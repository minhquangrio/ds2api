package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"ds2api/internal/assistantturn"
	"ds2api/internal/auth"
	"ds2api/internal/codex"
	"ds2api/internal/completionruntime"
	"ds2api/internal/config"
	dsprotocol "ds2api/internal/deepseek/protocol"
	openaifmt "ds2api/internal/format/openai"
	"ds2api/internal/geminiweb"
	"ds2api/internal/grok"
	"ds2api/internal/modelroute"
	"ds2api/internal/muse"
	"ds2api/internal/promptcompat"
	"ds2api/internal/sse"
	streamengine "ds2api/internal/stream"
)

func (h *Handler) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	if isVercelStreamReleaseRequest(r) {
		h.handleVercelStreamRelease(w, r)
		return
	}
	if isVercelStreamPowRequest(r) {
		h.handleVercelStreamPow(w, r)
		return
	}
	if isVercelStreamSwitchRequest(r) {
		h.handleVercelStreamSwitch(w, r)
		return
	}
	if isVercelStreamPrepareRequest(r) {
		h.handleVercelStreamPrepare(w, r)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, openAIGeneralMaxSize)
	var req map[string]any
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "too large") {
			writeOpenAIError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeOpenAIError(w, http.StatusBadRequest, "invalid json")
		return
	}

	requestedModel, _ := req["model"].(string)
	plan, targetResolved := modelroute.BuildPlan(h.Store, requestedModel)
	a, chosenTarget, chosenIdx, err := plan.Acquire(h.Auth, r, 0)
	if err != nil {
		status, detail := auth.MapAuthStatus(err)
		writeOpenAIError(w, status, detail)
		return
	}
	var sessionID string
	defer func() {
		h.autoDeleteRemoteSession(r.Context(), a, sessionID)
		h.Auth.Release(a)
	}()

	r = r.WithContext(auth.WithAuth(r.Context(), a))
	var (
		originalModel string
		rerouted      bool
	)
	if !targetResolved || chosenTarget.Provider == "" || chosenTarget.Provider == "deepseek" {
		staticCanon := modelroute.StaticCanonical(h.Store, requestedModel)
		if targetResolved && chosenTarget.Canonical != "" && !strings.EqualFold(staticCanon, chosenTarget.Canonical) {
			req["model"] = chosenTarget.Canonical
			_, rerouted = promptcompat.MaybeAutoRouteVision(req, h.Store)
			if rerouted {
				originalModel = strings.TrimSpace(requestedModel)
			} else if strings.TrimSpace(requestedModel) != "" {
				req["model"] = requestedModel
			}
		} else {
			originalModel, rerouted = promptcompat.MaybeAutoRouteVision(req, h.Store)
		}
	}
	if err := h.preprocessInlineFileInputs(r.Context(), a, req); err != nil {
		writeOpenAIInlineFileError(w, err)
		return
	}
	if err := h.preprocessInlineTextFilesForExpert(r.Context(), a, req); err != nil {
		writeOpenAIInlineFileError(w, err)
		return
	}
	if rerouted {
		promptcompat.StripImageBlocksFromRequest(req)
	}
	if !h.Auth.ToolsEnabledForRequest(r) {
		delete(req, "tools")
		delete(req, "tool_choice")
	}
	prepareStdReq := func(curAuth *auth.RequestAuth, target config.ModelTarget, resolved bool) (promptcompat.StandardRequest, int, error) {
		var (
			sr   promptcompat.StandardRequest
			nErr error
		)
		if resolved && !rerouted && strings.TrimSpace(target.Canonical) != "" {
			sr, nErr = promptcompat.NormalizeOpenAIChatRequestWithTarget(req, requestTraceID(r), target, requestedModel)
		} else {
			sr, nErr = promptcompat.NormalizeOpenAIChatRequest(h.Store, req, requestTraceID(r))
		}
		if nErr != nil {
			return promptcompat.StandardRequest{}, http.StatusBadRequest, nErr
		}
		if rerouted && originalModel != "" {
			sr.RequestedModel = originalModel
			sr.ResponseModel = originalModel
		} else if rerouted && strings.TrimSpace(requestedModel) != "" {
			sr.RequestedModel = strings.TrimSpace(requestedModel)
			sr.ResponseModel = strings.TrimSpace(requestedModel)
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
		writeOpenAIError(w, prepStatus, msg)
		return
	}
	quotaModel := plan.QuotaModel
	if quotaModel == "" {
		quotaModel = stdReq.ResolvedModel
	}
	if err := h.Auth.EnforceKeyModelQuota(r, h.UsageLedger, quotaModel); err != nil {
		status, detail := auth.MapAuthStatus(err)
		writeOpenAIError(w, status, detail)
		return
	}
	historySession := startChatHistory(h.ChatHistory, h.UsageLedger, r, a, stdReq)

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
		r = r.WithContext(auth.WithAuth(r.Context(), a))
		if historySession != nil {
			historySession.updateAccountID(a.AccountID)
		}
		return true
	}

	for {
		if a.Provider == "gemini" {
			onSwitched := func(newAccountID string) {
				if historySession != nil {
					historySession.updateAccountID(newAccountID)
				}
			}
			if !stdReq.Stream {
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
						historySession.error(statusCode, err.Error(), errCode, "", "")
					}
					writeOpenAIErrorWithCode(w, statusCode, err.Error(), errCode)
					return
				}
				respBody := openaifmt.BuildChatCompletionWithToolCalls("gemini-"+time.Now().Format("20060102150405"), stdReq.ResponseModel, turn.Prompt, turn.Thinking, turn.Text, turn.ToolCalls, stdReq.ToolsRaw)
				respBody["usage"] = assistantturn.OpenAIChatUsage(turn)
				if historySession != nil {
					historySession.success(http.StatusOK, turn.Thinking, turn.Text, "stop", assistantturn.OpenAIChatUsage(turn))
				}
				writeJSON(w, http.StatusOK, respBody)
				return
			}

			// History is recorded only after the stream finishes, so a failed or
			// truncated stream is not logged as a successful reply. SSE bytes are
			// already on the wire by then, so the error is recorded, not written.
			thinking, text, streamErr := geminiweb.ExecuteStreamWithRetry(
				r.Context(), a, h.Store, stdReq, w, geminiweb.StreamOpenAIChatBuffered, onSwitched,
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
					historySession.error(statusCode, streamErr.Error(), errCode, thinking, text)
				}
				if thinking == "" && text == "" {
					writeOpenAIErrorWithCode(w, statusCode, streamErr.Error(), errCode)
				}
				return
			}
			if historySession != nil {
				historySession.success(http.StatusOK, thinking, text, "stop", nil)
			}
			return
		}

		if a.Provider == "codex" {
			client, err := codex.DefaultRuntime().GetClient(r.Context(), a.Account, h.Store)
			if err != nil {
				if historySession != nil {
					historySession.error(http.StatusBadGateway, err.Error(), "upstream_error", "", "")
				}
				writeOpenAIError(w, http.StatusBadGateway, err.Error())
				return
			}
			if !stdReq.Stream {
				turn, err := codex.ExecuteTurn(r.Context(), client, stdReq)
				if err != nil {
					if historySession != nil {
						historySession.error(http.StatusBadGateway, err.Error(), "upstream_error", "", "")
					}
					writeOpenAIError(w, http.StatusBadGateway, err.Error())
					return
				}
				respBody := openaifmt.BuildChatCompletionWithToolCalls("codex-"+time.Now().Format("20060102150405"), stdReq.ResponseModel, turn.Prompt, turn.Thinking, turn.Text, turn.ToolCalls, stdReq.ToolsRaw)
				respBody["usage"] = assistantturn.OpenAIChatUsage(turn)
				if historySession != nil {
					historySession.success(http.StatusOK, turn.Thinking, turn.Text, "stop", assistantturn.OpenAIChatUsage(turn))
				}
				writeJSON(w, http.StatusOK, respBody)
				return
			}

			thinking, text, streamErr := codex.StreamOpenAIChat(r.Context(), client, stdReq, w)
			if streamErr != nil {
				config.Logger.Warn("[codex] stream error", "error", streamErr)
				if historySession != nil {
					historySession.error(http.StatusBadGateway, streamErr.Error(), "upstream_error", thinking, text)
				}
				return
			}
			if historySession != nil {
				historySession.success(http.StatusOK, thinking, text, "stop", nil)
			}
			return
		}

		if a.Provider == "muse" {
			onSwitched := func(newAccountID string) {
				if historySession != nil {
					historySession.updateAccountID(newAccountID)
				}
			}
			if !stdReq.Stream {
				turn, err := muse.ExecuteTurnWithRetry(r.Context(), a, h.Store, stdReq, onSwitched)
				if err != nil {
					if (errors.Is(err, muse.ErrAllMuseAccountsCoolingDown) || errors.Is(err, muse.ErrMuseWorkerUnavailable)) && tryFallback() {
						continue
					}
					statusCode, errCode := muse.ErrorDetail(turn, err)
					if errors.Is(err, muse.ErrAllMuseAccountsCoolingDown) {
						statusCode = http.StatusTooManyRequests
						errCode = "all_muse_accounts_cooling_down"
					}
					if historySession != nil {
						historySession.error(statusCode, err.Error(), errCode, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text))
					}
					writeOpenAIErrorWithCode(w, statusCode, err.Error(), errCode)
					return
				}
				respBody := openaifmt.BuildChatCompletionWithToolCalls("muse-"+time.Now().Format("20060102150405"), stdReq.ResponseModel, turn.Prompt, turn.Thinking, turn.Text, turn.ToolCalls, stdReq.ToolsRaw)
				respBody["usage"] = assistantturn.OpenAIChatUsage(turn)
				respBody["choices"].([]map[string]any)[0]["finish_reason"] = assistantturn.FinishReason(turn)
				if historySession != nil {
					historySession.success(http.StatusOK, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text), assistantturn.FinishReason(turn), assistantturn.OpenAIChatUsage(turn))
				}
				writeJSON(w, http.StatusOK, respBody)
				return
			}

			turn, streamErr := muse.ExecuteStreamTurnWithRetry(
				r.Context(), a, h.Store, stdReq, w, muse.StreamOpenAIChatWithTurn, onSwitched,
			)
			if streamErr != nil {
				if !muse.StreamCommitted(streamErr) && (errors.Is(streamErr, muse.ErrAllMuseAccountsCoolingDown) || errors.Is(streamErr, muse.ErrMuseWorkerUnavailable)) && tryFallback() {
					continue
				}
				config.Logger.Warn("[muse] stream error", "error", streamErr)
				statusCode, errCode := muse.ErrorDetail(turn, streamErr)
				if errors.Is(streamErr, muse.ErrAllMuseAccountsCoolingDown) {
					statusCode = http.StatusTooManyRequests
					errCode = "all_muse_accounts_cooling_down"
				}
				if historySession != nil {
					historySession.error(statusCode, streamErr.Error(), errCode, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text))
				}
				if !muse.StreamCommitted(streamErr) {
					writeOpenAIErrorWithCode(w, statusCode, streamErr.Error(), errCode)
				}
				return
			}
			if historySession != nil {
				historySession.success(http.StatusOK, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text), assistantturn.FinishReason(turn), assistantturn.OpenAIChatUsage(turn))
			}
			return
		}
		break
	}

	if a.Provider == "grok" {
		onSwitched := func(newAccountID string) {
			if historySession != nil {
				historySession.updateAccountID(newAccountID)
			}
		}
		if !stdReq.Stream {
			turn, err := grok.ExecuteTurnWithRetry(r.Context(), a, h.Store, stdReq, onSwitched)
			if err != nil {
				statusCode, errCode := grok.ErrorDetail(turn, err)
				if historySession != nil {
					historySession.error(statusCode, err.Error(), errCode, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text))
				}
				writeOpenAIErrorWithCode(w, statusCode, err.Error(), errCode)
				return
			}
			respBody := openaifmt.BuildChatCompletionWithToolCalls("grok-"+time.Now().Format("20060102150405"), stdReq.ResponseModel, turn.Prompt, turn.Thinking, turn.Text, turn.ToolCalls, stdReq.ToolsRaw)
			respBody["usage"] = assistantturn.OpenAIChatUsage(turn)
			respBody["choices"].([]map[string]any)[0]["finish_reason"] = assistantturn.FinishReason(turn)
			if historySession != nil {
				historySession.success(http.StatusOK, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text), assistantturn.FinishReason(turn), assistantturn.OpenAIChatUsage(turn))
			}
			writeJSON(w, http.StatusOK, respBody)
			return
		}

		turn, streamErr := grok.ExecuteStreamTurnWithRetry(
			r.Context(), a, h.Store, stdReq, w, grok.StreamOpenAIChatWithTurn, onSwitched,
		)
		if streamErr != nil {
			config.Logger.Warn("[grok] stream error", "error", streamErr)
			statusCode, errCode := grok.ErrorDetail(turn, streamErr)
			if historySession != nil {
				historySession.error(statusCode, streamErr.Error(), errCode, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text))
			}
			if !grok.StreamCommitted(streamErr) {
				writeOpenAIErrorWithCode(w, statusCode, streamErr.Error(), errCode)
			}
			return
		}
		if historySession != nil {
			historySession.success(http.StatusOK, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text), assistantturn.FinishReason(turn), assistantturn.OpenAIChatUsage(turn))
		}
		return
	}

	if !stdReq.Stream {
		result, outErr := completionruntime.ExecuteNonStreamWithRetry(r.Context(), h.DS, a, stdReq, completionruntime.Options{
			RetryEnabled:        true,
			CurrentInputFile:    h.Store,
			ExpertPromptSegment: h.Store,
		})
		sessionID = result.SessionID
		if outErr != nil {
			if historySession != nil {
				if completionruntime.IsDirectTokenAuthError(outErr) {
					historySession.discard()
				} else {
					historySession.error(outErr.Status, outErr.Message, outErr.Code, historyThinkingForArchive(result.Turn.RawThinking, result.Turn.DetectionThinking, result.Turn.Thinking), historyTextForArchive(result.Turn.RawText, result.Turn.Text))
				}
			}
			writeOpenAIErrorWithCode(w, outErr.Status, outErr.Message, outErr.Code)
			return
		}
		respBody := openaifmt.BuildChatCompletionWithToolCalls(result.SessionID, stdReq.ResponseModel, result.Turn.Prompt, result.Turn.Thinking, result.Turn.Text, result.Turn.ToolCalls, stdReq.ToolsRaw)
		respBody["usage"] = assistantturn.OpenAIChatUsage(result.Turn)
		finishReason := assistantturn.FinalizeTurn(result.Turn, assistantturn.FinalizeOptions{}).FinishReason
		if historySession != nil {
			historySession.success(http.StatusOK, historyThinkingForArchive(result.Turn.RawThinking, result.Turn.DetectionThinking, result.Turn.Thinking), historyTextForArchive(result.Turn.RawText, result.Turn.Text), finishReason, assistantturn.OpenAIChatUsage(result.Turn))
		}
		writeJSON(w, http.StatusOK, respBody)
		return
	}

	start, outErr := completionruntime.StartCompletion(r.Context(), h.DS, a, stdReq, completionruntime.Options{
		CurrentInputFile:    h.Store,
		ExpertPromptSegment: h.Store,
	})
	sessionID = start.SessionID
	if outErr != nil {
		if historySession != nil {
			if completionruntime.IsDirectTokenAuthError(outErr) {
				historySession.discard()
			} else {
				historySession.error(outErr.Status, outErr.Message, outErr.Code, "", "")
			}
		}
		writeOpenAIErrorWithCode(w, outErr.Status, outErr.Message, outErr.Code)
		return
	}
	streamReq := start.Request
	refFileTokens := streamReq.RefFileTokens
	h.handleStreamWithRetry(w, r, a, start.Response, start.Payload, start.Pow, sessionID, &sessionID, streamReq, streamReq.ResponseModel, streamReq.PromptTokenText, refFileTokens, streamReq.Thinking, streamReq.Search, streamReq.ToolNames, streamReq.ToolsRaw, streamReq.ToolChoice, historySession)
}

