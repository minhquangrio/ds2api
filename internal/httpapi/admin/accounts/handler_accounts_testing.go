package accounts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	authn "ds2api/internal/auth"
	"ds2api/internal/config"
	dsclient "ds2api/internal/deepseek/client"
	"ds2api/internal/geminiweb"
	"ds2api/internal/grok"
	"ds2api/internal/muse"
	"ds2api/internal/netsafe"
	"ds2api/internal/prompt"
	"ds2api/internal/promptcompat"
	"ds2api/internal/sse"
)

type modelAliasSnapshotReader struct {
	aliases map[string]string
}

func (m modelAliasSnapshotReader) ModelAliases() map[string]string {
	return m.aliases
}

func (h *Handler) testSingleAccount(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	identifier, _ := req["identifier"].(string)
	if strings.TrimSpace(identifier) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "需要账号标识（identifier / email / mobile）"})
		return
	}
	acc, ok := findAccountByIdentifier(h.Store, identifier)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "账号不存在"})
		return
	}
	model, _ := req["model"].(string)
	if model == "" {
		model = "deepseek-v4-flash"
	}
	message, _ := req["message"].(string)
	result := h.testAccount(r.Context(), acc, model, message)
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) testAllAccounts(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	model, _ := req["model"].(string)
	if model == "" {
		model = "deepseek-v4-flash"
	}
	accounts := h.Store.Snapshot().Accounts
	if len(accounts) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"total": 0, "success": 0, "failed": 0, "results": []any{}})
		return
	}

	// Concurrent testing with a semaphore to limit parallelism.
	const maxConcurrency = 5
	results := runAccountTestsConcurrently(accounts, maxConcurrency, func(_ int, account config.Account) map[string]any {
		return h.testAccount(r.Context(), account, model, "")
	})

	success := 0
	for _, res := range results {
		if ok, _ := res["success"].(bool); ok {
			success++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": len(accounts), "success": success, "failed": len(accounts) - success, "results": results})
}

func runAccountTestsConcurrently(accounts []config.Account, maxConcurrency int, testFn func(int, config.Account) map[string]any) []map[string]any {
	if maxConcurrency <= 0 {
		maxConcurrency = 1
	}
	sem := make(chan struct{}, maxConcurrency)
	results := make([]map[string]any, len(accounts))
	var wg sync.WaitGroup
	for i, acc := range accounts {
		wg.Add(1)
		go func(idx int, account config.Account) {
			defer wg.Done()
			sem <- struct{}{}        // acquire
			defer func() { <-sem }() // release
			results[idx] = testFn(idx, account)
		}(i, acc)
	}
	wg.Wait()
	return results
}

func (h *Handler) testAccount(ctx context.Context, acc config.Account, model, message string) map[string]any {
	start := time.Now()
	identifier := acc.Identifier()
	result := map[string]any{
		"account":         identifier,
		"success":         false,
		"response_time":   0,
		"message":         "",
		"model":           model,
		"session_count":   0,
		"config_writable": !h.Store.IsEnvBacked(),
		"config_warning":  "",
	}
	defer func() {
		status := "failed"
		if ok, _ := result["success"].(bool); ok {
			status = "ok"
		}
		_ = h.Store.UpdateAccountTestStatus(identifier, status)
	}()

	if acc.IsMuse() {
		// A Muse account has no DeepSeek token and no password: the only real
		// check is the worker opening a session against muse.ai.
		h.testMuseAccount(ctx, acc, result)
		return result
	}

	if acc.IsGrok() {
		client, err := grok.DefaultRuntime().GetClient(ctx, acc, h.Store)
		if err != nil {
			result["message"] = "Grok 客户端初始化失败: " + err.Error()
			return result
		}
		if strings.TrimSpace(message) == "" {
			quota, qErr := client.FetchQuota(ctx, identifier)
			if qErr != nil {
				result["message"] = "Grok SSO 验证失败: " + qErr.Error()
				return result
			}
			result["success"] = true
			result["message"] = fmt.Sprintf("Grok SSO 验证成功 (%s)", quota.Tier)
			result["response_time"] = int(time.Since(start).Milliseconds())
			return result
		}
		testModel := model
		if !config.IsSupportedGrokModel(testModel) {
			testModel = "grok-4.20-fast"
		}
		turn, gErr := grok.ExecuteTurn(ctx, client, promptcompat.StandardRequest{
			RequestedModel:  testModel,
			ResolvedModel:   testModel,
			ResponseModel:   testModel,
			FinalPrompt:     message,
			PromptTokenText: message,
		})
		if gErr != nil {
			result["message"] = "Grok 请求失败: " + gErr.Error()
			return result
		}
		result["success"] = true
		result["message"] = turn.Text
		result["response_time"] = int(time.Since(start).Milliseconds())
		return result
	}

	if acc.IsGemini() {
		client, err := geminiweb.DefaultRuntime().GetClient(ctx, acc, h.Store)
		if err != nil {
			result["message"] = "Gemini 客户端初始化失败: " + err.Error()
			return result
		}
		if strings.TrimSpace(message) == "" {
			sess := client.Session()
			if sess.AccessToken == "" {
				result["message"] = "Gemini 会话初始化失败 (无 AccessToken)"
				return result
			}
			result["success"] = true
			result["message"] = "Gemini 会话初始化成功"
			result["response_time"] = int(time.Since(start).Milliseconds())
			return result
		}
		res, err := client.Generate(ctx, message, geminiweb.GenerateOptions{
			Model: model,
		})
		if err != nil {
			result["message"] = "Gemini 请求失败: " + err.Error()
			return result
		}
		result["success"] = true
		result["message"] = res.Text
		result["response_time"] = int(time.Since(start).Milliseconds())
		return result
	}

	token := strings.TrimSpace(acc.Token)
	if token == "" && strings.TrimSpace(acc.Cookies) != "" {
		if parsed, pErr := dsclient.ParseDeepSeekSession(acc.Cookies); pErr == nil && parsed.Token != "" {
			token = parsed.Token
			_ = h.Store.UpdateAccountToken(acc.Identifier(), token)
		}
	}
	if token == "" {
		if strings.TrimSpace(acc.Password) == "" {
			result["message"] = "DeepSeek 账号缺少 Token 或有效 Cookie（无密码可供登录）"
			return result
		}
		var err error
		token, err = h.DS.Login(ctx, acc)
		if err != nil {
			result["message"] = "登录失败: " + err.Error()
			return result
		}
		if err := h.Store.UpdateAccountToken(acc.Identifier(), token); err != nil {
			result["config_warning"] = "登录成功，但 token 持久化失败（仅保存在内存，重启后会丢失）: " + err.Error()
		}
	}
	if acc.IsMuted() {
		result["message"] = fmt.Sprintf("账号已被禁言，解禁时间: %s", formatMuteUntil(acc.MutedUntil))
		result["muted"] = true
		result["muted_until"] = acc.MutedUntil
		return result
	}
	authCtx := &authn.RequestAuth{UseConfigToken: false, DeepSeekToken: token, AccountID: identifier, Account: acc}
	proxyCtx := authn.WithAuth(ctx, authCtx)
	sessionID, err := h.DS.CreateSession(proxyCtx, authCtx, 1)
	if err != nil {
		if strings.TrimSpace(acc.Password) != "" {
			newToken, loginErr := h.DS.Login(proxyCtx, acc)
			if loginErr != nil {
				result["message"] = "创建会话失败: " + err.Error()
				return result
			}
			token = newToken
			authCtx.DeepSeekToken = token
			if err := h.Store.UpdateAccountToken(acc.Identifier(), token); err != nil {
				result["config_warning"] = "刷新 token 成功，但 token 持久化失败（仅保存在内存，重启后会丢失）: " + err.Error()
			}
			sessionID, err = h.DS.CreateSession(proxyCtx, authCtx, 1)
			if err != nil {
				result["message"] = "创建会话失败: " + err.Error()
				return result
			}
		} else {
			result["message"] = "创建会话失败（Token/Cookie 可能已失效，请更新 Cookie）: " + err.Error()
			return result
		}
	}

	// 获取会话数量
	sessionStats, sessionErr := h.DS.GetSessionCountForToken(proxyCtx, token)
	if sessionErr == nil && sessionStats != nil {
		result["session_count"] = sessionStats.FirstPageCount
	}

	if strings.TrimSpace(message) == "" {
		result["success"] = true
		result["message"] = "Token 刷新成功（登录与会话创建成功）"
		if warning, _ := result["config_warning"].(string); strings.TrimSpace(warning) != "" {
			result["message"] = result["message"].(string) + "；" + warning
		}
		result["response_time"] = int(time.Since(start).Milliseconds())
		return result
	}
	thinking, search, ok := config.GetModelConfig(model)
	target, resolved := config.ResolveModelTarget(modelAliasSnapshotReader{
		aliases: h.Store.Snapshot().ModelAliases,
	}, model)
	if resolved {
		model = target.Canonical
		thinking, search, ok = config.GetModelConfig(model)
	}
	if !ok {
		thinking, search = false, false
	}
	pow, err := h.DS.GetPow(proxyCtx, authCtx, 1)
	if err != nil {
		result["message"] = "获取 PoW 失败: " + err.Error()
		return result
	}
	payload := promptcompat.StandardRequest{
		ResolvedModel: model,
		FinalPrompt:   prompt.MessagesPrepare([]map[string]any{{"role": "user", "content": message}}),
		Thinking:      thinking,
		Search:        search,
	}.CompletionPayload(sessionID)
	resp, err := h.DS.CallCompletion(proxyCtx, authCtx, payload, pow, 1)
	if err != nil {
		result["message"] = "请求失败: " + err.Error()
		return result
	}
	if resp.StatusCode != http.StatusOK {
		defer func() { _ = resp.Body.Close() }()
		result["message"] = fmt.Sprintf("请求失败: HTTP %d", resp.StatusCode)
		return result
	}
	collected := sse.CollectStream(resp, thinking, true)
	result["success"] = true
	result["response_time"] = int(time.Since(start).Milliseconds())
	if collected.Text != "" {
		result["message"] = collected.Text
	} else {
		result["message"] = "（无回复内容）"
	}
	if collected.Thinking != "" {
		result["thinking"] = collected.Thinking
	}
	return result
}

func (h *Handler) testAPI(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	model, _ := req["model"].(string)
	message, _ := req["message"].(string)
	apiKey, _ := req["api_key"].(string)
	if model == "" {
		model = "deepseek-v4-flash"
	}
	if message == "" {
		message = "你好"
	}
	if apiKey == "" {
		keys := h.Store.Snapshot().Keys
		if len(keys) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "没有可用的 API Key"})
			return
		}
		apiKey = keys[0]
	}
	host := strings.TrimSpace(r.Host)
	hostForCheck := host
	if h, _, splitErr := net.SplitHostPort(host); splitErr == nil {
		hostForCheck = h
	}
	if err := netsafe.CheckSelfTestHost(hostForCheck); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
		return
	}
	scheme := "http"
	if strings.Contains(strings.ToLower(host), "vercel") || strings.Contains(strings.ToLower(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	payload := map[string]any{"model": model, "messages": []map[string]any{{"role": "user", "content": message}}, "stream": false}
	b, _ := json.Marshal(payload)
	request, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, fmt.Sprintf("%s://%s/v1/chat/completions", scheme, host), bytes.NewReader(b))
	request.Header.Set("Authorization", "Bearer "+apiKey)
	request.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(request)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": err.Error()})
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK {
		var parsed any
		_ = json.Unmarshal(body, &parsed)
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "status_code": resp.StatusCode, "response": parsed})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": false, "status_code": resp.StatusCode, "response": string(body)})
}

