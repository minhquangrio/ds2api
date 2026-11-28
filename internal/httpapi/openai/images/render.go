package images

import (
	"strings"
	"time"

	"ds2api/internal/mediacompat"
)

// renderImagesResponse builds the OpenAI-shaped images body. `created` and
// `data` follow the upstream contract; `model`, `usage`, `thread_url` and the
// per-item content_type/width/height are additive fields DS2API documents for
// clients that need to know what produced the media.
func renderImagesResponse(req mediacompat.ImageRequest, result mediacompat.MediaResult, base string) map[string]any {
	created := result.Created
	if created == 0 {
		created = time.Now().Unix()
	}
	data := make([]map[string]any, 0, len(result.Items))
	for _, item := range result.Items {
		entry := map[string]any{"content_type": item.ContentType}
		if item.Width > 0 {
			entry["width"] = item.Width
		}
		if item.Height > 0 {
			entry["height"] = item.Height
		}
		switch {
		case item.B64JSON != "":
			entry["b64_json"] = item.B64JSON
		case item.MediaID != "" && base != "":
			entry["url"] = absoluteMediaURL(base, item)
		case item.URL != "" && base != "":
			entry["url"] = absoluteMediaURL(base, item)
		default:
			// A media item without bytes and without a fetchable id is a worker
			// contract violation; report it as an empty slot rather than lying.
			entry["b64_json"] = ""
		}
		data = append(data, entry)
	}
	model := result.Model
	if model == "" {
		model = req.ResponseModel
	}
	body := map[string]any{"created": created, "data": data, "model": model}
	if len(result.Usage) > 0 {
		body["usage"] = result.Usage
	}
	if result.ThreadURL != "" {
		body["thread_url"] = result.ThreadURL
	}
	return body
}

// absoluteMediaURL points url responses at this gateway, never at a worker
// hostname or an internal file path.
func absoluteMediaURL(base string, item mediacompat.MediaItem) string {
	trimmed := strings.TrimRight(base, "/")
	if item.MediaID != "" {
		return trimmed + "/v1/images/media/" + item.MediaID
	}
	if strings.HasPrefix(item.URL, "https://") || strings.HasPrefix(item.URL, "http://") {
		return item.URL
	}
	return trimmed
}

// renderImageTask projects a queued image job onto the documented task shape.
// `status` carries the job lifecycle (queued/processing/completed/failed/
// interrupted) and `data` appears only once the worker finished the generation,
// so a poll never returns a half-written picture.
func renderImageTask(task mediacompat.ImageTask, requestedModel, base string) map[string]any {
	model := strings.TrimSpace(task.Model)
	if model == "" {
		model = requestedModel
	}
	status := strings.TrimSpace(task.Status)
	if status == "" {
		status = "queued"
	}
	body := map[string]any{
		"id":         task.ID,
		"task_id":    task.ID,
		"object":     "image.task",
		"model":      model,
		"status":     status,
		"stage":      task.Stage,
		"progress":   task.Progress,
		"created_at": int64(task.CreatedAt),
	}
	if task.UpdatedAt > 0 {
		body["updated_at"] = int64(task.UpdatedAt)
	}
	if task.Error != "" {
		body["error"] = map[string]any{"message": task.Error, "code": task.ErrorCode}
	}
	if status == "completed" {
		body["data"] = renderMediaItems(task.Items, base)
		if len(task.Usage) > 0 {
			body["usage"] = task.Usage
		}
		if task.ThreadURL != "" {
			body["thread_url"] = task.ThreadURL
		}
	}
	return body
}

// renderMediaItems uses the same item shape as a synchronous images response.
func renderMediaItems(items []mediacompat.MediaItem, base string) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		entry := map[string]any{"content_type": item.ContentType}
		if item.Width > 0 {
			entry["width"] = item.Width
		}
		if item.Height > 0 {
			entry["height"] = item.Height
		}
		switch {
		case item.B64JSON != "":
			entry["b64_json"] = item.B64JSON
		case base != "" && (item.MediaID != "" || item.URL != ""):
			// Same rendering as a synchronous url response: a gateway media
			// route when an id exists, never an internal file name.
			entry["url"] = absoluteMediaURL(base, item)
		default:
			entry["b64_json"] = ""
		}
		out = append(out, entry)
	}
	return out
}
