package modelroute

import (
	"testing"

	"ds2api/internal/config"
)

type stubRouteStore struct {
	aliases map[string]string
	routes  map[string][]config.ModelRouteTarget
}

func (s stubRouteStore) ModelAliases() map[string]string { return s.aliases }
func (s stubRouteStore) ModelRoutes() map[string][]config.ModelRouteTarget {
	return s.routes
}

func TestPlannerSmoothWeightedRoundRobin(t *testing.T) {
	planner := NewPlanner()
	store := stubRouteStore{
		routes: map[string][]config.ModelRouteTarget{
			"gemini-flash-lite-nothinking": {
				{Model: "gemini-flash-lite-nothinking", Weight: 60},
				{Model: "muse-chat-nothinking", Weight: 40},
			},
		},
	}

	counts := map[string]int{}
	for i := 0; i < 10; i++ {
		targets, ok := planner.Plan(store, "gemini-flash-lite-nothinking")
		if !ok || len(targets) != 2 {
			t.Fatalf("unexpected plan result: ok=%v targets=%+v", ok, targets)
		}
		counts[targets[0].Canonical]++
		if targets[0].Canonical == targets[1].Canonical {
			t.Fatalf("expected distinct fallback target, got %+v", targets)
		}
	}

	if counts["gemini-flash-lite-nothinking"] != 6 || counts["muse-chat-nothinking"] != 4 {
		t.Fatalf("expected 6/4 smooth split, got %#v", counts)
	}
}

func TestPlannerSkipsZeroWeightTargets(t *testing.T) {
	planner := NewPlanner()
	store := stubRouteStore{
		routes: map[string][]config.ModelRouteTarget{
			"gemini-flash-lite-nothinking": {
				{Model: "gemini-flash-lite-nothinking", Weight: 0},
				{Model: "muse-chat-nothinking", Weight: 100},
			},
		},
	}

	for i := 0; i < 3; i++ {
		targets, ok := planner.Plan(store, "gemini-flash-lite-nothinking")
		if !ok || len(targets) != 1 || targets[0].Canonical != "muse-chat-nothinking" {
			t.Fatalf("expected only muse-chat-nothinking, got ok=%v targets=%+v", ok, targets)
		}
	}
}

func TestStaticCanonical(t *testing.T) {
	store := stubRouteStore{
		aliases: config.DefaultModelAliases(),
		routes: map[string][]config.ModelRouteTarget{
			"fast-pool": {
				{Model: "gemini-flash-lite-nothinking", Weight: 50},
				{Model: "muse-chat-nothinking", Weight: 50},
			},
		},
	}
	if got := StaticCanonical(store, "gemini-flash-lite-nothinking"); got != "gemini-flash-lite-nothinking" {
		t.Fatalf("expected gemini-flash-lite-nothinking, got %q", got)
	}
	if got := StaticCanonical(store, "gemini-2.5-flash-lite-nothinking"); got != "gemini-flash-lite-nothinking" {
		t.Fatalf("expected alias static canonical gemini-flash-lite-nothinking, got %q", got)
	}
	if got := StaticCanonical(store, "fast-pool"); got != "fast-pool" {
		t.Fatalf("expected custom route key fast-pool, got %q", got)
	}
}
