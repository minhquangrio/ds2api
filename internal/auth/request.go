package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"ds2api/internal/account"
	"ds2api/internal/config"
)

type ctxKey string

const authCtxKey ctxKey = "auth_context"

const toolsDisabledCtxKey ctxKey = "tools_disabled"

var (
	ErrUnauthorized      = errors.New("unauthorized: missing auth token")
	ErrAccountNotAllowed = errors.New("target account is not assigned to this API key")
	ErrNoAccount         = errors.New("no accounts configured or all accounts are busy")
	ErrNoProviderAccount = errors.New("no accounts configured for requested provider")
	ErrAllAccountsBusy   = errors.New("all accounts are busy")
)

func MapAuthStatus(err error) (int, string) {
	if err == nil {
		return http.StatusOK, ""
	}
	switch {
	case errors.Is(err, ErrUnauthorized):
		return http.StatusUnauthorized, "Unauthorized"
	case errors.Is(err, ErrAccountNotAllowed):
		return http.StatusForbidden, "Target account is not assigned to this API key"
	case errors.Is(err, ErrModelNotAllowed):
		return http.StatusForbidden, "Requested model is not allowed for this API key"
	case errors.Is(err, ErrQuotaExceeded):
		return http.StatusTooManyRequests, err.Error()
	case errors.Is(err, ErrNoProviderAccount):
		return http.StatusBadRequest, "No accounts configured for requested provider"
	case errors.Is(err, ErrNoAccount), errors.Is(err, ErrAllAccountsBusy):
		return http.StatusTooManyRequests, "No accounts configured or all accounts are busy"
	default:
		return http.StatusInternalServerError, err.Error()
	}
}

type RequestAuth struct {
	UseConfigToken  bool
	Provider        string
	DeepSeekToken   string
	CallerID        string
	AccountID       string
	TargetAccount   string
	TargetTier      string
	Account         config.Account
	TriedAccounts   map[string]bool
	TriedProxies    map[string]bool
	ToolsEnabled    bool
	AllowedAccounts map[string]struct{}
	resolver        *Resolver
}

type LoginFunc func(ctx context.Context, acc config.Account) (string, error)
type PostLoginFunc func(ctx context.Context, a *RequestAuth)

type Resolver struct {
	Store     *config.Store
	Pool      *account.Pool
	Login     LoginFunc
	PostLogin PostLoginFunc

	mu               sync.Mutex
	tokenRefreshedAt map[string]time.Time
}

func NewResolver(store *config.Store, pool *account.Pool, login LoginFunc) *Resolver {
	return &Resolver{
		Store:            store,
		Pool:             pool,
		Login:            login,
		tokenRefreshedAt: map[string]time.Time{},
	}
}

func accountAllowed(allowed map[string]struct{}, acc config.Account) bool {
	if len(allowed) == 0 {
		return true
	}
	if id := acc.Identifier(); id != "" {
		if _, ok := allowed[id]; ok {
			return true
		}
	}
	if email := acc.Email; email != "" {
		if _, ok := allowed[email]; ok {
			return true
		}
	}
	return false
}

func countAllowedAccountsForProviderTier(accounts []config.Account, provider, tier string, allowed map[string]struct{}) int {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" {
		p = "deepseek"
	}
	count := 0
	for _, acc := range accounts {
		if acc.AccountProvider() == p && accountAllowed(allowed, acc) {
			if p == "grok" && tier != "" && !acc.MatchesGrokTier(tier) {
				continue
			}
			count++
		}
	}
	return count
}

func countConfiguredAccountsForProvider(accounts []config.Account, provider string) int {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" {
		p = "deepseek"
	}
	count := 0
	for _, acc := range accounts {
		if acc.AccountProvider() == p {
			count++
		}
	}
	return count
}

func (r *Resolver) Determine(req *http.Request) (*RequestAuth, error) {
	return r.DetermineForProvider(req, "")
}

