package config

var grokChatBaseModels = []ModelInfo{
	// Web chat (grok.com)
	{ID: "grok-4.20-fast", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.3-fast", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-auto", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-expert", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-heavy", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.3-beta", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-non-reasoning", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-reasoning", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-non-reasoning-super", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-super", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-reasoning-super", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-non-reasoning-heavy", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-heavy", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-reasoning-heavy", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-multi-agent-0309", Object: "model", Created: 1741564800, OwnedBy: "xai"},

	// Console chat (console.x.ai, free SSO basic pool)
	{ID: "grok-4.3-console", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.3-low", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.3-medium", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.3-high", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-console", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-reasoning-console", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-0309-non-reasoning-console", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-multi-agent-console", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-multi-agent-low", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-multi-agent-medium", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-multi-agent-high", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-4.20-multi-agent-xhigh", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-build-console", Object: "model", Created: 1741564800, OwnedBy: "xai"},
}

var grokMediaModels = []ModelInfo{
	{ID: "grok-imagine-image-lite", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-imagine-image", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-imagine-image-pro", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-imagine-image-edit", Object: "model", Created: 1741564800, OwnedBy: "xai"},
	{ID: "grok-imagine-video", Object: "model", Created: 1741564800, OwnedBy: "xai"},
}

var GrokModels = append(appendNoThinkingVariants(grokChatBaseModels), grokMediaModels...)

func IsSupportedGrokModel(model string) bool {
	baseModel, _ := splitNoThinkingModel(model)
	for _, m := range grokChatBaseModels {
		if m.ID == baseModel {
			return true
		}
	}
	for _, m := range grokMediaModels {
		if m.ID == lower(model) {
			return true
		}
	}
	return false
}

// GrokRequiredTier returns the minimum account tier ("basic", "super", "heavy")
// required by a Grok model.
func GrokRequiredTier(model string) string {
	baseModel, _ := splitNoThinkingModel(model)
	switch baseModel {
	case "grok-4.20-heavy",
		"grok-4.20-0309-non-reasoning-heavy",
		"grok-4.20-0309-heavy",
		"grok-4.20-0309-reasoning-heavy",
		"grok-4.20-multi-agent-0309":
		return "heavy"
	case "grok-4.20-auto",
		"grok-4.20-expert",
		"grok-4.3-beta",
		"grok-4.20-0309",
		"grok-4.20-0309-reasoning",
		"grok-4.20-0309-non-reasoning-super",
		"grok-4.20-0309-super",
		"grok-4.20-0309-reasoning-super",
		"grok-imagine-image",
		"grok-imagine-image-pro",
		"grok-imagine-image-edit",
		"grok-imagine-video":
		return "super"
	default:
		return "basic"
	}
}

// GrokModelDefaultThinking reports whether a Grok model uses thinking/reasoning
// by default (accounting for "-nothinking") and whether the model is supported.
func GrokModelDefaultThinking(model string) (thinking bool, ok bool) {
	if !IsSupportedGrokModel(model) {
		return false, false
	}
	baseModel, noThinking := splitNoThinkingModel(model)
	switch baseModel {
	case "grok-4.20-fast",
		"grok-4.3-fast",
		"grok-4.20-0309-non-reasoning",
		"grok-4.20-0309-non-reasoning-super",
		"grok-4.20-0309-non-reasoning-heavy",
		"grok-4.20-0309-non-reasoning-console",
		"grok-imagine-image-lite",
		"grok-imagine-image",
		"grok-imagine-image-pro",
		"grok-imagine-image-edit",
		"grok-imagine-video":
		return false, true
	default:
		return !noThinking, true
	}
}
