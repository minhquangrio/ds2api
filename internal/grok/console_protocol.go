package grok

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"ds2api/internal/assistantturn"
	"ds2api/internal/promptcompat"
)

// BuildConsolePayload constructs the OpenAI Responses API payload for console.x.ai/v1/responses.
func BuildConsolePayload(req promptcompat.StandardRequest, spec ModelSpec, stream bool) map[string]any {
	inputItems := buildConsoleInputItems(req)

	consoleModel := spec.ConsoleModel
	if consoleModel == "" {
		consoleModel = spec.Name
	}
	maxTokens := spec.MaxOutputTokens
	if maxTokens <= 0 {
		maxTokens = 1000000
	}

	temp := 0.7
	topP := 0.95
	if v, ok := req.PassThrough["temperature"].(float64); ok {
		temp = v
	}
	if v, ok := req.PassThrough["top_p"].(float64); ok {
		topP = v
	}

	payload := map[string]any{
		"model":             consoleModel,
		"input":             inputItems,
		"max_output_tokens": maxTokens,
		"temperature":       temp,
		"top_p":             topP,
		"store":             false,
		"include":           []string{"reasoning.encrypted_content"},
		"stream":            stream,
	}

	if spec.WithReasoningField {
		effort := resolveConsoleEffort(req, spec)
		payload["reasoning"] = map[string]any{"effort": effort}
	}

	if spec.WithSearchTools && len(req.ToolNames) == 0 {
		payload["tools"] = []map[string]any{
			{"type": "web_search", "enable_image_understanding": true},
			{"type": "x_search", "enable_video_understanding": true},
		}
		payload["tool_choice"] = "auto"
	}
	return payload
}

func resolveConsoleEffort(req promptcompat.StandardRequest, spec ModelSpec) string {
	if spec.FixedEffort != "" {
		return spec.FixedEffort
	}
	if r, ok := req.PassThrough["reasoning"].(map[string]any); ok {
		if eff, _ := r["effort"].(string); eff != "" {
			return normalizeEffort(eff)
		}
	}
	if eff, _ := req.PassThrough["reasoning_effort"].(string); eff != "" {
		return normalizeEffort(eff)
	}
	if !req.Thinking {
		return "none"
	}
	return "medium"
}

func normalizeEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "none":
		return "none"
	case "minimal", "low":
		return "low"
	case "high":
		return "high"
	case "xhigh":
		return "xhigh"
	default:
		return "medium"
	}
}

func buildConsoleInputItems(req promptcompat.StandardRequest) []map[string]any {
	// If the caller supplied tool definitions, DS2API has already formatted the
	// prompt (including tool prompt + multi-turn tool call transcripts) into FinalPrompt.
	if len(req.ToolNames) > 0 || len(req.PromptMessages) == 0 {
		text := strings.TrimSpace(req.FinalPrompt)
		if text == "" {
			text = strings.TrimSpace(req.PromptTokenText)
		}
		return []map[string]any{
			{
				"role":    "user",
				"content": []map[string]any{{"type": "input_text", "text": text}},
			},
		}
	}

	items := make([]map[string]any, 0, len(req.PromptMessages))
	for _, msg := range req.PromptMessages {
		role, _ := msg["role"].(string)
		apiRole := "user"
		switch strings.ToLower(strings.TrimSpace(role)) {
		case "system", "developer":
			apiRole = "system"
		case "assistant":
			apiRole = "assistant"
		}
		blocks := extractConsoleContentBlocks(msg["content"])
		if len(blocks) > 0 {
			items = append(items, map[string]any{
				"role":    apiRole,
				"content": blocks,
			})
		}
	}
	if len(items) == 0 {
		text := strings.TrimSpace(req.FinalPrompt)
		if text == "" {
			text = strings.TrimSpace(req.PromptTokenText)
		}
		items = append(items, map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "input_text", "text": text}},
		})
	}
	return items
}

func extractConsoleContentBlocks(content any) []map[string]any {
	switch v := content.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return []map[string]any{{"type": "input_text", "text": v}}
	case []any:
		var blocks []map[string]any
		for _, raw := range v {
			b, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch b["type"] {
			case "text", "input_text":
				if t, _ := b["text"].(string); t != "" {
					blocks = append(blocks, map[string]any{"type": "input_text", "text": t})
				}
			case "image_url":
				if iu, ok := b["image_url"].(map[string]any); ok {
					if u, _ := iu["url"].(string); u != "" {
						blocks = append(blocks, map[string]any{"type": "input_image", "image_url": u})
					}
				}
			case "input_image":
				if u, _ := b["image_url"].(string); u != "" {
					blocks = append(blocks, map[string]any{"type": "input_image", "image_url": u})
				}
			default:
				if t, _ := b["text"].(string); t != "" {
					blocks = append(blocks, map[string]any{"type": "input_text", "text": t})
				}
			}
		}
		return blocks
	default:
		s := strings.TrimSpace(fmt.Sprint(v))
		if s == "" || s == "<nil>" {
			return nil
		}
		return []map[string]any{{"type": "input_text", "text": s}}
	}
}

// ClassifyConsoleLine classifies one raw SSE line from console.x.ai.
func ClassifyConsoleLine(line string) (string, string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "skip", ""
	}
	if strings.HasPrefix(trimmed, "event:") {
		return "event", strings.TrimSpace(trimmed[6:])
	}
	if strings.HasPrefix(trimmed, "data:") {
		data := strings.TrimSpace(trimmed[5:])
		if data == "[DONE]" {
			return "done", ""
		}
		return "data", data
	}
	return "skip", ""
}

// ConsoleStreamAdapter parses console.x.ai Responses API SSE events.
type ConsoleStreamAdapter struct {
	Usage assistantturn.Usage
	Done  bool
}

// Feed parses one console.x.ai SSE event and returns any visible text delta.
func (a *ConsoleStreamAdapter) Feed(eventType, data string) (string, error) {
	if a.Done || data == "" {
		return "", nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(data), &obj); err != nil {
		return "", nil
	}
	switch eventType {
	case "response.output_text.delta":
		delta, _ := obj["delta"].(string)
		return delta, nil
	case "response.completed":
		if resp, ok := obj["response"].(map[string]any); ok {
			if usageMap, ok := resp["usage"].(map[string]any); ok {
				a.Usage = parseConsoleUsage(usageMap)
			}
		}
		a.Done = true
	case "error":
		msg, _ := obj["message"].(string)
		if msg == "" {
			msg = data
		}
		return "", &UpstreamError{
			Status:  http.StatusBadGateway,
			Code:    "console_upstream_error",
			Message: "console.x.ai error: " + msg,
			Body:    data,
		}
	}
	return "", nil
}

func parseConsoleUsage(m map[string]any) assistantturn.Usage {
	inTok := toInt(m["input_tokens"])
	outTok := toInt(m["output_tokens"])
	total := toInt(m["total_tokens"])
	var reasonTok int
	if details, ok := m["output_tokens_details"].(map[string]any); ok {
		reasonTok = toInt(details["reasoning_tokens"])
	}
	if total == 0 {
		total = inTok + outTok
	}
	return assistantturn.Usage{
		InputTokens:     inTok,
		OutputTokens:    outTok,
		ReasoningTokens: reasonTok,
		TotalTokens:     total,
	}
}

func toInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	default:
		return 0
	}
}
