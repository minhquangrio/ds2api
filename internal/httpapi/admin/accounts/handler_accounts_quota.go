package accounts

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"ds2api/internal/config"
	"ds2api/internal/geminiweb"
	"ds2api/internal/grok"
	"ds2api/internal/muse"
)

const (
	allQuotasTimeout = 30 * time.Second
	allQuotasWorkers = 2
)

func (h *Handler) getAccountQuota(w http.ResponseWriter, r *http.Request) {
	identifier := chi.URLParam(r, "identifier")
	if decoded, err := url.PathUnescape(identifier); err == nil {
		identifier = decoded
	}

	acc, ok := findAccountByIdentifier(h.Store, identifier)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "账号不存在"})
		return
	}

	if acc.IsMuse() {
		h.writeMuseQuota(w, r, acc)
		return
	}

	if acc.IsGrok() {
		h.writeGrokQuota(w, r, acc)
		return
	}

	if !acc.IsGemini() {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "仅支持查询 Gemini / Muse / Grok 账号的配额与用量"})
		return
	}

	if strings.TrimSpace(acc.Cookies) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Gemini 账号未配置 cookies"})
		return
	}

	client, err := geminiweb.DefaultRuntime().GetClient(r.Context(), acc, h.Store)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": fmt.Sprintf("Gemini 客户端初始化失败: %v", err)})
		return
	}

	forceRefresh := r.URL.Query().Get("refresh") == "true"
	quotaSummary, err := client.GetFullQuota(r.Context(), forceRefresh)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": fmt.Sprintf("获取 Gemini 配额失败: %v", err)})
		return
	}

	quotaSummary.Identifier = acc.Identifier()
	writeJSON(w, http.StatusOK, quotaSummary)
}

// writeMuseQuota reports the real usage panel read by the worker. Muse has no
// usage API, so the numbers come from Settings → Usage and are reported as
// upstream printed them; an unreadable panel is an explicit quota_error, never
// a fabricated allowance.
func (h *Handler) writeMuseQuota(w http.ResponseWriter, r *http.Request, acc config.Account) {
	if strings.TrimSpace(acc.Cookies) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Muse 账号未配置 cookies (hatch_sess)"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	probe, err := muse.ProbeAccount(ctx, acc, h.Store, true)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": fmt.Sprintf("Muse 额度查询失败: %v", err)})
		return
	}
	if probe.Status == "expired" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"detail": "Muse 会话已失效，请重新导入 cookie", "identifier": acc.Identifier(),
			"provider": "muse", "status": probe.Status,
		})
		return
	}
	body := muse.QuotaSummary(probe)
	body["identifier"] = acc.Identifier()
	writeJSON(w, http.StatusOK, body)
}

func (h *Handler) writeGrokQuota(w http.ResponseWriter, r *http.Request, acc config.Account) {
	if strings.TrimSpace(acc.Cookies) == "" && strings.TrimSpace(acc.Token) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "Grok 账号未配置 SSO Token / Cookies"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	client, err := grok.DefaultRuntime().GetClient(ctx, acc, h.Store)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": fmt.Sprintf("Grok 客户端初始化失败: %v", err)})
		return
	}
	summary, err := client.FetchQuota(ctx, acc.Identifier())
	if err != nil {
		status := http.StatusBadGateway
		if grok.IsAuthError(err) {
			status = http.StatusUnauthorized
		}
		writeJSON(w, status, map[string]any{"detail": fmt.Sprintf("Grok 额度查询失败: %v", err)})
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (h *Handler) enableGrokNSFW(w http.ResponseWriter, r *http.Request) {
	identifier := chi.URLParam(r, "identifier")
	if decoded, err := url.PathUnescape(identifier); err == nil {
		identifier = decoded
	}
	acc, ok := findAccountByIdentifier(h.Store, identifier)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "账号不存在"})
		return
	}
	if !acc.IsGrok() {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "仅支持 Grok 账号"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	client, err := grok.DefaultRuntime().GetClient(ctx, acc, h.Store)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": fmt.Sprintf("Grok 客户端初始化失败: %v", err)})
		return
	}
	if err := client.EnableNSFWSequence(ctx); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": fmt.Sprintf("开启 NSFW / ToS 失败: %v", err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "ToS & NSFW initialized"})
}

func (h *Handler) getAllGeminiQuotas(w http.ResponseWriter, r *http.Request) {
	accounts := h.Store.Snapshot().Accounts
	var geminiAccounts []config.Account
	for _, acc := range accounts {
		if acc.IsGemini() {
			geminiAccounts = append(geminiAccounts, acc)
		}
	}

	if len(geminiAccounts) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"total":    0,
			"accounts": []any{},
		})
		return
	}

	forceRefresh := r.URL.Query().Get("refresh") == "true"
	type itemResult struct {
		Identifier string                               `json:"identifier"`
		Name       string                               `json:"name"`
		Email      string                               `json:"email,omitempty"`
		Enabled    bool                                 `json:"enabled"`
		Muted      bool                                 `json:"muted"`
		Quota      *geminiweb.GeminiAccountQuotaSummary `json:"quota,omitempty"`
		Error      string                               `json:"error,omitempty"`
	}

	results := make([]itemResult, len(geminiAccounts))
	var wg sync.WaitGroup
	// Note: Each account performs 3 sequential RPCs, so concurrency and timeout
	// depend on the total number of Gemini accounts.
	sem := make(chan struct{}, allQuotasWorkers)

	ctx, cancel := context.WithTimeout(r.Context(), allQuotasTimeout)
	defer cancel()

	for i, acc := range geminiAccounts {
		wg.Add(1)
		go func(idx int, a config.Account) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			res := itemResult{
				Identifier: a.Identifier(),
				Name:       a.Name,
				Email:      a.Email,
				Enabled:    a.IsEnabled(),
				Muted:      a.IsMuted(),
			}

			if strings.TrimSpace(a.Cookies) == "" {
				res.Error = "cookies not configured"
				results[idx] = res
				return
			}

			client, err := geminiweb.DefaultRuntime().GetClient(ctx, a, h.Store)
			if err != nil {
				res.Error = fmt.Sprintf("init client: %v", err)
				results[idx] = res
				return
			}

			quota, err := client.GetFullQuota(ctx, forceRefresh)
			if err != nil {
				res.Error = fmt.Sprintf("get quota: %v", err)
				results[idx] = res
				return
			}

			quota.Identifier = a.Identifier()
			res.Quota = quota
			results[idx] = res
		}(i, acc)
	}

	wg.Wait()

	writeJSON(w, http.StatusOK, map[string]any{
		"total":    len(results),
		"accounts": results,
	})
}
