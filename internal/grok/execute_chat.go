package grok

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"ds2api/internal/assistantturn"
	"ds2api/internal/config"
	"ds2api/internal/httpapi/openai/shared"
	"ds2api/internal/mediacompat"
	"ds2api/internal/promptcompat"
	"ds2api/internal/util"
)

func resolveRequestedModel(req promptcompat.StandardRequest) string {
	m := strings.TrimSpace(req.ResolvedModel)
	if m == "" {
		m = strings.TrimSpace(req.RequestedModel)
	}
	if m == "" {
		m = "grok-4.20-fast"
	}
	return CleanModelName(m)
}

// ExecuteTurn runs a non-streaming Grok chat, console, or media-in-chat turn.
func ExecuteTurn(ctx context.Context, client *Client, req promptcompat.StandardRequest) (assistantturn.Turn, error) {
	return StreamChat(ctx, client, req, nil)
}

// StreamChat runs one Grok chat, console, or media-in-chat turn and streams deltas via onDelta.
func StreamChat(ctx context.Context, client *Client, req promptcompat.StandardRequest, onDelta func(text, thinking string) error) (assistantturn.Turn, error) {
	if client == nil {
		return assistantturn.Turn{}, fmt.Errorf("grok client is nil")
	}
	spec := ResolveSpec(resolveRequestedModel(req))
	if spec.Capability == CapImage || spec.Capability == CapImageEdit {
		return executeImageInChat(ctx, client, req, spec, onDelta)
	}
	if spec.Capability == CapVideo {
		return executeVideoInChat(ctx, client, req, spec, onDelta)
	}

	emitted := false
	callback := func(text, thinking string) error {
		if (text == "" && thinking == "") || onDelta == nil {
			return nil
		}
		emitted = true
		return onDelta(text, thinking)
	}

	for attempt := 0; ; attempt++ {
		var (
			turn assistantturn.Turn
			err  error
		)
		if spec.Capability == CapConsoleChat {
			turn, err = streamConsoleOnce(ctx, client, req, spec, callback)
		} else {
			turn, err = streamWebChatOnce(ctx, client, req, spec, callback)
		}
		if emitted || err == nil {
			return turn, err
		}
		if !shared.EmptyOutputRetryEnabled() || !assistantturn.ShouldRetryEmptyOutput(turn, attempt, shared.EmptyOutputRetryMaxAttempts()) {
			return turn, err
		}
		prompt := strings.TrimSpace(req.FinalPrompt)
		if prompt == "" {
			prompt = req.PromptTokenText
		}
		req.FinalPrompt = shared.AppendEmptyOutputRetrySuffix(prompt)
	}
}

func streamWebChatOnce(ctx context.Context, client *Client, req promptcompat.StandardRequest, spec ModelSpec, onDelta func(string, string) error) (assistantturn.Turn, error) {
	prompt, files := ExtractChatPromptAndFiles(req)
	if prompt == "" {
		return assistantturn.Turn{}, &UpstreamError{Status: 400, Code: "invalid_request_error", Message: "empty message after extraction"}
	}

	attachments := make([]string, 0, len(files))
	for _, f := range files {
		fid, _, err := UploadFromInput(ctx, client, f)
		if err != nil {
			return assistantturn.Turn{}, err
		}
		if fid != "" {
			attachments = append(attachments, fid)
		}
	}

	opts := client.Options()
	payload := BuildChatPayload(prompt, spec.Mode, attachments, opts.Temporary)
	resp, err := client.DoPostStream(ctx, ChatEndpoint, BaseURL, BaseURL+"/", payload, false)
	if err != nil {
		return assistantturn.Turn{}, err
	}
	defer func() {
		if closeErr := resp.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close chat stream", "error", closeErr)
		}
	}()

	return consumeWebChatStream(resp, req, prompt, opts.ShowSearchSources, onDelta)
}

