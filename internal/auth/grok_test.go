package auth

import (
	"errors"
	"net/http"
	"testing"

	"ds2api/internal/account"
	"ds2api/internal/config"
)

func TestDetermineForProviderGrokTierFiltering(t *testing.T) {
	t.Setenv("DS2API_CONFIG_PATH", t.TempDir()+"/config.json")
	t.Setenv("DS2API_CONFIG_JSON", `{
		"api_keys": [{"key": "managed-key"}],
		"accounts": [
			{"name": "grok-basic", "provider": "grok", "cookies": "sso=basic_tok", "grok_tier": "basic"},
			{"name": "grok-super", "provider": "grok", "cookies": "sso=super_tok", "grok_tier": "super"}
		]
	}`)
	store := config.LoadStore()
	pool := account.NewPool(store)
	resolver := NewResolver(store, pool, nil)

	// Require super tier: must acquire grok-super
	req, _ := http.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer managed-key")
	req.Header.Set("X-Ds2-Target-Tier", "super")
	a, err := resolver.DetermineForProvider(req, "grok")
	if err != nil {
		t.Fatalf("expected super grok account, got %v", err)
	}
	if a.AccountID != "grok-super" {
		t.Fatalf("expected grok-super, got %s", a.AccountID)
	}
	resolver.Release(a)

	// Require heavy tier: no heavy account exists -> ErrNoProviderAccount
	reqHeavy, _ := http.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqHeavy.Header.Set("Authorization", "Bearer managed-key")
	reqHeavy.Header.Set("X-Ds2-Target-Tier", "heavy")
	_, err = resolver.DetermineForProvider(reqHeavy, "grok")
	if !errors.Is(err, ErrNoProviderAccount) {
		t.Fatalf("expected ErrNoProviderAccount for missing heavy tier, got %v", err)
	}

	// Unmanaged key rejected for grok
	reqBadKey, _ := http.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqBadKey.Header.Set("Authorization", "Bearer unknown-key")
	_, err = resolver.DetermineForProvider(reqBadKey, "grok")
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for non-managed key on grok, got %v", err)
	}
}