func (h *Handler) autoDeleteRemoteSession(ctx context.Context, a *auth.RequestAuth, sessionID string) {
	mode := h.Store.AutoDeleteMode()
	if mode == "none" || a.DeepSeekToken == "" {
		return
	}

	deleteBaseCtx := context.WithoutCancel(ctx)
	deleteCtx, cancel := context.WithTimeout(deleteBaseCtx, 10*time.Second)
	defer cancel()

	switch mode {
	case "single":
		if sessionID == "" {
			config.Logger.Warn("[auto_delete_sessions] skipped single-session delete because session_id is empty", "account", a.AccountID)
			return
		}
		_, err := h.DS.DeleteSessionForToken(deleteCtx, a.DeepSeekToken, sessionID)
		if err != nil {
			config.Logger.Warn("[auto_delete_sessions] failed", "account", a.AccountID, "mode", mode, "session_id", sessionID, "error", err)
			return
		}
		config.Logger.Debug("[auto_delete_sessions] success", "account", a.AccountID, "mode", mode, "session_id", sessionID)
	case "all":
		if err := h.DS.DeleteAllSessionsForToken(deleteCtx, a.DeepSeekToken); err != nil {
			config.Logger.Warn("[auto_delete_sessions] failed", "account", a.AccountID, "mode", mode, "error", err)
			return
		}
		config.Logger.Debug("[auto_delete_sessions] success", "account", a.AccountID, "mode", mode)
	default:
		config.Logger.Warn("[auto_delete_sessions] unknown mode", "account", a.AccountID, "mode", mode)
	}
}

