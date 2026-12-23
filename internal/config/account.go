package config

import (
	"encoding/json"
	"strings"
	"time"
)

// CleanWrappedToken extracts the raw token string if it was stored as a JSON object
// like {"value":"...","__version":"0"} or with Bearer prefix/quotes.
func CleanWrappedToken(s string) string {
	for i := 0; i < 5; i++ {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(strings.ToLower(s), "bearer ") {
			s = strings.TrimSpace(s[7:])
		}
		s = strings.Trim(s, `"'`)
		s = strings.TrimSpace(s)
		if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
			return s
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(s), &obj); err == nil && len(obj) > 0 {
			found := false
			for _, k := range []string{"value", "token", "userToken", "usertoken", "access_token", "authToken", "auth_token"} {
				if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
					s = v
					found = true
					break
				}
			}
			if found {
				continue
			}
		}
		break
	}
	return s
}

const (
	// PoolTypeDefault 允许无工具调用和含工具调用的请求使用此账号。
	PoolTypeDefault = "default"
	// PoolTypeNoTools 仅允许无工具调用的请求使用此账号。
	// tools_enabled=true 的 API 密钥不会调度到此账号。
	PoolTypeNoTools = "no_tools"
	// PoolTypeToolsOnly 仅允许含工具调用的请求使用此账号。
	// tools_enabled=false 的 API 密钥不会调度到此账号。
	PoolTypeToolsOnly = "tools_only"
)

func (a Account) Identifier() string {
	if strings.TrimSpace(a.Email) != "" {
		return strings.TrimSpace(a.Email)
	}
	if mobile := NormalizeMobileForStorage(a.Mobile); mobile != "" {
		return mobile
	}
	if strings.TrimSpace(a.Name) != "" {
		return strings.TrimSpace(a.Name)
	}
	if a.IsCodex() && strings.TrimSpace(a.CodexAccountID) != "" {
		return "codex:" + strings.TrimSpace(a.CodexAccountID)
	}
	return ""
}

// AccountProvider returns "gemini", "codex", "muse", "grok", or "deepseek" (defaults to "deepseek").
func (a Account) AccountProvider() string {
	p := strings.ToLower(strings.TrimSpace(a.Provider))
	if p == "codex" || a.CodexRefreshToken != "" || a.CodexAccountID != "" {
		return "codex"
	}
	if p == "gemini" {
		return "gemini"
	}
	if p == "muse" {
		return "muse"
	}
	if p == "grok" {
		return "grok"
	}
	if p == "" {
		return "deepseek"
	}
	return p
}

// IsGemini reports whether the account is a Gemini Web account.
func (a Account) IsGemini() bool {
	return a.AccountProvider() == "gemini"
}

// IsCodex reports whether the account is a Codex account.
func (a Account) IsCodex() bool {
	return a.AccountProvider() == "codex"
}

// IsMuse reports whether the account is a Muse.ai account.
func (a Account) IsMuse() bool {
	return a.AccountProvider() == "muse"
}

// IsGrok reports whether the account is a Grok account.
func (a Account) IsGrok() bool {
	return a.AccountProvider() == "grok"
}

// IsDeepSeek reports whether the account is a DeepSeek account.
func (a Account) IsDeepSeek() bool {
	return a.AccountProvider() == "deepseek"
}

// IsEnabled reports whether the account is eligible for scheduling.
// Disabled accounts are skipped by the pool.
func (a Account) IsEnabled() bool {
	return !a.Disabled
}

// IsMuted reports whether the account is currently muted (banned from chatting).
// Returns true only when MutedUntil is set and has not yet expired.
func (a Account) IsMuted() bool {
	if a.MutedUntil <= 0 {
		return false
	}
	return a.MutedUntil > float64(time.Now().Unix())
}

// IsBanned reports whether the account has been suspended by upstream
// (USER_IS_BANNED). A banned account stays out of the pool even if an admin
// manually re-enables it; only a successful token refresh can clear the flag.
func (a Account) IsBanned() bool {
	return a.Banned
}

// IsCoolingDown reports whether the account is in a local risk-control cooldown
// after a captcha challenge. Like IsMuted this expires on its own, so the pool
// picks the account back up without any sweeper.
func (a Account) IsCoolingDown() bool {
	if a.CooldownUntil <= 0 {
		return false
	}
	return a.CooldownUntil > float64(time.Now().Unix())
}

// IsSchedulable reports whether the pool may hand this account to a request.
func (a Account) IsSchedulable() bool {
	if a.IsCodex() && strings.TrimSpace(a.CodexRefreshToken) == "" {
		return false
	}
	if a.IsMuse() && strings.TrimSpace(a.Cookies) == "" {
		return false
	}
	if a.IsGrok() && strings.TrimSpace(a.Cookies) == "" && strings.TrimSpace(a.Token) == "" {
		return false
	}
	return a.IsEnabled() && !a.IsMuted() && !a.IsBanned() && !a.IsCoolingDown()
}

// NormalizeGrokTier normalizes a Grok account tier to "basic", "super", or "heavy".
func NormalizeGrokTier(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "super":
		return "super"
	case "heavy":
		return "heavy"
	default:
		return "basic"
	}
}

// MatchesGrokTier reports whether this account satisfies the required Grok tier.
// heavy >= super >= basic.
func (a Account) MatchesGrokTier(required string) bool {
	req := strings.ToLower(strings.TrimSpace(required))
	if req == "" || req == "basic" {
		return true
	}
	have := NormalizeGrokTier(a.GrokTier)
	if req == "super" {
		return have == "super" || have == "heavy"
	}
	if req == "heavy" {
		return have == "heavy"
	}
	return true
}

// NormalizePoolType 规范化账号号池类型，空值视为 default。
func NormalizePoolType(poolType string) string {
	switch strings.ToLower(strings.TrimSpace(poolType)) {
	case PoolTypeNoTools:
		return PoolTypeNoTools
	case PoolTypeToolsOnly:
		return PoolTypeToolsOnly
	default:
		return PoolTypeDefault
	}
}

// MatchesPoolType 判断账号是否可被指定工具开关的请求调用。
//   - no_tools 账号仅匹配 toolsEnabled=false 的请求
//   - tools_only 账号仅匹配 toolsEnabled=true 的请求
//   - default / 未知 账号总是匹配
func (a Account) MatchesPoolType(toolsEnabled bool) bool {
	switch NormalizePoolType(a.PoolType) {
	case PoolTypeNoTools:
		return !toolsEnabled
	case PoolTypeToolsOnly:
		return toolsEnabled
	default:
		return true
	}
}
