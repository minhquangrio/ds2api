package auth

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// loginLimitWindow/loginLimitAttempts bound online brute force against the
	// single admin credential. The admin key is also the JWT HMAC secret when
	// DS2API_JWT_SECRET is unset, so an unbounded login endpoint is the cheapest
	// way into a deployment.
	loginLimitWindow   = time.Minute
	loginLimitAttempts = 8
	// loginExpireHoursMax caps the client-requested JWT lifetime so a single
	// successful login cannot mint a token that outlives the deployment.
	loginExpireHoursMax = 24 * 30
)

// LoginLimiter is a fixed-window, per-client-IP attempt limiter for
// POST /admin/login. A nil limiter disables throttling (used by unit tests that
// construct bare handlers).
type LoginLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	window  time.Duration
	limit   int
	entries map[string]loginEntry
}

type loginEntry struct {
	windowStart time.Time
	attempts    int
}

// NewLoginLimiter returns the production limiter.
func NewLoginLimiter() *LoginLimiter {
	return newLoginLimiter(loginLimitWindow, loginLimitAttempts, time.Now)
}

func newLoginLimiter(window time.Duration, limit int, now func() time.Time) *LoginLimiter {
	if now == nil {
		now = time.Now
	}
	return &LoginLimiter{
		now:     now,
		window:  window,
		limit:   limit,
		entries: map[string]loginEntry{},
	}
}

// Allow records one attempt for key and reports whether it may proceed.
func (l *LoginLimiter) Allow(key string) bool {
	if l == nil || l.limit <= 0 || l.window <= 0 {
		return true
	}
	key = strings.TrimSpace(key)
	if key == "" {
		key = "unknown"
	}
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)

	entry, ok := l.entries[key]
	if !ok || now.Sub(entry.windowStart) >= l.window {
		l.entries[key] = loginEntry{windowStart: now, attempts: 1}
		return true
	}
	if entry.attempts >= l.limit {
		return false
	}
	entry.attempts++
	l.entries[key] = entry
	return true
}

// pruneLocked keeps the map bounded under distributed attacks.
func (l *LoginLimiter) pruneLocked(now time.Time) {
	if len(l.entries) < 1024 {
		return
	}
	for key, entry := range l.entries {
		if now.Sub(entry.windowStart) >= l.window {
			delete(l.entries, key)
		}
	}
}

// loginClientKey derives the throttle key from the transport peer address.
// X-Forwarded-For is deliberately ignored: it is client-controlled unless a
// trusted proxy is configured, so honoring it would let an attacker rotate the
// key and bypass the limiter.
func loginClientKey(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	remote := strings.TrimSpace(r.RemoteAddr)
	host, _, err := net.SplitHostPort(remote)
	if err == nil && host != "" {
		return host
	}
	if remote != "" {
		return remote
	}
	return "unknown"
}
