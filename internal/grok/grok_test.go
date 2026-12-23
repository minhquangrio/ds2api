package grok

import (
	"strings"
	"testing"

	"ds2api/internal/promptcompat"
)

func TestParseSSOTokenAndCookieBuilder(t *testing.T) {
	bare := ParseSSOToken("my-sso-token")
	if bare.SSOToken != "my-sso-token" {
		t.Fatalf("unexpected bare sso token: %+v", bare)
	}
	cookie := BuildSSOCookie(bare, "global-cf")
	if !strings.Contains(cookie, "sso=my-sso-token; sso-rw=my-sso-token") || !strings.Contains(cookie, "cf_clearance=global-cf") {
		t.Fatalf("unexpected built cookie: %q", cookie)
	}

	full := ParseSSOToken("sso=tok1; sso-rw=tok1; cf_clearance=localcf; x-userid=uid42")
	if full.SSOToken != "tok1" || full.CFClearance != "localcf" || full.UserID != "uid42" {
		t.Fatalf("unexpected parsed full cookie: %+v", full)
	}
	fullCookie := BuildSSOCookie(full, "global-cf")
	if !strings.Contains(fullCookie, "cf_clearance=localcf") {
		t.Fatalf("expected account cf_clearance to take precedence, got %q", fullCookie)
	}

	fromJSON := ParseSSOToken(`{"sso":"json-tok"}`)
	if fromJSON.SSOToken != "json-tok" {
		t.Fatalf("unexpected JSON parsed sso token: %+v", fromJSON)
	}

	cookieEditorJSON := `[
		{"domain": ".grok.com", "name": "sso", "value": "editor-sso\n"},
		{"domain": ".grok.com", "name": "sso-rw", "value": "editor-sso"},
		{"domain": ".grok.com", "name": "cf_clearance", "value": "cf-editor"},
		{"domain": ".grok.com", "name": "x-userid", "value": "uid99"},
		{"domain": ".grok.com", "name": "htjs_sesh", "value": "sess=1"}
	]`
	fromEditor := ParseSSOToken(cookieEditorJSON)
	if fromEditor.SSOToken != "editor-sso" || fromEditor.CFClearance != "cf-editor" || fromEditor.UserID != "uid99" {
		t.Fatalf("unexpected Cookie-Editor JSON parse: %+v", fromEditor)
	}
	editorHeader := BuildSSOCookie(fromEditor, "global-cf")
	if strings.ContainsAny(editorHeader, "\r\n") || !strings.Contains(editorHeader, "sso=editor-sso") || !strings.Contains(editorHeader, "cf_clearance=cf-editor") || !strings.Contains(editorHeader, "htjs_sesh=sess=1") {
		t.Fatalf("unexpected built Cookie-Editor header: %q", editorHeader)
	}
}

func TestStreamAdapterParsesThinkingCitationsAndSources(t *testing.T) {
	adapter := NewStreamAdapter(true)

	// 1. Tool card in thinking phase
	ev1, err := adapter.Feed(`{"result":{"response":{"messageTag":"tool_usage_card","rolloutId":"Agent1","toolUsageCard":{"webSearch":{"args":{"query":"grok 4.3"}}}}}}`)
	if err != nil || len(ev1) != 1 || ev1[0].Kind != "thinking" || !strings.Contains(ev1[0].Content, "web_search: grok 4.3") {
		t.Fatalf("unexpected tool card events: %+v err=%v", ev1, err)
	}

	// 2. Search results & citation card
	_, err = adapter.Feed(`{"result":{"response":{"webSearchResults":{"results":[{"url":"https://x.ai","title":"xAI Official"}]}}}}`)
	if err != nil {
		t.Fatalf("unexpected error feeding search results: %v", err)
	}
	_, err = adapter.Feed(`{"result":{"response":{"cardAttachment":{"jsonData":"{\"id\":\"c1\",\"url\":\"https://x.ai\"}"}}}}`)
	if err != nil {
		t.Fatalf("unexpected error feeding card attachment: %v", err)
	}

	// 3. Final text with inline citation
	ev3, err := adapter.Feed(`{"result":{"response":{"messageTag":"final","isThinking":false,"token":"Hello<grok:render card_id=\"c1\" card_type=\"citation\" type=\"render_inline_citation\"></grok:render> world"}}}`)
	if err != nil || len(ev3) != 1 || ev3[0].Kind != "text" || ev3[0].Content != "Hello [[1]](https://x.ai) world" {
		t.Fatalf("unexpected text events: %+v err=%v", ev3, err)
	}

	suffix := adapter.ReferencesSuffix()
	if !strings.Contains(suffix, "## Sources") || !strings.Contains(suffix, "[grok2api-sources]: #") || !strings.Contains(suffix, "[xAI Official](https://x.ai)") {
		t.Fatalf("unexpected sources suffix: %q", suffix)
	}

	// StripSourcesSection removes injected sources on multi-turn history reuse.
	stripped := StripSourcesSection("Answer text" + suffix)
	if stripped != "Answer text" {
		t.Fatalf("expected stripped text 'Answer text', got %q", stripped)
	}
}

func TestStreamAdapterDetectsRateLimitError(t *testing.T) {
	adapter := NewStreamAdapter(false)
	_, err := adapter.Feed(`{"error":{"code":8,"message":"Too many requests"}}`)
	if err == nil || !IsThrottledError(err) {
		t.Fatalf("expected throttled error, got %v", err)
	}
}

