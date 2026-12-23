package chat

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGrokAliasPrepareAvoidsAuthAndUploads(t *testing.T) {
	t.Setenv("VERCEL", "1")
	t.Setenv("DS2API_VERCEL_INTERNAL_SECRET", "fixture-secret")
	h := &Handler{Store: mockOpenAIConfig{aliases: map[string]string{"my-grok": "grok-4.3-console"}}}
	r := httptest.NewRequest("POST", "/v1/chat/completions?__stream_prepare=1", strings.NewReader(`{"model":"my-grok","stream":true}`))
	r.Header.Set("X-Ds2-Internal-Token", "fixture-secret")
	w := httptest.NewRecorder()
	h.handleVercelStreamPrepare(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"route":"proxy_to_go"`) || !strings.Contains(w.Body.String(), `"provider":"grok"`) {
		t.Fatalf("incorrect grok alias route: %d %s", w.Code, w.Body.String())
	}
}
