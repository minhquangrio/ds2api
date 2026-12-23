package config

import (
	"os"
	"strconv"
	"strings"
)

func (s *Store) ModelAliases() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := DefaultModelAliases()
	for k, v := range s.cfg.ModelAliases {
		key := strings.TrimSpace(lower(k))
		val := strings.TrimSpace(lower(v))
		if key == "" || val == "" {
			continue
		}
		out[key] = val
	}
	return out
}

func (s *Store) ToolcallMode() string {
	return "feature_match"
}

func (s *Store) ToolcallEarlyEmitConfidence() string {
	return "high"
}

func (s *Store) ResponsesStoreTTLSeconds() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Responses.StoreTTLSeconds > 0 {
		return s.cfg.Responses.StoreTTLSeconds
	}
	return 900
}

func (s *Store) EmbeddingsProvider() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.cfg.Embeddings.Provider)
}

func (s *Store) AutoDeleteMode() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	mode := strings.ToLower(strings.TrimSpace(s.cfg.AutoDelete.Mode))
	switch mode {
	case "none", "single", "all":
		return mode
	}
	if s.cfg.AutoDelete.Sessions {
		return "all"
	}
	return "none"
}

func (s *Store) AdminPasswordHash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.cfg.Admin.PasswordHash)
}

func (s *Store) AdminJWTExpireHours() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Admin.JWTExpireHours > 0 {
		return s.cfg.Admin.JWTExpireHours
	}
	if raw := strings.TrimSpace(os.Getenv("DS2API_JWT_EXPIRE_HOURS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return 24
}

func (s *Store) AdminJWTValidAfterUnix() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Admin.JWTValidAfterUnix
}

func (s *Store) RuntimeAccountMaxInflight() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Runtime.AccountMaxInflight > 0 {
		return s.cfg.Runtime.AccountMaxInflight
	}
	if raw := strings.TrimSpace(os.Getenv("DS2API_ACCOUNT_MAX_INFLIGHT")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return 2
}

func (s *Store) RuntimeAccountMaxQueue(defaultSize int) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Runtime.AccountMaxQueue > 0 {
		return s.cfg.Runtime.AccountMaxQueue
	}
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

func (s *Store) RuntimeGlobalMaxInflight(defaultSize int) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Runtime.GlobalMaxInflight > 0 {
		return s.cfg.Runtime.GlobalMaxInflight
	}
	if raw := strings.TrimSpace(os.Getenv("DS2API_GLOBAL_MAX_INFLIGHT")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	if defaultSize < 0 {
		return 0
	}
	return defaultSize
}

func (s *Store) RuntimeTokenRefreshIntervalHours() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Runtime.TokenRefreshIntervalHours > 0 {
		return s.cfg.Runtime.TokenRefreshIntervalHours
	}
	return 6
}

// RuntimeProxyMaxInflight returns the max concurrent in-flight requests allowed
// per proxy_id across all accounts sharing that proxy (0 = unlimited).
func (s *Store) RuntimeProxyMaxInflight() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Runtime.ProxyMaxInflight != nil {
		if *s.cfg.Runtime.ProxyMaxInflight < 0 {
			return 0
		}
		return *s.cfg.Runtime.ProxyMaxInflight
	}
	if raw := strings.TrimSpace(os.Getenv("DS2API_PROXY_MAX_INFLIGHT")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	return 1
}

// RuntimeGeminiProxyCooldownSeconds returns how long a proxy_id is cooled down
// across all pools after a Gemini upstream 1095 throttle (0 = disabled).
func (s *Store) RuntimeGeminiProxyCooldownSeconds() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Runtime.GeminiProxyCooldownSeconds != nil {
		if *s.cfg.Runtime.GeminiProxyCooldownSeconds < 0 {
			return 0
		}
		return *s.cfg.Runtime.GeminiProxyCooldownSeconds
	}
	if raw := strings.TrimSpace(os.Getenv("DS2API_GEMINI_PROXY_COOLDOWN_SECONDS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	return 8
}

// RuntimeGeminiProxyPacingSeconds returns the minimum spacing between Gemini
// requests on the same exit proxy_id after a request completes (0 = disabled).
func (s *Store) RuntimeGeminiProxyPacingSeconds() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Runtime.GeminiProxyPacingSeconds != nil {
		if *s.cfg.Runtime.GeminiProxyPacingSeconds < 0 {
			return 0
		}
		return *s.cfg.Runtime.GeminiProxyPacingSeconds
	}
	if raw := strings.TrimSpace(os.Getenv("DS2API_GEMINI_PROXY_PACING_SECONDS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	return 3
}

func (s *Store) AutoDeleteSessions() bool {
	return s.AutoDeleteMode() != "none"
}

func (s *Store) CurrentInputFileEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.CurrentInputFile.Enabled == nil {
		return false
	}
	return *s.cfg.CurrentInputFile.Enabled
}

func (s *Store) CurrentInputFileMinChars() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.CurrentInputFile.MinChars
}

