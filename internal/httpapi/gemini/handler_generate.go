package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/go-chi/chi/v5"

	"ds2api/internal/assistantturn"
	"ds2api/internal/auth"
	"ds2api/internal/codex"
	"ds2api/internal/completionruntime"
	"ds2api/internal/config"
	"ds2api/internal/geminiweb"
	"ds2api/internal/grok"
	"ds2api/internal/httpapi/openai/history"
	"ds2api/internal/httpapi/openai/shared"
	"ds2api/internal/httpapi/requestbody"
	"ds2api/internal/modelroute"
	"ds2api/internal/muse"
	"ds2api/internal/promptcompat"
	"ds2api/internal/responsehistory"
	"ds2api/internal/sse"
	"ds2api/internal/toolcall"
	"ds2api/internal/translatorcliproxy"
	"ds2api/internal/util"

	sdktranslator "github.com/router-for-me/CLIProxyAPI/v6/sdk/translator"
)

func (h *Handler) handleGenerateContent(w http.ResponseWriter, r *http.Request, stream bool) {
	if isGeminiVercelProxyRequest(r) && h.proxyViaOpenAI(w, r, stream) {
		return
	}
	if h.Auth == nil || h.DS == nil {
		if h.OpenAI != nil && h.proxyViaOpenAI(w, r, stream) {
			return
		}
		writeGeminiError(w, http.StatusInternalServerError, "Gemini runtime backend unavailable.")
		return
	}
	if h.handleGeminiDirect(w, r, stream) {
		return
	}
	writeGeminiError(w, http.StatusBadGateway, "Failed to handle Gemini request.")
}

func isGeminiVercelProxyRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	return strings.TrimSpace(r.URL.Query().Get("__stream_prepare")) == "1" ||
		strings.TrimSpace(r.URL.Query().Get("__stream_release")) == "1"
}

