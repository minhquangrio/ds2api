package settings

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	authn "ds2api/internal/auth"
	"ds2api/internal/config"
	"ds2api/internal/grok"
)

func (h *Handler) updateSettings(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}

	adminCfg, runtimeCfg, responsesCfg, embeddingsCfg, autoDeleteCfg, currentInputCfg, thinkingInjCfg, expertPromptSegCfg, autoRouteVisionCfg, aliasMap, err := parseSettingsUpdateRequest(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	if runtimeCfg != nil {
		if err := validateMergedRuntimeSettings(h.Store.Snapshot().Runtime, runtimeCfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
			return
		}
	}
	currentInputEnabledSet := hasNestedSettingsKey(req, "current_input_file", "enabled")
	currentInputMinCharsSet := hasNestedSettingsKey(req, "current_input_file", "min_chars")
	thinkingInjectionEnabledSet := hasNestedSettingsKey(req, "thinking_injection", "enabled")
	thinkingInjectionPromptSet := hasNestedSettingsKey(req, "thinking_injection", "prompt")
	expertPromptSegEnabledSet := hasNestedSettingsKey(req, "expert_prompt_segment", "enabled")
	expertPromptSegMaxCharsSet := hasNestedSettingsKey(req, "expert_prompt_segment", "max_chars")
	autoRouteVisionEnabledSet := hasNestedSettingsKey(req, "auto_route_vision", "enabled")
	modelRoutes, modelRoutesSet, err := parseModelRoutesUpdate(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	if modelRoutesSet {
		effectiveAliases := h.Store.Snapshot().ModelAliases
		if aliasMap != nil {
			effectiveAliases = aliasMap
		}
		if err := config.ValidateModelRoutes(modelRoutes, effectiveAliases); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
			return
		}
	}
	grokCfg := parseGrokSettingsUpdate(req)

	if err := h.Store.Update(func(c *config.Config) error {
		if adminCfg != nil {
			if adminCfg.JWTExpireHours > 0 {
				c.Admin.JWTExpireHours = adminCfg.JWTExpireHours
			}
		}
		if runtimeCfg != nil {
			if runtimeCfg.AccountMaxInflight > 0 {
				c.Runtime.AccountMaxInflight = runtimeCfg.AccountMaxInflight
			}
			if runtimeCfg.AccountMaxQueue > 0 {
				c.Runtime.AccountMaxQueue = runtimeCfg.AccountMaxQueue
			}
			if runtimeCfg.GlobalMaxInflight > 0 {
				c.Runtime.GlobalMaxInflight = runtimeCfg.GlobalMaxInflight
			}
			if runtimeCfg.TokenRefreshIntervalHours > 0 {
				c.Runtime.TokenRefreshIntervalHours = runtimeCfg.TokenRefreshIntervalHours
			}
			if runtimeCfg.ProxyMaxInflight != nil {
				v := *runtimeCfg.ProxyMaxInflight
				c.Runtime.ProxyMaxInflight = &v
			}
			if runtimeCfg.GeminiProxyCooldownSeconds != nil {
				v := *runtimeCfg.GeminiProxyCooldownSeconds
				c.Runtime.GeminiProxyCooldownSeconds = &v
			}
			if runtimeCfg.GeminiProxyPacingSeconds != nil {
				v := *runtimeCfg.GeminiProxyPacingSeconds
				c.Runtime.GeminiProxyPacingSeconds = &v
			}
		}
		if responsesCfg != nil && responsesCfg.StoreTTLSeconds > 0 {
			c.Responses.StoreTTLSeconds = responsesCfg.StoreTTLSeconds
		}
		if embeddingsCfg != nil && strings.TrimSpace(embeddingsCfg.Provider) != "" {
			c.Embeddings.Provider = strings.TrimSpace(embeddingsCfg.Provider)
		}
		if autoDeleteCfg != nil {
			c.AutoDelete.Mode = autoDeleteCfg.Mode
			c.AutoDelete.Sessions = autoDeleteCfg.Sessions
		}
		if currentInputCfg != nil {
			if currentInputEnabledSet {
				c.CurrentInputFile.Enabled = currentInputCfg.Enabled
			}
			if currentInputMinCharsSet {
				c.CurrentInputFile.MinChars = currentInputCfg.MinChars
			}
		}
		if thinkingInjCfg != nil {
			if thinkingInjectionEnabledSet {
				c.ThinkingInjection.Enabled = thinkingInjCfg.Enabled
			}
			if thinkingInjectionPromptSet {
				c.ThinkingInjection.Prompt = thinkingInjCfg.Prompt
			}
		}
		if expertPromptSegCfg != nil {
			if expertPromptSegEnabledSet {
				c.ExpertPromptSegment.Enabled = expertPromptSegCfg.Enabled
			}
			if expertPromptSegMaxCharsSet {
				c.ExpertPromptSegment.MaxChars = expertPromptSegCfg.MaxChars
			}
		}
		if autoRouteVisionCfg != nil && autoRouteVisionEnabledSet {
			c.AutoRouteVision.Enabled = autoRouteVisionCfg.Enabled
		}
		if grokCfg != nil {
			applyGrokSettingsUpdate(&c.Grok, grokCfg, req)
		}
		if aliasMap != nil {
			c.ModelAliases = aliasMap
		}
		if modelRoutesSet {
			c.ModelRoutes = modelRoutes
		}
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}

	if grokCfg != nil {
		for _, acc := range h.Store.Accounts() {
			if acc.IsGrok() {
				grok.DefaultRuntime().EvictClient(acc.Identifier())
			}
		}
	}
	h.applyRuntimeSettings()
	needsSync := config.IsVercel() || h.Store.IsEnvBacked()
	writeJSON(w, http.StatusOK, map[string]any{
		"success":             true,
		"message":             "settings updated and hot reloaded",
		"env_backed":          h.Store.IsEnvBacked(),
		"needs_vercel_sync":   needsSync,
		"manual_sync_message": "配置已保存。Vercel 部署请在 Vercel Sync 页面手动同步。",
	})
}

func (h *Handler) updateSettingsPassword(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	// Changing the admin credential is the one operation that must prove the
	// current one: without this check a leaked admin JWT (XSS, stolen browser
	// storage) silently installs an attacker-chosen password and, because the
	// password hash doubles as the JWT HMAC secret, permanent control.
	currentPassword := strings.TrimSpace(fieldString(req, "current_password"))
	if currentPassword == "" {
		currentPassword = strings.TrimSpace(fieldString(req, "old_password"))
	}
	if currentPassword == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "current_password is required to change the admin password"})
		return
	}
	if !authn.VerifyAdminCredential(currentPassword, h.Store) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "current password is incorrect"})
		return
	}
	newPassword := strings.TrimSpace(fieldString(req, "new_password"))
	if newPassword == "" {
		newPassword = strings.TrimSpace(fieldString(req, "password"))
	}
	if len(newPassword) < 4 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "new password must be at least 4 characters"})
		return
	}

	now := time.Now().Unix()
	hash := authn.HashAdminPassword(newPassword)
	if err := h.Store.Update(func(c *config.Config) error {
		c.Admin.PasswordHash = hash
		c.Admin.JWTValidAfterUnix = now
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success":              true,
		"message":              "password updated",
		"force_relogin":        true,
		"jwt_valid_after_unix": now,
	})
}

