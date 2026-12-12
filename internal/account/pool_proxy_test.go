package account

import (
	"context"
	"sync"
	"testing"
	"time"

	"ds2api/internal/config"
)

func newSharedProxyPoolForTest(t *testing.T, proxyMaxInflight string) *Pool {
	t.Helper()
	t.Setenv("DS2API_ACCOUNT_MAX_INFLIGHT", "2")
	t.Setenv("DS2API_ACCOUNT_MAX_QUEUE", "10")
	t.Setenv("DS2API_PROXY_MAX_INFLIGHT", proxyMaxInflight)
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys":["k1"],
		"proxies":[
			{"id":"proxy_1","type":"http","host":"10.0.0.1","port":8080},
			{"id":"proxy_2","type":"http","host":"10.0.0.2","port":8080}
		],
		"accounts":[
			{"email":"acc1@example.com","provider":"gemini","cookies":"c1","proxy_id":"proxy_1","pool_type":"default"},
			{"email":"acc2@example.com","provider":"gemini","cookies":"c2","proxy_id":"proxy_1","pool_type":"no_tools"},
			{"email":"acc3@example.com","provider":"gemini","cookies":"c3","proxy_id":"proxy_1","pool_type":"tools_only"},
			{"email":"acc4@example.com","provider":"gemini","cookies":"c4","proxy_id":"proxy_2","pool_type":"default"}
		]
	}`)
	return NewPool(config.LoadStore())
}

func TestPoolSameProxyCannotRunConcurrentlyAcrossPools(t *testing.T) {
	pool := newSharedProxyPoolForTest(t, "")

	// Default max_inflight_per_proxy must be 1.
	if got := pool.Status()["max_inflight_per_proxy"]; got != 1 {
		t.Fatalf("expected default max_inflight_per_proxy=1, got %#v", got)
	}

	// Pool 1 (no_tools) acquires acc1 on proxy_1.
	first, ok := pool.Acquire("", nil, toolsEnabledFilter(false))
	if !ok || first.Identifier() != "acc1@example.com" {
		t.Fatalf("expected acc1 on first acquire, got ok=%v id=%q", ok, first.Identifier())
	}

	// Pool 2 (tools_only) arrives concurrently: must skip acc3 (also proxy_1)
	// and pick acc4 on proxy_2 instead.
	second, ok := pool.Acquire("", nil, toolsEnabledFilter(true))
	if !ok || second.Identifier() != "acc4@example.com" {
		t.Fatalf("expected acc4 on proxy_2 while proxy_1 is busy, got ok=%v id=%q", ok, second.Identifier())
	}

	// Now both proxy_1 and proxy_2 are busy; a third request must not acquire acc2/acc3 on proxy_1.
	if third, ok := pool.Acquire("", nil, nil); ok {
		t.Fatalf("expected third acquire to fail while proxy_1 and proxy_2 are busy, got %q", third.Identifier())
	}

	// Releasing acc1 frees proxy_1 so acc2 can run.
	pool.Release(first.Identifier())
	third, ok := pool.Acquire("", nil, toolsEnabledFilter(false))
	if !ok || third.Identifier() != "acc2@example.com" {
		t.Fatalf("expected acc2 after proxy_1 released, got ok=%v id=%q", ok, third.Identifier())
	}
}

func TestPoolAcquireWaitQueuesForSameProxyAndWakesMatchingWaiter(t *testing.T) {
	pool := newSharedProxyPoolForTest(t, "1")

	// Occupy both proxies: acc1 holds proxy_1, acc4 holds proxy_2.
	acc1, ok := pool.Acquire("acc1@example.com", nil, nil)
	if !ok {
		t.Fatal("expected acc1 acquire")
	}
	acc4, ok := pool.Acquire("acc4@example.com", nil, nil)
	if !ok {
		t.Fatal("expected acc4 acquire")
	}

	proxy1Only := func(acc config.Account) bool { return acc.ProxyID == "proxy_1" }
	proxy2Only := func(acc config.Account) bool { return acc.ProxyID == "proxy_2" }

	w1Done := make(chan string, 1)
	w2Done := make(chan string, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	// Waiter 1 queues first for proxy_1; Waiter 2 queues second for proxy_2.
	go func() {
		acc, ok := pool.AcquireWait(ctx, "", nil, proxy1Only)
		if ok {
			w1Done <- acc.Identifier()
		}
	}()
	waitForWaitingCount(t, pool, 1)

	go func() {
		acc, ok := pool.AcquireWait(ctx, "", nil, proxy2Only)
		if ok {
			w2Done <- acc.Identifier()
		}
	}()
	waitForWaitingCount(t, pool, 2)

	// Releasing proxy_2 while proxy_1 is still busy must wake Waiter 2 immediately.
	pool.Release(acc4.Identifier())
	select {
	case id := <-w2Done:
		if id != "acc4@example.com" {
			t.Fatalf("expected waiter 2 to acquire acc4, got %q", id)
		}
	case <-time.After(400 * time.Millisecond):
		t.Fatal("waiter 2 stalled behind waiter 1 even though proxy_2 was released")
	}

	pool.Release(acc1.Identifier())
	select {
	case id := <-w1Done:
		if id == "" {
			t.Fatal("expected waiter 1 to acquire a proxy_1 account")
		}
	case <-time.After(400 * time.Millisecond):
		t.Fatal("waiter 1 did not wake after proxy_1 released")
	}
}

func TestPoolProxyMaxInflightZeroAllowsConcurrentSameProxy(t *testing.T) {
	pool := newSharedProxyPoolForTest(t, "0")

	var wg sync.WaitGroup
	got := make([]string, 0, 3)
	var mu sync.Mutex
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			acc, ok := pool.Acquire("", nil, func(a config.Account) bool { return a.ProxyID == "proxy_1" })
			if ok {
				mu.Lock()
				got = append(got, acc.Identifier())
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(got) != 3 {
		t.Fatalf("expected unlimited proxy_max_inflight=0 to allow 3 concurrent acquires on proxy_1, got %v", got)
	}
}

func TestPoolProxyMaxInflightTwoSpreadsAcrossIdleProxiesFirst(t *testing.T) {
	pool := newSharedProxyPoolForTest(t, "2")

	first, ok := pool.Acquire("", nil, nil)
	if !ok {
		t.Fatal("expected first acquire")
	}
	second, ok := pool.Acquire("", nil, nil)
	if !ok {
		t.Fatal("expected second acquire")
	}
	if first.ProxyID == second.ProxyID {
		t.Fatalf("expected second acquire to prefer idle proxy_2 instead of clustering on %q", first.ProxyID)
	}
	third, ok := pool.Acquire("", nil, nil)
	if !ok || third.ProxyID != "proxy_1" {
		t.Fatalf("expected third acquire to fall back to proxy_1 (limit=2), got ok=%v proxy=%q", ok, third.ProxyID)
	}
}

func TestPoolProxyCooldownBlocksAllAccountsAndFailsFast(t *testing.T) {
	pool := newSharedProxyPoolForTest(t, "1")
	now := time.Unix(1000, 0)
	pool.nowFunc = func() time.Time { return now }

	pool.SetProxyCooldown("proxy_1", 30*time.Second)
	if !pool.IsProxyCoolingDown("proxy_1") {
		t.Fatal("expected proxy_1 to be cooling down")
	}

	// Only acc4 (proxy_2) should be acquirable; all 3 accounts on proxy_1 are skipped.
	acc, ok := pool.Acquire("", nil, nil)
	if !ok || acc.Identifier() != "acc4@example.com" {
		t.Fatalf("expected acc4 on proxy_2 while proxy_1 cools down, got ok=%v id=%q", ok, acc.Identifier())
	}

	// AcquireWait restricted to proxy_1 must fail fast instead of hanging.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, ok := pool.AcquireWait(ctx, "", nil, func(a config.Account) bool { return a.ProxyID == "proxy_1" }); ok {
		t.Fatal("expected AcquireWait to return false when all matching proxies are cooling down")
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatalf("expected fast fail during proxy cooldown, took %s", time.Since(start))
	}

	// Once cooldown expires, proxy_1 accounts become schedulable again.
	now = now.Add(31 * time.Second)
	if pool.IsProxyCoolingDown("proxy_1") {
		t.Fatal("expected proxy_1 cooldown to expire")
	}
	acc, ok = pool.Acquire("", nil, func(a config.Account) bool { return a.ProxyID == "proxy_1" })
	if !ok || acc.ProxyID != "proxy_1" {
		t.Fatalf("expected proxy_1 account after cooldown expired, got ok=%v id=%q", ok, acc.Identifier())
	}
}

func TestPoolDirectGeminiAccountsShareExitBucket(t *testing.T) {
	t.Setenv("DS2API_ACCOUNT_MAX_INFLIGHT", "2")
	t.Setenv("DS2API_PROXY_MAX_INFLIGHT", "1")
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys":["k1"],
		"accounts":[
			{"email":"g1@example.com","provider":"gemini","cookies":"c1"},
			{"email":"g2@example.com","provider":"gemini","cookies":"c2"},
			{"email":"ds1@example.com","provider":"deepseek","token":"t1"},
			{"email":"ds2@example.com","provider":"deepseek","token":"t2"}
		]
	}`)
	pool := NewPool(config.LoadStore())

	geminiOnly := func(a config.Account) bool { return a.IsGemini() }
	dsOnly := func(a config.Account) bool { return a.IsDeepSeek() }

	g1, ok := pool.Acquire("", nil, geminiOnly)
	if !ok || g1.Identifier() != "g1@example.com" {
		t.Fatalf("expected g1, got ok=%v id=%q", ok, g1.Identifier())
	}
	// Second direct Gemini account must wait while g1 holds the shared __direct_gemini__ bucket.
	if g2, ok := pool.Acquire("", nil, geminiOnly); ok {
		t.Fatalf("expected second direct gemini account to be blocked by shared direct bucket, got %q", g2.Identifier())
	}

	// Direct DeepSeek accounts without proxy_id remain unaffected.
	ds1, ok := pool.Acquire("", nil, dsOnly)
	if !ok {
		t.Fatal("expected ds1 acquire")
	}
	ds2, ok := pool.Acquire("", nil, dsOnly)
	if !ok || ds2.Identifier() == ds1.Identifier() {
		t.Fatalf("expected second direct deepseek account to remain concurrent, got ok=%v id=%q", ok, ds2.Identifier())
	}
}

