package grok

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"ds2api/internal/auth"
	"ds2api/internal/config"
	"ds2api/internal/mediacompat"
)

var wsImageURLRe = regexp.MustCompile(`(?i)/images/([a-f0-9-]+)\.(png|jpg|jpeg)`)

// ExecuteImage runs synchronous image generation or editing for a Grok model.
func (c *Client) ExecuteImage(ctx context.Context, req mediacompat.ImageRequest) (mediacompat.MediaResult, error) {
	modelName := CleanModelName(req.ResolvedModel)
	if modelName == "" {
		modelName = CleanModelName(req.RequestedModel)
	}
	if modelName == "" {
		modelName = "grok-imagine-image"
	}

	var (
		items []mediacompat.MediaItem
		err   error
	)
	switch {
	case req.IsEdit() || modelName == "grok-imagine-image-edit":
		items, err = c.executeImageEdit(ctx, req)
	case modelName == "grok-imagine-image-lite":
		items, err = c.executeImageLite(ctx, req)
	default:
		enablePro := modelName == "grok-imagine-image-pro"
		items, err = c.executeImageWS(ctx, req, enablePro)
	}
	if err != nil {
		return mediacompat.MediaResult{}, err
	}
	return mediacompat.MediaResult{
		Model:   req.ResponseModel,
		Created: time.Now().Unix(),
		Items:   items,
		Usage:   map[string]any{"images": len(items)},
	}, nil
}

func (c *Client) executeImageLite(ctx context.Context, req mediacompat.ImageRequest) ([]mediacompat.MediaItem, error) {
	n := req.N
	if n <= 0 {
		n = 1
	}
	opts := c.Options()
	var items []mediacompat.MediaItem
	seen := map[string]struct{}{}

	for len(items) < n {
		payload := BuildChatPayload("Generate image: "+req.Prompt, ModeFast, nil, opts.Temporary)
		resp, err := c.DoPostStream(ctx, ChatEndpoint, BaseURL, BaseURL+"/", payload, false)
		if err != nil {
			return nil, err
		}
		adapter := NewStreamAdapter(false)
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
			events, feedErr := adapter.Feed(data)
			if feedErr != nil {
				_ = resp.Close()
				return nil, feedErr
			}
			for _, ev := range events {
				if ev.Kind == "image" && ev.Content != "" {
					if _, ok := seen[ev.Content]; !ok {
						seen[ev.Content] = struct{}{}
						item, err := c.buildMediaItemFromURL(ctx, ev.Content, "", req.ResponseFormat)
						if err == nil {
							items = append(items, item)
						}
					}
				}
			}
		}
		if closeErr := resp.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close lite image stream", "error", closeErr)
		}
		if len(items) == 0 {
			return nil, errors.New("grok-imagine-image-lite returned no images")
		}
		if len(items) >= n {
			break
		}
	}
	return items[:n], nil
}

func resolveAspectRatioFromSize(aspectRatio, size, defaultRatio string) string {
	if strings.TrimSpace(aspectRatio) != "" {
		return strings.TrimSpace(aspectRatio)
	}
	switch strings.ToLower(strings.TrimSpace(size)) {
	case "1280x720", "16:9":
		return "16:9"
	case "720x1280", "9:16":
		return "9:16"
	case "1792x1024", "3:2":
		return "3:2"
	case "1024x1792", "2:3":
		return "2:3"
	case "1024x1024", "1:1":
		return "1:1"
	default:
		return defaultRatio
	}
}