func consumeWebChatStream(r io.Reader, req promptcompat.StandardRequest, prompt string, showSearchSources bool, onDelta func(string, string) error) (assistantturn.Turn, error) {
	adapter := NewStreamAdapter(showSearchSources)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)

	var textBuf, thinkBuf strings.Builder
	buffered := len(req.ToolNames) > 0
	emit := func(txt, think string) error {
		if buffered || onDelta == nil {
			return nil
		}
		if !req.Thinking {
			think = ""
		}
		return onDelta(txt, think)
	}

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
			return assistantturn.Turn{}, feedErr
		}
		for _, ev := range events {
			switch ev.Kind {
			case "thinking":
				thinkBuf.WriteString(ev.Content)
				if err := emit("", ev.Content); err != nil {
					return assistantturn.Turn{}, err
				}
			case "text":
				textBuf.WriteString(ev.Content)
				if err := emit(ev.Content, ""); err != nil {
					return assistantturn.Turn{}, err
				}
			case "image":
				md := "\n\n![image](" + ev.Content + ")\n"
				textBuf.WriteString(md)
				if err := emit(md, ""); err != nil {
					return assistantturn.Turn{}, err
				}
			}
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		return assistantturn.Turn{}, &UpstreamError{Status: 502, Code: "stream_read_error", Message: scanErr.Error()}
	}

	if suffix := adapter.ReferencesSuffix(); suffix != "" {
		textBuf.WriteString(suffix)
		if err := emit(suffix, ""); err != nil {
			return assistantturn.Turn{}, err
		}
	}

	rawText := textBuf.String()
	rawThink := thinkBuf.String()
	visibleThink := ""
	if req.Thinking {
		visibleThink = rawThink
	}
	turn := assistantturn.BuildTurnFromStreamSnapshot(assistantturn.StreamSnapshot{
		RawText:           rawText,
		VisibleText:       rawText,
		RawThinking:       rawThink,
		DetectionThinking: rawThink,
		VisibleThinking:   visibleThink,
	}, assistantturn.BuildOptions{
		Model:      req.ResponseModel,
		Prompt:     prompt,
		ToolNames:  req.ToolNames,
		ToolsRaw:   req.ToolsRaw,
		ToolChoice: req.ToolChoice,
	})
	return finalizeStreamTurn(turn, req, buffered, onDelta)
}

func streamConsoleOnce(ctx context.Context, client *Client, req promptcompat.StandardRequest, spec ModelSpec, onDelta func(string, string) error) (assistantturn.Turn, error) {
	prompt := strings.TrimSpace(req.FinalPrompt)
	if prompt == "" {
		prompt = strings.TrimSpace(req.PromptTokenText)
	}
	if prompt == "" {
		return assistantturn.Turn{}, &UpstreamError{Status: 400, Code: "invalid_request_error", Message: "empty message after extraction"}
	}

	payload := BuildConsolePayload(req, spec, true)
	resp, err := client.DoPostStream(ctx, ConsoleResponsesEndpoint, ConsoleBaseURL, ConsoleBaseURL+"/", payload, true)
	if err != nil {
		return assistantturn.Turn{}, err
	}
	defer func() {
		if closeErr := resp.Close(); closeErr != nil {
			config.Logger.Warn("[grok] failed to close console stream", "error", closeErr)
		}
	}()

	return consumeConsoleStream(resp, req, prompt, onDelta)
}

