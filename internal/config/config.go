package config

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"
)

type Config struct {
	Keys                    []string                      `json:"keys,omitempty"`
	APIKeys                 []APIKey                      `json:"api_keys,omitempty"`
	Accounts                []Account                     `json:"accounts,omitempty"`
	Proxies                 []Proxy                       `json:"proxies,omitempty"`
	ModelAliases            map[string]string             `json:"model_aliases,omitempty"`
	ModelRoutes             map[string][]ModelRouteTarget `json:"model_routes,omitempty"`
	ModelFallbackToDeepSeek bool                          `json:"model_fallback_to_deepseek,omitempty"`
	Admin                   AdminConfig                   `json:"admin,omitempty"`
	Runtime                 RuntimeConfig                 `json:"runtime,omitempty"`
	Responses               ResponsesConfig               `json:"responses,omitempty"`
	Embeddings              EmbeddingsConfig              `json:"embeddings,omitempty"`
	AutoDelete              AutoDeleteConfig              `json:"auto_delete"`
	CurrentInputFile        CurrentInputFileConfig        `json:"current_input_file,omitempty"`
	ThinkingInjection       ThinkingInjectionConfig       `json:"thinking_injection,omitempty"`
	ExpertTextFileInline    ExpertTextFileInlineConfig    `json:"expert_text_file_inline,omitempty"`
	ExpertPromptSegment     ExpertPromptSegmentConfig     `json:"expert_prompt_segment,omitempty"`
	AutoRouteVision         AutoRouteVisionConfig         `json:"auto_route_vision,omitempty"`
	ElasticPool             ElasticPoolConfig             `json:"elastic_pool,omitempty"`
	Codex                   CodexConfig                   `json:"codex,omitempty"`
	Muse                    MuseConfig                    `json:"muse,omitempty"`
	Grok                    GrokConfig                    `json:"grok,omitempty"`
	Vercel                  VercelConfig                  `json:"vercel,omitempty"`
	VercelSyncHash          string                        `json:"_vercel_sync_hash,omitempty"`
	VercelSyncTime          int64                         `json:"_vercel_sync_time,omitempty"`
	AdditionalFields        map[string]any                `json:"-"`
}

type CodexConfig struct {
	// Enabled is a pointer so "unset" is distinguishable from an explicit
	// false; an absent setting keeps the provider usable.
	Enabled            *bool  `json:"enabled,omitempty"`
	DefaultModel       string `json:"default_model,omitempty"`
	RefreshSkewSeconds int64  `json:"refresh_skew_seconds,omitempty"`
}

type MuseConfig struct {
	Enabled   *bool  `json:"enabled,omitempty"`
	WorkerURL string `json:"worker_url,omitempty"`
	Secret    string `json:"secret,omitempty"`
}

type GrokConfig struct {
	Enabled           *bool  `json:"enabled,omitempty"`
	CFClearance       string `json:"cf_clearance,omitempty"`
	UserAgent         string `json:"user_agent,omitempty"`
	DynamicStatsig    *bool  `json:"dynamic_statsig,omitempty"`
	EnableNSFW        *bool  `json:"enable_nsfw,omitempty"`
	ThinkingSummary   *bool  `json:"thinking_summary,omitempty"`
	ShowSearchSources *bool  `json:"show_search_sources,omitempty"`
	Temporary         *bool  `json:"temporary,omitempty"`
}