func (h *Handler) handleGeminiDirect(w http.ResponseWriter, r *http.Request, stream bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, shared.GeneralMaxSize)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		if requestbody.IsTooLarge(err) {
			writeGeminiError(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else if errors.Is(err, requestbody.ErrInvalidUTF8Body) {
			writeGeminiError(w, http.StatusBadRequest, "invalid json")
		} else {
			writeGeminiError(w, http.StatusBadRequest, "invalid body")
		}
		return true
	}
	routeModel := strings.TrimSpace(chi.URLParam(r, "model"))
	var req map[string]any
	if err := json.Unmarshal(raw, &req); err != nil {
		writeGeminiError(w, http.StatusBadRequest, "invalid json")
		return true
	}
	if !h.Auth.ToolsEnabledForRequest(r) {
		delete(req, "tools")
	}
	plan, targetResolved := modelroute.BuildPlan(h.Store, routeModel)
	a, chosenTarget, chosenIdx, err := plan.Acquire(h.Auth, r, 0)
	if err != nil {
		status, msg := auth.MapAuthStatus(err)
		writeGeminiError(w, status, msg)
		return true
	}
	defer func() { h.Auth.Release(a) }()

	prepareStdReq := func(curAuth *auth.RequestAuth, target config.ModelTarget, resolved bool) (promptcompat.StandardRequest, int, error) {
		var (
			sr   promptcompat.StandardRequest
			nErr error
		)
		if resolved && strings.TrimSpace(target.Canonical) != "" {
			sr, nErr = normalizeGeminiRequestWithTarget(routeModel, req, stream, target)
		} else {
			sr, nErr = normalizeGeminiRequest(h.Store, routeModel, req, stream)
		}
		if nErr != nil {
			return promptcompat.StandardRequest{}, http.StatusBadRequest, nErr
		}
		outReq, fileErr := h.applyCurrentInputFile(r.Context(), curAuth, sr)
		if fileErr != nil {
			status, _ := mapCurrentInputFileError(fileErr)
			return promptcompat.StandardRequest{}, status, fileErr
		}
		return outReq, http.StatusOK, nil
	}
	stdReq, prepStatus, err := prepareStdReq(a, chosenTarget, targetResolved)
	if err != nil {
		msg := err.Error()
		if prepStatus != http.StatusBadRequest {
			_, msg = mapCurrentInputFileError(err)
		}
		writeGeminiError(w, prepStatus, msg)
		return true
	}
	quotaModel := plan.QuotaModel
	if quotaModel == "" {
		quotaModel = stdReq.ResolvedModel
	}
	if err := h.Auth.EnforceKeyModelQuota(r, h.UsageLedger, quotaModel); err != nil {
		status, msg := auth.MapAuthStatus(err)
		writeGeminiError(w, status, msg)
		return true
	}
	historySession := responsehistory.Start(responsehistory.StartParams{
		Store:    h.ChatHistory,
		Ledger:   h.UsageLedger,
		Request:  r,
		Auth:     a,
		Surface:  "gemini.generate_content",
		Standard: stdReq,
	})

	tryFallback := func() bool {
		if chosenIdx < 0 || chosenIdx+1 >= len(plan.Candidates) {
			return false
		}
		nextA, nextTarget, nextIdx, nextErr := plan.Acquire(h.Auth, r, chosenIdx+1)
		if nextErr != nil {
			return false
		}
		nextReq, _, prepErr := prepareStdReq(nextA, nextTarget, true)
		if prepErr != nil {
			h.Auth.Release(nextA)
			return false
		}
		h.Auth.Release(a)
		a = nextA
		chosenTarget = nextTarget
		chosenIdx = nextIdx
		stdReq = nextReq
		if historySession != nil {
			historySession.SetAccountID(a.AccountID)
		}
		return true
	}

	for {
		if a.Provider == "gemini" {
			onSwitched := func(newAccountID string) {
				if historySession != nil {
					historySession.SetAccountID(newAccountID)
				}
			}
			if stream {
				thinking, text, streamErr := geminiweb.ExecuteStreamWithRetry(
					r.Context(), a, h.Store, stdReq, w, geminiweb.StreamGeminiContentBuffered, onSwitched,
				)
				if streamErr != nil {
					if thinking == "" && text == "" && errors.Is(streamErr, geminiweb.ErrAllGeminiAccountsCoolingDown) && tryFallback() {
						continue
					}
					config.Logger.Warn("[gemini] stream error", "error", streamErr)
					statusCode := http.StatusBadGateway
					errCode := "upstream_error"
					if errors.Is(streamErr, geminiweb.ErrAllGeminiAccountsCoolingDown) {
						statusCode = http.StatusTooManyRequests
						errCode = "all_gemini_accounts_cooling_down"
					}
					if historySession != nil {
						historySession.Error(statusCode, streamErr.Error(), errCode, thinking, text)
					}
					if thinking == "" && text == "" {
						writeGeminiError(w, statusCode, streamErr.Error())
					}
					return true
				}
				if historySession != nil {
					historySession.Success(http.StatusOK, thinking, text, "STOP", nil)
				}
				return true
			}
			turn, err := geminiweb.ExecuteTurnWithRetry(r.Context(), a, h.Store, stdReq, onSwitched)
			if err != nil {
				if errors.Is(err, geminiweb.ErrAllGeminiAccountsCoolingDown) && tryFallback() {
					continue
				}
				statusCode := http.StatusBadGateway
				errCode := "upstream_error"
				if errors.Is(err, geminiweb.ErrAllGeminiAccountsCoolingDown) {
					statusCode = http.StatusTooManyRequests
					errCode = "all_gemini_accounts_cooling_down"
				}
				if historySession != nil {
					historySession.Error(statusCode, err.Error(), errCode, "", "")
				}
				writeGeminiError(w, statusCode, err.Error())
				return true
			}
			if historySession != nil {
				historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
			}
			writeJSON(w, http.StatusOK, buildGeminiGenerateContentResponseFromTurn(turn))
			return true
		}
		if a.Provider == "grok" {
			onSwitched := func(id string) {
				if historySession != nil {
					historySession.SetAccountID(id)
				}
			}
			if stream {
				turn, streamErr := grok.ExecuteStreamTurnWithRetry(r.Context(), a, h.Store, stdReq, w, grok.StreamGeminiContentWithTurn, onSwitched)
				if streamErr != nil {
					status, code := grok.ErrorDetail(turn, streamErr)
					config.Logger.Warn("[grok] stream error", "error", streamErr)
					if historySession != nil {
						historySession.ErrorTurn(status, streamErr.Error(), code, turn)
					}
					if !grok.StreamCommitted(streamErr) {
						writeGeminiError(w, status, streamErr.Error())
					}
					return true
				}
				if historySession != nil {
					historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
				}
				return true
			}
			turn, err := grok.ExecuteTurnWithRetry(r.Context(), a, h.Store, stdReq, onSwitched)
			if err != nil {
				status, code := grok.ErrorDetail(turn, err)
				if historySession != nil {
					historySession.ErrorTurn(status, err.Error(), code, turn)
				}
				writeGeminiError(w, status, err.Error())
				return true
			}
			if historySession != nil {
				historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
			}
			writeJSON(w, http.StatusOK, buildGeminiGenerateContentResponseFromTurn(turn))
			return true
		}
		if a.Provider == "codex" {
			client, err := codex.DefaultRuntime().GetClient(r.Context(), a.Account, h.Store)
			if err != nil {
				if historySession != nil {
					historySession.Error(http.StatusBadGateway, err.Error(), "upstream_error", "", "")
				}
				writeGeminiError(w, http.StatusBadGateway, err.Error())
				return true
			}
			if stream {
				thinking, text, streamErr := codex.StreamGeminiContent(r.Context(), client, stdReq, w)
				if streamErr != nil {
					config.Logger.Warn("[codex] stream error", "error", streamErr)
					if historySession != nil {
						historySession.Error(http.StatusBadGateway, streamErr.Error(), "upstream_error", thinking, text)
					}
					return true
				}
				if historySession != nil {
					historySession.Success(http.StatusOK, thinking, text, "STOP", nil)
				}
				return true
			}
			turn, err := codex.ExecuteTurn(r.Context(), client, stdReq)
			if err != nil {
				if historySession != nil {
					historySession.Error(http.StatusBadGateway, err.Error(), "upstream_error", "", "")
				}
				writeGeminiError(w, http.StatusBadGateway, err.Error())
				return true
			}
			if historySession != nil {
				historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
			}
			writeJSON(w, http.StatusOK, buildGeminiGenerateContentResponseFromTurn(turn))
			return true
		}
		if a.Provider == "grok" {
			onSwitched := func(id string) {
				if historySession != nil {
					historySession.SetAccountID(id)
				}
			}
			if stream {
				turn, streamErr := grok.ExecuteStreamTurnWithRetry(r.Context(), a, h.Store, stdReq, w, grok.StreamGeminiContentWithTurn, onSwitched)
				if streamErr != nil {
					status, code := grok.ErrorDetail(turn, streamErr)
					config.Logger.Warn("[grok] stream error", "error", streamErr)
					if historySession != nil {
						historySession.ErrorTurn(status, streamErr.Error(), code, turn)
					}
					if !grok.StreamCommitted(streamErr) {
						writeGeminiError(w, status, streamErr.Error())
					}
					return true
				}
				if historySession != nil {
					historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
				}
				return true
			}
			turn, err := grok.ExecuteTurnWithRetry(r.Context(), a, h.Store, stdReq, onSwitched)
			if err != nil {
				status, code := grok.ErrorDetail(turn, err)
				if historySession != nil {
					historySession.ErrorTurn(status, err.Error(), code, turn)
				}
				writeGeminiError(w, status, err.Error())
				return true
			}
			if historySession != nil {
				historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
			}
			writeJSON(w, http.StatusOK, buildGeminiGenerateContentResponseFromTurn(turn))
			return true
		}
		if a.Provider == "muse" {
			onSwitched := func(id string) {
				if historySession != nil {
					historySession.SetAccountID(id)
				}
			}
			if stream {
				turn, streamErr := muse.ExecuteStreamTurnWithRetry(r.Context(), a, h.Store, stdReq, w, muse.StreamGeminiContentWithTurn, onSwitched)
				if streamErr != nil {
					if !muse.StreamCommitted(streamErr) && (errors.Is(streamErr, muse.ErrAllMuseAccountsCoolingDown) || errors.Is(streamErr, muse.ErrMuseWorkerUnavailable)) && tryFallback() {
						continue
					}
					status, code := muse.ErrorDetail(turn, streamErr)
					config.Logger.Warn("[muse] stream error", "error", streamErr)
					if historySession != nil {
						historySession.ErrorTurn(status, streamErr.Error(), code, turn)
					}
					if !muse.StreamCommitted(streamErr) {
						writeGeminiError(w, status, streamErr.Error())
					}
					return true
				}
				if historySession != nil {
					historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
				}
				return true
			}
			turn, err := muse.ExecuteTurnWithRetry(r.Context(), a, h.Store, stdReq, onSwitched)
			if err != nil {
				if (errors.Is(err, muse.ErrAllMuseAccountsCoolingDown) || errors.Is(err, muse.ErrMuseWorkerUnavailable)) && tryFallback() {
					continue
				}
				status, code := muse.ErrorDetail(turn, err)
				if historySession != nil {
					historySession.ErrorTurn(status, err.Error(), code, turn)
				}
				writeGeminiError(w, status, err.Error())
				return true
			}
			if historySession != nil {
				historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
			}
			writeJSON(w, http.StatusOK, buildGeminiGenerateContentResponseFromTurn(turn))
			return true
		}
		if a.Provider == "grok" {
			onSwitched := func(id string) {
				if historySession != nil {
					historySession.SetAccountID(id)
				}
			}
			if stream {
				turn, streamErr := grok.ExecuteStreamTurnWithRetry(r.Context(), a, h.Store, stdReq, w, grok.StreamGeminiContentWithTurn, onSwitched)
				if streamErr != nil {
					status, code := grok.ErrorDetail(turn, streamErr)
					config.Logger.Warn("[grok] stream error", "error", streamErr)
					if historySession != nil {
						historySession.ErrorTurn(status, streamErr.Error(), code, turn)
					}
					if !grok.StreamCommitted(streamErr) {
						writeGeminiError(w, status, streamErr.Error())
					}
					return true
				}
				if historySession != nil {
					historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
				}
				return true
			}
			turn, err := grok.ExecuteTurnWithRetry(r.Context(), a, h.Store, stdReq, onSwitched)
			if err != nil {
				status, code := grok.ErrorDetail(turn, err)
				if historySession != nil {
					historySession.ErrorTurn(status, err.Error(), code, turn)
				}
				writeGeminiError(w, status, err.Error())
				return true
			}
			if historySession != nil {
				historySession.SuccessTurn(http.StatusOK, turn, responsehistory.GenericUsage(turn))
			}
			writeJSON(w, http.StatusOK, buildGeminiGenerateContentResponseFromTurn(turn))
			return true
		}
		if stream {
			h.handleGeminiDirectStream(w, r, a, stdReq, historySession)
			return true
		}
		result, outErr := completionruntime.ExecuteNonStreamWithRetry(r.Context(), h.DS, a, stdReq, completionruntime.Options{
			RetryEnabled:        true,
			CurrentInputFile:    h.Store,
			ExpertPromptSegment: h.Store,
		})
		if outErr != nil {
			if historySession != nil {
				if completionruntime.IsDirectTokenAuthError(outErr) {
					historySession.Discard()
				} else {
					historySession.ErrorTurn(outErr.Status, outErr.Message, outErr.Code, result.Turn)
				}
			}
			writeGeminiError(w, outErr.Status, outErr.Message)
			return true
		}
		if historySession != nil {
			historySession.SuccessTurn(http.StatusOK, result.Turn, responsehistory.GenericUsage(result.Turn))
		}
		writeJSON(w, http.StatusOK, buildGeminiGenerateContentResponseFromTurn(result.Turn))
		return true
	}
}