func TestPoolReleaseWithProxyPacingQueuesAndWakes(t *testing.T) {
	t.Setenv("DS2API_ACCOUNT_MAX_INFLIGHT", "1")
	t.Setenv("DS2API_ACCOUNT_MAX_QUEUE", "4")
	t.Setenv("DS2API_PROXY_MAX_INFLIGHT", "1")
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys":["k1"],
		"proxies":[{"id":"proxy_1","type":"http","host":"10.0.0.1","port":8080}],
		"accounts":[
			{"email":"g1@example.com","provider":"gemini","cookies":"c1","proxy_id":"proxy_1"},
			{"email":"g2@example.com","provider":"gemini","cookies":"c2","proxy_id":"proxy_1"}
		]
	}`)
	pool := NewPool(config.LoadStore())

	g1, ok := pool.Acquire("", nil, nil)
	if !ok {
		t.Fatal("expected g1 acquire")
	}
	pool.ReleaseWithProxyPacing(g1.Identifier(), 60*time.Millisecond)

	// Immediate non-blocking Acquire must respect the pacing window.
	if acc, ok := pool.Acquire("", nil, nil); ok {
		t.Fatalf("expected pacing window to block immediate acquire, got %q", acc.Identifier())
	}

	// AcquireWait must queue (not fail fast) and wake automatically once pacing clears.
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	g2, ok := pool.AcquireWait(ctx, "", nil, nil)
	if !ok {
		t.Fatal("expected AcquireWait to succeed after pacing window elapsed")
	}
	if time.Since(start) < 40*time.Millisecond {
		t.Fatalf("expected AcquireWait to respect pacing delay, returned in %s", time.Since(start))
	}
	if g2.Identifier() != "g2@example.com" {
		t.Fatalf("expected g2 after g1 rotated to tail, got %q", g2.Identifier())
	}
}
