package account

import (
	"context"
	"time"

	"ds2api/internal/config"
)

// AccountFilter 决定某个账号是否可被当前请求调度。
// nil 表示不做过滤（兼容旧调用方）。
type AccountFilter func(config.Account) bool

// Acquire 非阻塞获取一个满足 filter 的账号。
func (p *Pool) Acquire(target string, exclude map[string]bool, filter AccountFilter) (config.Account, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.acquireLocked(target, exclude, filter)
}

// AcquireWait 阻塞等待获取一个满足 filter 的账号。
func (p *Pool) AcquireWait(ctx context.Context, target string, exclude map[string]bool, filter AccountFilter) (config.Account, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	exclude = normalizeExclude(exclude)
	for {
		if ctx.Err() != nil {
			return config.Account{}, false
		}

		p.mu.Lock()
		if acc, ok := p.acquireLocked(target, exclude, filter); ok {
			p.mu.Unlock()
			return acc, true
		}
		if !p.canQueueLocked(target, exclude, filter) {
			p.mu.Unlock()
			return config.Account{}, false
		}
		waiterCh := make(chan struct{})
		p.waiters = append(p.waiters, poolWaiter{
			ch:      waiterCh,
			target:  target,
			exclude: exclude,
			filter:  filter,
		})
		p.mu.Unlock()

		select {
		case <-ctx.Done():
			p.mu.Lock()
			if !p.removeWaiterLocked(waiterCh) {
				// Another goroutine already closed waiterCh to wake us up;
				// pass the wakeup along so another eligible waiter doesn't stall.
				p.notifyWaiterLocked()
			}
			p.mu.Unlock()
			return config.Account{}, false
		case <-waiterCh:
		}
	}
}

func (p *Pool) acquireLocked(target string, exclude map[string]bool, filter AccountFilter) (config.Account, bool) {
	now := p.nowTime()
	proxyCounts := p.proxyInUseCountsLocked()
	if target != "" {
		if exclude[target] || !p.canAcquireIDLocked(target) {
			return config.Account{}, false
		}
		acc, ok := p.store.FindAccount(target)
		if !ok {
			return config.Account{}, false
		}
		if !acc.IsSchedulable() {
			return config.Account{}, false
		}
		if filter != nil && !filter(acc) {
			return config.Account{}, false
		}
		if !p.canAcquireProxyLocked(EffectiveProxyID(acc), proxyCounts, now) {
			return config.Account{}, false
		}
		p.inUse[target]++
		p.bumpQueue(target)
		return acc, true
	}

	return p.tryAcquire(exclude, filter, proxyCounts, now)
}

func (p *Pool) tryAcquire(exclude map[string]bool, filter AccountFilter, proxyCounts map[string]int, now time.Time) (config.Account, bool) {
	var fallbackID string
	var fallbackAcc config.Account
	hasFallback := false

	for i := 0; i < len(p.queue); i++ {
		id := p.queue[i]
		if exclude[id] || !p.canAcquireIDLocked(id) {
			continue
		}
		acc, ok := p.store.FindAccount(id)
		if !ok {
			continue
		}
		if !acc.IsSchedulable() {
			continue
		}
		if filter != nil && !filter(acc) {
			continue
		}
		pid := EffectiveProxyID(acc)
		if !p.canAcquireProxyLocked(pid, proxyCounts, now) {
			continue
		}
		// Prefer accounts on an idle proxy first to avoid clustering requests
		// on the same exit IP when maxInflightPerProxy > 1 or 0 (unlimited).
		if pid != "" && proxyCounts[pid] > 0 {
			if !hasFallback {
				fallbackID = id
				fallbackAcc = acc
				hasFallback = true
			}
			continue
		}
		p.inUse[id]++
		p.bumpQueue(id)
		return acc, true
	}
	if hasFallback {
		p.inUse[fallbackID]++
		p.bumpQueue(fallbackID)
		return fallbackAcc, true
	}
	return config.Account{}, false
}

func (p *Pool) bumpQueue(accountID string) {
	for i, id := range p.queue {
		if id != accountID {
			continue
		}
		p.queue = append(p.queue[:i], p.queue[i+1:]...)
		p.queue = append(p.queue, accountID)
		return
	}
}

func normalizeExclude(exclude map[string]bool) map[string]bool {
	if exclude == nil {
		return map[string]bool{}
	}
	return exclude
}
