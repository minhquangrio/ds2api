package grok

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"ds2api/internal/assistantturn"
)

var (
	ErrAllGrokAccountsCoolingDown = errors.New("all grok accounts are cooling down")
	ErrGrokInvalidModel           = errors.New("invalid grok model")
	ErrGrokAuth                   = errors.New("grok authentication failed or cookie expired")
	ErrGrokJobNotFound            = errors.New("grok media job not found")
	ErrGrokConflict               = errors.New("grok resource conflict")
)

// UpstreamError represents an error returned by grok.com or console.x.ai.
type UpstreamError struct {
	Status  int
	Code    string
	Message string
	Body    string
}

func (e *UpstreamError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("grok upstream returned %d", e.Status)
}

// IsInvalidCredentialsBody checks if an upstream error body indicates an invalid or suspended SSO token.
func IsInvalidCredentialsBody(body string) bool {
	text := strings.ToLower(strings.TrimSpace(body))
	if text == "" {
		return false
	}
	markers := []string{
		"invalid-credentials",
		"bad-credentials",
		"failed to look up session id",
		"blocked-user",
		"email-domain-rejected",
		"session not found",
		"account suspended",
		"token revoked",
		"token expired",
	}
	for _, m := range markers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// IsAuthError reports whether err represents an authentication or session expiration failure.
func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrGrokAuth) {
		return true
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		if ue.Status == http.StatusUnauthorized {
			return true
		}
		if (ue.Status == http.StatusBadRequest || ue.Status == http.StatusForbidden) && IsInvalidCredentialsBody(ue.Body) {
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "invalid-credentials") ||
		strings.Contains(msg, "session_expired") ||
		strings.Contains(msg, "token expired") ||
		strings.Contains(msg, "returned 401")
}

// IsThrottledError reports whether err should trigger account rotation / cooldown.
func IsThrottledError(err error) bool {
	if err == nil {
		return false
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		switch ue.Status {
		case http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusServiceUnavailable:
			return true
		case http.StatusForbidden:
			// Cloudflare challenge or account-level 403 can retry on another account/proxy.
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "too many requests") ||
		strings.Contains(msg, "429") ||
		strings.Contains(msg, "503")
}

// ErrorDetail maps a chat turn error to an HTTP status and stable error code.
func ErrorDetail(turn assistantturn.Turn, err error) (int, string) {
	if errors.Is(err, ErrGrokInvalidModel) {
		return http.StatusBadRequest, "unsupported_model"
	}
	if errors.Is(err, ErrAllGrokAccountsCoolingDown) {
		return http.StatusTooManyRequests, "all_grok_accounts_cooling_down"
	}
	if turn.Error != nil && strings.HasPrefix(err.Error(), turn.Error.Code+":") {
		return turn.Error.Status, turn.Error.Code
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		if ue.Status == http.StatusTooManyRequests {
			return http.StatusTooManyRequests, "rate_limit_exceeded"
		}
		if ue.Status == http.StatusUnauthorized {
			return http.StatusUnauthorized, "session_expired"
		}
		if ue.Status == http.StatusBadRequest {
			return http.StatusBadRequest, "invalid_request_error"
		}
		if ue.Status == http.StatusForbidden {
			return http.StatusForbidden, "upstream_forbidden"
		}
	}
	if IsAuthError(err) {
		return http.StatusUnauthorized, "session_expired"
	}
	if IsThrottledError(err) {
		return http.StatusTooManyRequests, "rate_limit_exceeded"
	}
	return http.StatusBadGateway, "upstream_error"
}

// MediaErrorDetail maps a media failure to an HTTP status and stable error code.
func MediaErrorDetail(err error) (int, string) {
	switch {
	case err == nil:
		return http.StatusOK, ""
	case errors.Is(err, ErrGrokInvalidModel):
		return http.StatusBadRequest, "unsupported_model"
	case errors.Is(err, ErrGrokConflict):
		return http.StatusConflict, "conflict"
	case errors.Is(err, ErrGrokJobNotFound):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, ErrAllGrokAccountsCoolingDown):
		return http.StatusTooManyRequests, "all_grok_accounts_cooling_down"
	case IsAuthError(err):
		return http.StatusUnauthorized, "session_expired"
	case IsThrottledError(err):
		return http.StatusTooManyRequests, "rate_limit_exceeded"
	default:
		return http.StatusBadGateway, "upstream_error"
	}
}
