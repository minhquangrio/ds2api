package geminiweb

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"ds2api/internal/assistantturn"
	"ds2api/internal/auth"
	"ds2api/internal/config"
	"ds2api/internal/promptcompat"
)

var (
	ErrGeminiThrottled              = errors.New("gemini upstream throttled (BardErrorInfo 1095)")
	ErrAllGeminiAccountsCoolingDown = errors.New("all upstream gemini accounts are cooling down")
)

func IsThrottledError(err error) bool { return errors.Is(err, ErrGeminiThrottled) }

// geminiCooldownDuration reads cooldown time from env, defaulting to 20s
// (~1.6x safety margin over Google's ~12s experimental recovery window).
func geminiCooldownDuration() time.Duration {
	if raw := os.Getenv("DS2API_GEMINI_COOLDOWN_SECONDS"); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 20 * time.Second
}

// geminiRetryCeiling caps retry attempts by number of schedulable Gemini accounts,
// capped at 16 to avoid stopping early on larger shared-proxy pools. Returns at least 1.
func geminiRetryCeiling(store any) int {
	const ceiling = 16
	snap, ok := store.(StoreSnapshotter)
	if !ok {
		return 3
	}
	n := 0
	for _, acc := range snap.Snapshot().Accounts {
		if acc.IsGemini() && acc.IsSchedulable() {
			n++
		}
	}
	if n < 1 {
		return 1
	}
	if n > ceiling {
		return ceiling
	}
	return n
}

type proxyCooldownReader interface {
	RuntimeGeminiProxyCooldownSeconds() int
}

func geminiProxyCooldownDuration(store any) time.Duration {
	if reader, ok := store.(proxyCooldownReader); ok && reader != nil {
		sec := reader.RuntimeGeminiProxyCooldownSeconds()
		if sec <= 0 {
			return 0
		}
		return time.Duration(sec) * time.Second
	}
	if raw := strings.TrimSpace(os.Getenv("DS2API_GEMINI_PROXY_COOLDOWN_SECONDS")); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil {
			if sec <= 0 {
				return 0
			}
			return time.Duration(sec) * time.Second
		}
	}
	return 8 * time.Second
}

const geminiSwitchMaxWait = 15 * time.Second

// switchAfterThrottle cools down the current account and its proxy, keeps the
// cached client session intact, and switches to the next eligible account.
// Returns false if no switch is possible (exhausted pool, pinned target, or direct token).
func switchAfterThrottle(ctx context.Context, a *auth.RequestAuth, store any, attempt int, op string) bool {
	config.Logger.Warn("[gemini_retry] upstream 1095 throttle detected",
		"op", op, "account", a.AccountID, "proxy_id", a.Account.ProxyID, "attempt", attempt+1)
	a.CoolDown(geminiCooldownDuration())
	a.CoolDownProxy(geminiProxyCooldownDuration(store))
	return a.SwitchAccountWait(ctx, geminiSwitchMaxWait)
}

// ExecuteTurnWithRetry executes a non-streaming turn with automatic account switching when throttled.
func ExecuteTurnWithRetry(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	stdReq promptcompat.StandardRequest,
	onAccountSwitched func(newAccountID string),
) (assistantturn.Turn, error) {
	maxAttempts := geminiRetryCeiling(store)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
		if err != nil {
			return assistantturn.Turn{}, err
		}

		turn, execErr := ExecuteTurn(ctx, client, stdReq)
		if execErr == nil {
			return turn, nil
		}
		if !IsThrottledError(execErr) || !a.UseConfigToken || a.TargetAccount != "" {
			return assistantturn.Turn{}, execErr
		}
		if attempt+1 >= maxAttempts {
			return assistantturn.Turn{}, ErrAllGeminiAccountsCoolingDown
		}
		if !switchAfterThrottle(ctx, a, store, attempt, "turn") {
			return assistantturn.Turn{}, ErrAllGeminiAccountsCoolingDown
		}
		if onAccountSwitched != nil {
			onAccountSwitched(a.AccountID)
		}
	}
	return assistantturn.Turn{}, ErrAllGeminiAccountsCoolingDown
}

// StreamRenderer renders a Gemini stream into a protocol-specific SSE output.
type StreamRenderer func(ctx context.Context, client *Client, stdReq promptcompat.StandardRequest, w http.ResponseWriter) (string, string, error)

// ExecuteStreamWithRetry executes a stream with automatic account switching when throttled before first byte.
func ExecuteStreamWithRetry(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	stdReq promptcompat.StandardRequest,
	w http.ResponseWriter,
	render StreamRenderer,
	onAccountSwitched func(newAccountID string),
) (string, string, error) {
	maxAttempts := geminiRetryCeiling(store)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
		if err != nil {
			return "", "", err
		}

		thinking, text, streamErr := render(ctx, client, stdReq, w)
		if streamErr == nil {
			return thinking, text, nil
		}
		if !IsThrottledError(streamErr) || !a.UseConfigToken || a.TargetAccount != "" {
			return thinking, text, streamErr
		}
		if attempt+1 >= maxAttempts {
			return "", "", ErrAllGeminiAccountsCoolingDown
		}
		if !switchAfterThrottle(ctx, a, store, attempt, "stream") {
			return "", "", ErrAllGeminiAccountsCoolingDown
		}
		if onAccountSwitched != nil {
			onAccountSwitched(a.AccountID)
		}
	}
	return "", "", ErrAllGeminiAccountsCoolingDown
}