type Account struct {
	Name           string  `json:"name,omitempty"`
	Remark         string  `json:"remark,omitempty"`
	Email          string  `json:"email,omitempty"`
	Mobile         string  `json:"mobile,omitempty"`
	Password       string  `json:"password,omitempty"`
	Token          string  `json:"token,omitempty"`
	DeviceID       string  `json:"device_id,omitempty"`
	ProxyID        string  `json:"proxy_id,omitempty"`
	PoolType       string  `json:"pool_type,omitempty"`
	Locale         string  `json:"locale,omitempty"`
	Disabled       bool    `json:"disabled,omitempty"`
	DisabledReason string  `json:"disabled_reason,omitempty"`
	Banned         bool    `json:"banned,omitempty"`
	MutedUntil     float64 `json:"muted_until,omitempty"`
	// CooldownUntil 是本地风控冷却到期时间（Unix 秒）。
	// 与 MutedUntil 不同：MutedUntil 由上游下发，CooldownUntil 是我们自己
	// 在收到验证码挑战后主动设置的——挑战意味着风控已经盯上这个账号，
	// 继续用它只会把情况变得更糟。
	CooldownUntil      float64 `json:"cooldown_until,omitempty"`
	Provider           string  `json:"provider,omitempty"`
	Cookies            string  `json:"cookies,omitempty"`
	GrokTier           string  `json:"grok_tier,omitempty"`
	CodexRefreshToken  string  `json:"codex_refresh_token,omitempty"`
	CodexIDToken       string  `json:"codex_id_token,omitempty"`
	CodexExpiresAt     int64   `json:"codex_expires_at,omitempty"` // unix seconds
	CodexAccountID     string  `json:"codex_account_id,omitempty"`
	CodexPlanType      string  `json:"codex_plan_type,omitempty"`
	CodexAccountSource string  `json:"codex_account_source,omitempty"`
}

type APIKey struct {
	Key          string   `json:"key"`
	Name         string   `json:"name,omitempty"`
	Remark       string   `json:"remark,omitempty"`
	ToolsEnabled bool     `json:"tools_enabled,omitempty"`
	Accounts     []string `json:"accounts,omitempty"`     // identifier; empty = all
	Models       []string `json:"models,omitempty"`       // canonical names; empty = all
	QuotaTokens  int64    `json:"quota_tokens,omitempty"` // 0 = unlimited
}

type Proxy struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Type     string `json:"type,omitempty"`
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	// Rotate makes the entry a rotating proxy source ("proxy xoay"). When set,
	// Host/Port/Username/Password are ignored and the runtime fetches a fresh
	// exit node from the provider API through internal/proxyrotate.
	Rotate *RotateProxyConfig `json:"rotate,omitempty"`
}

// IsRotating reports whether this entry resolves its endpoint at runtime.
func (p Proxy) IsRotating() bool { return p.Rotate != nil }

func NormalizeProxy(p Proxy) Proxy {
	p.ID = strings.TrimSpace(p.ID)
	p.Name = strings.TrimSpace(p.Name)
	p.Type = strings.ToLower(strings.TrimSpace(p.Type))
	p.Host = strings.TrimSpace(p.Host)
	p.Username = strings.TrimSpace(p.Username)
	p.Password = strings.TrimSpace(p.Password)
	if p.Rotate != nil {
		rotate := NormalizeRotateProxy(p.Rotate)
		p.Rotate = rotate
		if p.Type == "" {
			p.Type = rotate.Protocol
		}
		// A rotating entry has no fixed address: keeping a stale host/port
		// around would make the admin view ambiguous.
		p.Host = ""
		p.Port = 0
		p.Username = ""
		p.Password = ""
	}
	if p.ID == "" {
		p.ID = StableProxyID(p)
	}
	if p.Name == "" && p.Host != "" && p.Port > 0 {
		p.Name = fmt.Sprintf("%s:%d", p.Host, p.Port)
	}
	if p.Name == "" && p.Rotate != nil {
		p.Name = "rotate:" + p.Rotate.Provider + "/" + p.Rotate.Network
	}
	return p
}

func StableProxyID(p Proxy) string {
	if p.Rotate != nil {
		return rotateStableProxyID(*NormalizeRotateProxy(p.Rotate))
	}
	sum := sha1.Sum([]byte(strings.ToLower(strings.TrimSpace(p.Type)) + "|" + strings.ToLower(strings.TrimSpace(p.Host)) + "|" + fmt.Sprintf("%d", p.Port) + "|" + strings.TrimSpace(p.Username)))
	return "proxy_" + hex.EncodeToString(sum[:6])
}

