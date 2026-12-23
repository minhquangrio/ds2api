package grok

import (
	"context"
	"encoding/json"
	"sync"
	"time"
)

// QuotaWindow holds the rate-limit state for one Grok mode.
type QuotaWindow struct {
	Mode          string `json:"mode"`
	Remaining     int    `json:"remaining"`
	Total         int    `json:"total"`
	WindowSeconds int    `json:"window_seconds"`
	ResetAt       int64  `json:"reset_at,omitempty"`
	Available     bool   `json:"available"`
	Error         string `json:"error,omitempty"`
}

// AccountQuotaSummary is returned by the Admin quota endpoint for Grok accounts.
type AccountQuotaSummary struct {
	Identifier string        `json:"identifier"`
	Provider   string        `json:"provider"`
	Tier       string        `json:"tier"`
	Status     string        `json:"status"`
	Windows    []QuotaWindow `json:"windows"`
	CheckedAt  int64         `json:"checked_at"`
}

var quotaModes = []struct {
	mode          string
	defaultWindow int
}{
	{mode: "auto", defaultWindow: 7200},
	{mode: "fast", defaultWindow: 86400},
	{mode: "expert", defaultWindow: 7200},
	{mode: "heavy", defaultWindow: 7200},
	{mode: "grok-420-computer-use-sa", defaultWindow: 7200},
}

// FetchQuota fetches live rate-limit windows from grok.com/rest/rate-limits.
func (c *Client) FetchQuota(ctx context.Context, identifier string) (*AccountQuotaSummary, error) {
	windows := make([]QuotaWindow, len(quotaModes))
	var (
		wg       sync.WaitGroup
		firstErr error
		errMu    sync.Mutex
	)
	now := time.Now().Unix()

	for i, qm := range quotaModes {
		wg.Add(1)
		go func(idx int, modeName string, defaultWin int) {
			defer wg.Done()
			body, err := c.DoPostJSON(ctx, RateLimitsEndpoint, BaseURL, BaseURL+"/", map[string]any{
				"modelName": modeName,
			})
			if err != nil {
				if IsAuthError(err) {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
				}
				windows[idx] = QuotaWindow{
					Mode:      modeName,
					Available: false,
					Error:     err.Error(),
				}
				return
			}
			var parsed struct {
				RemainingQueries  *int `json:"remainingQueries"`
				TotalQueries      *int `json:"totalQueries"`
				WindowSizeSeconds *int `json:"windowSizeSeconds"`
			}
			if err := json.Unmarshal(body, &parsed); err != nil || parsed.RemainingQueries == nil {
				windows[idx] = QuotaWindow{
					Mode:      modeName,
					Available: false,
					Error:     "missing quota fields",
				}
				return
			}
			rem := *parsed.RemainingQueries
			tot := rem
			if parsed.TotalQueries != nil {
				tot = *parsed.TotalQueries
			}
			ws := defaultWin
			if parsed.WindowSizeSeconds != nil && *parsed.WindowSizeSeconds > 0 {
				ws = *parsed.WindowSizeSeconds
			}
			windows[idx] = QuotaWindow{
				Mode:          modeName,
				Remaining:     rem,
				Total:         tot,
				WindowSeconds: ws,
				ResetAt:       now + int64(ws),
				Available:     true,
			}
		}(i, qm.mode, qm.defaultWindow)
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	return &AccountQuotaSummary{
		Identifier: identifier,
		Provider:   "grok",
		Tier:       c.Options().Tier,
		Status:     "ok",
		Windows:    windows,
		CheckedAt:  now,
	}, nil
}
