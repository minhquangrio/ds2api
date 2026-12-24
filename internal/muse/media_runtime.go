package muse

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"ds2api/internal/auth"
	"ds2api/internal/mediacompat"
)

// executeWithAccountRotation is the single Muse rotation rule shared by every
// transport: acquire a client, run one operation, and switch account while
// nothing has been sent to the caller yet. Text turns rotate on per-account
// throttles, auth rejections, and 502/503/504 session/VM failures; media calls
// stay restricted to throttles to avoid duplicate billing.
func executeWithAccountRotation[T any](
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	op string,
	shouldRotate func(error) bool,
	run func(*Client) (T, error),
	onAccountSwitched func(newAccountID string),
) (T, error) {
	var zero T
	if shouldRotate == nil {
		shouldRotate = IsThrottledError
	}
	maxAttempts := museRetryCeiling(store)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
		if err != nil {
			return zero, err
		}
		value, execErr := run(client)
		if execErr == nil {
			return value, nil
		}
		if !shouldRotate(execErr) || !a.UseConfigToken || a.TargetAccount != "" {
			return value, execErr
		}
		if attempt+1 >= maxAttempts {
			a.CoolDown(museCooldownDuration())
			return value, fmt.Errorf("%w: %v", ErrAllMuseAccountsCoolingDown, execErr)
		}
		if !switchAfterThrottle(ctx, a, attempt, op) {
			return value, fmt.Errorf("%w: %v", ErrAllMuseAccountsCoolingDown, execErr)
		}
		if onAccountSwitched != nil {
			onAccountSwitched(a.AccountID)
		}
	}
	return zero, ErrAllMuseAccountsCoolingDown
}

// ExecuteImageWithRetry runs one image generation or edit. Media generation is
// never retried for an empty or partial result (unlike text): a submitted job
// may already be billed upstream, so only a pre-send throttle rotates account.
func ExecuteImageWithRetry(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	req mediacompat.ImageRequest,
	onAccountSwitched func(newAccountID string),
) (mediacompat.MediaResult, error) {
	return executeWithAccountRotation(ctx, a, store, "image", IsThrottledError, func(client *Client) (mediacompat.MediaResult, error) {
		return client.ExecuteImage(ctx, req)
	}, onAccountSwitched)
}

// ExecuteVideoCreateWithRetry submits one asynchronous video job.
func ExecuteVideoCreateWithRetry(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	req mediacompat.VideoRequest,
	onAccountSwitched func(newAccountID string),
) (mediacompat.VideoTask, error) {
	return executeWithAccountRotation(ctx, a, store, "video", IsThrottledError, func(client *Client) (mediacompat.VideoTask, error) {
		return client.CreateVideo(ctx, req)
	}, onAccountSwitched)
}

// PollVideo reads a task with the caller's own identity; no rotation applies.
func PollVideo(ctx context.Context, a *auth.RequestAuth, store any, taskID string) (mediacompat.VideoTask, error) {
	client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
	if err != nil {
		return mediacompat.VideoTask{}, err
	}
	return client.PollVideo(ctx, taskID, a.CallerID)
}

// FetchVideoContent returns the finished bytes for a task owned by this caller.
func FetchVideoContent(ctx context.Context, a *auth.RequestAuth, store any, taskID string) ([]byte, string, error) {
	client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
	if err != nil {
		return nil, "", err
	}
	return client.FetchVideoContent(ctx, taskID, a.CallerID)
}

// ListVideos reads the caller's own video jobs from the worker.
func ListVideos(ctx context.Context, a *auth.RequestAuth, store any) ([]mediacompat.VideoTask, error) {
	client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
	if err != nil {
		return nil, err
	}
	return client.ListVideos(ctx, a.CallerID)
}

// FetchMediaBytes reads one stored image blob for url responses.
func FetchMediaBytes(ctx context.Context, a *auth.RequestAuth, store any, mediaID string) ([]byte, string, error) {
	client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
	if err != nil {
		return nil, "", err
	}
	return client.FetchMediaBytes(ctx, mediaID)
}

// MediaErrorDetail maps a media failure to an HTTP status and stable code,
// mirroring ErrorDetail for text turns without dragging the turn model in.
func MediaErrorDetail(err error) (int, string) {
	switch {
	case err == nil:
		return http.StatusOK, ""
	case errors.Is(err, ErrMuseInvalidModel):
		return http.StatusBadRequest, "unsupported_model"
	case errors.Is(err, ErrMuseConflict):
		return http.StatusConflict, "conflict"
	case errors.Is(err, ErrMuseQueueFull):
		return http.StatusTooManyRequests, "queue_full"
	case errors.Is(err, ErrMuseJobNotFound):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, ErrAllMuseAccountsCoolingDown):
		return http.StatusTooManyRequests, "all_muse_accounts_cooling_down"
	case IsThrottledError(err):
		return http.StatusTooManyRequests, "rate_limit_exceeded"
	case IsAuthError(err):
		return http.StatusUnauthorized, "session_expired"
	case errors.Is(err, ErrMuseWorkerUnavailable):
		return http.StatusBadGateway, "worker_unavailable"
	default:
		return http.StatusBadGateway, "upstream_error"
	}
}

// ExecuteImageTask passes one queued image job to the worker. There is no
// account rotation here: a queued job belongs to the account the worker was
// handed, and rotation after submission would duplicate a billed generation.
func ExecuteImageTask(
	ctx context.Context,
	a *auth.RequestAuth,
	store any,
	req mediacompat.ImageRequest,
) (mediacompat.ImageTask, error) {
	client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
	if err != nil {
		return mediacompat.ImageTask{}, err
	}
	return client.CreateImageTask(ctx, req)
}

// PollImageTask reads a queued image job with the caller's own identity.
func PollImageTask(ctx context.Context, a *auth.RequestAuth, store any, taskID string) (mediacompat.ImageTask, error) {
	client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
	if err != nil {
		return mediacompat.ImageTask{}, err
	}
	return client.PollImageTask(ctx, taskID, a.CallerID)
}

// ListImageTasks reads the caller's own image jobs.
func ListImageTasks(ctx context.Context, a *auth.RequestAuth, store any) ([]mediacompat.ImageTask, error) {
	client, err := DefaultRuntime().GetClient(ctx, a.Account, store)
	if err != nil {
		return nil, err
	}
	return client.ListImageTasks(ctx, a.CallerID)
}