func (h *Handler) applyCurrentInputFile(ctx context.Context, a *auth.RequestAuth, stdReq promptcompat.StandardRequest) (promptcompat.StandardRequest, error) {
	if h == nil {
		return stdReq, nil
	}
	return (history.Service{Store: h.Store, DS: h.DS}).ApplyCurrentInputFile(ctx, a, stdReq)
}

func mapCurrentInputFileError(err error) (int, string) {
	return history.MapError(err)
}

func (h *Handler) handleGeminiDirectStream(w http.ResponseWriter, r *http.Request, a *auth.RequestAuth, stdReq promptcompat.StandardRequest, historySession *responsehistory.Session) {
	start, outErr := completionruntime.StartCompletion(r.Context(), h.DS, a, stdReq, completionruntime.Options{
		CurrentInputFile:    h.Store,
		ExpertPromptSegment: h.Store,
	})
	if outErr != nil {
		if historySession != nil {
			if completionruntime.IsDirectTokenAuthError(outErr) {
				historySession.Discard()
			} else {
				historySession.Error(outErr.Status, outErr.Message, outErr.Code, "", "")
			}
		}
		writeGeminiError(w, outErr.Status, outErr.Message)
		return
	}
	streamReq := start.Request
	h.handleStreamGenerateContentWithRetry(w, r, a, start.Response, start.Payload, start.Pow, streamReq, streamReq.ResponseModel, streamReq.PromptTokenText, streamReq.Thinking, streamReq.Search, streamReq.ToolNames, streamReq.ToolsRaw, historySession)
}