func hasNestedSettingsKey(req map[string]any, section, key string) bool {
	raw, ok := req[section].(map[string]any)
	if !ok {
		return false
	}
	_, exists := raw[key]
	return exists
}

func applyGrokSettingsUpdate(dst, src *config.GrokConfig, req map[string]any) {
	if dst == nil || src == nil {
		return
	}
	if hasNestedSettingsKey(req, "grok", "enabled") {
		dst.Enabled = src.Enabled
	}
	if hasNestedSettingsKey(req, "grok", "cf_clearance") {
		dst.CFClearance = src.CFClearance
	}
	if hasNestedSettingsKey(req, "grok", "user_agent") {
		dst.UserAgent = src.UserAgent
	}
	if hasNestedSettingsKey(req, "grok", "dynamic_statsig") {
		dst.DynamicStatsig = src.DynamicStatsig
	}
	if hasNestedSettingsKey(req, "grok", "enable_nsfw") {
		dst.EnableNSFW = src.EnableNSFW
	}
	if hasNestedSettingsKey(req, "grok", "thinking_summary") {
		dst.ThinkingSummary = src.ThinkingSummary
	}
	if hasNestedSettingsKey(req, "grok", "show_search_sources") {
		dst.ShowSearchSources = src.ShowSearchSources
	}
	if hasNestedSettingsKey(req, "grok", "temporary") {
		dst.Temporary = src.Temporary
	}
}