func (h *Handler) handleNonStream(w http.ResponseWriter, resp *http.Response, completionID, model, finalPrompt string, refFileTokens int, thinkingEnabled, searchEnabled bool, toolNames []string, toolsRaw any, historySession *chatHistorySession) {
	if resp.StatusCode != http.StatusOK {
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if historySession != nil {
			historySession.error(resp.StatusCode, string(body), "error", "", "")
		}
		writeOpenAIError(w, resp.StatusCode, string(body))
		return
	}
	result := sse.CollectStream(resp, thinkingEnabled, true)

	turn := assistantturn.BuildTurnFromCollected(result, assistantturn.BuildOptions{
		Model:         model,
		Prompt:        finalPrompt,
		RefFileTokens: refFileTokens,
		SearchEnabled: searchEnabled,
		ToolNames:     toolNames,
		ToolsRaw:      toolsRaw,
		ToolChoice:    promptcompat.DefaultToolChoicePolicy(),
	})
	outcome := assistantturn.FinalizeTurn(turn, assistantturn.FinalizeOptions{})
	if outcome.ShouldFail {
		status, message, code := outcome.Error.Status, outcome.Error.Message, outcome.Error.Code
		if historySession != nil {
			historySession.error(status, message, code, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text))
		}
		writeOpenAIErrorWithCode(w, status, message, code)
		return
	}
	respBody := openaifmt.BuildChatCompletionWithToolCalls(completionID, model, finalPrompt, turn.Thinking, turn.Text, turn.ToolCalls, toolsRaw)
	respBody["usage"] = assistantturn.OpenAIChatUsage(turn)
	if historySession != nil {
		historySession.success(http.StatusOK, historyThinkingForArchive(turn.RawThinking, turn.DetectionThinking, turn.Thinking), historyTextForArchive(turn.RawText, turn.Text), outcome.FinishReason, assistantturn.OpenAIChatUsage(turn))
	}
	writeJSON(w, http.StatusOK, respBody)
}

