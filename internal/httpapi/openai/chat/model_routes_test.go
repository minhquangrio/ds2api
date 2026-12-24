package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ds2api/internal/account"
	"ds2api/internal/auth"
	"ds2api/internal/config"
)

func TestChatCompletionsWeightedModelRouteToMuseAndKeyPolicyQuota(t *testing.T) {
	var capturedModel string
	museWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode muse worker payload: %v", err)
		}
		capturedModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":          "hello from muse",
			"finish_reason": "stop",
			"usage": map[string]int{
				"prompt_tokens":     10,
				"completion_tokens": 5,
			},
		})
	}))
	defer museWorker.Close()

	t.Setenv("DS2API_CONFIG_JSON", `{
		"api_keys": [
			{"key": "key-gemini-only", "models": ["gemini-flash-lite-nothinking"]}
		],
		"accounts": [
			{"provider": "muse", "name": "muse-1", "cookies": "muse-cookie-1"}
		],
		"muse": {"enabled": true, "worker_url": "`+museWorker.URL+`"},
		"model_routes": {
			"gemini-flash-lite-nothinking": [
				{"model": "gemini-flash-lite-nothinking", "weight": 50},
				{"model": "muse-chat-nothinking", "weight": 50}
			]
		}
	}`)
	store := config.LoadStore()
	pool := account.NewPool(store)
	resolver := auth.NewResolver(store, pool, nil)
	h := &Handler{
		Store:       store,
		Auth:        resolver,
		ChatHistory: newTestChatHistoryStore(t),
	}

	reqBody := `{"model":"gemini-flash-lite-nothinking","messages":[{"role":"user","content":"hi"}],"stream":false}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer key-gemini-only")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.ChatCompletions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when routed to muse with gemini allowlisted key, got %d body=%s", rec.Code, rec.Body.String())
	}
	if capturedModel != "muse-chat" {
		t.Fatalf("expected worker model muse-chat, got %q", capturedModel)
	}
	out := decodeJSONBody(t, rec.Body.String())
	if got := out["model"]; got != "gemini-flash-lite-nothinking" {
		t.Fatalf("expected response model gemini-flash-lite-nothinking, got %v", got)
	}
}

func TestHandleVercelStreamPrepareWeightedRouteReturnsProxyToGo(t *testing.T) {
	t.Setenv("VERCEL", "1")
	t.Setenv("DS2API_VERCEL_INTERNAL_SECRET", "sec-123")
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys": ["k1"],
		"accounts": [
			{"provider": "muse", "name": "muse-1", "cookies": "muse-cookie-1"}
		],
		"model_routes": {
			"gemini-flash-lite-nothinking": [
				{"model": "gemini-flash-lite-nothinking", "weight": 50},
				{"model": "muse-chat-nothinking", "weight": 50}
			]
		}
	}`)
	store := config.LoadStore()
	pool := account.NewPool(store)
	h := &Handler{
		Store: store,
		Auth:  auth.NewResolver(store, pool, nil),
	}

	reqBody := `{"model":"gemini-flash-lite-nothinking","messages":[{"role":"user","content":"hi"}],"stream":true}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?__stream_prepare=1", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer k1")
	req.Header.Set("X-Ds2-Internal-Token", "sec-123")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.ChatCompletions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	out := decodeJSONBody(t, rec.Body.String())
	if out["route"] != "proxy_to_go" {
		t.Fatalf("expected route=proxy_to_go, got %#v", out)
	}
}

func TestChatCompletionsMidRequestFallbackWhenPrimaryMuseWorkerUnavailable(t *testing.T) {
	// Closed server triggers ErrMuseWorkerUnavailable on primary branch.
	deadWorker := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := deadWorker.URL
	deadWorker.Close()

	ds := &inlineUploadDSStub{
		completionResp: makeOpenAISSEHTTPResponse(
			`data: {"p":"response/content","v":"fallback from deepseek"}`,
			`data: [DONE]`,
		),
	}

	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys": ["k1"],
		"accounts": [
			{"provider": "muse", "name": "muse-1", "cookies": "muse-cookie-1"},
			{"provider": "deepseek", "email": "ds1@example.com", "token": "ds-tok"}
		],
		"muse": {"enabled": true, "worker_url": "`+deadURL+`"},
		"model_routes": {
			"gemini-flash-lite-nothinking": [
				{"model": "muse-chat-nothinking", "weight": 100},
				{"model": "deepseek-v4-flash-nothinking", "weight": 1}
			]
		}
	}`)
	store := config.LoadStore()
	pool := account.NewPool(store)
	h := &Handler{
		Store: store,
		Auth: auth.NewResolver(store, pool, func(context.Context, config.Account) (string, error) {
			return "ds-tok", nil
		}),
		DS:          ds,
		ChatHistory: newTestChatHistoryStore(t),
	}

	reqBody := `{"model":"gemini-flash-lite-nothinking","messages":[{"role":"user","content":"hi"}],"stream":false}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer k1")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	h.ChatCompletions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after mid-request fallback, got %d body=%s", rec.Code, rec.Body.String())
	}
	out := decodeJSONBody(t, rec.Body.String())
	if got := out["model"]; got != "gemini-flash-lite-nothinking" {
		t.Fatalf("expected response model gemini-flash-lite-nothinking, got %v", got)
	}
	choices, _ := out["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("expected choices in response, got %#v", out)
	}
	msg, _ := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "fallback from deepseek" {
		t.Fatalf("expected fallback content, got %#v", msg["content"])
	}
}
