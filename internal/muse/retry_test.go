package muse

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"ds2api/internal/account"
	"ds2api/internal/auth"
	"ds2api/internal/config"
	"ds2api/internal/promptcompat"
)

type mockStore struct {
	cfg config.Config
}

func (m *mockStore) Snapshot() config.Config {
	return m.cfg
}

func TestMuseCooldownDuration(t *testing.T) {
	t.Run("Default60s", func(t *testing.T) {
		t.Setenv("DS2API_MUSE_COOLDOWN_SECONDS", "")
		if d := museCooldownDuration(); d != 60*time.Second {
			t.Errorf("expected 60s, got %v", d)
		}
	})

	t.Run("CustomDuration", func(t *testing.T) {
		t.Setenv("DS2API_MUSE_COOLDOWN_SECONDS", "15")
		if d := museCooldownDuration(); d != 15*time.Second {
			t.Errorf("expected 15s, got %v", d)
		}
	})
}

func TestMuseRetryCeiling(t *testing.T) {
	store := &mockStore{
		cfg: config.Config{
			Accounts: []config.Account{
				{Provider: "muse", Name: "m1", Cookies: "sess1"},
				{Provider: "muse", Name: "m2", Cookies: "sess2"},
			},
		},
	}
	if ceiling := museRetryCeiling(store); ceiling != 2 {
		t.Errorf("expected ceiling 2, got %d", ceiling)
	}
}

func TestExecuteTurnWithRetryRotatesOnSessionAssignmentAndHatch502(t *testing.T) {
	t.Setenv("DS2API_CONFIG_PATH", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("DS2API_CONFIG_JSON", `{"keys":["fixture-key"],"accounts":[
		{"name":"m1","provider":"muse","cookies":"hatch_sess=one"},
		{"name":"m2","provider":"muse","cookies":"hatch_sess=two"},
		{"name":"m3","provider":"muse","cookies":"hatch_sess=three"}]}`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		acc, _ := body["account"].(map[string]any)
		accID, _ := acc["account_id"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch accID {
		case "m1":
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "Muse session assignment was not confirmed", "code": "session_unavailable"})
		case "m2":
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "Hatch subscription HTTP 502: b''", "code": "upstream_error"})
		default:
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"text": "ok from m3", "finish_reason": "stop"})
		}
	}))
	defer server.Close()
	t.Setenv("DS2API_MUSE_WORKER_URL", server.URL)

	store := config.LoadStore()
	resolver := auth.NewResolver(store, account.NewPool(store), func(context.Context, config.Account) (string, error) {
		return "", nil
	})
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("Authorization", "Bearer fixture-key")
	a, err := resolver.DetermineForProvider(req, "muse")
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.Release(a)

	turn, err := ExecuteTurnWithRetry(req.Context(), a, store, promptcompat.StandardRequest{
		ResolvedModel: ModelMuseChat,
		ResponseModel: ModelMuseChat,
		FinalPrompt:   "hello",
	}, nil)
	if err != nil {
		t.Fatalf("expected rotation to succeed on m3, got err=%v", err)
	}
	if turn.Text != "ok from m3" {
		t.Fatalf("expected ok from m3, got %q", turn.Text)
	}
}

func TestExecuteTurnWithRetryReturnsCoolingDownWhenAllMuseAccountsFail503(t *testing.T) {
	t.Setenv("DS2API_CONFIG_PATH", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("DS2API_CONFIG_JSON", `{"keys":["fixture-key"],"accounts":[
		{"name":"m1","provider":"muse","cookies":"hatch_sess=one"},
		{"name":"m2","provider":"muse","cookies":"hatch_sess=two"}]}`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "Muse session assignment was not confirmed"})
	}))
	defer server.Close()
	t.Setenv("DS2API_MUSE_WORKER_URL", server.URL)

	store := config.LoadStore()
	resolver := auth.NewResolver(store, account.NewPool(store), func(context.Context, config.Account) (string, error) {
		return "", nil
	})
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("Authorization", "Bearer fixture-key")
	a, err := resolver.DetermineForProvider(req, "muse")
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.Release(a)

	_, err = ExecuteTurnWithRetry(req.Context(), a, store, promptcompat.StandardRequest{
		ResolvedModel: ModelMuseChat,
		ResponseModel: ModelMuseChat,
		FinalPrompt:   "hello",
	}, nil)
	if !errors.Is(err, ErrAllMuseAccountsCoolingDown) {
		t.Fatalf("expected ErrAllMuseAccountsCoolingDown for route fallback, got %v", err)
	}
}
