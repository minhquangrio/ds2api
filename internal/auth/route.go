package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"ds2api/internal/account"
	"ds2api/internal/config"
)

// RouteCandidate describes a candidate provider/tier target in an ordered
// weighted routing plan.
type RouteCandidate struct {
	Provider   string
	TargetTier string
	Canonical  string
}

// DetermineRoute selects an account across ordered route candidates. When more
// than one candidate exists, it first tries non-blocking acquires in candidate
// order so saturated/cooling-down pools immediately spill over to healthy ones,
// then falls back to blocking waits if all candidates are busy.
func (r *Resolver) DetermineRoute(req *http.Request, candidates []RouteCandidate) (*RequestAuth, int, error) {
	return r.DetermineRouteFrom(req, candidates, 0)
}

// DetermineRouteFrom behaves like DetermineRoute starting at candidate index startIdx.
func (r *Resolver) DetermineRouteFrom(req *http.Request, candidates []RouteCandidate, startIdx int) (*RequestAuth, int, error) {
	if startIdx < 0 {
		startIdx = 0
	}
	if len(candidates) <= startIdx {
		return nil, -1, ErrNoProviderAccount
	}
	remaining := candidates[startIdx:]
	if len(remaining) == 1 {
		c := remaining[0]
		a, err := r.determineForProviderAndTier(req, c.Provider, c.TargetTier, true)
		if err != nil {
			return nil, -1, err
		}
		return a, startIdx, nil
	}

	callerKey := extractCallerToken(req)
	if callerKey == "" {
		return nil, -1, ErrUnauthorized
	}
	callerID := callerTokenID(callerKey)
	ctx := req.Context()

	if !r.Store.HasAPIKey(callerKey) {
		for offset, c := range remaining {
			p := strings.ToLower(strings.TrimSpace(c.Provider))
			if p == "" {
				p = "deepseek"
			}
			if p == "muse" || p == "grok" {
				continue
			}
			return &RequestAuth{
				UseConfigToken: false,
				Provider:       p,
				DeepSeekToken:  callerKey,
				CallerID:       callerID,
				resolver:       r,
				TriedAccounts:  map[string]bool{},
			}, startIdx + offset, nil
		}
		return nil, -1, ErrUnauthorized
	}

	target := strings.TrimSpace(req.Header.Get("X-Ds2-Target-Account"))
	toolsEnabled := r.Store.APIKeyToolsEnabled(callerKey)
	policy := r.Store.APIKeyPolicy(callerKey)

	if target == "" {
		for offset, c := range remaining {
			allowDSFallback := offset == len(remaining)-1
			a, err := r.acquireManagedForProvider(ctx, callerID, target, c.Provider, c.TargetTier, toolsEnabled, policy, false, allowDSFallback)
			if err == nil {
				return a, startIdx + offset, nil
			}
		}
	}

	var lastErr error
	for offset, c := range remaining {
		allowDSFallback := offset == len(remaining)-1
		a, err := r.acquireManagedForProvider(ctx, callerID, target, c.Provider, c.TargetTier, toolsEnabled, policy, true, allowDSFallback)
		if err == nil {
			return a, startIdx + offset, nil
		}
		lastErr = err
		if target != "" || (!errors.Is(err, ErrNoProviderAccount) && !errors.Is(err, ErrAllAccountsBusy) && !errors.Is(err, ErrNoAccount)) {
			return nil, -1, err
		}
	}
	if lastErr == nil {
		lastErr = ErrNoProviderAccount
	}
	return nil, -1, lastErr
}

func (r *Resolver) determineForProviderAndTier(req *http.Request, provider, targetTier string, allowDSFallback bool) (*RequestAuth, error) {
	callerKey := extractCallerToken(req)
	if callerKey == "" {
		return nil, ErrUnauthorized
	}
	callerID := callerTokenID(callerKey)
	ctx := req.Context()
	effectiveProvider := strings.ToLower(strings.TrimSpace(provider))
	if headerProvider := strings.ToLower(strings.TrimSpace(req.Header.Get("X-Ds2-Target-Provider"))); headerProvider != "" && effectiveProvider == "" {
		effectiveProvider = headerProvider
	}
	if effectiveProvider == "" {
		effectiveProvider = "deepseek"
	}

	if !r.Store.HasAPIKey(callerKey) {
		if effectiveProvider == "muse" || effectiveProvider == "grok" {
			return nil, ErrUnauthorized
		}
		return &RequestAuth{
			UseConfigToken: false,
			Provider:       effectiveProvider,
			DeepSeekToken:  callerKey,
			CallerID:       callerID,
			resolver:       r,
			TriedAccounts:  map[string]bool{},
		}, nil
	}
	target := strings.TrimSpace(req.Header.Get("X-Ds2-Target-Account"))
	if strings.TrimSpace(targetTier) == "" {
		targetTier = strings.ToLower(strings.TrimSpace(req.Header.Get("X-Ds2-Target-Tier")))
	}
	toolsEnabled := r.Store.APIKeyToolsEnabled(callerKey)
	policy := r.Store.APIKeyPolicy(callerKey)
	return r.acquireManagedForProvider(ctx, callerID, target, effectiveProvider, targetTier, toolsEnabled, policy, true, allowDSFallback)
}

