package muse

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"ds2api/internal/config"
)

// ProbeResult is the worker's verdict on one Muse account session. `Status` is
// "ok", "expired" or "error"; quota is whatever upstream exposed (session and
// VM state), never a fabricated allowance.
type ProbeResult struct {
	Status    string         `json:"status"`
	AccountID string         `json:"account_id"`
	Quota     map[string]any `json:"quota"`
	Error     string         `json:"error"`
}

// ProbeAccount asks the worker to validate one account's session.
func (c *Client) ProbeAccount(ctx context.Context) (ProbeResult, error) {
	body, err := json.Marshal(c.accountPayload())
	if err != nil {
		return ProbeResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.WorkerURL+"/v1/account/probe", bytes.NewReader(body))
	if err != nil {
		return ProbeResult{}, err
	}
	c.buildHeaders(req)

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("%w: %v", ErrMuseWorkerUnavailable, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			config.Logger.Warn("[muse] failed to close probe body", "error", closeErr)
		}
	}()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ProbeResult{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return ProbeResult{}, workerError(resp.StatusCode, raw)
	}
	var result ProbeResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return ProbeResult{}, fmt.Errorf("failed to parse muse probe response: %w", err)
	}
	result.Status = strings.ToLower(strings.TrimSpace(result.Status))
	if result.Status == "" {
		result.Status = "error"
	}
	return result, nil
}

// ProbeAccount validates an account through the shared runtime. It exists for
// the admin console, whose "test" button must not run DeepSeek login for a Muse
// account.
func ProbeAccount(ctx context.Context, acc config.Account, store any) (ProbeResult, error) {
	client, err := DefaultRuntime().GetClient(ctx, acc, store)
	if err != nil {
		return ProbeResult{}, err
	}
	return client.ProbeAccount(ctx)
}