func (h *Handler) handleStream(w http.ResponseWriter, r *http.Request, resp *http.Response, completionID, model, finalPrompt string, refFileTokens int, thinkingEnabled, searchEnabled bool, toolNames []string, toolsRaw any, historySession *chatHistorySession) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		if historySession != nil {
			historySession.error(resp.StatusCode, string(body), "error", "", "")
		}
		writeOpenAIError(w, resp.StatusCode, string(body))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_, canFlush := w.(http.Flusher)
	if !canFlush {
		config.Logger.Warn("[stream] response writer does not support flush; streaming may be buffered")
	}

	created := time.Now().Unix()
	bufferToolContent := len(toolNames) > 0
	emitEarlyToolDeltas := h.toolcallFeatureMatchEnabled() && h.toolcallEarlyEmitHighConfidence()
	stripReferenceMarkers := stripReferenceMarkersEnabled()
	initialType := "text"
	if thinkingEnabled {
		initialType = "thinking"
	}

	streamRuntime := newChatStreamRuntime(
		w,
		rc,
		canFlush,
		completionID,
		created,
		model,
		finalPrompt,
		thinkingEnabled,
		searchEnabled,
		stripReferenceMarkers,
		toolNames,
		toolsRaw,
		promptcompat.DefaultToolChoicePolicy(),
		bufferToolContent,
		emitEarlyToolDeltas,
	)
	streamRuntime.refFileTokens = refFileTokens

	streamengine.ConsumeSSE(streamengine.ConsumeConfig{
		Context:             r.Context(),
		Body:                resp.Body,
		ThinkingEnabled:     thinkingEnabled,
		InitialType:         initialType,
		KeepAliveInterval:   time.Duration(dsprotocol.KeepAliveTimeout) * time.Second,
		IdleTimeout:         time.Duration(dsprotocol.StreamIdleTimeout) * time.Second,
		MaxKeepAliveNoInput: dsprotocol.MaxKeepaliveCount,
	}, streamengine.ConsumeHooks{
		OnKeepAlive: func() {
			streamRuntime.sendKeepAlive()
		},
		OnParsed: func(parsed sse.LineResult) streamengine.ParsedDecision {
			decision := streamRuntime.onParsed(parsed)
			if historySession != nil {
				historySession.progress(streamRuntime.historyThinking(), streamRuntime.historyText())
			}
			return decision
		},
		OnFinalize: func(reason streamengine.StopReason, _ error) {
			if string(reason) == "content_filter" {
				streamRuntime.finalize("content_filter", false)
			} else {
				streamRuntime.finalize("stop", false)
			}
			if historySession == nil {
				return
			}
			if streamRuntime.finalErrorMessage != "" {
				historySession.error(streamRuntime.finalErrorStatus, streamRuntime.finalErrorMessage, streamRuntime.finalErrorCode, streamRuntime.historyThinking(), streamRuntime.historyText())
				return
			}
			historySession.success(http.StatusOK, streamRuntime.historyThinking(), streamRuntime.historyText(), streamRuntime.finalFinishReason, streamRuntime.finalUsage)
		},
		OnContextDone: func() {
			streamRuntime.markContextCancelled()
			if historySession != nil {
				historySession.stopped(streamRuntime.historyThinking(), streamRuntime.historyText(), string(streamengine.StopReasonContextCancelled))
			}
		},
	})
}
