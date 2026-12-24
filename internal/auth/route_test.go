package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"ds2api/internal/account"
	"ds2api/internal/config"
)

func TestDetermineRouteSpillsOverWhenPrimaryPoolBusyOrMissing(t *testing.T) {
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys": ["k1"],
		"accounts": [
			{"provider": "gemini", "email": "g1@example.com", "cookies": "__Secure-1PSID=g1"},
			{"provider": "muse", "name": "muse-1", "cookies": "muse-cookie-1"}
		]
	}`)
	store := config.LoadStore()
	pool := account.NewPool(store)
	pool.ApplyRuntimeLimits(1, 1, 10)
	r := NewResolver(store, pool, nil)

	candidates := []RouteCandidate{
		{Provider: "gemini", Canonical: "gemini-flash-lite-nothinking"},
		{Provider: "muse", Canonical: "muse-chat-nothinking"},
	}

	// First request gets Gemini while Gemini has a free slot.
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req1.Header.Set("Authorization", "Bearer k1")
	a1, idx1, err := r.DetermineRoute(req1, candidates)
	if err != nil {
		t.Fatalf("unexpected err1: %v", err)
	}
	if idx1 != 0 || a1.Provider != "gemini" {
		t.Fatalf("expected primary gemini (idx 0), got idx=%d provider=%s", idx1, a1.Provider)
	}

	// While Gemini slot is occupied (max inflight = 1), second request spills over to Muse immediately.
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req2.Header.Set("Authorization", "Bearer k1")
	a2, idx2, err := r.DetermineRoute(req2, candidates)
	if err != nil {
		t.Fatalf("unexpected err2: %v", err)
	}
	if idx2 != 1 || a2.Provider != "muse" {
		t.Fatalf("expected spillover to muse (idx 1), got idx=%d provider=%s", idx2, a2.Provider)
	}

	r.Release(a1)
	r.Release(a2)
}

func TestDetermineRouteFallsBackWhenPrimaryHasNoAccounts(t *testing.T) {
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys": ["k1"],
		"model_fallback_to_deepseek": true,
		"accounts": [
			{"provider": "deepseek", "email": "ds1@example.com", "token": "ds-tok"},
			{"provider": "muse", "name": "muse-1", "cookies": "muse-cookie-1"}
		]
	}`)
	store := config.LoadStore()
	pool := account.NewPool(store)
	r := NewResolver(store, pool, nil)

	candidates := []RouteCandidate{
		{Provider: "gemini", Canonical: "gemini-flash-lite-nothinking"},
		{Provider: "muse", Canonical: "muse-chat-nothinking"},
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer k1")
	a, idx, err := r.DetermineRoute(req, candidates)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	defer r.Release(a)
	if idx != 1 || a.Provider != "muse" {
		t.Fatalf("expected explicit route fallback to muse instead of deepseek, got idx=%d provider=%s", idx, a.Provider)
	}
}