func (h *Handler) proxyViaOpenAI(w http.ResponseWriter, r *http.Request, stream bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, shared.GeneralMaxSize)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		if requestbody.IsTooLarge(err) {
			writeGeminiError(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else if errors.Is(err, requestbody.ErrInvalidUTF8Body) {
			writeGeminiError(w, http.StatusBadRequest, "invalid json")
		} else {
			writeGeminiError(w, http.StatusBadRequest, "invalid body")
		}
		return true
	}
	routeModel := strings.TrimSpace(chi.URLParam(r, "model"))
	var req map[string]any
	if err := json.Unmarshal(raw, &req); err != nil {
		writeGeminiError(w, http.StatusBadRequest, "invalid json")
		return true
	}
	translatedReq := translatorcliproxy.ToOpenAI(sdktranslator.FormatGemini, routeModel, raw, stream)
	if !strings.Contains(string(translatedReq), `"stream"`) {
		var reqMap map[string]any
		if json.Unmarshal(translatedReq, &reqMap) == nil {
			reqMap["stream"] = stream
			if b, e := json.Marshal(reqMap); e == nil {
				translatedReq = b
			}
		}
	}
	translatedReq = applyGeminiThinkingPolicyToOpenAIRequest(translatedReq, req)

	isVercelPrepare := strings.TrimSpace(r.URL.Query().Get("__stream_prepare")) == "1"
	isVercelRelease := strings.TrimSpace(r.URL.Query().Get("__stream_release")) == "1"

	if isVercelRelease {
		proxyReq := r.Clone(r.Context())
		proxyReq.URL.Path = "/v1/chat/completions"
		proxyReq.Body = io.NopCloser(bytes.NewReader(raw))
		proxyReq.ContentLength = int64(len(raw))
		rec := httptest.NewRecorder()
		h.OpenAI.ChatCompletions(rec, proxyReq)
		res := rec.Result()
		defer func() { _ = res.Body.Close() }()
		body, _ := io.ReadAll(res.Body)
		for k, vv := range res.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(body)
		return true
	}

	proxyReq := r.Clone(r.Context())
	proxyReq.URL.Path = "/v1/chat/completions"
	proxyReq.Body = io.NopCloser(bytes.NewReader(translatedReq))
	proxyReq.ContentLength = int64(len(translatedReq))

	if stream && !isVercelPrepare {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		streamWriter := translatorcliproxy.NewOpenAIStreamTranslatorWriter(w, sdktranslator.FormatGemini, routeModel, raw, translatedReq)
		h.OpenAI.ChatCompletions(streamWriter, proxyReq)
		return true
	}

	rec := httptest.NewRecorder()
	h.OpenAI.ChatCompletions(rec, proxyReq)
	res := rec.Result()
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		for k, vv := range res.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		writeGeminiErrorFromOpenAI(w, res.StatusCode, body)
		return true
	}
	if isVercelPrepare {
		for k, vv := range res.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(body)
		return true
	}
	converted := translatorcliproxy.FromOpenAINonStream(sdktranslator.FormatGemini, routeModel, raw, translatedReq, body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(converted)
	return true
}

