package account

import (
	"sort"
	"strings"
	"sync"
	"time"

	"ds2api/internal/config"
)

type Pool struct {
	store                  *config.Store
	mu                     sync.Mutex
	queue                  []string
	inUse                  map[string]int
	proxyCooldown          map[string]time.Time
	proxyPacing            map[string]time.Time
	proxyWakeupTimers      map[string]*time.Timer
	waiters                []poolWaiter
	maxInflightPerAccount  int
	maxInflightPerProxy    int
	recommendedConcurrency int
	maxQueueSize           int
	globalMaxInflight      int
	nowFunc                func() time.Time
}

func NewPool(store *config.Store) *Pool {
	maxPer := 2
	maxPerProxy := proxyMaxInflightFromEnv()
	if store != nil {
		maxPer = store.RuntimeAccountMaxInflight()
		maxPerProxy = store.RuntimeProxyMaxInflight()
	}
	p := &Pool{
		store:                 store,
		inUse:                 map[string]int{},
		proxyCooldown:         map[string]time.Time{},
		proxyPacing:           map[string]time.Time{},
		proxyWakeupTimers:     map[string]*time.Timer{},
		maxInflightPerAccount: maxPer,
		maxInflightPerProxy:   maxPerProxy,
	}
	p.Reset()
	return p
}

func (p *Pool) nowTime() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

func (p *Pool) Reset() {
	accounts := p.store.Accounts()
	sort.SliceStable(accounts, func(i, j int) bool {
		iHas := accounts[i].Token != ""
		jHas := accounts[j].Token != ""
		if iHas == jHas {
			return i < j
		}
		return iHas
	})
	ids := make([]string, 0, len(accounts))
	for _, a := range accounts {
		id := a.Identifier()
		if id != "" {
			ids = append(ids, id)
		}
	}
	maxPer := maxInflightFromEnv()
	maxPerProxy := proxyMaxInflightFromEnv()
	if p.store != nil {
		maxPer = p.store.RuntimeAccountMaxInflight()
		maxPerProxy = p.store.RuntimeProxyMaxInflight()
	}
	recommended := defaultRecommendedConcurrency(len(ids), maxPer)
	queueLimit := maxQueueFromEnv(recommended)
	globalLimit := recommended
	if p.store != nil {
		queueLimit = p.store.RuntimeAccountMaxQueue(recommended)
		globalLimit = p.store.RuntimeGlobalMaxInflight(recommended)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drainWaitersLocked()
	for pid, timer := range p.proxyWakeupTimers {
		if timer != nil {
			timer.Stop()
		}
		delete(p.proxyWakeupTimers, pid)
	}
	p.queue = ids
	p.inUse = map[string]int{}
	if p.proxyCooldown == nil {
		p.proxyCooldown = map[string]time.Time{}
	}
	if p.proxyPacing == nil {
		p.proxyPacing = map[string]time.Time{}
	}
	if p.proxyWakeupTimers == nil {
		p.proxyWakeupTimers = map[string]*time.Timer{}
	}
	p.maxInflightPerAccount = maxPer
	p.maxInflightPerProxy = maxPerProxy
	p.recommendedConcurrency = recommended
	p.maxQueueSize = queueLimit
	p.globalMaxInflight = globalLimit
	config.Logger.Info(
		"[init_account_queue] initialized",
		"total", len(ids),
		"max_inflight_per_account", p.maxInflightPerAccount,
		"max_inflight_per_proxy", p.maxInflightPerProxy,
		"global_max_inflight", p.globalMaxInflight,
		"recommended_concurrency", p.recommendedConcurrency,
		"max_queue_size", p.maxQueueSize,
	)
}

// SetProxyCooldown marks proxyID as cooling down until now+d so concurrent
// pools and retries avoid other accounts sharing that proxy.
func (p *Pool) SetProxyCooldown(proxyID string, d time.Duration) {
	pid := strings.TrimSpace(proxyID)
	if p == nil || pid == "" || d <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proxyCooldown == nil {
		p.proxyCooldown = map[string]time.Time{}
	}
	until := p.nowTime().Add(d)
	if existing, ok := p.proxyCooldown[pid]; ok && existing.After(until) {
		return
	}
	p.proxyCooldown[pid] = until
	p.scheduleProxyWakeupLocked(pid, d)
}

// IsProxyCoolingDown reports whether proxyID is currently in cooldown.
func (p *Pool) IsProxyCoolingDown(proxyID string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.isProxyCoolingDownLocked(proxyID, p.nowTime())
}

func (p *Pool) Release(accountID string) {
	p.ReleaseWithProxyPacing(accountID, 0)
}

// ReleaseWithProxyPacing releases an account slot and optionally enforces a
// short spacing window (pacing) before the next request on the same proxy_id.
func (p *Pool) ReleaseWithProxyPacing(accountID string, pacing time.Duration) {
	if accountID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	count := p.inUse[accountID]
	if count <= 0 {
		return
	}
	if count == 1 {
		delete(p.inUse, accountID)
	} else {
		p.inUse[accountID] = count - 1
	}
	if pacing > 0 && p.store != nil {
		if acc, ok := p.store.FindAccount(accountID); ok {
			if pid := EffectiveProxyID(acc); pid != "" {
				if p.proxyPacing == nil {
					p.proxyPacing = map[string]time.Time{}
				}
				until := p.nowTime().Add(pacing)
				if existing, has := p.proxyPacing[pid]; !has || until.After(existing) {
					p.proxyPacing[pid] = until
					p.scheduleProxyWakeupLocked(pid, pacing)
				}
			}
		}
	}
	p.notifyWaiterLocked()
}

func (p *Pool) Status() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.nowTime()
	proxyCounts := p.proxyInUseCountsLocked()
	coolingProxies := make([]string, 0, len(p.proxyCooldown))
	for pid := range p.proxyCooldown {
		if p.isProxyCoolingDownLocked(pid, now) {
			coolingProxies = append(coolingProxies, pid)
		}
	}
	sort.Strings(coolingProxies)

	available := make([]string, 0, len(p.queue))
	inUseAccounts := make([]string, 0, len(p.inUse))
	inUseSlots := 0
	for _, id := range p.queue {
		acc, ok := p.store.FindAccount(id)
		if !ok || !acc.IsEnabled() || acc.IsMuted() {
			continue
		}
		if p.inUse[id] < p.maxInflightPerAccount && p.canAcquireProxyLocked(EffectiveProxyID(acc), proxyCounts, now) {
			available = append(available, id)
		}
	}
	for id, count := range p.inUse {
		if count > 0 {
			inUseAccounts = append(inUseAccounts, id)
			inUseSlots += count
		}
	}
	sort.Strings(inUseAccounts)
	return map[string]any{
		"available":                len(available),
		"in_use":                   inUseSlots,
		"total":                    len(p.store.Accounts()),
		"available_accounts":       available,
		"in_use_accounts":          inUseAccounts,
		"max_inflight_per_account": p.maxInflightPerAccount,
		"max_inflight_per_proxy":   p.maxInflightPerProxy,
		"proxy_in_use":             proxyCounts,
		"cooling_proxies":          coolingProxies,
		"global_max_inflight":      p.globalMaxInflight,
		"recommended_concurrency":  p.recommendedConcurrency,
		"waiting":                  len(p.waiters),
		"max_queue_size":           p.maxQueueSize,
	}
}