func (h *Handler) deleteAllSessions(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	identifier, _ := req["identifier"].(string)
	if strings.TrimSpace(identifier) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "需要账号标识（identifier / email / mobile）"})
		return
	}
	acc, ok := findAccountByIdentifier(h.Store, identifier)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "账号不存在"})
		return
	}

	authCtx := &authn.RequestAuth{UseConfigToken: false, AccountID: acc.Identifier(), Account: acc}
	proxyCtx := authn.WithAuth(r.Context(), authCtx)
	token := strings.TrimSpace(acc.Token)
	if token == "" && strings.TrimSpace(acc.Cookies) != "" {
		if parsed, pErr := dsclient.ParseDeepSeekSession(acc.Cookies); pErr == nil && parsed.Token != "" {
			token = parsed.Token
			_ = h.Store.UpdateAccountToken(acc.Identifier(), token)
		}
	}
	if token == "" {
		if strings.TrimSpace(acc.Password) == "" {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "message": "账号缺少 Token 或有效 Cookie（无密码可供登录）"})
			return
		}
		var err error
		token, err = h.DS.Login(proxyCtx, acc)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "message": "登录失败: " + err.Error()})
			return
		}
		_ = h.Store.UpdateAccountToken(acc.Identifier(), token)
	}
	authCtx.DeepSeekToken = token

	// 删除所有会话
	err := h.DS.DeleteAllSessionsForToken(proxyCtx, token)
	if err != nil {
		if strings.TrimSpace(acc.Password) != "" {
			// token 可能过期，尝试重新登录并重试一次
			newToken, loginErr := h.DS.Login(proxyCtx, acc)
			if loginErr != nil {
				writeJSON(w, http.StatusOK, map[string]any{"success": false, "message": "删除失败: " + err.Error()})
				return
			}
			token = newToken
			_ = h.Store.UpdateAccountToken(acc.Identifier(), token)
			authCtx.DeepSeekToken = token
			if retryErr := h.DS.DeleteAllSessionsForToken(proxyCtx, token); retryErr != nil {
				writeJSON(w, http.StatusOK, map[string]any{"success": false, "message": "删除失败: " + retryErr.Error()})
				return
			}
		} else {
			writeJSON(w, http.StatusOK, map[string]any{"success": false, "message": "删除失败（Token/Cookie 可能已失效）: " + err.Error()})
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "删除成功"})
}