func (s *Store) ThinkingInjectionEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.ThinkingInjection.Enabled == nil {
		return false
	}
	return *s.cfg.ThinkingInjection.Enabled
}

func (s *Store) ThinkingInjectionPrompt() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.cfg.ThinkingInjection.Prompt)
}

func (s *Store) ExpertPromptSegmentEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.ExpertPromptSegment.Enabled == nil {
		return true
	}
	return *s.cfg.ExpertPromptSegment.Enabled
}

func (s *Store) ExpertPromptSegmentMaxChars() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.ExpertPromptSegment.MaxChars > 0 {
		return s.cfg.ExpertPromptSegment.MaxChars
	}
	return 160000
}

func (s *Store) ExpertTextFileInlineEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.ExpertTextFileInline.Enabled == nil {
		return true
	}
	return *s.cfg.ExpertTextFileInline.Enabled
}

func (s *Store) ExpertTextFileInlineMaxFileBytes() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.ExpertTextFileInline.MaxFileBytes > 0 {
		return s.cfg.ExpertTextFileInline.MaxFileBytes
	}
	return 3 * 1024 * 1024 // 3 MiB
}

func (s *Store) ExpertTextFileInlineAllowedExtensions() map[string]struct{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return extensionSet(s.cfg.ExpertTextFileInline.AllowedExtensions)
}

func extensionSet(exts []string) map[string]struct{} {
	if len(exts) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(exts))
	for _, e := range exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		out[e] = struct{}{}
	}
	return out
}

func (s *Store) AutoRouteVisionEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.AutoRouteVision.Enabled == nil {
		return false
	}
	return *s.cfg.AutoRouteVision.Enabled
}

func (s *Store) ModelFallbackToDeepSeek() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.ModelFallbackToDeepSeek
}

// CodexEnabled reports whether the ChatGPT/Codex provider may serve requests.
// An unset value counts as enabled so existing configs keep working.
func (s *Store) CodexEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Codex.Enabled == nil {
		return true
	}
	return *s.cfg.Codex.Enabled
}

// CodexDefaultModel returns the configured fallback model for Codex requests.
func (s *Store) CodexDefaultModel() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.cfg.Codex.DefaultModel)
}

// MuseEnabled reports whether the Muse provider may serve requests.
// An unset value counts as enabled so existing configs keep working.
func (s *Store) MuseEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Muse.Enabled == nil {
		return true
	}
	return *s.cfg.Muse.Enabled
}

// MuseWorkerURL returns the configured worker URL for Muse requests.
func (s *Store) MuseWorkerURL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if url := strings.TrimSpace(s.cfg.Muse.WorkerURL); url != "" {
		return url
	}
	return "http://127.0.0.1:8765"
}

// MuseWorkerSecret returns the configured worker secret for Muse requests.
func (s *Store) MuseWorkerSecret() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.cfg.Muse.Secret)
}

// GrokEnabled reports whether the Grok provider may serve requests.
// An unset value counts as enabled so existing configs keep working.
func (s *Store) GrokEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.Grok.Enabled == nil {
		return true
	}
	return *s.cfg.Grok.Enabled
}

// GrokConfig returns a copy of the configured Grok settings.
func (s *Store) GrokConfig() GrokConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return GrokConfig{
		Enabled:           cloneBoolPtr(s.cfg.Grok.Enabled),
		CFClearance:       strings.TrimSpace(s.cfg.Grok.CFClearance),
		UserAgent:         strings.TrimSpace(s.cfg.Grok.UserAgent),
		DynamicStatsig:    cloneBoolPtr(s.cfg.Grok.DynamicStatsig),
		EnableNSFW:        cloneBoolPtr(s.cfg.Grok.EnableNSFW),
		ThinkingSummary:   cloneBoolPtr(s.cfg.Grok.ThinkingSummary),
		ShowSearchSources: cloneBoolPtr(s.cfg.Grok.ShowSearchSources),
		Temporary:         cloneBoolPtr(s.cfg.Grok.Temporary),
	}
}