func (r *Resolver) acquireManagedForProvider(ctx context.Context, callerID, target, provider, targetTier string, toolsEnabled bool, policy config.KeyPolicy, blocking, allowDSFallback bool) (*RequestAuth, error) {
	effectiveProvider := strings.ToLower(strings.TrimSpace(provider))
	if effectiveProvider == "" {
		effectiveProvider = "deepseek"
	}

	if target != "" && len(policy.Accounts) > 0 {
		if acc, ok := r.Store.FindAccount(target); ok {
			if !accountAllowed(policy.Accounts, acc) {
				return nil, ErrAccountNotAllowed
			}
		} else {
			if _, ok := policy.Accounts[target]; !ok {
				return nil, ErrAccountNotAllowed
			}
		}
	}

	if effectiveProvider == "gemini" {
		if countConfiguredAccountsForProvider(r.Store.Accounts(), "gemini") == 0 {
			if allowDSFallback && r.Store.ModelFallbackToDeepSeek() {
				effectiveProvider = "deepseek"
			} else {
				return nil, ErrNoProviderAccount
			}
		}
	}

	if effectiveProvider == "codex" && !r.Store.CodexEnabled() {
		return nil, ErrNoProviderAccount
	}

	if effectiveProvider == "muse" {
		if !r.Store.MuseEnabled() || countConfiguredAccountsForProvider(r.Store.Accounts(), "muse") == 0 {
			return nil, ErrNoProviderAccount
		}
	}

	if effectiveProvider == "grok" {
		if !r.Store.GrokEnabled() || countConfiguredAccountsForProvider(r.Store.Accounts(), "grok") == 0 {
			return nil, ErrNoProviderAccount
		}
	}

	tried := map[string]bool{}
	var lastEnsureErr error
	filter := account.AccountFilter(func(acc config.Account) bool {
		if effectiveProvider == "grok" && targetTier != "" && !acc.MatchesGrokTier(targetTier) {
			return false
		}
		return acc.MatchesPoolType(toolsEnabled) &&
			acc.AccountProvider() == effectiveProvider &&
			accountAllowed(policy.Accounts, acc)
	})
	totalAccounts := countAllowedAccountsForProviderTier(r.Store.Accounts(), effectiveProvider, targetTier, policy.Accounts)
	const maxInitialGeminiProxyWait = 15 * time.Second
	waitedProxyCooldown := false

	for {
		if target == "" && len(tried) >= totalAccounts {
			if lastEnsureErr != nil {
				return nil, lastEnsureErr
			}
			if effectiveProvider == "gemini" || effectiveProvider == "muse" || effectiveProvider == "grok" {
				if totalAccounts == 0 {
					return nil, ErrNoProviderAccount
				}
				return nil, ErrAllAccountsBusy
			}
			return nil, ErrNoAccount
		}
		var (
			acc config.Account
			ok  bool
		)
		if blocking {
			acc, ok = r.Pool.AcquireWait(ctx, target, tried, filter)
		} else {
			acc, ok = r.Pool.Acquire(target, tried, filter)
		}
		if !ok {
			if blocking && !waitedProxyCooldown && effectiveProvider == "gemini" && target == "" && ctx.Err() == nil {
				if waitDur, found := r.Pool.EarliestProxyWait(tried, filter); found && waitDur > 0 && waitDur <= maxInitialGeminiProxyWait {
					waitedProxyCooldown = true
					timer := time.NewTimer(waitDur + 15*time.Millisecond)
					select {
					case <-ctx.Done():
						timer.Stop()
					case <-timer.C:
						continue
					}
				}
			}
			if lastEnsureErr != nil {
				return nil, lastEnsureErr
			}
			if effectiveProvider == "gemini" || effectiveProvider == "muse" || effectiveProvider == "grok" {
				if totalAccounts == 0 {
					return nil, ErrNoProviderAccount
				}
				return nil, ErrAllAccountsBusy
			}
			return nil, ErrNoAccount
		}

		a := &RequestAuth{
			UseConfigToken:  true,
			Provider:        effectiveProvider,
			CallerID:        callerID,
			AccountID:       acc.Identifier(),
			TargetAccount:   target,
			TargetTier:      targetTier,
			Account:         acc,
			TriedAccounts:   tried,
			TriedProxies:    map[string]bool{},
			ToolsEnabled:    toolsEnabled,
			AllowedAccounts: policy.Accounts,
			resolver:        r,
		}

		if err := r.ensureManagedToken(ctx, a); err != nil {
			lastEnsureErr = err
			tried[a.AccountID] = true
			r.Pool.Release(a.AccountID)
			if target != "" {
				return nil, err
			}
			continue
		}
		return a, nil
	}
}
