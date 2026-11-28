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

// ProbeAccount asks the worker to validate one account's session. With
// checkQuota it also reads the Settings → Usage panel, which costs a browser
// page load and can fail on its own without invalidating the session.
func (c *Client) ProbeAccount(ctx context.Context, checkQuota bool) (ProbeResult, error) {
	payload := c.accountPayload()
	if checkQuota {
		payload["quota"] = true
	}
	body, err := json.Marshal(payload)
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
func ProbeAccount(ctx context.Context, acc config.Account, store any, checkQuota bool) (ProbeResult, error) {
	client, err := DefaultRuntime().GetClient(ctx, acc, store)
	if err != nil {
		return ProbeResult{}, err
	}
	return client.ProbeAccount(ctx, checkQuota)
}

// QuotaSummary projects the worker's usage read onto the documented fields, so
// a client never depends on the raw panel text.
func QuotaSummary(probe ProbeResult) map[string]any {
	quota := probe.Quota
	summary := map[string]any{
		"provider": "muse",
		"status":   probe.Status,
	}
	if probe.Error != "" {
		summary["error"] = probe.Error
	}
	if quota == nil {
		return summary
	}
	if value, ok := quota["session_status"]; ok {
		summary["session_status"] = value
	}
	if value, ok := quota["vm_state"]; ok {
		summary["vm_state"] = value
	}
	if value, ok := quota["quota_error"]; ok {
		summary["quota_error"] = value
	}
	for _, key := range []string{
		"plan", "weekly_reset", "weekly_used_pct", "extra_left", "extra_used_pct",
		"extra_expires", "checked_at", "found",
	} {
		if value, ok := quota[key]; ok {
			summary[key] = value
		}
	}
	return summary
}