func applyGeminiThinkingPolicyToOpenAIRequest(translated []byte, original map[string]any) []byte {
	req := map[string]any{}
	if err := json.Unmarshal(translated, &req); err != nil {
		return translated
	}
	enabled, ok := resolveGeminiThinkingOverride(original)
	if !ok {
		return translated
	}
	typ := "disabled"
	if enabled {
		typ = "enabled"
	}
	req["thinking"] = map[string]any{"type": typ}
	out, err := json.Marshal(req)
	if err != nil {
		return translated
	}
	return out
}

func resolveGeminiThinkingOverride(req map[string]any) (bool, bool) {
	generationConfig, ok := req["generationConfig"].(map[string]any)
	if !ok {
		generationConfig, ok = req["generation_config"].(map[string]any)
	}
	if !ok {
		return false, false
	}
	thinkingConfig, ok := generationConfig["thinkingConfig"].(map[string]any)
	if !ok {
		thinkingConfig, ok = generationConfig["thinking_config"].(map[string]any)
	}
	if !ok {
		return false, false
	}
	budget, ok := numericAny(thinkingConfig["thinkingBudget"])
	if !ok {
		budget, ok = numericAny(thinkingConfig["thinking_budget"])
	}
	if !ok {
		return false, false
	}
	return budget > 0, true
}

