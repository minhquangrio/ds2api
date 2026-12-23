package accounts

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ds2api/internal/account"
	"ds2api/internal/config"
)

func TestGrokAdminAccountAddAndList(t *testing.T) {
	t.Setenv("DS2API_CONFIG_PATH", t.TempDir()+"/config.json")
	t.Setenv("DS2API_CONFIG_JSON", `{"accounts":[]}`)
	store := config.LoadStore()
	pool := account.NewPool(store)
	h := &Handler{Store: store, Pool: pool}

	addReq := httptest.NewRequest(http.MethodPost, "/admin/accounts", strings.NewReader(`{
		"name": "grok-free-1",
		"provider": "grok",
		"grok_tier": "basic",
		"cookies": "sso=test_sso_value"
	}`))
	addW := httptest.NewRecorder()
	h.AddAccount(addW, addReq)
	if addW.Code != http.StatusOK {
		t.Fatalf("AddAccount failed: %d %s", addW.Code, addW.Body.String())
	}

	listReq := httptest.NewRequest(http.MethodGet, "/admin/accounts?provider=grok", nil)
	listW := httptest.NewRecorder()
	h.ListAccounts(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("ListAccounts failed: %d %s", listW.Code, listW.Body.String())
	}
	var body struct {
		Total int              `json:"total"`
		Items []map[string]any `json:"items"`
		Stats map[string]int   `json:"stats"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal list response: %v", err)
	}
	if body.Total != 1 || body.Stats["grok"] != 1 {
		t.Fatalf("expected 1 grok account, got total=%d stats=%+v", body.Total, body.Stats)
	}
	if body.Items[0]["grok_tier"] != "basic" {
		t.Fatalf("expected grok_tier=basic, got %v", body.Items[0]["grok_tier"])
	}
}