func consumeConsoleStream(r io.Reader, req promptcompat.StandardRequest, prompt string, onDelta func(string, string) error) (assistantturn.Turn, error) {
	adapter := &ConsoleStreamAdapter{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)

	var textBuf strings.Builder
	var currentEvent string
	buffered := len(req.ToolNames) > 0

scanLoop:
	for scanner.Scan() {
		kind, val := ClassifyConsoleLine(scanner.Text())
		switch kind {
		case "event":
			currentEvent = val
		case "data":
			delta, feedErr := adapter.Feed(currentEvent, val)
			currentEvent = ""
			if feedErr != nil {
				return assistantturn.Turn{}, feedErr
			}
			if delta != "" {
				textBuf.WriteString(delta)
				if !buffered && onDelta != nil {
					if err := onDelta(delta, ""); err != nil {
						return assistantturn.Turn{}, err
					}
				}
			}
		case "done":
			break scanLoop
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		return assistantturn.Turn{}, &UpstreamError{Status: 502, Code: "stream_read_error", Message: scanErr.Error()}
	}

	rawText := textBuf.String()
	turn := assistantturn.BuildTurnFromStreamSnapshot(assistantturn.StreamSnapshot{
		RawText:     rawText,
		VisibleText: rawText,
	}, assistantturn.BuildOptions{
		Model:      req.ResponseModel,
		Prompt:     prompt,
		ToolNames:  req.ToolNames,
		ToolsRaw:   req.ToolsRaw,
		ToolChoice: req.ToolChoice,
	})
	if adapter.Usage.TotalTokens > 0 {
		turn.Usage = adapter.Usage
	} else {
		inTok := util.EstimateTokens(prompt)
		outTok := util.EstimateTokens(rawText)
		turn.Usage = assistantturn.Usage{InputTokens: inTok, OutputTokens: outTok, TotalTokens: inTok + outTok}
	}
	return finalizeStreamTurn(turn, req, buffered, onDelta)
}

func finalizeStreamTurn(turn assistantturn.Turn, req promptcompat.StandardRequest, buffered bool, onDelta func(string, string) error) (assistantturn.Turn, error) {
	if turn.Text == "" && len(turn.ToolCalls) == 0 && turn.Error != nil {
		return turn, fmt.Errorf("%s: %s", turn.Error.Code, turn.Error.Message)
	}
	if buffered && len(turn.ToolCalls) == 0 && onDelta != nil {
		visibleThinking := ""
		if req.Thinking {
			visibleThinking = turn.Thinking
		}
		if turn.Text != "" || visibleThinking != "" {
			if err := onDelta(turn.Text, visibleThinking); err != nil {
				return turn, err
			}
		}
	}
	return turn, nil
}

func executeImageInChat(ctx context.Context, client *Client, req promptcompat.StandardRequest, spec ModelSpec, onDelta func(string, string) error) (assistantturn.Turn, error) {
	prompt, files := ExtractChatPromptAndFiles(req)
	surface := mediacompat.SurfaceImagesGeneration
	var refs []mediacompat.Reference
	if spec.Capability == CapImageEdit || len(files) > 0 {
		surface = mediacompat.SurfaceImagesEdit
		for idx, f := range files {
			raw, ct, err := resolveReferenceBytes(ctx, client, f)
			if err != nil {
				return assistantturn.Turn{}, err
			}
			refs = append(refs, mediacompat.Reference{
				Filename:    fmt.Sprintf("ref_%d.png", idx+1),
				ContentType: ct,
				Data:        raw,
			})
		}
	}
	imgReq := mediacompat.ImageRequest{
		Surface:        surface,
		RequestedModel: req.RequestedModel,
		ResolvedModel:  spec.Name,
		ResponseModel:  req.ResponseModel,
		Provider:       "grok",
		Prompt:         prompt,
		N:              1,
		Size:           "1024x1024",
		AspectRatio:    "1:1",
		ResponseFormat: mediacompat.ResponseFormatB64JSON,
		References:     refs,
	}
	result, err := client.ExecuteImage(ctx, imgReq)
	if err != nil {
		return assistantturn.Turn{}, err
	}
	var parts []string
	for _, item := range result.Items {
		if item.B64JSON != "" {
			ct := item.ContentType
			if ct == "" {
				ct = "image/jpeg"
			}
			parts = append(parts, fmt.Sprintf("![image](data:%s;base64,%s)", ct, item.B64JSON))
		} else if item.URL != "" {
			parts = append(parts, fmt.Sprintf("![image](%s)", item.URL))
		}
	}
	text := strings.Join(parts, "\n\n")
	if onDelta != nil && text != "" {
		if err := onDelta(text, ""); err != nil {
			return assistantturn.Turn{}, err
		}
	}
	return assistantturn.Turn{Model: req.ResponseModel, Prompt: prompt, Text: text}, nil
}

func executeVideoInChat(ctx context.Context, client *Client, req promptcompat.StandardRequest, spec ModelSpec, onDelta func(string, string) error) (assistantturn.Turn, error) {
	prompt, files := ExtractChatPromptAndFiles(req)
	var refs []mediacompat.Reference
	for idx, f := range files {
		raw, ct, err := resolveReferenceBytes(ctx, client, f)
		if err != nil {
			return assistantturn.Turn{}, err
		}
		refs = append(refs, mediacompat.Reference{
			Filename:    fmt.Sprintf("ref_%d.png", idx+1),
			ContentType: ct,
			Data:        raw,
		})
	}
	vidReq := mediacompat.VideoRequest{
		Surface:         mediacompat.SurfaceVideosCreate,
		RequestedModel:  req.RequestedModel,
		ResolvedModel:   spec.Name,
		ResponseModel:   req.ResponseModel,
		Provider:        "grok",
		Prompt:          prompt,
		DurationSeconds: 6,
		Size:            "720x1280",
		AspectRatio:     "9:16",
		References:      refs,
	}
	videoURL, _, _, err := client.runVideoGeneration(ctx, vidReq, func(progress int) {
		if onDelta != nil && req.Thinking {
			_ = onDelta("", fmt.Sprintf("Video generating %d%%\n", progress))
		}
	})
	if err != nil {
		return assistantturn.Turn{}, err
	}
	text := fmt.Sprintf("<video src=\"%s\" controls=\"controls\"></video>\n\n[Download Video](%s)", videoURL, videoURL)
	if onDelta != nil {
		if err := onDelta(text, ""); err != nil {
			return assistantturn.Turn{}, err
		}
	}
	return assistantturn.Turn{Model: req.ResponseModel, Prompt: prompt, Text: text}, nil
}