func (c *Client) executeImageWS(ctx context.Context, req mediacompat.ImageRequest, enablePro bool) ([]mediacompat.MediaItem, error) {
	n := req.N
	if n <= 0 {
		n = 1
	}
	aspectRatio := resolveAspectRatioFromSize(req.AspectRatio, req.Size, "2:3")
	enableNSFW := c.Options().EnableNSFW

	conn, resp, err := c.DialWS(ctx, WSImagineEndpoint)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("grok imagine websocket dial failed: %w", err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close imagine websocket", "error", closeErr)
		}
	}()

	resetMsg := map[string]any{
		"type":      "conversation.item.create",
		"timestamp": time.Now().UnixMilli(),
		"item":      map[string]any{"type": "message", "content": []any{map[string]any{"type": "reset"}}},
	}
	reqMsg := map[string]any{
		"type":      "conversation.item.create",
		"timestamp": time.Now().UnixMilli(),
		"item": map[string]any{
			"type": "message",
			"content": []any{map[string]any{
				"requestId": uuid.NewString(),
				"text":      req.Prompt,
				"type":      "input_text",
				"properties": map[string]any{
					"section_count":       0,
					"is_kids_mode":        false,
					"enable_nsfw":         enableNSFW,
					"skip_upsampler":      false,
					"enable_side_by_side": true,
					"is_initial":          false,
					"aspect_ratio":        aspectRatio,
					"enable_pro":          enablePro,
				},
			}},
		},
	}
	if err := conn.WriteJSON(resetMsg); err != nil {
		return nil, err
	}
	if err := conn.WriteJSON(reqMsg); err != nil {
		return nil, err
	}

	type slot struct {
		imageID string
		width   int
		height  int
		blobB64 string
		url     string
		done    bool
	}
	slots := map[string]*slot{}
	var items []mediacompat.MediaItem

	deadline := time.Now().Add(90 * time.Second)
	for len(items) < n && time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		_, raw, err := conn.ReadMessage()
		if err != nil {
			if len(items) > 0 {
				break
			}
			return nil, fmt.Errorf("grok imagine websocket read failed: %w", err)
		}
		var msg map[string]any
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		switch msg["type"] {
		case "error":
			errMsg, _ := msg["err_msg"].(string)
			if errMsg == "" {
				errMsg = "websocket generation error"
			}
			return nil, &UpstreamError{Status: 502, Message: "grok imagine error: " + errMsg}
		case "image":
			rawURL, _ := msg["url"].(string)
			blob, _ := msg["blob"].(string)
			iid := uuid.NewString()
			if m := wsImageURLRe.FindStringSubmatch(rawURL); len(m) >= 2 {
				iid = m[1]
			}
			if s, ok := slots[iid]; ok && !s.done {
				s.blobB64 = blob
				s.url = rawURL
			}
		case "json":
			status, _ := msg["current_status"].(string)
			iid, _ := msg["image_id"].(string)
			if iid == "" {
				iid, _ = msg["job_id"].(string)
			}
			if iid == "" {
				continue
			}
			if status == "start_stage" {
				slots[iid] = &slot{
					imageID: iid,
					width:   toInt(msg["width"]),
					height:  toInt(msg["height"]),
				}
			} else if status == "completed" {
				s, ok := slots[iid]
				if !ok || s.done {
					continue
				}
				s.done = true
				if mod, _ := msg["moderated"].(bool); mod {
					continue
				}
				item, err := c.buildMediaItemFromURL(ctx, s.url, s.blobB64, req.ResponseFormat)
				if err == nil {
					item.Width = s.width
					item.Height = s.height
					items = append(items, item)
				}
			}
		}
	}
	if len(items) == 0 {
		return nil, errors.New("grok imagine websocket returned no images")
	}
	if len(items) > n {
		items = items[:n]
	}
	return items, nil
}

