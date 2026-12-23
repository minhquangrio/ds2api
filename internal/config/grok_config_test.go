package config

import (
	"encoding/json"
	"testing"
)

func TestGrokAccountAndModelResolution(t *testing.T) {
	acc := Account{
		Name:     "grok-test",
		Provider: "grok",
		Cookies:  "sso=abc123; sso-rw=abc123",
		GrokTier: "super",
	}
	if !acc.IsGrok() {
		t.Fatalf("expected acc.IsGrok() == true")
	}
	if !acc.IsSchedulable() {
		t.Fatalf("expected acc.IsSchedulable() == true")
	}
	if !acc.MatchesGrokTier("basic") || !acc.MatchesGrokTier("super") || acc.MatchesGrokTier("heavy") {
		t.Fatalf("unexpected tier matching for super account")
	}

	accNoCreds := acc
	accNoCreds.Cookies = ""
	accNoCreds.Token = ""
	if accNoCreds.IsSchedulable() {
		t.Fatalf("expected grok account without credentials to be unschedulable")
	}

	t.Setenv("DS2API_CONFIG_JSON", `{"accounts":[]}`)
	store := LoadStore()

	cases := []struct {
		model     string
		wantCanon string
		wantTier  string
	}{
		{"grok-4.20-fast", "grok-4.20-fast", "basic"},
		{"grok-4.20-auto", "grok-4.20-auto", "super"},
		{"grok-4.20-heavy", "grok-4.20-heavy", "heavy"},
		{"grok-4.3-console", "grok-4.3-console", "basic"},
		{"grok-4.3-console-nothinking", "grok-4.3-console-nothinking", "basic"},
		{"grok-imagine-image", "grok-imagine-image", "super"},
		{"grok-imagine-video", "grok-imagine-video", "super"},
		{"grok-4", "grok-4.20-auto", "super"},
		{"grok/custom-x", "custom-x", "basic"},
	}
	for _, tc := range cases {
		target, ok := ResolveModelTarget(store, tc.model)
		if !ok || target.Provider != "grok" || target.Canonical != tc.wantCanon {
			t.Fatalf("ResolveModelTarget(%q) = %+v, %v (want provider=grok canonical=%q)", tc.model, target, ok, tc.wantCanon)
		}
		if gotTier := GrokRequiredTier(target.Canonical); gotTier != tc.wantTier {
			t.Fatalf("GrokRequiredTier(%q) = %q, want %q", target.Canonical, gotTier, tc.wantTier)
		}
	}

	info, ok := OpenAIModelByID(store, "grok-4.3-console")
	if !ok || info.OwnedBy != "xai" {
		t.Fatalf("OpenAIModelByID(grok-4.3-console) = %+v, %v", info, ok)
	}
}

func TestGrokEnabledAndConfigRoundtrip(t *testing.T) {
	t.Setenv("DS2API_CONFIG_JSON", `{"accounts":[]}`)
	if !LoadStore().GrokEnabled() {
		t.Fatalf("expected GrokEnabled to default to true")
	}

	t.Setenv("DS2API_CONFIG_JSON", `{
		"accounts": [{"name":"g1","provider":"grok","token":"raw-sso-tok","grok_tier":"heavy"}],
		"grok": {"enabled": false, "cf_clearance": "cf123", "dynamic_statsig": true}
	}`)
	store := LoadStore()
	if store.GrokEnabled() {
		t.Fatalf("expected GrokEnabled == false when explicitly disabled")
	}
	gcfg := store.GrokConfig()
	if gcfg.CFClearance != "cf123" || gcfg.DynamicStatsig == nil || !*gcfg.DynamicStatsig {
		t.Fatalf("unexpected GrokConfig: %+v", gcfg)
	}
	accs := store.Accounts()
	if len(accs) != 1 || accs[0].Cookies != "raw-sso-tok" || accs[0].GrokTier != "heavy" {
		t.Fatalf("expected normalized grok account cookies and tier, got %+v", accs)
	}

	raw, err := json.Marshal(store.Snapshot())
	if err != nil {
		t.Fatalf("marshal config failed: %v", err)
	}
	var decoded Config
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal config failed: %v", err)
	}
	if decoded.Grok.CFClearance != "cf123" {
		t.Fatalf("expected cf_clearance to roundtrip, got %+v", decoded.Grok)
	}

	excluded := OpenAIModelsResponseExcludingOwners("xai")
	data, _ := excluded["data"].([]ModelInfo)
	for _, m := range data {
		if m.OwnedBy == "xai" {
			t.Fatalf("expected xai models excluded, found %s", m.ID)
		}
	}
}

func TestGrokGetModelConfigDefaults(t *testing.T) {
	cases := []struct {
		model        string
		wantThinking bool
		wantOK       bool
	}{
		{"grok-4.20-fast", false, true},
		{"grok-4.3-fast", false, true},
		{"grok-4.20-0309-non-reasoning", false, true},
		{"grok-4.20-0309-non-reasoning-console", false, true},
		{"grok-imagine-image", false, true},
		{"grok-imagine-video", false, true},
		{"grok-4.20-auto", true, true},
		{"grok-4.20-expert", true, true},
		{"grok-4.20-heavy", true, true},
		{"grok-4.3-beta", true, true},
		{"grok-4.3-beta-nothinking", false, true},
		{"grok-4.3-console", true, true},
		{"grok-4.3-console-nothinking", false, true},
		{"grok-build-console", true, true},
		{"unknown-grok-model", false, false},
	}
	for _, tc := range cases {
		thinking, search, ok := GetModelConfig(tc.model)
		if ok != tc.wantOK || thinking != tc.wantThinking || search {
			t.Fatalf("GetModelConfig(%q) = (%v, %v, %v), want (%v, false, %v)", tc.model, thinking, search, ok, tc.wantThinking, tc.wantOK)
		}
	}
}