func (c *Config) ClearAccountTokens() {
	if c == nil {
		return
	}
	for i := range c.Accounts {
		c.Accounts[i].Token = ""
		// Note: CodexRefreshToken and Gemini Cookies are persistent long-term credentials and must not be cleared here.
	}
}

func (c *Config) NormalizeCredentials() {
	if c == nil {
		return
	}
	normalizedAPIKeys := normalizeAPIKeys(c.APIKeys)
	if len(normalizedAPIKeys) > 0 {
		c.APIKeys = normalizedAPIKeys
		c.Keys = apiKeysToStrings(c.APIKeys)
	} else {
		c.Keys = normalizeKeys(c.Keys)
		c.APIKeys = apiKeysFromStrings(c.Keys, nil)
	}

	for i := range c.Accounts {
		c.Accounts[i].Name = strings.TrimSpace(c.Accounts[i].Name)
		c.Accounts[i].Remark = strings.TrimSpace(c.Accounts[i].Remark)
		c.Accounts[i].DeviceID = strings.TrimSpace(c.Accounts[i].DeviceID)
		c.Accounts[i].Locale = strings.TrimSpace(c.Accounts[i].Locale)
		c.Accounts[i].PoolType = NormalizePoolType(c.Accounts[i].PoolType)
		c.Accounts[i].Token = CleanWrappedToken(c.Accounts[i].Token)
		if c.Accounts[i].IsCodex() {
			c.Accounts[i].Provider = "codex"
			c.Accounts[i].CodexRefreshToken = strings.TrimSpace(c.Accounts[i].CodexRefreshToken)
			c.Accounts[i].CodexAccountID = strings.TrimSpace(c.Accounts[i].CodexAccountID)
			c.Accounts[i].CodexIDToken = strings.TrimSpace(c.Accounts[i].CodexIDToken)
			if c.Accounts[i].Email == "" && c.Accounts[i].Name == "" && c.Accounts[i].CodexAccountID != "" {
				c.Accounts[i].Name = "codex:" + c.Accounts[i].CodexAccountID
			}
		}
		if c.Accounts[i].IsMuse() {
			c.Accounts[i].Provider = "muse"
			c.Accounts[i].Cookies = strings.TrimSpace(c.Accounts[i].Cookies)
			if c.Accounts[i].Email == "" && c.Accounts[i].Name == "" {
				c.Accounts[i].Name = fmt.Sprintf("muse_%d", i+1)
			}
		}
		if c.Accounts[i].IsGrok() {
			c.Accounts[i].Provider = "grok"
			c.Accounts[i].Cookies = strings.TrimSpace(c.Accounts[i].Cookies)
			if c.Accounts[i].Cookies == "" && c.Accounts[i].Token != "" {
				c.Accounts[i].Cookies = c.Accounts[i].Token
			}
			c.Accounts[i].GrokTier = NormalizeGrokTier(c.Accounts[i].GrokTier)
			if c.Accounts[i].Email == "" && c.Accounts[i].Name == "" {
				c.Accounts[i].Name = fmt.Sprintf("grok_%d", i+1)
			}
		}
	}

	c.Vercel = NormalizeVercelConfig(c.Vercel)
	c.normalizeModelAliases()
	c.normalizeModelRoutes()
}

// DropInvalidAccounts removes accounts that cannot be addressed by admin APIs
// (no email and no normalizable mobile). This prevents legacy token-only
// records from becoming orphaned empty entries after token stripping.
func (c *Config) DropInvalidAccounts() {
	if c == nil || len(c.Accounts) == 0 {
		return
	}
	kept := make([]Account, 0, len(c.Accounts))
	for _, acc := range c.Accounts {
		if acc.Identifier() == "" {
			continue
		}
		kept = append(kept, acc)
	}
	c.Accounts = kept
}