func TestConsoleProtocolPayloadAndAdapter(t *testing.T) {
	spec := ResolveSpec("grok-4.3-high")
	payload := BuildConsolePayload(promptcompat.StandardRequest{
		FinalPrompt: "Explain Go",
		Thinking:    true,
	}, spec, true)

	if payload["model"] != "grok-4.3" {
		t.Fatalf("expected console model grok-4.3, got %v", payload["model"])
	}
	reasoning, _ := payload["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("expected fixed effort high, got %+v", reasoning)
	}

	adapter := &ConsoleStreamAdapter{}
	delta, err := adapter.Feed("response.output_text.delta", `{"delta":"Hi!"}`)
	if err != nil || delta != "Hi!" {
		t.Fatalf("unexpected delta: %q err=%v", delta, err)
	}
	_, err = adapter.Feed("response.completed", `{"response":{"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`)
	if err != nil || !adapter.Done || adapter.Usage.TotalTokens != 15 {
		t.Fatalf("unexpected completed state: done=%v usage=%+v err=%v", adapter.Done, adapter.Usage, err)
	}
}

func TestMediaStoreAndVideoSegments(t *testing.T) {
	id := defaultMediaStore.saveBlob([]byte("imgbytes"), "image/png")
	if !strings.HasPrefix(id, "grok_m_") {
		t.Fatalf("expected grok_m_ prefix, got %q", id)
	}
	data, ct, ok := defaultMediaStore.getBlob(id)
	if !ok || string(data) != "imgbytes" || ct != "image/png" {
		t.Fatalf("unexpected blob read: ok=%v ct=%q", ok, ct)
	}

	segs := videoSegmentLengths(16)
	if len(segs) != 2 || segs[0] != 10 || segs[1] != 6 {
		t.Fatalf("unexpected 16s segments: %v", segs)
	}
}

func TestConsumeStreamsFlushBufferedPlainTextWhenNoToolCalls(t *testing.T) {
	// Web chat SSE with tools enabled, but upstream replies with plain text + thinking.
	webSSE := strings.Join([]string{
		`data: {"result":{"response":{"messageTag":"raw_thinking","isThinking":true,"token":"step 1"}}}`,
		`data: {"result":{"response":{"messageTag":"final","isThinking":false,"token":"hello world"}}}`,
		`data: [DONE]`,
	}, "\n")

	var webText, webThink strings.Builder
	req := promptcompat.StandardRequest{
		ResponseModel: "grok-4.20-auto",
		ToolNames:     []string{"get_weather"},
		ToolChoice:    promptcompat.DefaultToolChoicePolicy(),
		Thinking:      true,
	}
	turn, err := consumeWebChatStream(strings.NewReader(webSSE), req, "hi", false, func(txt, think string) error {
		webText.WriteString(txt)
		webThink.WriteString(think)
		return nil
	})
	if err != nil {
		t.Fatalf("consumeWebChatStream unexpected error: %v", err)
	}
	if turn.Text != "hello world" || webText.String() != "hello world" || strings.TrimSpace(webThink.String()) != "step 1" {
		t.Fatalf("unexpected web buffered flush: turn=%q deltaText=%q deltaThink=%q", turn.Text, webText.String(), webThink.String())
	}

	// Web chat SSE with tools enabled and an actual tool call should NOT leak raw XML via onDelta.
	webToolSSE := strings.Join([]string{
		`data: {"result":{"response":{"messageTag":"final","isThinking":false,"token":"<tool_calls><invoke name=\"get_weather\"><parameter name=\"city\">HN</parameter></invoke></tool_calls>"}}}`,
		`data: [DONE]`,
	}, "\n")
	calledOnTool := false
	toolTurn, err := consumeWebChatStream(strings.NewReader(webToolSSE), req, "hi", false, func(txt, think string) error {
		calledOnTool = true
		return nil
	})
	if err != nil {
		t.Fatalf("consumeWebChatStream tool unexpected error: %v", err)
	}
	if calledOnTool || len(toolTurn.ToolCalls) != 1 || toolTurn.ToolCalls[0].Name != "get_weather" {
		t.Fatalf("unexpected tool handling: called=%v toolCalls=%+v", calledOnTool, toolTurn.ToolCalls)
	}

	// Console SSE with tools enabled, plain text response must flush on completion.
	consoleSSE := strings.Join([]string{
		"event: response.output_text.delta",
		`data: {"delta":"console ok"}`,
		"",
		"event: response.completed",
		`data: {"response":{"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`,
		"data: [DONE]",
	}, "\n")
	var consoleText strings.Builder
	cTurn, err := consumeConsoleStream(strings.NewReader(consoleSSE), req, "hi", func(txt, think string) error {
		consoleText.WriteString(txt)
		return nil
	})
	if err != nil {
		t.Fatalf("consumeConsoleStream unexpected error: %v", err)
	}
	if cTurn.Text != "console ok" || consoleText.String() != "console ok" || cTurn.Usage.TotalTokens != 7 {
		t.Fatalf("unexpected console buffered flush: turn=%q delta=%q usage=%+v", cTurn.Text, consoleText.String(), cTurn.Usage)
	}
}
