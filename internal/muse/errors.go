package muse

import (
	"errors"
	"strings"
)

var (
	ErrMuseWorkerUnavailable      = errors.New("muse worker service is unavailable")
	ErrMuseThrottled              = errors.New("upstream muse account throttled")
	ErrAllMuseAccountsCoolingDown = errors.New("all upstream muse accounts are cooling down")
	ErrMuseUnauthorized           = errors.New("muse authentication failed (check session cookies)")
	ErrMuseInvalidModel           = errors.New("unsupported muse model for operation")
	// ErrMuseConflict is a worker-side 409: an Idempotency-Key reused with a
	// different request. It is the caller's problem, not an upstream fault.
	ErrMuseConflict = errors.New("muse worker request conflict")
	// ErrMuseQueueFull is the worker's admission cap for async image tasks.
	ErrMuseQueueFull = errors.New("muse image queue is full")
)

// IsThrottledError reports whether the error represents upstream rate limiting or throttling.
func IsThrottledError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrMuseThrottled) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "throttled") ||
		strings.Contains(msg, "429") ||
		strings.Contains(msg, "cooling down")
}

// IsAuthError reports whether the error represents an expired or invalid cookie session.
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrMuseUnauthorized) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unauthorized") ||
		strings.Contains(msg, "session_expired") ||
		strings.Contains(msg, "missing muse session cookies") ||
		strings.Contains(msg, "invalid cookie")
}

// IsAccountRetryableError reports whether a pre-output chat failure is tied to
// the selected Muse account/VM session (429, 401, or 502/503/504 from worker)
// and should cool down that account, rotate to another Muse account, or fall
// back to another provider if the Muse pool is exhausted.
func IsAccountRetryableError(err error) bool {
	if err == nil {
		return false
	}
	if IsThrottledError(err) || IsAuthError(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "(502)") ||
		strings.Contains(msg, "(503)") ||
		strings.Contains(msg, "(504)") ||
		strings.Contains(msg, "session assignment was not confirmed") ||
		strings.Contains(msg, "session_unavailable") ||
		strings.Contains(msg, "vm_unavailable") ||
		strings.Contains(msg, "hatch subscription")
}
