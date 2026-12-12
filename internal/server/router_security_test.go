package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeadersApplied(t *testing.T) {
	handler := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin", nil))

	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected nosniff, got %q", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("expected DENY, got %q", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("expected no-referrer, got %q", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
		t.Fatalf("expected frame-ancestors lock, got %q", got)
	}
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS must not be sent over plain http, got %q", got)
	}
}

func TestSecurityHeadersHSTSBehindProxy(t *testing.T) {
	handler := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("Strict-Transport-Security"); got == "" {
		t.Fatalf("expected HSTS when the request arrived over https")
	}
}

func TestAdminResponsesAreNotCached(t *testing.T) {
	handler := adminNoStore(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	adminRec := httptest.NewRecorder()
	handler.ServeHTTP(adminRec, httptest.NewRequest(http.MethodGet, "/admin/config", nil))
	if got := adminRec.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("expected no-store on admin responses, got %q", got)
	}

	publicRec := httptest.NewRecorder()
	handler.ServeHTTP(publicRec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if got := publicRec.Header().Get("Cache-Control"); got != "" {
		t.Fatalf("expected public routes untouched, got %q", got)
	}
}

func TestCORSRejectsNullOriginAndHonorsAllowList(t *testing.T) {
	handler := cors(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))

	nullReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	nullReq.Header.Set("Origin", "null")
	nullRec := httptest.NewRecorder()
	handler.ServeHTTP(nullRec, nullReq)
	if got := nullRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected the opaque null origin to be rejected, got %q", got)
	}

	t.Setenv("DS2API_CORS_ALLOWED_ORIGINS", "https://admin.example.com")
	blockedReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	blockedReq.Header.Set("Origin", "https://evil.example.com")
	blockedRec := httptest.NewRecorder()
	handler.ServeHTTP(blockedRec, blockedReq)
	if got := blockedRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected unlisted origin to be rejected, got %q", got)
	}

	allowedReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	allowedReq.Header.Set("Origin", "https://admin.example.com")
	allowedRec := httptest.NewRecorder()
	handler.ServeHTTP(allowedRec, allowedReq)
	if got := allowedRec.Header().Get("Access-Control-Allow-Origin"); got != "https://admin.example.com" {
		t.Fatalf("expected listed origin to be echoed, got %q", got)
	}
}

func TestRedactAdminKeyPath(t *testing.T) {
	cases := map[string]string{
		"/admin/keys/sk-live-123456":       "/admin/keys/REDACTED",
		"/admin/keys/sk-live-123456/extra": "/admin/keys/REDACTED/extra",
		"/admin/accounts":                  "",
		"/admin/keys/":                     "",
		"/admin/keys/REDACTED":             "",
	}
	for in, want := range cases {
		got, ok := redactAdminKeyPath(in)
		if want == "" {
			if ok {
				t.Fatalf("expected %q not to be rewritten, got %q", in, got)
			}
			continue
		}
		if !ok || got != want {
			t.Fatalf("redactAdminKeyPath(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
}

func TestWriteUnhandledErrorDoesNotLeakDetail(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteUnhandledError(rec, errString("config path /secret/config.json missing"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "/secret/config.json") {
		t.Fatalf("response leaked the internal error detail: %s", rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("expected json body, got %q", rec.Body.String())
	}
	inner, _ := payload["error"].(map[string]any)
	if inner["message"] != "Internal Server Error" {
		t.Fatalf("unexpected payload: %v", payload)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
