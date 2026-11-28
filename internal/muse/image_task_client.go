package muse

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ds2api/internal/mediacompat"
)

// workerImageTask is the worker's record for one asynchronous image job.
type workerImageTask struct {
	ID             string  `json:"id"`
	TaskID         string  `json:"task_id"`
	TaskStatus     string  `json:"task_status"`
	Status         string  `json:"status"`
	Stage          string  `json:"stage"`
	Model          string  `json:"model"`
	Progress       int     `json:"progress"`
	CreatedAt      float64 `json:"created_at"`
	UpdatedAt      float64 `json:"updated_at"`
	ResponseFormat string  `json:"response_format"`
	Error          string  `json:"error"`
	ErrorCode      string  `json:"error_code"`
	ThreadURL      string  `json:"thread_url"`
	Data           []struct {
		B64JSON     *string `json:"b64_json"`
		URL         *string `json:"url"`
		MediaID     *string `json:"media_id"`
		ContentType string  `json:"content_type"`
		Width       int     `json:"width"`
		Height      int     `json:"height"`
	} `json:"data"`
	Usage map[string]any `json:"usage"`
}

type workerImageTaskEnvelope struct {
	Status string            `json:"status"`
	Data   []workerImageTask `json:"data"`
	Error  string            `json:"error"`
	Code   string            `json:"code"`
}

func (t workerImageTask) toShared() mediacompat.ImageTask {
	status := strings.TrimSpace(t.TaskStatus)
	if status == "" {
		// Single-task responses carry the lifecycle under "status"; list items
		// and errors use the same field, so an "ok" envelope is not a state.
		if value := strings.TrimSpace(t.Status); value != "" && value != "ok" {
			status = value
		}
	}
	task := mediacompat.ImageTask{
		ID: t.ID, Status: status, Stage: t.Stage, Model: t.Model, Progress: t.Progress,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, Error: t.Error, ErrorCode: t.ErrorCode,
		ResponseFormat: t.ResponseFormat, Usage: t.Usage, ThreadURL: t.ThreadURL,
	}
	if task.ID == "" {
		task.ID = strings.TrimSpace(t.TaskID)
	}
	if task.Model == "" {
		task.Model = ModelMuseImage
	}
	if task.CreatedAt == 0 {
		task.CreatedAt = float64(time.Now().Unix())
	}
	for _, item := range t.Data {
		media := mediacompat.MediaItem{ContentType: item.ContentType, Width: item.Width, Height: item.Height}
		if item.B64JSON != nil {
			media.B64JSON = *item.B64JSON
		}
		if item.MediaID != nil {
			media.MediaID = *item.MediaID
		}
		if item.URL != nil {
			media.URL = *item.URL
		}
		task.Items = append(task.Items, media)
	}
	return task
}

// CreateImageTask submits one asynchronous generation or edit and returns the
// queued record. The worker runs the job; this call never waits for media.
func (c *Client) CreateImageTask(ctx context.Context, req mediacompat.ImageRequest) (mediacompat.ImageTask, error) {
	if err := validateImageModel(workerMediaModel(req.ResolvedModel, req.RequestedModel)); err != nil {
		return mediacompat.ImageTask{}, err
	}
	path := "/v1/images/tasks"
	if req.IsEdit() {
		path += "/edits"
	}
	body, err := json.Marshal(c.buildImagePayload(req))
	if err != nil {
		return mediacompat.ImageTask{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.WorkerURL+path, bytes.NewReader(body))
	if err != nil {
		return mediacompat.ImageTask{}, err
	}
	c.buildHeaders(httpReq)
	if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
		httpReq.Header.Set("Idempotency-Key", key)
	}

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return mediacompat.ImageTask{}, fmt.Errorf("%w: %v", ErrMuseWorkerUnavailable, err)
	}
	defer closeWorkerBody(resp, "image task create")

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return mediacompat.ImageTask{}, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return mediacompat.ImageTask{}, workerError(resp.StatusCode, raw)
	}
	var task workerImageTask
	if err := json.Unmarshal(raw, &task); err != nil {
		return mediacompat.ImageTask{}, fmt.Errorf("failed to parse muse image task response: %w", err)
	}
	shared := task.toShared()
	if strings.TrimSpace(shared.ID) == "" {
		return mediacompat.ImageTask{}, fmt.Errorf("%w: worker returned no image task", ErrMuseWorkerUnavailable)
	}
	if shared.Status == "" {
		shared.Status = "queued"
	}
	return shared, nil
}

// PollImageTask reads one image task owned by this caller.
func (c *Client) PollImageTask(ctx context.Context, taskID, callerID string) (mediacompat.ImageTask, error) {
	resp, err := c.doWorkerGet(ctx, "/v1/images/tasks/"+url.PathEscape(taskID), callerID)
	if err != nil {
		return mediacompat.ImageTask{}, err
	}
	defer closeWorkerBody(resp, "image task poll")
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mediaResponseLimit))
	if err != nil {
		return mediacompat.ImageTask{}, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return mediacompat.ImageTask{}, ErrMuseJobNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return mediacompat.ImageTask{}, workerError(resp.StatusCode, raw)
	}
	var task workerImageTask
	if err := json.Unmarshal(raw, &task); err != nil {
		return mediacompat.ImageTask{}, fmt.Errorf("failed to parse muse image task response: %w", err)
	}
	shared := task.toShared()
	if strings.TrimSpace(shared.ID) == "" {
		return mediacompat.ImageTask{}, fmt.Errorf("%w: worker returned no image task", ErrMuseWorkerUnavailable)
	}
	return shared, nil
}

// ListImageTasks returns this caller's image jobs, newest first.
func (c *Client) ListImageTasks(ctx context.Context, callerID string) ([]mediacompat.ImageTask, error) {
	resp, err := c.doWorkerGet(ctx, "/v1/images/tasks", callerID)
	if err != nil {
		return nil, err
	}
	defer closeWorkerBody(resp, "image task list")
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, workerError(resp.StatusCode, raw)
	}
	var envelope workerImageTaskEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("failed to parse muse image task list: %w", err)
	}
	tasks := make([]mediacompat.ImageTask, 0, len(envelope.Data))
	for _, item := range envelope.Data {
		tasks = append(tasks, item.toShared())
	}
	return tasks, nil
}
