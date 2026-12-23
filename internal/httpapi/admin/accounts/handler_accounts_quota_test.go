package accounts

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetAccountQuota_NotFound(t *testing.T) {
	router := newHTTPAdminHarness(t, `{"accounts":[{"email":"u@example.com","password":"pwd"}]}`, &testingDSMock{})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, adminReq(http.MethodGet, "/accounts/nonexistent/quota", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent account, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestGetAccountQuota_NotGemini(t *testing.T) {
	router := newHTTPAdminHarness(t, `{"accounts":[{"email":"u@example.com","password":"pwd"}]}`, &testingDSMock{})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, adminReq(http.MethodGet, "/accounts/u@example.com/quota", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-Gemini account, got %d body=%s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if detail, _ := res["detail"].(string); detail != "仅支持查询 Gemini / Muse / Grok 账号的配额与用量" {
		t.Fatalf("unexpected detail: %s", detail)
	}
}

func TestGetAccountQuota_MissingCookies(t *testing.T) {
	router := newHTTPAdminHarness(t, `{"accounts":[{"name":"gem-empty","provider":"gemini"}]}`, &testingDSMock{})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, adminReq(http.MethodGet, "/accounts/gem-empty/quota", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for Gemini account with empty cookies, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestGetAllGeminiQuotas_NoGeminiAccounts(t *testing.T) {
	router := newHTTPAdminHarness(t, `{"accounts":[{"email":"u@example.com","password":"pwd"}]}`, &testingDSMock{})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, adminReq(http.MethodGet, "/accounts/gemini/quotas", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for 0 Gemini accounts, got %d body=%s", rec.Code, rec.Body.String())
	}
	var res struct {
		Total    int   `json:"total"`
		Accounts []any `json:"accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if res.Total != 0 || len(res.Accounts) != 0 {
		t.Fatalf("expected total 0 and empty accounts, got total=%d accounts=%v", res.Total, res.Accounts)
	}
}

func TestGetAccountQuota_MuseMissingCookies(t *testing.T) {
	router := newHTTPAdminHarness(t, `{"accounts":[{"name":"muse-empty","provider":"muse"}]}`, &testingDSMock{})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, adminReq(http.MethodGet, "/accounts/muse-empty/quota", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for Muse account without cookies, got %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestGetAccountQuota_MuseReportsPanelFields is the contract for the real
// usage read: the worker's panel numbers reach the admin response verbatim,
// and an unreadable panel is an explicit quota_error rather than a number.
func TestGetAccountQuota_MuseReportsPanelFields(t *testing.T) {
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/account/probe" {
			t.Errorf("unexpected worker path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["quota"] != true {
			t.Errorf("the quota endpoint must ask for a panel read: %+v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "account_id": "muse-1",
			"quota": map[string]any{
				"session_status": "assigned", "vm_state": "RUNNING",
				"plan": "Free plan", "weekly_reset": "Sep 30", "weekly_used_pct": 12,
				"extra_left": "2B tokens left", "extra_used_pct": 3,
				"extra_expires": "never", "found": true, "checked_at": 1795847415,
				"raw": "panel text",
			},
		})
	}))
	defer worker.Close()
	t.Setenv("DS2API_MUSE_WORKER_URL", worker.URL)

	router := newHTTPAdminHarness(t, `{"accounts":[{"name":"muse-1","provider":"muse","cookies":"hatch_sess=x"}]}`, &testingDSMock{})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, adminReq(http.MethodGet, "/accounts/muse-1/quota", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if res["provider"] != "muse" || res["plan"] != "Free plan" {
		t.Fatalf("response=%+v", res)
	}
	if res["weekly_used_pct"] != float64(12) || res["extra_left"] != "2B tokens left" {
		t.Fatalf("usage fields=%+v", res)
	}
	if _, leaked := res["raw"]; leaked {
		t.Fatal("the raw panel text must not reach the admin API")
	}
}
