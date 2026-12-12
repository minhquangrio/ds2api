package account

import (
	"os"
	"strconv"
	"strings"
	"time"

	"ds2api/internal/config"
)

// DirectGeminiProxyID groups Gemini accounts with an empty proxy_id under one
// virtual exit-IP bucket so direct VPS IP traffic shares pacing and cooldowns.
const DirectGeminiProxyID = "__direct_gemini__"

// EffectiveProxyID returns acc.ProxyID when configured, or DirectGeminiProxyID
// for direct Gemini accounts so they share host-IP limits safely.
func EffectiveProxyID(acc config.Account) string {
	if pid := strings.TrimSpace(acc.ProxyID); pid != "" {
		return pid
	}
	if acc.IsGemini() {
		return DirectGeminiProxyID
	}
	return ""
}

func (p *Pool) ApplyRuntimeLimits(maxInflightPerAccount, maxQueueSize, globalMaxInflight int) {
	if maxInflightPerAccount <= 0 {
		maxInflightPerAccount = 1
	}
	if maxQueueSize < 0 {
		maxQueueSize = 0
	}
	if globalMaxInflight <= 0 {
		globalMaxInflight = maxInflightPerAccount * len(p.store.Accounts())
		if globalMaxInflight <= 0 {
			globalMaxInflight = maxInflightPerAccount
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxInflightPerAccount = maxInflightPerAccount
	p.maxQueueSize = maxQueueSize
	p.globalMaxInflight = globalMaxInflight
	p.recommendedConcurrency = defaultRecommendedConcurrency(len(p.queue), p.maxInflightPerAccount)
	p.drainWaitersLocked()
}

// ApplyProxyMaxInflight hot-reloads the per-proxy concurrency limit (0 = unlimited).
func (p *Pool) ApplyProxyMaxInflight(maxInflightPerProxy int) {
	if maxInflightPerProxy < 0 {
		maxInflightPerProxy = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxInflightPerProxy = maxInflightPerProxy
	p.drainWaitersLocked()
}

func maxInflightFromEnv() int {
	if raw := strings.TrimSpace(os.Getenv("DS2API_ACCOUNT_MAX_INFLIGHT")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return 2
}

func proxyMaxInflightFromEnv() int {
	if raw := strings.TrimSpace(os.Getenv("DS2API_PROXY_MAX_INFLIGHT")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	return 1
}

func defaultRecommendedConcurrency(accountCount, maxInflightPerAccount int) int {
	if accountCount <= 0 {
		return 0
	}
	if maxInflightPerAccount <= 0 {
		maxInflightPerAccount = 2
	}
	return accountCount * maxInflightPerAccount
}

func maxQueueFromEnv(defaultSize int) int {
	if raw := strings.TrimSpace(os.Getenv("DS2API_ACCOUNT_MAX_QUEUE")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	if defaultSize < 0 {
		return 0
	}
	return defaultSize
}

func (p *Pool) canAcquireIDLocked(accountID string) bool {
	if accountID == "" {
		return false
	}
	if p.inUse[accountID] >= p.maxInflightPerAccount {
		return false
	}
	if p.globalMaxInflight > 0 && p.currentInUseLocked() >= p.globalMaxInflight {
		return false
	}
	return true
}

func (p *Pool) currentInUseLocked() int {
	total := 0
	for _, n := range p.inUse {
		total += n
	}
	return total
}

func (p *Pool) proxyInUseCountsLocked() map[string]int {
	counts := map[string]int{}
	if p.store == nil || len(p.inUse) == 0 {
		return counts
	}
	for id, n := range p.inUse {
		if n <= 0 {
			continue
		}
		acc, ok := p.store.FindAccount(id)
		if !ok {
			continue
		}
		if pid := EffectiveProxyID(acc); pid != "" {
			counts[pid] += n
		}
	}
	return counts
}

func (p *Pool) isProxyCoolingDownLocked(proxyID string, now time.Time) bool {
	pid := strings.TrimSpace(proxyID)
	if pid == "" || len(p.proxyCooldown) == 0 {
		return false
	}
	until, ok := p.proxyCooldown[pid]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(p.proxyCooldown, pid)
		return false
	}
	return true
}

func (p *Pool) isProxyPacingLocked(proxyID string, now time.Time) bool {
	pid := strings.TrimSpace(proxyID)
	if pid == "" || len(p.proxyPacing) == 0 {
		return false
	}
	until, ok := p.proxyPacing[pid]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(p.proxyPacing, pid)
		return false
	}
	return true
}

func (p *Pool) canAcquireProxyLocked(proxyID string, proxyCounts map[string]int, now time.Time) bool {
	pid := strings.TrimSpace(proxyID)
	if pid == "" {
		return true
	}
	if p.isProxyCoolingDownLocked(pid, now) || p.isProxyPacingLocked(pid, now) {
		return false
	}
	if p.maxInflightPerProxy > 0 && proxyCounts[pid] >= p.maxInflightPerProxy {
		return false
	}
	return true
}

func (p *Pool) scheduleProxyWakeupLocked(proxyID string, d time.Duration) {
	if p == nil || proxyID == "" || d <= 0 || p.nowFunc != nil {
		return
	}
	if p.proxyWakeupTimers == nil {
		p.proxyWakeupTimers = map[string]*time.Timer{}
	}
	if prev, ok := p.proxyWakeupTimers[proxyID]; ok && prev != nil {
		prev.Stop()
	}
	delay := d + 5*time.Millisecond
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if cur, ok := p.proxyWakeupTimers[proxyID]; ok && cur == timer {
			delete(p.proxyWakeupTimers, proxyID)
		}
		p.notifyWaiterLocked()
	})
	p.proxyWakeupTimers[proxyID] = timer
}

// EarliestProxyWait reports the shortest remaining wait until a schedulable,
// non-excluded account matching filter clears its proxy cooldown/pacing.
// Returns (0, false) if no matching schedulable account exists.
func (p *Pool) EarliestProxyWait(exclude map[string]bool, filter AccountFilter) (time.Duration, bool) {
	if p == nil {
		return 0, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.nowTime()
	found := false
	var minWait time.Duration
	for _, id := range p.queue {
		if exclude[id] {
			continue
		}
		acc, ok := p.store.FindAccount(id)
		if !ok || !acc.IsSchedulable() {
			continue
		}
		if filter != nil && !filter(acc) {
			continue
		}
		pid := EffectiveProxyID(acc)
		var wait time.Duration
		if pid != "" {
			if until, ok := p.proxyCooldown[pid]; ok && now.Before(until) {
				if d := until.Sub(now); d > wait {
					wait = d
				}
			}
			if until, ok := p.proxyPacing[pid]; ok && now.Before(until) {
				if d := until.Sub(now); d > wait {
					wait = d
				}
			}
		}
		if !found || wait < minWait {
			minWait = wait
			found = true
		}
	}
	return minWait, found
}