func (c *Client) executeImageEdit(ctx context.Context, req mediacompat.ImageRequest) ([]mediacompat.MediaItem, error) {
	if len(req.References) == 0 {
		return nil, errors.New("image edit requires at least one reference image")
	}
	userID := c.Creds().UserID
	var refURLs []string
	for _, ref := range req.References {
		fid, furi, err := UploadBytes(ctx, c, ref.Filename, ref.ContentType, ref.Data)
		if err != nil {
			return nil, err
		}
		if resolved := ResolveAssetReference(userID, fid, furi); resolved != "" {
			refURLs = append(refURLs, resolved)
		}
	}
	if len(refURLs) == 0 {
		return nil, errors.New("failed to resolve uploaded image reference URLs")
	}
	parentPostID, err := CreateMediaPost(ctx, c, "MEDIA_POST_TYPE_IMAGE", refURLs[0], "", BaseURL+"/imagine")
	if err != nil {
		return nil, err
	}

	opts := c.Options()
	payload := map[string]any{
		"temporary":                 opts.Temporary,
		"modelName":                 "imagine-image-edit",
		"message":                   req.Prompt,
		"enableImageGeneration":     true,
		"returnImageBytes":          false,
		"returnRawGrokInXaiRequest": false,
		"enableImageStreaming":      true,
		"imageGenerationCount":      2,
		"forceConcise":              false,
		"enableSideBySide":          true,
		"sendFinalMetadata":         true,
		"isReasoning":               false,
		"disableTextFollowUps":      true,
		"disableMemory":             true,
		"forceSideBySide":           false,
		"responseMetadata": map[string]any{
			"modelConfigOverride": map[string]any{
				"modelMap": map[string]any{
					"imageEditModel": "imagine",
					"imageEditModelConfig": map[string]any{
						"imageReferences": refURLs,
						"parentPostId":    parentPostID,
					},
				},
			},
		},
	}

	resp, err := c.DoPostStream(ctx, ChatEndpoint, BaseURL, BaseURL+"/", payload, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := resp.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close image edit stream", "error", closeErr)
		}
	}()

	var finalURLs []string
	seen := map[string]struct{}{}
	addURL := func(raw string) {
		if raw == "" {
			return
		}
		full, _, _ := ResolveDownloadURL(raw)
		if _, ok := seen[full]; !ok {
			seen[full] = struct{}{}
			finalURLs = append(finalURLs, full)
		}
	}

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
			return nil, parseStreamError(errObj, data)
		}
		result, _ := obj["result"].(map[string]any)
		rResp, _ := result["response"].(map[string]any)
		if rResp == nil {
			continue
		}
		if sg, ok := rResp["streamingImageGenerationResponse"].(map[string]any); ok {
			if toInt(sg["progress"]) >= 100 && sg["moderated"] != true {
				if aid, _ := sg["assetId"].(string); aid != "" && userID != "" {
					addURL(ResolveAssetReference(userID, aid, ""))
				} else if u, _ := sg["imageUrl"].(string); u != "" {
					addURL(u)
				}
			}
		}
		if mr, ok := rResp["modelResponse"].(map[string]any); ok {
			if urls, ok := mr["generatedImageUrls"].([]any); ok {
				for _, u := range urls {
					if s, ok := u.(string); ok {
						addURL(s)
					}
				}
			}
		}
	}

	if len(finalURLs) == 0 {
		return nil, errors.New("grok image edit returned no images")
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	if len(finalURLs) > n {
		finalURLs = finalURLs[:n]
	}
	items := make([]mediacompat.MediaItem, 0, len(finalURLs))
	for _, u := range finalURLs {
		item, err := c.buildMediaItemFromURL(ctx, u, "", req.ResponseFormat)
		if err == nil {
			items = append(items, item)
		}
	}
	if len(items) == 0 {
		return nil, errors.New("failed to download edited images")
	}
	return items, nil
}

func (c *Client) buildMediaItemFromURL(ctx context.Context, rawURL, blobB64, responseFormat string) (mediacompat.MediaItem, error) {
	ct := InferContentType(rawURL)
	if ct == "" {
		ct = "image/jpeg"
	}
	var raw []byte
	if blobB64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(blobB64)
		if err == nil {
			raw = decoded
		}
	}
	if len(raw) == 0 && rawURL != "" {
		full, origin, referer := ResolveDownloadURL(rawURL)
		downloaded, dlCT, err := c.DoGetBytes(ctx, full, origin, referer)
		if err != nil {
			return mediacompat.MediaItem{}, err
		}
		raw = downloaded
		if dlCT != "" {
			ct = dlCT
		}
	}
	if len(raw) == 0 {
		return mediacompat.MediaItem{}, errors.New("empty image payload")
	}
	if responseFormat == mediacompat.ResponseFormatB64JSON {
		return mediacompat.MediaItem{
			B64JSON:     base64.StdEncoding.EncodeToString(raw),
			ContentType: ct,
		}, nil
	}
	mediaID := defaultMediaStore.saveBlob(raw, ct)
	return mediacompat.MediaItem{
		MediaID:     mediaID,
		ContentType: ct,
	}, nil
}

