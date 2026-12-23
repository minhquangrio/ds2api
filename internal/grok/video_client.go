package grok

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"ds2api/internal/auth"
	"ds2api/internal/config"
	"ds2api/internal/mediacompat"
)

// CreateVideo starts an asynchronous Grok video generation job and returns immediately.
func (c *Client) CreateVideo(ctx context.Context, req mediacompat.VideoRequest) (mediacompat.VideoTask, error) {
	taskID := newPrefixedID("grok_vid_")
	now := float64(time.Now().Unix())
	dur := req.DurationSeconds
	if dur <= 0 {
		dur = 6
	}
	task := mediacompat.VideoTask{
		ID:              taskID,
		Status:          "queued",
		Stage:           "queued",
		Model:           req.ResponseModel,
		Progress:        5,
		CreatedAt:       now,
		UpdatedAt:       now,
		DurationSeconds: dur,
	}
	defaultMediaStore.putVideoJob(req.CallerID, task, nil, "")

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		task.Status = "processing"
		task.Stage = "generating"
		task.UpdatedAt = float64(time.Now().Unix())
		defaultMediaStore.putVideoJob(req.CallerID, task, nil, "")

		_, videoBytes, ct, err := c.runVideoGeneration(bgCtx, req, func(progress int) {
			task.Progress = progress
			task.UpdatedAt = float64(time.Now().Unix())
			defaultMediaStore.putVideoJob(req.CallerID, task, nil, "")
		})
		if err != nil {
			task.Status = "failed"
			task.Error = err.Error()
			_, task.ErrorCode = MediaErrorDetail(err)
			task.UpdatedAt = float64(time.Now().Unix())
			defaultMediaStore.putVideoJob(req.CallerID, task, nil, "")
			return
		}
		task.Status = "completed"
		task.Stage = "completed"
		task.Progress = 100
		task.MediaID = taskID
		task.ContentType = ct
		task.SizeBytes = int64(len(videoBytes))
		task.UpdatedAt = float64(time.Now().Unix())
		defaultMediaStore.putVideoJob(req.CallerID, task, videoBytes, ct)
	}()

	return task, nil
}

func videoSegmentLengths(seconds int) []int {
	switch seconds {
	case 10:
		return []int{10}
	case 12:
		return []int{6, 6}
	case 16:
		return []int{10, 6}
	case 20:
		return []int{10, 10}
	default:
		return []int{6}
	}
}

func (c *Client) runVideoGeneration(ctx context.Context, req mediacompat.VideoRequest, onProgress func(int)) (string, []byte, string, error) {
	aspectRatio := resolveAspectRatioFromSize(req.AspectRatio, req.Size, "9:16")
	resolution := "720p"
	if res, _ := req.PassThrough["resolution_name"].(string); res == "480p" || res == "720p" {
		resolution = res
	}
	preset := "custom"
	if p, _ := req.PassThrough["preset"].(string); p != "" {
		preset = strings.ToLower(strings.TrimSpace(p))
	}
	modeFlag := "--mode=custom"
	switch preset {
	case "fun":
		modeFlag = "--mode=extremely-crazy"
	case "normal":
		modeFlag = "--mode=normal"
	case "spicy":
		modeFlag = "--mode=extremely-spicy-or-crazy"
	}

	userID := c.Creds().UserID
	var refURLs []string
	parentPostID := ""
	if len(req.References) > 0 {
		for _, ref := range req.References {
			fid, furi, err := UploadBytes(ctx, c, ref.Filename, ref.ContentType, ref.Data)
			if err != nil {
				return "", nil, "", err
			}
			if u := ResolveAssetReference(userID, fid, furi); u != "" {
				refURLs = append(refURLs, u)
			}
		}
		if len(refURLs) > 0 {
			pid, err := CreateMediaPost(ctx, c, "MEDIA_POST_TYPE_IMAGE", refURLs[0], "", BaseURL+"/imagine")
			if err != nil {
				return "", nil, "", err
			}
			parentPostID = pid
		}
	}
	if parentPostID == "" {
		pid, err := CreateMediaPost(ctx, c, "MEDIA_POST_TYPE_VIDEO", "", req.Prompt, BaseURL+"/imagine")
		if err != nil {
			return "", nil, "", err
		}
		parentPostID = pid
	}

	segments := videoSegmentLengths(req.DurationSeconds)
	var (
		currentVideoURL string
		currentPostID   string
		totalElapsed    int
	)
	for i, segLen := range segments {
		var videoCfg map[string]any
		if i == 0 {
			videoCfg = map[string]any{
				"parentPostId":   parentPostID,
				"aspectRatio":    aspectRatio,
				"videoLength":    segLen,
				"resolutionName": resolution,
			}
			if len(refURLs) > 0 {
				videoCfg["isVideoEdit"] = false
				videoCfg["isReferenceToVideo"] = true
				videoCfg["imageReferences"] = refURLs
			}
		} else {
			startTime := math.Round((float64(totalElapsed)+(1.0/24.0))*1e6) / 1e6
			videoCfg = map[string]any{
				"isVideoExtension":        true,
				"videoExtensionStartTime": startTime,
				"extendPostId":            currentPostID,
				"stitchWithExtendPostId":  true,
				"originalPrompt":          req.Prompt,
				"originalPostId":          parentPostID,
				"originalRefType":         "ORIGINAL_REF_TYPE_VIDEO_EXTENSION",
				"mode":                    preset,
				"aspectRatio":             aspectRatio,
				"videoLength":             segLen,
				"resolutionName":          resolution,
				"parentPostId":            parentPostID,
				"isVideoEdit":             false,
			}
		}
		payload := map[string]any{
			"temporary":        true,
			"modelName":        "imagine-video-gen",
			"message":          strings.TrimSpace(req.Prompt + " " + modeFlag),
			"enableSideBySide": true,
			"responseMetadata": map[string]any{
				"experiments": []any{},
				"modelConfigOverride": map[string]any{
					"modelMap": map[string]any{
						"videoGenModelConfig": videoCfg,
					},
				},
			},
		}
		vURL, vPostID, err := c.collectVideoSegment(ctx, payload, func(segProg int) {
			if onProgress != nil {
				overall := (i*100 + segProg) / len(segments)
				onProgress(overall)
			}
		})
		if err != nil {
			return "", nil, "", err
		}
		currentVideoURL = vURL
		if vPostID != "" {
			currentPostID = vPostID
		} else {
			currentPostID = parentPostID
		}
		totalElapsed += segLen
	}

	fullURL, origin, referer := ResolveDownloadURL(currentVideoURL)
	data, ct, err := c.DoGetBytes(ctx, fullURL, origin, referer)
	if err != nil {
		return "", nil, "", err
	}
	if ct == "" {
		ct = "video/mp4"
	}
	return fullURL, data, ct, nil
}

