package grok

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"ds2api/internal/promptcompat"
)

var (
	grokRenderRe = regexp.MustCompile(`(?s)<grok:render\s+card_id="([^"]+)"\s+card_type="([^"]+)"\s+type="([^"]+)"[^>]*>.*?</grok:render>`)
	sourcesStrip = regexp.MustCompile(`(?s)(?:^|\r?\n\r?\n)## Sources\r?\n\[grok2api-sources\]: #\r?\n.*$`)
	camelToSnake = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// FrameEvent represents one normalized event decoded from a grok.com SSE payload.
type FrameEvent struct {
	Kind    string // "thinking" | "text" | "image" | "image_progress" | "soft_stop"
	Content string
	ImageID string
}

// SearchSource holds one web or X search citation collected from Grok frames.
type SearchSource struct {
	URL   string
	Title string
	Type  string
}

// BuildChatPayload builds the request body for POST /rest/app-chat/conversations/new.
func BuildChatPayload(message string, mode ModeID, fileAttachments []string, temporary bool) map[string]any {
	if fileAttachments == nil {
		fileAttachments = []string{}
	}
	return map[string]any{
		"collectionIds": []any{},
		"connectors":    []any{},
		"deviceEnvInfo": map[string]any{
			"darkModeEnabled":  false,
			"devicePixelRatio": 2,
			"screenHeight":     1329,
			"screenWidth":      2056,
			"viewportHeight":   1083,
			"viewportWidth":    2056,
		},
		"disableMemory":               true,
		"disableSearch":               false,
		"disableSelfHarmShortCircuit": false,
		"disableTextFollowUps":        false,
		"enableImageGeneration":       true,
		"enableImageStreaming":        true,
		"enableSideBySide":            true,
		"fileAttachments":             fileAttachments,
		"forceConcise":                false,
		"forceSideBySide":             false,
		"imageAttachments":            []any{},
		"imageGenerationCount":        2,
		"isAsyncChat":                 false,
		"message":                     message,
		"modeId":                      mode.String(),
		"responseMetadata":            map[string]any{},
		"returnImageBytes":            false,
		"returnRawGrokInXaiRequest":   false,
		"searchAllConnectors":         false,
		"sendFinalMetadata":           true,
		"temporary":                   temporary,
		"toolOverrides": map[string]any{
			"gmailSearch":           false,
			"googleCalendarSearch":  false,
			"outlookSearch":         false,
			"outlookCalendarSearch": false,
			"googleDriveSearch":     false,
		},
	}
}

// StripSourcesSection strips previously injected ## Sources blocks from assistant history.
func StripSourcesSection(text string) string {
	if text == "" {
		return ""
	}
	return strings.TrimSpace(sourcesStrip.ReplaceAllString(text, ""))
}

// ExtractChatPromptAndFiles extracts the final prompt text and any inline image/file URLs/data URIs.
func ExtractChatPromptAndFiles(req promptcompat.StandardRequest) (string, []string) {
	var files []string
	seen := map[string]struct{}{}
	addFile := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		files = append(files, v)
	}

	extractFromContent := func(content any) {
		blocks, ok := content.([]any)
		if !ok {
			return
		}
		for _, raw := range blocks {
			b, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch b["type"] {
			case "image_url":
				if iu, ok := b["image_url"].(map[string]any); ok {
					if u, _ := iu["url"].(string); u != "" {
						addFile(u)
					}
				}
			case "input_image":
				if u, _ := b["image_url"].(string); u != "" {
					addFile(u)
				}
			case "input_audio", "file":
				if inner, ok := b[fmt.Sprint(b["type"])].(map[string]any); ok {
					if data, _ := inner["data"].(string); data != "" {
						addFile(data)
					} else if data, _ := inner["file_data"].(string); data != "" {
						addFile(data)
					}
				}
			}
		}
	}

	for _, rawMsg := range req.Messages {
		if m, ok := rawMsg.(map[string]any); ok {
			extractFromContent(m["content"])
		}
	}

	prompt := strings.TrimSpace(req.FinalPrompt)
	if prompt == "" {
		prompt = strings.TrimSpace(req.PromptTokenText)
	}
	return StripSourcesSection(prompt), files
}