func (r *Resolver) DetermineForProvider(req *http.Request, provider string) (*RequestAuth, error) {
	callerKey := extractCallerToken(req)
	if callerKey == "" {
		return nil, ErrUnauthorized
	}
	callerID := callerTokenID(callerKey)
	ctx := req.Context()
	effectiveProvider := strings.ToLower(strings.TrimSpace(provider))
	if headerProvider := strings.ToLower(strings.TrimSpace(req.Header.Get("X-Ds2-Target-Provider"))); headerProvider != "" {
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
	targetTier := strings.ToLower(strings.TrimSpace(req.Header.Get("X-Ds2-Target-Tier")))
	toolsEnabled := r.Store.APIKeyToolsEnabled(callerKey)
	policy := r.Store.APIKeyPolicy(callerKey)
	a, err := r.acquireManagedRequestAuthByProvider(ctx, callerID, target, effectiveProvider, targetTier, toolsEnabled, policy)
	if err != nil {
		return nil, err
	}
	return a, nil
}

func (r *Resolver) acquireManagedRequestAuthByProvider(ctx context.Context, callerID, target, provider, targetTier string, toolsEnabled bool, policy config.KeyPolicy) (*RequestAuth, error) {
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
			if r.Store.ModelFallbackToDeepSeek() {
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
		if !r.Store.MuseEnabled() {
			return nil, ErrNoProviderAccount
		}
		if countConfiguredAccountsForProvider(r.Store.Accounts(), "muse") == 0 {
			return nil, ErrNoProviderAccount
		}
	}

	if effectiveProvider == "grok" {
		if !r.Store.GrokEnabled() {
			return nil, ErrNoProviderAccount
		}
		if countConfiguredAccountsForProvider(r.Store.Accounts(), "grok") == 0 {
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
		acc, ok := r.Pool.AcquireWait(ctx, target, tried, filter)
		if !ok {
			if !waitedProxyCooldown && effectiveProvider == "gemini" && target == "" && ctx.Err() == nil {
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

// DetermineCaller resolves caller identity without acquiring any pooled account.
// Use this for local-cache lookup routes that only need tenant isolation.
func (r *Resolver) DetermineCaller(req *http.Request) (*RequestAuth, error) {
	callerKey := extractCallerToken(req)
	if callerKey == "" {
		return nil, ErrUnauthorized
	}
	callerID := callerTokenID(callerKey)
	a := &RequestAuth{
		UseConfigToken: false,
		CallerID:       callerID,
		resolver:       r,
		TriedAccounts:  map[string]bool{},
	}
	if r == nil || r.Store == nil || !r.Store.HasAPIKey(callerKey) {
		a.DeepSeekToken = callerKey
	}
	return a, nil
}

func WithAuth(ctx context.Context, a *RequestAuth) context.Context {
	return context.WithValue(ctx, authCtxKey, a)
}

func FromContext(ctx context.Context) (*RequestAuth, bool) {
	v := ctx.Value(authCtxKey)
	a, ok := v.(*RequestAuth)
	return a, ok
}

// ToolsEnabledForRequest reports whether tool-call prompt injection should
// happen for the caller behind req. Managed API keys with tools_enabled=false
// disable injection; direct-token callers and missing/unknown keys keep the
// default (enabled) behavior.
func (r *Resolver) ToolsEnabledForRequest(req *http.Request) bool {
	callerKey := extractCallerToken(req)
	if callerKey == "" {
		return true
	}
	if r == nil || r.Store == nil || !r.Store.HasAPIKey(callerKey) {
		return true
	}
	return r.Store.APIKeyToolsEnabled(callerKey)
}

// WithToolsDisabled stores a flag in the context so downstream consumers
// (e.g. current-input-file tool transcript generation) can skip tool handling.
func WithToolsDisabled(ctx context.Context) context.Context {
	return context.WithValue(ctx, toolsDisabledCtxKey, true)
}

// ToolsDisabledFromContext returns true when the caller's API key has
// tools_enabled=false and the request context was marked accordingly.
func ToolsDisabledFromContext(ctx context.Context) bool {
	v := ctx.Value(toolsDisabledCtxKey)
	b, _ := v.(bool)
	return b
}

func (r *Resolver) loginAndPersist(ctx context.Context, a *RequestAuth) error {
	token, err := r.Login(ctx, a.Account)
	if err != nil {
		return err
	}
	a.Account.Token = token
	a.DeepSeekToken = token
	r.markTokenRefreshedNow(a.AccountID)
	if err := r.Store.UpdateAccountToken(a.AccountID, token); err != nil {
		return err
	}
	if r.PostLogin != nil {
		r.PostLogin(ctx, a)
	}
	return nil
}

func (r *Resolver) RefreshToken(ctx context.Context, a *RequestAuth) bool {
	if !a.UseConfigToken || a.AccountID == "" {
		return false
	}
	if strings.TrimSpace(a.Account.Password) == "" {
		config.Logger.Warn("[refresh_token] cannot refresh passwordless account", "account", a.AccountID)
		return false
	}
	_ = r.Store.UpdateAccountToken(a.AccountID, "")
	a.Account.Token = ""
	if err := r.loginAndPersist(ctx, a); err != nil {
		config.Logger.Error("[refresh_token] failed", "account", a.AccountID, "error", err)
		return false
	}
	return true
}

func (r *Resolver) MarkTokenInvalid(a *RequestAuth) {
	if !a.UseConfigToken || a.AccountID == "" {
		return
	}
	a.Account.Token = ""
	a.DeepSeekToken = ""
	r.clearTokenRefreshMark(a.AccountID)
	_ = r.Store.UpdateAccountToken(a.AccountID, "")
}

// SetAccountMutedUntil 持久化账号禁言到期时间。
// 与 DisableAccount 不同，这只是临时禁用，到期后号池会自动恢复调度。
// 当弹性号池开启时，封号后立即在同一个事务内触发 ReconcileElasticPool
// 补位：被封账号让出名额，按原始顺序从后面的休眠账号中启用一个补上。
func (r *Resolver) SetAccountMutedUntil(a *RequestAuth, muteUntil float64) {
	if !a.UseConfigToken || a.AccountID == "" || muteUntil <= 0 {
		return
	}
	identifier := a.AccountID
	if err := r.Store.Update(func(c *config.Config) error {
		for i := range c.Accounts {
			if c.Accounts[i].Identifier() != identifier {
				continue
			}
			c.Accounts[i].MutedUntil = muteUntil
			break
		}
		if c.ElasticPool.Enabled {
			account.ReconcileElasticPool(c)
		}
		return nil
	}); err != nil {
		config.Logger.Error("[muted_account] failed to persist muted_until", "account", identifier, "error", err)
		return
	}
	a.Account.MutedUntil = muteUntil
	if r.Pool != nil {
		r.Pool.Reset()
	}
	config.Logger.Info("[muted_account] account muted until", "account", identifier, "mute_until", muteUntil)
}

// SetAccountCooldownUntil ghi cooldown_until vào config store. Mirror đúng
// persistCooldownUntil của deepseek/client/client_auth.go.
func (r *Resolver) SetAccountCooldownUntil(a *RequestAuth, d time.Duration) {
	if r == nil || a == nil || !a.UseConfigToken || a.AccountID == "" || d <= 0 {
		return
	}
	until := float64(time.Now().Add(d).Unix())
	identifier := a.AccountID

	if err := r.Store.Update(func(c *config.Config) error {
		for i := range c.Accounts {
			if c.Accounts[i].Identifier() == identifier {
				c.Accounts[i].CooldownUntil = until
				break
			}
		}
		if c.ElasticPool.Enabled {
			account.ReconcileElasticPool(c)
		}
		return nil
	}); err != nil {
		config.Logger.Error("[gemini_cooldown] failed to persist cooldown_until",
			"account", identifier, "error", err)
		return
	}

	a.Account.CooldownUntil = until

	// KHÔNG gọi r.Pool.Reset() ở đây.
	// Pool.Reset() xoá p.inUse (phá vỡ đếm lease đang in-flight) và
	// drainWaitersLocked() (thundering herd). Không cần thiết: Pool.tryAcquire()
	// đọc store.FindAccount() tươi ở mỗi lần acquire rồi tự kiểm tra IsSchedulable().
	config.Logger.Warn("[gemini_cooldown] account cooling down after upstream throttle",
		"account", identifier, "duration", d.String(), "until", until)
}

// SetAccountBanned 将账号标记为被上游停用（USER_IS_BANNED）。
// 手动启用或启用全部账号不会解除该状态；只有成功刷新 token 后才会在 Login 中清除。
func (r *Resolver) SetAccountBanned(a *RequestAuth, reason string) {
	if !a.UseConfigToken || a.AccountID == "" {
		return
	}
	if strings.TrimSpace(reason) == "" {
		reason = "账户已被停用"
	}
	identifier := a.AccountID
	if err := r.Store.Update(func(c *config.Config) error {
		for i := range c.Accounts {
			if c.Accounts[i].Identifier() != identifier {
				continue
			}
			c.Accounts[i].Banned = true
			c.Accounts[i].Disabled = true
			c.Accounts[i].DisabledReason = reason
			break
		}
		if c.ElasticPool.Enabled {
			account.ReconcileElasticPool(c)
		}
		return nil
	}); err != nil {
		config.Logger.Error("[banned_account] failed to persist banned state", "account", identifier, "error", err)
		return
	}
	a.Account.Banned = true
	a.Account.Disabled = true
	a.Account.DisabledReason = reason
	if r.Pool != nil {
		r.Pool.Reset()
	}
	config.Logger.Warn("[banned_account] account disabled after USER_IS_BANNED", "account", identifier, "reason", reason)
}

func (r *Resolver) SwitchAccount(ctx context.Context, a *RequestAuth) bool {
	return r.SwitchAccountWait(ctx, a, 0)
}

// SwitchAccountWait switches to another eligible account, optionally waiting up
// to maxWait for busy/paced proxies before falling back to another clean account
// on a briefly cooled-down shared proxy.
func (r *Resolver) SwitchAccountWait(ctx context.Context, a *RequestAuth, maxWait time.Duration) bool {
	if r == nil || a == nil || !a.UseConfigToken {
		return false
	}
	if strings.TrimSpace(a.TargetAccount) != "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if a.TriedAccounts == nil {
		a.TriedAccounts = map[string]bool{}
	}
	if a.AccountID != "" {
		a.TriedAccounts[a.AccountID] = true
		r.Pool.Release(a.AccountID)
	}
	effectiveProvider := a.Provider
	if effectiveProvider == "" {
		effectiveProvider = a.Account.AccountProvider()
	}
	baseFilter := account.AccountFilter(func(acc config.Account) bool {
		if effectiveProvider == "grok" && a.TargetTier != "" && !acc.MatchesGrokTier(a.TargetTier) {
			return false
		}
		return acc.MatchesPoolType(a.ToolsEnabled) &&
			acc.AccountProvider() == effectiveProvider &&
			accountAllowed(a.AllowedAccounts, acc)
	})
	diffProxyFilter := account.AccountFilter(func(acc config.Account) bool {
		if len(a.TriedProxies) > 0 {
			if pid := account.EffectiveProxyID(acc); pid != "" && a.TriedProxies[pid] {
				return false
			}
		}
		return baseFilter(acc)
	})

	tryAcquireLoop := func(waitCtx context.Context, filter account.AccountFilter, allowWait bool) bool {
		for {
			var (
				acc config.Account
				ok  bool
			)
			if allowWait {
				acc, ok = r.Pool.AcquireWait(waitCtx, "", a.TriedAccounts, filter)
			} else {
				acc, ok = r.Pool.Acquire("", a.TriedAccounts, filter)
			}
			if !ok {
				return false
			}
			a.Account = acc
			a.AccountID = acc.Identifier()
			if err := r.ensureManagedToken(ctx, a); err != nil {
				a.TriedAccounts[a.AccountID] = true
				r.Pool.Release(a.AccountID)
				continue
			}
			return true
		}
	}

	if maxWait <= 0 {
		return tryAcquireLoop(ctx, diffProxyFilter, false)
	}

	deadline := time.Now().Add(maxWait)
	phase1Ctx, cancel1 := context.WithDeadline(ctx, deadline)
	ok := tryAcquireLoop(phase1Ctx, diffProxyFilter, true)
	cancel1()
	if ok || ctx.Err() != nil {
		return ok
	}

	if len(a.TriedProxies) == 0 {
		return false
	}
	waitDur, found := r.Pool.EarliestProxyWait(a.TriedAccounts, baseFilter)
	if !found || time.Now().Add(waitDur).After(deadline) {
		return false
	}
	if waitDur > 0 {
		timer := time.NewTimer(waitDur + 15*time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
	a.TriedProxies = map[string]bool{}
	phase2Ctx, cancel2 := context.WithDeadline(ctx, deadline)
	defer cancel2()
	return tryAcquireLoop(phase2Ctx, baseFilter, true)
}

func (a *RequestAuth) SwitchAccount(ctx context.Context) bool {
	if a == nil || a.resolver == nil {
		return false
	}
	return a.resolver.SwitchAccount(ctx, a)
}

// SwitchAccountWait switches to another eligible account, waiting up to maxWait
// when proxies are briefly busy or cooling down.
func (a *RequestAuth) SwitchAccountWait(ctx context.Context, maxWait time.Duration) bool {
	if a == nil || a.resolver == nil {
		return false
	}
	return a.resolver.SwitchAccountWait(ctx, a, maxWait)
}

// CoolDown đặt cooldown cho account hiện tại. Đối xứng với SwitchAccount,
// để package geminiweb không cần chạm vào resolver (trường unexported).
func (a *RequestAuth) CoolDown(d time.Duration) bool {
	if a == nil || a.resolver == nil || !a.UseConfigToken || a.AccountID == "" || d <= 0 {
		return false
	}
	a.resolver.SetAccountCooldownUntil(a, d)
	return true
}

// CoolDownProxy marks the current account's proxy as excluded for this request
// and cools it down in the shared pool for d so concurrent pools also avoid it.
func (a *RequestAuth) CoolDownProxy(d time.Duration) bool {
	if a == nil || !a.UseConfigToken {
		return false
	}
	pid := account.EffectiveProxyID(a.Account)
	if pid == "" {
		return false
	}
	if a.TriedProxies == nil {
		a.TriedProxies = map[string]bool{}
	}
	a.TriedProxies[pid] = true
	if d > 0 && a.resolver != nil && a.resolver.Pool != nil {
		a.resolver.Pool.SetProxyCooldown(pid, d)
	}
	return true
}

func (r *Resolver) Release(a *RequestAuth) {
	if a == nil || !a.UseConfigToken || a.AccountID == "" {
		return
	}
	if a.Account.IsGemini() && r.Store != nil {
		if sec := r.Store.RuntimeGeminiProxyPacingSeconds(); sec > 0 {
			r.Pool.ReleaseWithProxyPacing(a.AccountID, time.Duration(sec)*time.Second)
			return
		}
	}
	r.Pool.Release(a.AccountID)
}

func extractCallerToken(req *http.Request) string {
	authHeader := strings.TrimSpace(req.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
		token := strings.TrimSpace(authHeader[7:])
		if token != "" {
			return token
		}
	}
	if key := strings.TrimSpace(req.Header.Get("x-api-key")); key != "" {
		return key
	}
	// Gemini/Google clients commonly send API key via x-goog-api-key.
	if key := strings.TrimSpace(req.Header.Get("x-goog-api-key")); key != "" {
		return key
	}
	// Gemini AI Studio compatibility: allow query key fallback only when no
	// header-based credential is present.
	if key := strings.TrimSpace(req.URL.Query().Get("key")); key != "" {
		return key
	}
	return strings.TrimSpace(req.URL.Query().Get("api_key"))
}

func CallerTokenID(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token))
	return "caller:" + hex.EncodeToString(sum[:8])
}

func callerTokenID(token string) string {
	return CallerTokenID(token)
}

func (r *Resolver) ensureManagedToken(ctx context.Context, a *RequestAuth) error {
	if a.Account.IsGemini() || a.Provider == "gemini" {
		if strings.TrimSpace(a.Account.Cookies) == "" {
			return errors.New("gemini account missing cookies")
		}
		return nil
	}
	if a.Account.IsMuse() || a.Provider == "muse" {
		if strings.TrimSpace(a.Account.Cookies) == "" {
			return errors.New("muse account missing cookies")
		}
		return nil
	}
	if a.Account.IsGrok() || a.Provider == "grok" {
		if strings.TrimSpace(a.Account.Cookies) == "" && strings.TrimSpace(a.Account.Token) == "" {
			return errors.New("grok account missing SSO token/cookies")
		}
		return nil
	}
	if a.Account.IsCodex() || a.Provider == "codex" {
		return ensureCodexToken(ctx, a, r.Store)
	}
	if strings.TrimSpace(a.Account.Token) != "" {
		cleaned := config.CleanWrappedToken(a.Account.Token)
		if cleaned != a.Account.Token {
			a.Account.Token = cleaned
			if r.Store != nil {
				_ = r.Store.UpdateAccountToken(a.Account.Identifier(), cleaned)
			}
		}
	}
	if strings.TrimSpace(a.Account.Token) == "" {
		if strings.TrimSpace(a.Account.Cookies) != "" && strings.TrimSpace(a.Account.Password) == "" {
			return errors.New("deepseek cookie session missing token (please provide cookies or token)")
		}
		return r.loginAndPersist(ctx, a)
	}
	if r.shouldForceRefresh(a.Account) {
		if err := r.loginAndPersist(ctx, a); err != nil {
			return err
		}
		return nil
	}
	a.DeepSeekToken = a.Account.Token
	return nil
}

func (r *Resolver) shouldForceRefresh(acc config.Account) bool {
	if r == nil || r.Store == nil {
		return false
	}
	accountID := acc.Identifier()
	if strings.TrimSpace(accountID) == "" {
		return false
	}
	if strings.TrimSpace(acc.Password) == "" {
		return false
	}
	intervalHours := r.Store.RuntimeTokenRefreshIntervalHours()
	if intervalHours <= 0 {
		return false
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	last, ok := r.tokenRefreshedAt[accountID]
	if !ok || last.IsZero() {
		r.tokenRefreshedAt[accountID] = now
		return false
	}
	return now.Sub(last) >= time.Duration(intervalHours)*time.Hour
}

func (r *Resolver) markTokenRefreshedNow(accountID string) {
	if strings.TrimSpace(accountID) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tokenRefreshedAt[accountID] = time.Now()
}

func (r *Resolver) clearTokenRefreshMark(accountID string) {
	if strings.TrimSpace(accountID) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tokenRefreshedAt, accountID)
}