// ExecuteImageTask submits an asynchronous Grok image job and returns immediately.
func ExecuteImageTask(ctx context.Context, a *auth.RequestAuth, store any, req mediacompat.ImageRequest) (mediacompat.ImageTask, error) {
	taskID := newPrefixedID("grok_img_")
	now := float64(time.Now().Unix())
	task := mediacompat.ImageTask{
		ID:        taskID,
		Status:    "queued",
		Stage:     "queued",
		Model:     req.ResponseModel,
		Progress:  5,
		CreatedAt: now,
		UpdatedAt: now,
	}
	defaultMediaStore.putImageTask(req.CallerID, task)

	acc := a.Account
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()

		client, err := DefaultRuntime().GetClient(bgCtx, acc, store)
		if err != nil {
			task.Status = "failed"
			task.Error = err.Error()
			task.ErrorCode = "upstream_error"
			task.UpdatedAt = float64(time.Now().Unix())
			defaultMediaStore.putImageTask(req.CallerID, task)
			return
		}
		task.Status = "processing"
		task.Stage = "generating"
		task.Progress = 25
		task.UpdatedAt = float64(time.Now().Unix())
		defaultMediaStore.putImageTask(req.CallerID, task)

		res, err := client.ExecuteImage(bgCtx, req)
		if err != nil {
			task.Status = "failed"
			task.Error = err.Error()
			_, task.ErrorCode = MediaErrorDetail(err)
			task.UpdatedAt = float64(time.Now().Unix())
			defaultMediaStore.putImageTask(req.CallerID, task)
			return
		}
		task.Status = "completed"
		task.Stage = "completed"
		task.Progress = 100
		task.Items = res.Items
		task.Usage = res.Usage
		task.UpdatedAt = float64(time.Now().Unix())
		defaultMediaStore.putImageTask(req.CallerID, task)
	}()
	return task, nil
}

// PollImageTask returns the status of a Grok async image task.
func PollImageTask(_ context.Context, a *auth.RequestAuth, _ any, taskID string) (mediacompat.ImageTask, error) {
	task, ok := defaultMediaStore.getImageTask(a.CallerID, taskID)
	if !ok {
		return mediacompat.ImageTask{}, ErrGrokJobNotFound
	}
	return task, nil
}

// ListImageTasks returns all Grok image tasks belonging to the calling key.
func ListImageTasks(_ context.Context, a *auth.RequestAuth, _ any) ([]mediacompat.ImageTask, error) {
	return defaultMediaStore.listImageTasks(a.CallerID), nil
}

// FetchMediaBytes retrieves cached Grok image bytes by media ID.
func FetchMediaBytes(_ context.Context, _ *auth.RequestAuth, _ any, mediaID string) ([]byte, string, error) {
	data, ct, ok := defaultMediaStore.getBlob(mediaID)
	if !ok {
		return nil, "", ErrGrokJobNotFound
	}
	return data, ct, nil
}

func resolveReferenceBytes(ctx context.Context, client *Client, input string) ([]byte, string, error) {
	trimmed := strings.TrimSpace(input)
	if strings.HasPrefix(trimmed, "data:") {
		_, b64, ct, err := ParseDataURI(trimmed)
		if err != nil {
			return nil, "", err
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		return raw, ct, err
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, "", errors.New("reference must be an HTTP(S) URL or data URI")
	}
	return client.DoGetBytes(ctx, trimmed, u.Scheme+"://"+u.Host, u.Scheme+"://"+u.Host+"/")
}