// ClassifySSELine classifies a raw SSE line from grok.com into eventType ("data"|"done"|"skip") and payload.
func ClassifySSELine(line string) (string, string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "skip", ""
	}
	if strings.HasPrefix(trimmed, "data:") {
		data := strings.TrimSpace(trimmed[5:])
		if data == "[DONE]" {
			return "done", ""
		}
		return "data", data
	}
	if strings.HasPrefix(trimmed, "event:") {
		return "skip", ""
	}
	if strings.HasPrefix(trimmed, "{") {
		return "data", trimmed
	}
	return "skip", ""
}

// StreamAdapter converts stateful grok.com app-chat SSE frames into FrameEvents.
type StreamAdapter struct {
	cardCache      map[string]map[string]any
	citationOrder  []string
	citationMap    map[string]int
	lastCitation   int
	emittedKeys    map[string]struct{}
	lastRollout    string
	contentStarted bool
	sources        []SearchSource
	sourcesSeen    map[string]struct{}
	ImageURLs      []string
	ShowSources    bool
}

// NewStreamAdapter creates a new per-request grok.com SSE parser.
func NewStreamAdapter(showSources bool) *StreamAdapter {
	return &StreamAdapter{
		cardCache:    make(map[string]map[string]any),
		citationMap:  make(map[string]int),
		emittedKeys:  make(map[string]struct{}),
		lastCitation: -1,
		sourcesSeen:  make(map[string]struct{}),
		ShowSources:  showSources,
	}
}