func (c *Config) normalizeModelAliases() {
	if c == nil {
		return
	}

	aliases := map[string]string{}
	for k, v := range c.ModelAliases {
		key := strings.TrimSpace(lower(k))
		val := strings.TrimSpace(lower(v))
		if key == "" || val == "" {
			continue
		}
		aliases[key] = val
	}
	if len(aliases) == 0 {
		c.ModelAliases = nil
	} else {
		c.ModelAliases = aliases
	}
}

type AdminConfig struct {
	PasswordHash      string `json:"password_hash,omitempty"`
	JWTExpireHours    int    `json:"jwt_expire_hours,omitempty"`
	JWTValidAfterUnix int64  `json:"jwt_valid_after_unix,omitempty"`
}

type RuntimeConfig struct {
	AccountMaxInflight         int  `json:"account_max_inflight,omitempty"`
	AccountMaxQueue            int  `json:"account_max_queue,omitempty"`
	GlobalMaxInflight          int  `json:"global_max_inflight,omitempty"`
	TokenRefreshIntervalHours  int  `json:"token_refresh_interval_hours,omitempty"`
	ProxyMaxInflight           *int `json:"proxy_max_inflight,omitempty"`
	GeminiProxyCooldownSeconds *int `json:"gemini_proxy_cooldown_seconds,omitempty"`
	GeminiProxyPacingSeconds   *int `json:"gemini_proxy_pacing_seconds,omitempty"`
}

type ResponsesConfig struct {
	StoreTTLSeconds int `json:"store_ttl_seconds,omitempty"`
}

type EmbeddingsConfig struct {
	Provider string `json:"provider,omitempty"`
}

type AutoDeleteConfig struct {
	Mode     string `json:"mode,omitempty"`
	Sessions bool   `json:"sessions,omitempty"`
}

type CurrentInputFileConfig struct {
	Enabled  *bool `json:"enabled,omitempty"`
	MinChars int   `json:"min_chars,omitempty"`
}

type ThinkingInjectionConfig struct {
	Enabled *bool  `json:"enabled,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
}

type ExpertPromptSegmentConfig struct {
	Enabled  *bool `json:"enabled,omitempty"`
	MaxChars int   `json:"max_chars,omitempty"`
}

type ExpertTextFileInlineConfig struct {
	Enabled           *bool    `json:"enabled,omitempty"`
	MaxFileBytes      int      `json:"max_file_bytes,omitempty"`
	AllowedExtensions []string `json:"allowed_extensions,omitempty"`
}

type AutoRouteVisionConfig struct {
	Enabled *bool `json:"enabled,omitempty"`
}

// ElasticPoolConfig 控制弹性号池行为。
// 开启后按 config.Accounts 原始顺序在未禁言账号中启用前 N 个，
// 其余禁用；封号(muted)账号一律禁用且不占名额。
// PerPool=false 时所有账号共用 GlobalCount；PerPool=true 时
// default/no_tools/tools_only 三种号池类型分别使用各自的 Count。
type ElasticPoolConfig struct {
	Enabled        bool `json:"enabled,omitempty"`
	PerPool        bool `json:"per_pool,omitempty"`
	GlobalCount    int  `json:"global_count,omitempty"`
	DefaultCount   int  `json:"default_count,omitempty"`
	NoToolsCount   int  `json:"no_tools_count,omitempty"`
	ToolsOnlyCount int  `json:"tools_only_count,omitempty"`
}

type VercelConfig struct {
	Token     string `json:"token,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	TeamID    string `json:"team_id,omitempty"`
}

func NormalizeVercelConfig(v VercelConfig) VercelConfig {
	return VercelConfig{
		Token:     strings.TrimSpace(v.Token),
		ProjectID: strings.TrimSpace(v.ProjectID),
		TeamID:    strings.TrimSpace(v.TeamID),
	}
}

func (c *Config) ClearVercelCredentials() {
	if c == nil {
		return
	}
	c.Vercel = VercelConfig{}
}
