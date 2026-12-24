package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSettingsModelRoutesReadAndUpdate(t *testing.T) {
	h := newAdminTestHandler(t, `{"keys":["k1"]}`)

	payload := map[string]any{
		"model_routes": map[string]any{
			"gemini-flash-lite-nothinking": []map[string]any{
				{"model": "gemini-flash-lite-nothinking", "weight": 70},
				{"model": "muse-chat-nothinking", "weight": 30},
			},
		},
	}
	b, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPut, "/admin/settings", bytes.NewReader(b))
	rec := httptest.NewRecorder()
	h.updateSettings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/admin/settings", nil)
	getRec := httptest.NewRecorder()
	h.getSettings(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from getSettings, got %d body=%s", getRec.Code, getRec.Body.String())
	}

	var got map[string]any
	if err := json.Unmarshal(getRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode getSettings: %v", err)
	}
	routes, ok := got["model_routes"].(map[string]any)
	if !ok || len(routes["gemini-flash-lite-nothinking"].([]any)) != 2 {
		t.Fatalf("unexpected model_routes in getSettings: %#v", got["model_routes"])
	}

	// Invalid route should be rejected with 400.
	badPayload := map[string]any{
		"model_routes": map[string]any{
			"gemini-flash-lite-nothinking": []map[string]any{
				{"model": "unknown-target-model", "weight": 100},
			},
		},
	}
	badBytes, _ := json.Marshal(badPayload)
	badReq := httptest.NewRequest(http.MethodPut, "/admin/settings", bytes.NewReader(badBytes))
	badRec := httptest.NewRecorder()
	h.updateSettings(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid model_routes, got %d body=%s", badRec.Code, badRec.Body.String())
	}
}
