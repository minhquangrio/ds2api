package grok

import "strings"

// ModeID identifies the upstream grok.com modeId or console routing path.
type ModeID int

const (
	ModeAuto ModeID = iota
	ModeFast
	ModeExpert
	ModeHeavy
	ModeGrok43
	ModeConsole
)

func (m ModeID) String() string {
	switch m {
	case ModeAuto:
		return "auto"
	case ModeFast:
		return "fast"
	case ModeExpert:
		return "expert"
	case ModeHeavy:
		return "heavy"
	case ModeGrok43:
		return "grok-420-computer-use-sa"
	case ModeConsole:
		return "console"
	default:
		return "auto"
	}
}

// Capability classifies what a Grok model is built for.
type Capability string

const (
	CapChat        Capability = "chat"
	CapImage       Capability = "image"
	CapImageEdit   Capability = "image_edit"
	CapVideo       Capability = "video"
	CapConsoleChat Capability = "console_chat"
)

// ModelSpec describes one supported Grok model and its routing properties.
type ModelSpec struct {
	Name               string
	Mode               ModeID
	MinTier            string // "basic" | "super" | "heavy"
	Capability         Capability
	ConsoleModel       string
	FixedEffort        string
	MaxOutputTokens    int
	WithReasoningField bool
	WithSearchTools    bool
	PreferBest         bool
}

var registryList = []ModelSpec{
	// Web Chat (grok.com)
	{Name: "grok-4.20-0309-non-reasoning", Mode: ModeFast, MinTier: "basic", Capability: CapChat},
	{Name: "grok-4.20-0309", Mode: ModeAuto, MinTier: "super", Capability: CapChat},
	{Name: "grok-4.20-0309-reasoning", Mode: ModeExpert, MinTier: "super", Capability: CapChat},
	{Name: "grok-4.20-0309-non-reasoning-super", Mode: ModeFast, MinTier: "super", Capability: CapChat},
	{Name: "grok-4.20-0309-super", Mode: ModeAuto, MinTier: "super", Capability: CapChat},
	{Name: "grok-4.20-0309-reasoning-super", Mode: ModeExpert, MinTier: "super", Capability: CapChat},
	{Name: "grok-4.20-0309-non-reasoning-heavy", Mode: ModeFast, MinTier: "heavy", Capability: CapChat},
	{Name: "grok-4.20-0309-heavy", Mode: ModeAuto, MinTier: "heavy", Capability: CapChat},
	{Name: "grok-4.20-0309-reasoning-heavy", Mode: ModeExpert, MinTier: "heavy", Capability: CapChat},
	{Name: "grok-4.20-multi-agent-0309", Mode: ModeHeavy, MinTier: "heavy", Capability: CapChat},
	{Name: "grok-4.20-fast", Mode: ModeFast, MinTier: "basic", Capability: CapChat, PreferBest: true},
	{Name: "grok-4.3-fast", Mode: ModeFast, MinTier: "basic", Capability: CapChat, PreferBest: true},
	{Name: "grok-4.20-auto", Mode: ModeAuto, MinTier: "super", Capability: CapChat, PreferBest: true},
	{Name: "grok-4.20-expert", Mode: ModeExpert, MinTier: "super", Capability: CapChat, PreferBest: true},
	{Name: "grok-4.20-heavy", Mode: ModeHeavy, MinTier: "heavy", Capability: CapChat, PreferBest: true},
	{Name: "grok-4.3-beta", Mode: ModeGrok43, MinTier: "super", Capability: CapChat},

	// Image & Image Edit & Video
	{Name: "grok-imagine-image-lite", Mode: ModeFast, MinTier: "basic", Capability: CapImage},
	{Name: "grok-imagine-image", Mode: ModeAuto, MinTier: "super", Capability: CapImage},
	{Name: "grok-imagine-image-pro", Mode: ModeAuto, MinTier: "super", Capability: CapImage},
	{Name: "grok-imagine-image-edit", Mode: ModeAuto, MinTier: "super", Capability: CapImageEdit},
	{Name: "grok-imagine-video", Mode: ModeAuto, MinTier: "super", Capability: CapVideo},

	// Console Chat (console.x.ai/v1/responses — free SSO basic pool)
	{Name: "grok-4.3-console", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.3", MaxOutputTokens: 1000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-4.3-low", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.3", FixedEffort: "low", MaxOutputTokens: 1000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-4.3-medium", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.3", FixedEffort: "medium", MaxOutputTokens: 1000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-4.3-high", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.3", FixedEffort: "high", MaxOutputTokens: 1000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-4.20-0309-reasoning-console", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.20-0309-reasoning", MaxOutputTokens: 1000000, WithSearchTools: true},
	{Name: "grok-4.20-0309-console", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.20-0309", MaxOutputTokens: 1000000, WithSearchTools: true},
	{Name: "grok-4.20-0309-non-reasoning-console", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.20-0309-non-reasoning", MaxOutputTokens: 1000000, WithSearchTools: true},
	{Name: "grok-4.20-multi-agent-console", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.20-multi-agent-0309", MaxOutputTokens: 2000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-4.20-multi-agent-low", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.20-multi-agent-0309", FixedEffort: "low", MaxOutputTokens: 2000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-4.20-multi-agent-medium", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.20-multi-agent-0309", FixedEffort: "medium", MaxOutputTokens: 2000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-4.20-multi-agent-high", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.20-multi-agent-0309", FixedEffort: "high", MaxOutputTokens: 2000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-4.20-multi-agent-xhigh", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-4.20-multi-agent-0309", FixedEffort: "xhigh", MaxOutputTokens: 2000000, WithReasoningField: true, WithSearchTools: true},
	{Name: "grok-build-console", Mode: ModeConsole, MinTier: "basic", Capability: CapConsoleChat, ConsoleModel: "grok-build-0.1", MaxOutputTokens: 256000, WithSearchTools: true},
}

var registryByName = func() map[string]ModelSpec {
	m := make(map[string]ModelSpec, len(registryList))
	for _, spec := range registryList {
		m[spec.Name] = spec
	}
	return m
}()

// CleanModelName strips the optional "grok/" prefix and "-nothinking" suffix.
func CleanModelName(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	clean = strings.TrimPrefix(clean, "grok/")
	clean = strings.TrimSuffix(clean, "-nothinking")
	return clean
}

// LookupModel resolves a Grok model name to its ModelSpec.
func LookupModel(raw string) (ModelSpec, bool) {
	clean := CleanModelName(raw)
	if spec, ok := registryByName[clean]; ok {
		return spec, true
	}
	return ModelSpec{}, false
}

// ResolveSpec resolves a Grok model name or falls back to grok-4.20-fast for custom grok/ models.
func ResolveSpec(raw string) ModelSpec {
	if spec, ok := LookupModel(raw); ok {
		return spec
	}
	clean := CleanModelName(raw)
	return ModelSpec{
		Name:       clean,
		Mode:       ModeFast,
		MinTier:    "basic",
		Capability: CapChat,
	}
}

// IsConsoleModel reports whether the given model routes through console.x.ai.
func IsConsoleModel(raw string) bool {
	spec, ok := LookupModel(raw)
	return ok && spec.Capability == CapConsoleChat
}

// IsImageModel reports whether the given model generates or edits images.
func IsImageModel(raw string) bool {
	spec, ok := LookupModel(raw)
	return ok && (spec.Capability == CapImage || spec.Capability == CapImageEdit)
}

// IsVideoModel reports whether the given model generates video.
func IsVideoModel(raw string) bool {
	spec, ok := LookupModel(raw)
	return ok && spec.Capability == CapVideo
}
