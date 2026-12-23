package files

import (
	"context"
	"net/http"
	"testing"

	"ds2api/internal/auth"
	"ds2api/internal/config"
	dsclient "ds2api/internal/deepseek/client"
)

type panicDeepSeekCaller struct {
	t *testing.T
}

func (p panicDeepSeekCaller) CreateSession(context.Context, *auth.RequestAuth, int) (string, error) {
	p.t.Fatal("unexpected DeepSeek CreateSession call")
	return "", nil
}

func (p panicDeepSeekCaller) GetPow(context.Context, *auth.RequestAuth, int) (string, error) {
	p.t.Fatal("unexpected DeepSeek GetPow call")
	return "", nil
}

func (p panicDeepSeekCaller) UploadFile(context.Context, *auth.RequestAuth, dsclient.UploadFileRequest, int) (*dsclient.UploadFileResult, error) {
	p.t.Fatal("unexpected DeepSeek UploadFile call")
	return nil, nil
}

func (p panicDeepSeekCaller) CallCompletion(context.Context, *auth.RequestAuth, map[string]any, string, int) (*http.Response, error) {
	p.t.Fatal("unexpected DeepSeek CallCompletion call")
	return nil, nil
}

func (p panicDeepSeekCaller) StopStream(context.Context, *auth.RequestAuth, string, int) error {
	return nil
}

func (p panicDeepSeekCaller) FireCompletionAndStop(context.Context, *auth.RequestAuth, map[string]any, string) (int, error) {
	return 0, nil
}

func (p panicDeepSeekCaller) DeleteSessionForToken(context.Context, string, string) (*dsclient.DeleteSessionResult, error) {
	return nil, nil
}

func (p panicDeepSeekCaller) DeleteAllSessionsForToken(context.Context, string) error {
	return nil
}

func TestGrokAndCodexSkipDeepSeekInlineUpload(t *testing.T) {
	h := &Handler{
		Store: expertInlineMockStore{},
		DS:    panicDeepSeekCaller{t: t},
	}

	grokReq := map[string]any{
		"model": "grok-4.20-auto",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,iVBORw0KGgo="}},
					map[string]any{"type": "text", "text": "describe"},
				},
			},
		},
	}
	if err := h.PreprocessInlineFileInputs(context.Background(), &auth.RequestAuth{
		Provider: "grok",
		Account:  config.Account{Provider: "grok"},
	}, grokReq); err != nil {
		t.Fatalf("unexpected error for grok request: %v", err)
	}
	if _, hasRef := grokReq["ref_file_ids"]; hasRef {
		t.Fatalf("expected no DeepSeek ref_file_ids on grok request")
	}

	codexReq := map[string]any{
		"model": "gpt-5.3-codex",
		"input": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_image", "image_url": "data:image/png;base64,iVBORw0KGgo="},
				},
			},
		},
	}
	if err := h.PreprocessInlineFileInputs(context.Background(), &auth.RequestAuth{
		Provider: "codex",
		Account:  config.Account{Provider: "codex"},
	}, codexReq); err != nil {
		t.Fatalf("unexpected error for codex request: %v", err)
	}
}
