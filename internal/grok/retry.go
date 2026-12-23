package grok

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"ds2api/internal/assistantturn"
	"ds2api/internal/auth"
	"ds2api/internal/config"
	"ds2api/internal/mediacompat"
	"ds2api/internal/promptcompat"
)

func grokCooldownDuration() time.Duration {
	if raw := os.Getenv("DS2API_GROK_COOLDOWN_SECONDS"); raw != "" {
		if sec, err := strconv.Atoi(raw); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 60 * time.Second
}

func grokRetryCeiling(store any) int {
	const ceiling = 5
	snap, ok := store.(StoreSnapshotter)
	if !ok {
		return 3
	}
	n := 0
	for _, acc := range snap.Snapshot().Accounts {
		if acc.IsGrok() && acc.IsSchedulable() {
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

func switchAfterThrottle(ctx context.Context, a *auth.RequestAuth, attempt int, op string, err error) bool {
	config.Logger.Warn("[grok_retry] upstream throttle detected",
		"op", op, "account", a.AccountID, "attempt", attempt+1, "error", err)
	a.CoolDown(grokCooldownDuration())
	DefaultRuntime().EvictClient(a.AccountID)
	return a.SwitchAccount(ctx)
}

func handleRetryExhausted(a *auth.RequestAuth, op string, attempt, maxAttempts int, err error) error {
	config.Logger.Warn("[grok_retry] grok request failed",
		"op", op, "account", a.AccountID, "attempt", attempt+1, "error", err)
	if IsAuthError(err) || maxAttempts <= 1 {
		return err
	}
	a.CoolDown(grokCooldownDuration())
	return fmt.Errorf("%w: %v", ErrAllGrokAccountsCoolingDown, err)
}

func executeWithAccountRotation[T any](
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	op string,
	run func(*Client) (T, error),
	onAccountSwitched func(newAccountID string),
) (T, error) {
	var zero T
	maxAttempts := grokRetryCeiling(store)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
		if err != nil {
			return zero, err
		}
		value, execErr := run(client)
		if execErr == nil {
			return value, nil
		}
		if !IsThrottledError(execErr) || !a.UseConfigToken || a.TargetAccount != "" {
			return value, execErr
		}
		if attempt+1 >= maxAttempts {
			return value, handleRetryExhausted(a, op, attempt, maxAttempts, execErr)
		}
		if !switchAfterThrottle(ctx, a, attempt, op, execErr) {
			return value, fmt.Errorf("%w: %v", ErrAllGrokAccountsCoolingDown, execErr)
		}
		if onAccountSwitched != nil {
			onAccountSwitched(a.AccountID)
		}
	}
	return zero, ErrAllGrokAccountsCoolingDown
}

// ExecuteTurnWithRetry executes one non-streaming Grok turn with account rotation on throttle.
func ExecuteTurnWithRetry(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	stdReq promptcompat.StandardRequest,
	onAccountSwitched func(newAccountID string),
) (assistantturn.Turn, error) {
	return executeWithAccountRotation(ctx, a, store, "turn", func(client *Client) (assistantturn.Turn, error) {
		return ExecuteTurn(ctx, client, stdReq)
	}, onAccountSwitched)
}

// ExecuteImageWithRetry runs one image generation or edit with pre-send throttle rotation.
func ExecuteImageWithRetry(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	req mediacompat.ImageRequest,
	onAccountSwitched func(newAccountID string),
) (mediacompat.MediaResult, error) {
	return executeWithAccountRotation(ctx, a, store, "image", func(client *Client) (mediacompat.MediaResult, error) {
		return client.ExecuteImage(ctx, req)
	}, onAccountSwitched)
}

// ExecuteVideoCreateWithRetry submits one asynchronous video job with pre-send throttle rotation.
func ExecuteVideoCreateWithRetry(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	req mediacompat.VideoRequest,
	onAccountSwitched func(newAccountID string),
) (mediacompat.VideoTask, error) {
	return executeWithAccountRotation(ctx, a, store, "video", func(client *Client) (mediacompat.VideoTask, error) {
		return client.CreateVideo(ctx, req)
	}, onAccountSwitched)
}

type commitTrackingWriter struct {
	http.ResponseWriter
	committed bool
}

func (c *commitTrackingWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		c.committed = true
	}
	return c.ResponseWriter.Write(p)
}

func (c *commitTrackingWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		c.committed = true
		f.Flush()
	}
}

func (c *commitTrackingWriter) Header() http.Header {
	return c.ResponseWriter.Header()
}

func (c *commitTrackingWriter) WriteHeader(statusCode int) {
	c.committed = true
	c.ResponseWriter.WriteHeader(statusCode)
}

// StreamRenderer renders a Grok stream into protocol-specific SSE output.
type StreamRenderer func(ctx context.Context, client *Client, stdReq promptcompat.StandardRequest, w http.ResponseWriter) (string, string, error)

// TurnStreamRenderer renders a Grok stream and returns the assembled Turn.
type TurnStreamRenderer func(context.Context, *Client, promptcompat.StandardRequest, http.ResponseWriter) (assistantturn.Turn, error)

type committedStreamError struct{ error }

func (e *committedStreamError) Unwrap() error { return e.error }

// StreamCommitted reports whether bytes were already flushed to the HTTP response.
func StreamCommitted(err error) bool {
	var committed *committedStreamError
	return errors.As(err, &committed)
}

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
	turn, err := ExecuteStreamTurnWithRetry(ctx, a, store, stdReq, w, func(ctx context.Context, c *Client, req promptcompat.StandardRequest, w http.ResponseWriter) (assistantturn.Turn, error) {
		thinking, text, err := render(ctx, c, req, w)
		return assistantturn.Turn{Thinking: thinking, Text: text}, err
	}, onAccountSwitched)
	return turn.Thinking, turn.Text, err
}

// ExecuteStreamTurnWithRetry executes a streaming turn with account rotation on pre-byte throttle.
func ExecuteStreamTurnWithRetry(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	stdReq promptcompat.StandardRequest,
	w http.ResponseWriter,
	render TurnStreamRenderer,
	onAccountSwitched func(string),
) (assistantturn.Turn, error) {
	maxAttempts := grokRetryCeiling(store)
	cw := &commitTrackingWriter{ResponseWriter: w}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
		if err != nil {
			return assistantturn.Turn{}, err
		}
		turn, streamErr := render(ctx, client, stdReq, cw)
		if streamErr == nil {
			return turn, nil
		}
		if cw.committed {
			return turn, &committedStreamError{streamErr}
		}
		if !IsThrottledError(streamErr) || !a.UseConfigToken || a.TargetAccount != "" {
			return turn, streamErr
		}
		if attempt+1 >= maxAttempts {
			return turn, handleRetryExhausted(a, "stream", attempt, maxAttempts, streamErr)
		}
		if !switchAfterThrottle(ctx, a, attempt, "stream", streamErr) {
			return turn, fmt.Errorf("%w: %v", ErrAllGrokAccountsCoolingDown, streamErr)
		}
		if onAccountSwitched != nil {
			onAccountSwitched(a.AccountID)
		}
	}
	return assistantturn.Turn{}, ErrAllGrokAccountsCoolingDown
}
