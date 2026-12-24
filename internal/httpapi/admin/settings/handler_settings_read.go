package settings

import (
	"net/http"
	"strings"

	authn "ds2api/internal/auth"
	"ds2api/internal/config"
	"ds2api/internal/promptcompat"
)

func (h *Handler) getSettings(w http.ResponseWriter, _ *http.Request) {
	snap := h.Store.Snapshot()
	recommended := defaultRuntimeRecommended(len(snap.Accounts), h.Store.RuntimeAccountMaxInflight())
	needsSync := config.IsVercel() && snap.VercelSyncHash != "" && snap.VercelSyncHash != h.computeSyncHash()
	modelRoutes := snap.ModelRoutes
	if modelRoutes == nil {
		modelRoutes = map[string][]config.ModelRouteTarget{}
	}
	modelAliases := snap.ModelAliases
	if modelAliases == nil {
		modelAliases = map[string]string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"admin": map[string]any{
			"has_password_hash":        strings.TrimSpace(snap.Admin.PasswordHash) != "",
			"jwt_expire_hours":         h.Store.AdminJWTExpireHours(),
			"jwt_valid_after_unix":     snap.Admin.JWTValidAfterUnix,
			"default_password_warning": authn.UsingDefaultAdminKey(h.Store),
		},
		"runtime": map[string]any{
			"account_max_inflight":          h.Store.RuntimeAccountMaxInflight(),
			"account_max_queue":             h.Store.RuntimeAccountMaxQueue(recommended),
			"global_max_inflight":           h.Store.RuntimeGlobalMaxInflight(recommended),
			"token_refresh_interval_hours":  h.Store.RuntimeTokenRefreshIntervalHours(),
			"proxy_max_inflight":            h.Store.RuntimeProxyMaxInflight(),
			"gemini_proxy_cooldown_seconds": h.Store.RuntimeGeminiProxyCooldownSeconds(),
			"gemini_proxy_pacing_seconds":   h.Store.RuntimeGeminiProxyPacingSeconds(),
		},
		"responses":   snap.Responses,
		"embeddings":  snap.Embeddings,
		"auto_delete": snap.AutoDelete,
		"current_input_file": map[string]any{
			"enabled":   h.Store.CurrentInputFileEnabled(),
			"min_chars": h.Store.CurrentInputFileMinChars(),
		},
		"thinking_injection": map[string]any{
			"enabled":        h.Store.ThinkingInjectionEnabled(),
			"prompt":         h.Store.ThinkingInjectionPrompt(),
			"default_prompt": promptcompat.DefaultThinkingInjectionPrompt,
		},
		"expert_prompt_segment": map[string]any{
			"enabled":   h.Store.ExpertPromptSegmentEnabled(),
			"max_chars": h.Store.ExpertPromptSegmentMaxChars(),
		},
		"auto_route_vision": map[string]any{
			"enabled": h.Store.AutoRouteVisionEnabled(),
		},
		"grok":              normalizedGrokSettings(snap.Grok),
		"model_aliases":     modelAliases,
		"model_routes":      modelRoutes,
		"env_backed":        h.Store.IsEnvBacked(),
		"needs_vercel_sync": needsSync,
	})
}

func normalizedGrokSettings(g config.GrokConfig) map[string]any {
	enabled := true
	if g.Enabled != nil {
		enabled = *g.Enabled
	}
	enableNSFW := true
	if g.EnableNSFW != nil {
		enableNSFW = *g.EnableNSFW
	}
	temporary := true
	if g.Temporary != nil {
		temporary = *g.Temporary
	}
	dynamicStatsig := false
	if g.DynamicStatsig != nil {
		dynamicStatsig = *g.DynamicStatsig
	}
	thinkingSummary := false
	if g.ThinkingSummary != nil {
		thinkingSummary = *g.ThinkingSummary
	}
	showSearchSources := false
	if g.ShowSearchSources != nil {
		showSearchSources = *g.ShowSearchSources
	}
	return map[string]any{
		"enabled":             enabled,
		"cf_clearance":        strings.TrimSpace(g.CFClearance),
		"user_agent":          strings.TrimSpace(g.UserAgent),
		"dynamic_statsig":     dynamicStatsig,
		"enable_nsfw":         enableNSFW,
		"thinking_summary":    thinkingSummary,
		"show_search_sources": showSearchSources,
		"temporary":           temporary,
	}
}
