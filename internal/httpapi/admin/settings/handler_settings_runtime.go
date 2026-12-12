package settings

import "ds2api/internal/config"

func validateMergedRuntimeSettings(current config.RuntimeConfig, incoming *config.RuntimeConfig) error {
	merged := current
	if incoming != nil {
		if incoming.AccountMaxInflight > 0 {
			merged.AccountMaxInflight = incoming.AccountMaxInflight
		}
		if incoming.AccountMaxQueue > 0 {
			merged.AccountMaxQueue = incoming.AccountMaxQueue
		}
		if incoming.GlobalMaxInflight > 0 {
			merged.GlobalMaxInflight = incoming.GlobalMaxInflight
		}
		if incoming.TokenRefreshIntervalHours > 0 {
			merged.TokenRefreshIntervalHours = incoming.TokenRefreshIntervalHours
		}
		if incoming.ProxyMaxInflight != nil {
			v := *incoming.ProxyMaxInflight
			merged.ProxyMaxInflight = &v
		}
		if incoming.GeminiProxyCooldownSeconds != nil {
			v := *incoming.GeminiProxyCooldownSeconds
			merged.GeminiProxyCooldownSeconds = &v
		}
		if incoming.GeminiProxyPacingSeconds != nil {
			v := *incoming.GeminiProxyPacingSeconds
			merged.GeminiProxyPacingSeconds = &v
		}
	}
	return validateRuntimeSettings(merged)
}

type proxyLimitApplier interface {
	ApplyProxyMaxInflight(maxInflightPerProxy int)
}

func (h *Handler) applyRuntimeSettings() {
	if h == nil || h.Store == nil || h.Pool == nil {
		return
	}
	accountCount := len(h.Store.Accounts())
	maxPer := h.Store.RuntimeAccountMaxInflight()
	recommended := defaultRuntimeRecommended(accountCount, maxPer)
	maxQueue := h.Store.RuntimeAccountMaxQueue(recommended)
	global := h.Store.RuntimeGlobalMaxInflight(recommended)
	h.Pool.ApplyRuntimeLimits(maxPer, maxQueue, global)
	if applier, ok := h.Pool.(proxyLimitApplier); ok {
		applier.ApplyProxyMaxInflight(h.Store.RuntimeProxyMaxInflight())
	}
}

func defaultRuntimeRecommended(accountCount, maxPer int) int {
	if maxPer <= 0 {
		maxPer = 1
	}
	if accountCount <= 0 {
		return maxPer
	}
	return accountCount * maxPer
}
