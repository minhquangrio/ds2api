package config

import (
	"encoding/json"
	"testing"
)

func TestValidateModelRoutes(t *testing.T) {
	valid := map[string][]ModelRouteTarget{
		"gemini-flash-lite-nothinking": {
			{Model: "gemini-flash-lite-nothinking", Weight: 60},
			{Model: "muse-chat-nothinking", Weight: 40},
		},
	}
	if err := ValidateModelRoutes(valid, nil); err != nil {
		t.Fatalf("expected valid routes, got %v", err)
	}

	// Zero-weight branch is allowed as long as total weight > 0.
	withMutedBranch := map[string][]ModelRouteTarget{
		"gemini-flash-lite-nothinking": {
			{Model: "gemini-flash-lite-nothinking", Weight: 100},
			{Model: "muse-chat-nothinking", Weight: 0},
		},
	}
	if err := ValidateModelRoutes(withMutedBranch, nil); err != nil {
		t.Fatalf("expected zero-weight branch to pass, got %v", err)
	}

	cases := []struct {
		name   string
		routes map[string][]ModelRouteTarget
	}{
		{
			name: "zero total weight",
			routes: map[string][]ModelRouteTarget{
				"gemini-flash-lite-nothinking": {
					{Model: "gemini-flash-lite-nothinking", Weight: 0},
					{Model: "muse-chat-nothinking", Weight: 0},
				},
			},
		},
		{
			name: "negative weight",
			routes: map[string][]ModelRouteTarget{
				"gemini-flash-lite-nothinking": {
					{Model: "gemini-flash-lite-nothinking", Weight: 50},
					{Model: "muse-chat-nothinking", Weight: -1},
				},
			},
		},
		{
			name: "duplicate target",
			routes: map[string][]ModelRouteTarget{
				"gemini-flash-lite-nothinking": {
					{Model: "muse-chat-nothinking", Weight: 50},
					{Model: "muse-chat-nothinking", Weight: 50},
				},
			},
		},
		{
			name: "unknown target model",
			routes: map[string][]ModelRouteTarget{
				"gemini-flash-lite-nothinking": {
					{Model: "nonexistent-model-xyz", Weight: 50},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateModelRoutes(tc.routes, nil); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestConfigJSONRoundtripModelRoutes(t *testing.T) {
	raw := `{
		"keys": ["k1"],
		"model_routes": {
			"Gemini-Flash-Lite-NoThinking": [
				{"model": "Gemini-Flash-Lite-NoThinking", "weight": 70},
				{"model": "MUSE-CHAT-NOTHINKING", "weight": 30}
			]
		}
	}`
	var cfg Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	routes := cfg.ModelRoutes["gemini-flash-lite-nothinking"]
	if len(routes) != 2 || routes[0].Model != "gemini-flash-lite-nothinking" || routes[1].Model != "muse-chat-nothinking" {
		t.Fatalf("unexpected normalized routes: %#v", cfg.ModelRoutes)
	}
	cloned := cfg.Clone()
	cloned.ModelRoutes["gemini-flash-lite-nothinking"][0].Weight = 99
	if cfg.ModelRoutes["gemini-flash-lite-nothinking"][0].Weight != 70 {
		t.Fatalf("clone mutated original routes")
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	var roundtripped Config
	if err := json.Unmarshal(out, &roundtripped); err != nil {
		t.Fatalf("roundtrip unmarshal failed: %v", err)
	}
	if len(roundtripped.ModelRoutes["gemini-flash-lite-nothinking"]) != 2 {
		t.Fatalf("expected roundtripped model_routes, got %#v", roundtripped.ModelRoutes)
	}
}