func (c *Client) collectVideoSegment(ctx context.Context, payload map[string]any, onProgress func(int)) (string, string, error) {
	resp, err := c.DoPostStream(ctx, ChatEndpoint, BaseURL, BaseURL+"/imagine", payload, false)
	if err != nil {
		return "", "", err
	}
	defer func() {
		if closeErr := resp.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close video stream", "error", closeErr)
		}
	}()

	var finalURL, postID string
	userID := c.Creds().UserID
	scanner := bufio.NewScanner(resp)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		evType, data := ClassifySSELine(scanner.Text())
		if evType == "done" {
			break
		}
		if evType != "data" || data == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(data), &obj); err != nil {
			continue
		}
		if errObj, ok := obj["error"].(map[string]any); ok {
			return "", "", parseStreamError(errObj, data)
		}
		result, _ := obj["result"].(map[string]any)
		rResp, _ := result["response"].(map[string]any)
		if rResp == nil {
			continue
		}
		if sv, ok := rResp["streamingVideoGenerationResponse"].(map[string]any); ok {
			prog := toInt(sv["progress"])
			if onProgress != nil {
				onProgress(prog)
			}
			if vp, _ := sv["videoPostId"].(string); vp != "" {
				postID = vp
			} else if vi, _ := sv["videoId"].(string); vi != "" {
				postID = vi
			}
			if prog >= 100 && sv["moderated"] != true {
				if u, _ := sv["videoUrl"].(string); u != "" {
					finalURL, _, _ = ResolveDownloadURL(u)
				} else if aid, _ := sv["assetId"].(string); aid != "" && userID != "" {
					finalURL = ResolveAssetReference(userID, aid, "")
				}
			}
		}
	}
	if finalURL == "" {
		return "", "", errors.New("grok video generation returned no video URL")
	}
	return finalURL, postID, nil
}

// PollVideo returns the current state of an async Grok video task.
func PollVideo(_ context.Context, a *auth.RequestAuth, _ any, taskID string) (mediacompat.VideoTask, error) {
	job, ok := defaultMediaStore.getVideoJob(a.CallerID, taskID)
	if !ok {
		return mediacompat.VideoTask{}, ErrGrokJobNotFound
	}
	return job.task, nil
}

// FetchVideoContent returns downloaded MP4 bytes for a completed Grok video job.
func FetchVideoContent(_ context.Context, a *auth.RequestAuth, _ any, taskID string) ([]byte, string, error) {
	job, ok := defaultMediaStore.getVideoJob(a.CallerID, taskID)
	if !ok {
		return nil, "", ErrGrokJobNotFound
	}
	if len(job.videoBytes) == 0 {
		return nil, "", ErrGrokConflict
	}
	return job.videoBytes, job.contentType, nil
}

// ListVideos returns all Grok video tasks belonging to the caller.
func ListVideos(_ context.Context, a *auth.RequestAuth, _ any) ([]mediacompat.VideoTask, error) {
	return defaultMediaStore.listVideoTasks(a.CallerID), nil
}