func numericAny(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func writeGeminiErrorFromOpenAI(w http.ResponseWriter, status int, raw []byte) {
	message := strings.TrimSpace(string(raw))
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err == nil {
		if errObj, ok := parsed["error"].(map[string]any); ok {
			if msg, ok := errObj["message"].(string); ok && strings.TrimSpace(msg) != "" {
				message = strings.TrimSpace(msg)
			}
		}
	}
	if message == "" {
		message = http.StatusText(status)
	}
	writeGeminiError(w, status, message)
}

//nolint:unused // retained for native Gemini non-stream handling path.
func (h *Handler) handleNonStreamGenerateContent(w http.ResponseWriter, resp *http.Response, model, finalPrompt string, thinkingEnabled bool, toolNames []string) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if detail := completionruntime.TryDetectCaptchaFromBody(body); detail != "" {
			config.Logger.Warn("[gemini_nonstream] captcha challenge detected on initial response", "detail", detail)
		}
		writeGeminiError(w, resp.StatusCode, strings.TrimSpace(string(body)))
		return
	}

	result := sse.CollectStream(resp, thinkingEnabled, true)
	writeJSON(w, http.StatusOK, buildGeminiGenerateContentResponse(
		model,
		finalPrompt,
		cleanVisibleOutput(result.Thinking, false),
		cleanVisibleOutput(result.Text, false),
		toolNames,
	))
}

