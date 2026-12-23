package promptcompat

import "testing"

func TestStandardRequestCompletionPayloadSetsModelTypeFromResolvedModel(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		thinking  bool
		search    bool
		modelType string
	}{
		{name: "default", model: "deepseek-v4-flash", thinking: false, search: false, modelType: "default"},
		{name: "default_nothinking", model: "deepseek-v4-flash-nothinking", thinking: false, search: false, modelType: "default"},
		{name: "expert", model: "deepseek-v4-pro", thinking: true, search: false, modelType: "expert"},
		{name: "vision", model: "deepseek-v4-vision", thinking: true, search: false, modelType: "vision"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := StandardRequest{
				ResolvedModel: tc.model,
				FinalPrompt:   "hello",
				Thinking:      tc.thinking,
				Search:        tc.search,
				RefFileIDs:    []string{"file-a", "file-b"},
				PassThrough: map[string]any{
					"temperature": 0.3,
				},
			}

			payload := req.CompletionPayload("session-123")

			if got := payload["model_type"]; got != tc.modelType {
				t.Fatalf("expected model_type %s, got %#v", tc.modelType, got)
			}
			if got := payload["chat_session_id"]; got != "session-123" {
				t.Fatalf("unexpected chat_session_id: %#v", got)
			}
			if got := payload["thinking_enabled"]; got != tc.thinking {
				t.Fatalf("unexpected thinking_enabled: %#v", got)
			}
			if got := payload["search_enabled"]; got != tc.search {
				t.Fatalf("unexpected search_enabled: %#v", got)
			}
			if got := payload["temperature"]; got != 0.3 {
				t.Fatalf("expected passthrough temperature, got %#v", got)
			}
			refFileIDs, ok := payload["ref_file_ids"].([]any)
			if !ok {
				t.Fatalf("expected ref_file_ids slice, got %#v", payload["ref_file_ids"])
			}
			if tc.modelType == "expert" {
				if len(refFileIDs) != 0 {
					t.Fatalf("expected empty ref_file_ids for expert model, got %#v", refFileIDs)
				}
			} else {
				if len(refFileIDs) != 2 || refFileIDs[0] != "file-a" || refFileIDs[1] != "file-b" {
					t.Fatalf("unexpected ref_file_ids: %#v", refFileIDs)
				}
			}
		})
	}
}

type mockPromptStore struct{}

func (mockPromptStore) ModelAliases() map[string]string { return nil }
func (mockPromptStore) AutoRouteVisionEnabled() bool    { return false }

func TestNormalizeOpenAIRequestPreservesReasoningPassThrough(t *testing.T) {
	req := map[string]any{
		"model": "grok-4.3-console",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
		},
		"reasoning_effort": "high",
		"reasoning":        map[string]any{"effort": "high"},
	}
	stdReq, err := NormalizeOpenAIChatRequest(mockPromptStore{}, req, "trace-1")
	if err != nil {
		t.Fatalf("NormalizeOpenAIChatRequest failed: %v", err)
	}
	if !stdReq.Thinking {
		t.Fatalf("expected Thinking=true for grok-4.3-console")
	}
	if stdReq.PassThrough["reasoning_effort"] != "high" {
		t.Fatalf("expected reasoning_effort passthrough, got %#v", stdReq.PassThrough)
	}
	rMap, _ := stdReq.PassThrough["reasoning"].(map[string]any)
	if rMap["effort"] != "high" {
		t.Fatalf("expected reasoning map passthrough, got %#v", stdReq.PassThrough["reasoning"])
	}
}
