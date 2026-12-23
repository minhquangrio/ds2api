package images

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"ds2api/internal/auth"
	"ds2api/internal/grok"
	"ds2api/internal/httpapi/openai/shared"
	"ds2api/internal/mediacompat"
	"ds2api/internal/muse"
)

// TaskCreate handles POST /v1/images/tasks and /v1/images/tasks/edits: the
// generation is queued at the worker and the caller polls, so neither a reverse
// proxy nor a serverless function has to stay open for the whole generation.
func (h *Handler) TaskCreate(w http.ResponseWriter, r *http.Request) {
	edit := strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "/edits")
	surface := mediacompat.SurfaceImagesGeneration
	if edit {
		surface = mediacompat.SurfaceImagesEdit
	}
	var (
		payload    map[string]any
		references []mediacompat.Reference
		err        error
	)
	if isMultipartRequest(r) {
		payload, references, err = parseFormBody(w, r)
	} else {
		payload, references, err = parseJSONBody(w, r)
	}
	if err != nil {
		writeDecodeError(w, err)
		return
	}

	req, a, ok := h.prepareMediaRequest(w, r, payload, references, surface)
	if !ok {
		return
	}
	defer h.Auth.Release(a)

	req.Async = true
	if key := strings.TrimSpace(r.Header.Get("Idempotency-Key")); key != "" && req.IdempotencyKey == "" {
		req.IdempotencyKey = key
	}
	h.submitTask(w, r, a, req)
}

// submitTask queues one already-normalized request and answers 202. It is
// shared by /v1/images/tasks and by async=true on generations/edits so both
// paths bill, log and render identically.
func (h *Handler) submitTask(w http.ResponseWriter, r *http.Request, a *auth.RequestAuth, req mediacompat.ImageRequest) {
	req.CallerID = a.CallerID
	session := h.startHistory(r, a, req)
	var (
		task mediacompat.ImageTask
		err  error
	)
	if a.Provider == "grok" {
		task, err = grok.ExecuteImageTask(r.Context(), a, h.Store, req)
	} else {
		task, err = muse.ExecuteImageTask(r.Context(), a, h.Store, req)
	}
	if err != nil {
		status, code := muse.MediaErrorDetail(err)
		if a.Provider == "grok" {
			status, code = grok.MediaErrorDetail(err)
		}
		if session != nil {
			session.Error(status, err.Error(), code, "", "")
		}
		shared.WriteOpenAIErrorWithCode(w, status, err.Error(), code)
		return
	}
	if session != nil {
		session.Success(http.StatusAccepted, "", "image task "+task.ID+" accepted", "stop", map[string]any{"images": 0})
	}
	shared.WriteJSON(w, http.StatusAccepted, renderImageTask(task, req.ResponseModel, h.publicBaseURL(r)))
}

// TaskRetrieve handles GET /v1/images/tasks/{task_id}.
func (h *Handler) TaskRetrieve(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "task_id"))
	if id == "" {
		shared.WriteOpenAIError(w, http.StatusBadRequest, "task id is required")
		return
	}
	provider := "muse"
	if strings.HasPrefix(id, "grok_img_") {
		provider = "grok"
	}
	a, err := h.Auth.DetermineForProvider(r, provider)
	if err != nil {
		status, detail := auth.MapAuthStatus(err)
		shared.WriteOpenAIError(w, status, detail)
		return
	}
	defer h.Auth.Release(a)

	var task mediacompat.ImageTask
	if provider == "grok" {
		task, err = grok.PollImageTask(r.Context(), a, h.Store, id)
	} else {
		task, err = muse.PollImageTask(r.Context(), a, h.Store, id)
	}
	if err != nil {
		status, code := muse.MediaErrorDetail(err)
		if provider == "grok" {
			status, code = grok.MediaErrorDetail(err)
		}
		if code == "not_found" {
			shared.WriteOpenAIErrorWithCode(w, status, "image task not found for this caller", code)
			return
		}
		shared.WriteOpenAIErrorWithCode(w, status, err.Error(), code)
		return
	}
	if task.Status == "completed" {
		h.Ownership.register(a.CallerID, mediacompat.MediaResult{Items: task.Items})
	}
	shared.WriteJSON(w, http.StatusOK, renderImageTask(task, "", h.publicBaseURL(r)))
}

// TaskList handles GET /v1/images/tasks for the calling key.
func (h *Handler) TaskList(w http.ResponseWriter, r *http.Request) {
	var allTasks []mediacompat.ImageTask
	if a, err := h.Auth.DetermineForProvider(r, "muse"); err == nil {
		tasks, listErr := muse.ListImageTasks(r.Context(), a, h.Store)
		h.Auth.Release(a)
		if listErr != nil {
			status, code := muse.MediaErrorDetail(listErr)
			shared.WriteOpenAIErrorWithCode(w, status, listErr.Error(), code)
			return
		}
		allTasks = append(allTasks, tasks...)
	} else if err != auth.ErrNoProviderAccount {
		status, detail := auth.MapAuthStatus(err)
		shared.WriteOpenAIError(w, status, detail)
		return
	}
	if a, err := h.Auth.DetermineForProvider(r, "grok"); err == nil {
		tasks, _ := grok.ListImageTasks(r.Context(), a, h.Store)
		h.Auth.Release(a)
		allTasks = append(allTasks, tasks...)
	}
	base := h.publicBaseURL(r)
	data := make([]map[string]any, 0, len(allTasks))
	for _, task := range allTasks {
		data = append(data, renderImageTask(task, "", base))
	}
	shared.WriteJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}