// testMuseAccount validates one Muse session through the worker probe. It
// never invents a quota and never falls back to a DeepSeek login.
func (h *Handler) testMuseAccount(ctx context.Context, acc config.Account, out map[string]any) {
	if strings.TrimSpace(acc.Cookies) == "" {
		out["message"] = "Muse 账号缺少 cookies (hatch_sess)"
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	// The console "test" button also reports the usage allowance; a panel that
	// cannot be parsed is surfaced as quota_error, not as a session failure.
	probe, err := muse.ProbeAccount(probeCtx, acc, h.Store, true)
	if err != nil {
		out["message"] = "Muse worker 会话检测失败: " + err.Error()
		return
	}
	out["model"] = "muse"
	quota := muse.QuotaSummary(probe)
	if probe.Quota != nil {
		out["muse_quota"] = quota
	}
	switch probe.Status {
	case "ok":
		out["success"] = true
		out["message"] = museQuotaMessage(quota)
	case "expired":
		out["message"] = "Muse 会话已失效，请重新导入 cookie"
	default:
		detail := probe.Error
		if detail == "" {
			detail = "unknown error"
		}
		out["message"] = "Muse 会话检测失败: " + detail
	}
}

// museQuotaMessage renders the usage panel the worker just read, so the account
// row answers "how much is left" without opening a second dialog.
func museQuotaMessage(quota map[string]any) string {
	const base = "Muse 会话有效"
	plan, _ := quota["plan"].(string)
	used, hasUsed := quota["weekly_used_pct"]
	parts := make([]string, 0, 4)
	if plan != "" {
		parts = append(parts, plan)
	}
	if hasUsed {
		parts = append(parts, fmt.Sprintf("本周已用 %v%%", used))
	}
	if reset, _ := quota["weekly_reset"].(string); reset != "" {
		parts = append(parts, "重置 "+reset)
	}
	if left, _ := quota["extra_left"].(string); left != "" {
		parts = append(parts, "附加 "+left)
	}
	if detail, _ := quota["quota_error"].(string); detail != "" {
		parts = append(parts, "额度读取失败: "+detail)
	}
	if len(parts) == 0 {
		return base
	}
	return base + "（" + strings.Join(parts, "，") + "）"
}

func formatMuteUntil(muteUntil float64) string {
	if muteUntil <= 0 {
		return "未知"
	}
	t := time.Unix(int64(muteUntil), 0)
	return t.Format("2006-01-02 15:04:05")
}