//nolint:unused // retained for native Gemini non-stream handling path.
func buildGeminiGenerateContentResponse(model, finalPrompt, finalThinking, finalText string, toolNames []string) map[string]any {
	parts := buildGeminiPartsFromFinal(finalText, finalThinking, toolNames)
	usage := buildGeminiUsage(model, finalPrompt, finalThinking, finalText)
	return map[string]any{
		"candidates": []map[string]any{
			{
				"index": 0,
				"content": map[string]any{
					"role":  "model",
					"parts": parts,
				},
				"finishReason": "STOP",
			},
		},
		"modelVersion":  model,
		"usageMetadata": usage,
	}
}

func buildGeminiGenerateContentResponseFromTurn(turn assistantturn.Turn) map[string]any {
	parts := buildGeminiPartsFromTurn(turn)
	return map[string]any{
		"candidates": []map[string]any{
			{
				"index": 0,
				"content": map[string]any{
					"role":  "model",
					"parts": parts,
				},
				"finishReason": "STOP",
			},
		},
		"modelVersion": turn.Model,
		"usageMetadata": map[string]any{
			"promptTokenCount":     turn.Usage.InputTokens,
			"candidatesTokenCount": turn.Usage.OutputTokens,
			"totalTokenCount":      turn.Usage.TotalTokens,
		},
	}
}

func buildGeminiPartsFromTurn(turn assistantturn.Turn) []map[string]any {
	thinkingPart := func() []map[string]any {
		if turn.Thinking == "" {
			return nil
		}
		return []map[string]any{{"text": turn.Thinking, "thought": true}}
	}
	if len(turn.ToolCalls) > 0 {
		parts := thinkingPart()
		if parts == nil {
			parts = make([]map[string]any, 0, len(turn.ToolCalls))
		}
		for _, tc := range turn.ToolCalls {
			parts = append(parts, map[string]any{
				"functionCall": map[string]any{
					"name": tc.Name,
					"args": tc.Input,
				},
			})
		}
		return parts
	}
	parts := thinkingPart()
	if turn.Text != "" {
		parts = append(parts, map[string]any{"text": turn.Text})
	}
	if len(parts) == 0 {
		parts = append(parts, map[string]any{"text": ""})
	}
	return parts
}

//nolint:unused // retained for native Gemini non-stream handling path.
func buildGeminiUsage(model, finalPrompt, finalThinking, finalText string) map[string]any {
	promptTokens := util.CountPromptTokens(finalPrompt, model)
	reasoningTokens := util.CountOutputTokens(finalThinking, model)
	completionTokens := util.CountOutputTokens(finalText, model)
	return map[string]any{
		"promptTokenCount":     promptTokens,
		"candidatesTokenCount": reasoningTokens + completionTokens,
		"totalTokenCount":      promptTokens + reasoningTokens + completionTokens,
	}
}

//nolint:unused // retained for native Gemini non-stream handling path.
func buildGeminiPartsFromFinal(finalText, finalThinking string, toolNames []string) []map[string]any {
	detected := toolcall.ParseToolCalls(finalText, toolNames)
	if len(detected) == 0 && finalThinking != "" {
		detected = toolcall.ParseToolCalls(finalThinking, toolNames)
	}
	thinkingPart := func() []map[string]any {
		if finalThinking == "" {
			return nil
		}
		return []map[string]any{{"text": finalThinking, "thought": true}}
	}
	if len(detected) > 0 {
		parts := thinkingPart()
		if parts == nil {
			parts = make([]map[string]any, 0, len(detected))
		}
		for _, tc := range detected {
			parts = append(parts, map[string]any{
				"functionCall": map[string]any{
					"name": tc.Name,
					"args": tc.Input,
				},
			})
		}
		return parts
	}

	parts := thinkingPart()
	if finalText != "" {
		parts = append(parts, map[string]any{"text": finalText})
	}
	if len(parts) == 0 {
		parts = append(parts, map[string]any{"text": ""})
	}
	return parts
}
