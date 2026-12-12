package auth

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestLoginLimiterBlocksAfterThreshold(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	limiter := newLoginLimiter(time.Minute, 3, func() time.Time { return now })

	for i := 0; i < 3; i++ {
		if !limiter.Allow("203.0.113.7") {
			t.Fatalf("attempt %d should be allowed", i+1)
		}
	}
	if limiter.Allow("203.0.113.7") {
		t.Fatalf("expected the 4th attempt to be blocked")
	}
	if !limiter.Allow("203.0.113.8") {
		t.Fatalf("a different client must not be blocked")
	}

	now = now.Add(time.Minute)
	if !limiter.Allow("203.0.113.7") {
		t.Fatalf("expected the window to reset after one minute")
	}
}

func TestLoginLimiterNilIsPermissive(t *testing.T) {
	var limiter *LoginLimiter
	if !limiter.Allow("anything") {
		t.Fatalf("nil limiter must allow attempts")
	}
}

func TestLoginClientKeyIgnoresForwardedHeaders(t *testing.T) {
	req := httptest.NewRequest("POST", "/admin/login", nil)
	req.RemoteAddr = "198.51.100.9:51234"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := loginClientKey(req); got != "198.51.100.9" {
		t.Fatalf("expected transport peer, got %q", got)
	}
}