// ReferencesSuffix returns the markdown Sources block if ShowSources is enabled and sources were collected.
func (a *StreamAdapter) ReferencesSuffix() string {
	if !a.ShowSources || len(a.sources) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## Sources\n[grok2api-sources]: #\n")
	for _, src := range a.sources {
		title := src.Title
		if title == "" {
			title = src.URL
		}
		title = strings.ReplaceAll(title, `\`, `\\`)
		title = strings.ReplaceAll(title, `[`, `\[`)
		title = strings.ReplaceAll(title, `]`, `\]`)
		b.WriteString("- [")
		b.WriteString(title)
		b.WriteString("](")
		b.WriteString(src.URL)
		b.WriteString(")\n")
	}
	return b.String()
}

// Feed parses one JSON data payload and emits zero or more FrameEvents (or an UpstreamError).
func (a *StreamAdapter) Feed(data string) ([]FrameEvent, error) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(data), &obj); err != nil {
		return nil, nil
	}
	if errObj, ok := obj["error"].(map[string]any); ok {
		return nil, parseStreamError(errObj, data)
	}
	result, _ := obj["result"].(map[string]any)
	if result == nil {
		return nil, nil
	}
	resp, _ := result["response"].(map[string]any)
	if resp == nil {
		return nil, nil
	}

	var events []FrameEvent
	if cardRaw, ok := resp["cardAttachment"].(map[string]any); ok {
		events = append(events, a.handleCard(cardRaw)...)
	}
	a.collectSources(resp)

	tag, _ := resp["messageTag"].(string)
	rollout, _ := resp["rolloutId"].(string)

	if tag == "tool_usage_card" {
		if a.contentStarted {
			return events, nil
		}
		if line := formatToolCard(resp, rollout); line != "" {
			if rollout != "" {
				a.lastRollout = rollout
			}
			a.appendThinking(&events, line, rollout)
		}
		return events, nil
	}
	if tag == "raw_function_result" {
		return events, nil
	}
	if _, hasToolID := resp["toolUsageCardId"]; hasToolID && resp["webSearchResults"] == nil && resp["codeExecutionResult"] == nil {
		return events, nil
	}

	tokenVal, hasToken := resp["token"]
	isThinking, _ := resp["isThinking"].(bool)

	if hasToken && tokenVal != nil && isThinking {
		if a.contentStarted {
			return events, nil
		}
		raw := fmt.Sprint(tokenVal)
		raw = strings.TrimPrefix(raw, "- ")
		if raw == "" {
			return events, nil
		}
		if rollout != "" && rollout != a.lastRollout {
			a.lastRollout = rollout
			events = append(events, FrameEvent{Kind: "thinking", Content: "\n[" + rollout + "]\n"})
		}
		a.appendThinking(&events, raw, rollout)
		return events, nil
	}

	if hasToken && tokenVal != nil && !isThinking && tag == "final" {
		a.contentStarted = true
		cleaned := a.cleanToken(fmt.Sprint(tokenVal))
		if cleaned != "" {
			events = append(events, FrameEvent{Kind: "text", Content: cleaned})
		}
		return events, nil
	}

	if softStop, _ := resp["isSoftStop"].(bool); softStop {
		events = append(events, FrameEvent{Kind: "soft_stop"})
		return events, nil
	}
	if resp["finalMetadata"] != nil {
		events = append(events, FrameEvent{Kind: "soft_stop"})
		return events, nil
	}
	return events, nil
}

func (a *StreamAdapter) handleCard(cardRaw map[string]any) []FrameEvent {
	rawJSON, _ := cardRaw["jsonData"].(string)
	if rawJSON == "" {
		return nil
	}
	var jd map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &jd); err != nil {
		return nil
	}
	if id, _ := jd["id"].(string); id != "" {
		a.cardCache[id] = jd
	}
	chunk, _ := jd["image_chunk"].(map[string]any)
	if chunk == nil {
		return nil
	}
	var events []FrameEvent
	imgUUID, _ := chunk["imageUuid"].(string)
	if prog, ok := chunk["progress"].(float64); ok {
		events = append(events, FrameEvent{Kind: "image_progress", Content: fmt.Sprintf("%d", int(prog)), ImageID: imgUUID})
		if int(prog) >= 100 {
			if moderated, _ := chunk["moderated"].(bool); !moderated {
				if imgPath, _ := chunk["imageUrl"].(string); imgPath != "" {
					fullURL := AssetsCDN + "/" + strings.TrimLeft(imgPath, "/")
					a.ImageURLs = append(a.ImageURLs, fullURL)
					events = append(events, FrameEvent{Kind: "image", Content: fullURL, ImageID: imgUUID})
				}
			}
		}
	}
	return events
}

func (a *StreamAdapter) collectSources(resp map[string]any) {
	if wsr, ok := resp["webSearchResults"].(map[string]any); ok {
		if results, ok := wsr["results"].([]any); ok {
			for _, raw := range results {
				item, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				u, _ := item["url"].(string)
				if u == "" {
					continue
				}
				if _, seen := a.sourcesSeen[u]; seen {
					continue
				}
				a.sourcesSeen[u] = struct{}{}
				title, _ := item["title"].(string)
				a.sources = append(a.sources, SearchSource{URL: u, Title: title, Type: "web"})
			}
		}
	}
	if xsr, ok := resp["xSearchResults"].(map[string]any); ok {
		if results, ok := xsr["results"].([]any); ok {
			for _, raw := range results {
				item, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				postID, _ := item["postId"].(string)
				username, _ := item["username"].(string)
				if postID == "" || username == "" {
					continue
				}
				u := fmt.Sprintf("https://x.com/%s/status/%s", username, postID)
				if _, seen := a.sourcesSeen[u]; seen {
					continue
				}
				a.sourcesSeen[u] = struct{}{}
				text, _ := item["text"].(string)
				text = strings.Join(strings.Fields(text), " ")
				title := "𝕏/@" + username
				if text != "" {
					if len([]rune(text)) > 50 {
						text = string([]rune(text)[:50]) + "..."
					}
					title = "𝕏/@" + username + ": " + text
				}
				a.sources = append(a.sources, SearchSource{URL: u, Title: title, Type: "x_post"})
			}
		}
	}
}

func (a *StreamAdapter) cleanToken(token string) string {
	if !strings.Contains(token, "<grok:render") {
		return token
	}
	cleaned := grokRenderRe.ReplaceAllStringFunc(token, func(match string) string {
		groups := grokRenderRe.FindStringSubmatch(match)
		if len(groups) < 4 {
			return ""
		}
		cardID, renderType := groups[1], groups[3]
		card, ok := a.cardCache[cardID]
		if !ok {
			return ""
		}
		switch renderType {
		case "render_searched_image":
			img, _ := card["image"].(map[string]any)
			title, _ := img["title"].(string)
			if title == "" {
				title = "image"
			}
			thumb, _ := img["thumbnail"].(string)
			if thumb == "" {
				thumb, _ = img["original"].(string)
			}
			link, _ := img["link"].(string)
			if link != "" {
				return fmt.Sprintf("[![%s](%s)](%s)", title, thumb, link)
			}
			return fmt.Sprintf("![%s](%s)", title, thumb)
		case "render_generated_image":
			return ""
		case "render_inline_citation":
			u, _ := card["url"].(string)
			if u == "" {
				return ""
			}
			idx, exists := a.citationMap[u]
			if !exists {
				a.citationOrder = append(a.citationOrder, u)
				idx = len(a.citationOrder)
				a.citationMap[u] = idx
			}
			if idx == a.lastCitation {
				return ""
			}
			a.lastCitation = idx
			return fmt.Sprintf(" [[%d]](%s)", idx, u)
		default:
			return ""
		}
	})
	if strings.HasPrefix(cleaned, "\n") && strings.Contains(cleaned, "[[") {
		cleaned = strings.TrimLeft(cleaned, "\n")
	}
	return cleaned
}

func (a *StreamAdapter) appendThinking(events *[]FrameEvent, text, rollout string) {
	if text == "" {
		return
	}
	key := rollout + ":" + text
	if _, ok := a.emittedKeys[key]; ok {
		return
	}
	a.emittedKeys[key] = struct{}{}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	*events = append(*events, FrameEvent{Kind: "thinking", Content: text})
}

func formatToolCard(resp map[string]any, rollout string) string {
	card, _ := resp["toolUsageCard"].(map[string]any)
	if card == nil {
		return ""
	}
	for k, v := range card {
		if k == "toolUsageCardId" {
			continue
		}
		inner, ok := v.(map[string]any)
		if !ok {
			continue
		}
		toolName := strings.ToLower(camelToSnake.ReplaceAllString(k, "${1}_${2}"))
		args, _ := inner["args"].(map[string]any)
		emoji := "🔧"
		var argKeys []string
		switch toolName {
		case "web_search":
			emoji, argKeys = "🔍", []string{"query", "q"}
		case "x_search", "x_keyword_search", "x_semantic_search":
			emoji, argKeys = "🔍", []string{"query"}
		case "browse_page":
			emoji, argKeys = "🌐", []string{"url"}
		case "search_images", "image_search":
			emoji, argKeys = "🖼️", []string{"image_description", "imageDescription"}
		case "chatroom_send":
			emoji, argKeys = "📋", []string{"message"}
		case "code_execution":
			emoji = "💻"
		}
		displayArg := ""
		for _, ak := range argKeys {
			if val, ok := args[ak]; ok && val != nil {
				if s := strings.TrimSpace(fmt.Sprint(val)); s != "" {
					displayArg = s
					break
				}
			}
		}
		prefix := ""
		if rollout != "" {
			prefix = "[" + rollout + "] "
		}
		if displayArg != "" {
			return fmt.Sprintf("%s%s %s: %s", prefix, emoji, toolName, displayArg)
		}
		return fmt.Sprintf("%s%s %s", prefix, emoji, toolName)
	}
	return ""
}

func parseStreamError(errObj map[string]any, raw string) error {
	msg, _ := errObj["message"].(string)
	if msg == "" {
		msg, _ = errObj["error"].(string)
	}
	if msg == "" {
		msg = "upstream stream error"
	}
	status := http.StatusBadGateway
	code, _ := errObj["code"].(float64)
	low := strings.ToLower(msg)
	if int(code) == 8 || strings.Contains(low, "too many requests") || strings.Contains(low, "rate limit") {
		status = http.StatusTooManyRequests
	}
	if len(raw) > 400 {
		raw = raw[:400]
	}
	return &UpstreamError{
		Status:  status,
		Message: "grok upstream stream error: " + msg,
		Body:    raw,
	}
}
