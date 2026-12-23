package grok

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"ds2api/internal/mediacompat"
)

const (
	mediaBlobTTL = 30 * time.Minute
	mediaTaskTTL = 60 * time.Minute
)

type storedBlob struct {
	data        []byte
	contentType string
	expiresAt   time.Time
}

type storedImageTask struct {
	callerID  string
	task      mediacompat.ImageTask
	expiresAt time.Time
}

type storedVideoJob struct {
	callerID    string
	task        mediacompat.VideoTask
	videoBytes  []byte
	contentType string
	expiresAt   time.Time
}

type mediaRegistry struct {
	mu         sync.RWMutex
	blobs      map[string]storedBlob
	imageTasks map[string]storedImageTask
	videoJobs  map[string]storedVideoJob
}

var defaultMediaStore = &mediaRegistry{
	blobs:      make(map[string]storedBlob),
	imageTasks: make(map[string]storedImageTask),
	videoJobs:  make(map[string]storedVideoJob),
}

func newPrefixedID(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmtFallbackID(prefix)
	}
	return prefix + hex.EncodeToString(b)
}

func fmtFallbackID(prefix string) string {
	return prefix + time.Now().Format("20060102150405")
}

func (r *mediaRegistry) saveBlob(data []byte, contentType string) string {
	id := newPrefixedID("grok_m_")
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range r.blobs {
		if now.After(v.expiresAt) {
			delete(r.blobs, k)
		}
	}
	r.blobs[id] = storedBlob{
		data:        data,
		contentType: contentType,
		expiresAt:   now.Add(mediaBlobTTL),
	}
	return id
}

func (r *mediaRegistry) getBlob(id string) ([]byte, string, bool) {
	now := time.Now()
	r.mu.RLock()
	item, ok := r.blobs[id]
	r.mu.RUnlock()
	if !ok || now.After(item.expiresAt) {
		return nil, "", false
	}
	return item.data, item.contentType, true
}

func (r *mediaRegistry) putImageTask(callerID string, task mediacompat.ImageTask) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range r.imageTasks {
		if now.After(v.expiresAt) {
			delete(r.imageTasks, k)
		}
	}
	r.imageTasks[task.ID] = storedImageTask{
		callerID:  callerID,
		task:      task,
		expiresAt: now.Add(mediaTaskTTL),
	}
}

func (r *mediaRegistry) getImageTask(callerID, id string) (mediacompat.ImageTask, bool) {
	now := time.Now()
	r.mu.RLock()
	item, ok := r.imageTasks[id]
	r.mu.RUnlock()
	if !ok || now.After(item.expiresAt) {
		return mediacompat.ImageTask{}, false
	}
	if callerID != "" && item.callerID != "" && item.callerID != callerID {
		return mediacompat.ImageTask{}, false
	}
	return item.task, true
}

func (r *mediaRegistry) listImageTasks(callerID string) []mediacompat.ImageTask {
	now := time.Now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]mediacompat.ImageTask, 0)
	for _, item := range r.imageTasks {
		if now.After(item.expiresAt) {
			continue
		}
		if callerID != "" && item.callerID != callerID {
			continue
		}
		out = append(out, item.task)
	}
	return out
}

func (r *mediaRegistry) putVideoJob(callerID string, task mediacompat.VideoTask, videoBytes []byte, ct string) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, v := range r.videoJobs {
		if now.After(v.expiresAt) {
			delete(r.videoJobs, k)
		}
	}
	r.videoJobs[task.ID] = storedVideoJob{
		callerID:    callerID,
		task:        task,
		videoBytes:  videoBytes,
		contentType: ct,
		expiresAt:   now.Add(mediaTaskTTL),
	}
}

func (r *mediaRegistry) getVideoJob(callerID, id string) (storedVideoJob, bool) {
	now := time.Now()
	r.mu.RLock()
	item, ok := r.videoJobs[id]
	r.mu.RUnlock()
	if !ok || now.After(item.expiresAt) {
		return storedVideoJob{}, false
	}
	if callerID != "" && item.callerID != "" && item.callerID != callerID {
		return storedVideoJob{}, false
	}
	return item, true
}

func (r *mediaRegistry) listVideoTasks(callerID string) []mediacompat.VideoTask {
	now := time.Now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]mediacompat.VideoTask, 0)
	for _, item := range r.videoJobs {
		if now.After(item.expiresAt) {
			continue
		}
		if callerID != "" && item.callerID != callerID {
			continue
		}
		out = append(out, item.task)
	}
	return out
}
