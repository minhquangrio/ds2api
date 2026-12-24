package modelroute

import (
	"sort"
	"strings"
	"sync"

	"ds2api/internal/config"
)

type aliasOnlyReader struct {
	reader config.ModelAliasReader
}

func (a aliasOnlyReader) ModelAliases() map[string]string {
	if a.reader == nil {
		return nil
	}
	return a.reader.ModelAliases()
}

type routeEntry struct {
	target config.ModelTarget
	weight int
}

type smoothNode struct {
	model         string
	weight        int
	currentWeight int
}

type routeState struct {
	signature string
	nodes     []smoothNode
}

// Planner selects ordered model targets for a request using smooth weighted
// round-robin over configured model_routes rules.
type Planner struct {
	mu     sync.Mutex
	states map[string]*routeState
}

var defaultPlanner = NewPlanner()

// NewPlanner constructs an isolated weighted route planner.
func NewPlanner() *Planner {
	return &Planner{
		states: map[string]*routeState{},
	}
}

// DefaultPlanner returns the process-wide weighted route planner.
func DefaultPlanner() *Planner {
	return defaultPlanner
}

// HasRoute reports whether requestedModel matches an active model_routes rule.
func HasRoute(store config.ModelAliasReader, requestedModel string) bool {
	model := strings.ToLower(strings.TrimSpace(requestedModel))
	if model == "" || store == nil {
		return false
	}
	rr, ok := store.(config.ModelRouteReader)
	if !ok || rr == nil {
		return false
	}
	routes := rr.ModelRoutes()
	for _, rt := range routes[model] {
		if rt.Weight > 0 {
			return true
		}
	}
	return false
}

// Plan resolves ordered targets for requestedModel once. If requestedModel
// matches a configured model_routes rule, the primary target is chosen via
// smooth weighted round-robin and remaining positive-weight targets follow in
// descending weight order as fallback candidates.
func (p *Planner) Plan(store config.ModelAliasReader, requestedModel string) ([]config.ModelTarget, bool) {
	model := strings.ToLower(strings.TrimSpace(requestedModel))
	if model == "" {
		return nil, false
	}
	aliasReader := aliasOnlyReader{reader: store}
	if rr, ok := store.(config.ModelRouteReader); ok && rr != nil {
		routes := rr.ModelRoutes()
		if rawTargets := routes[model]; len(rawTargets) > 0 {
			entries := make([]routeEntry, 0, len(rawTargets))
			for _, rt := range rawTargets {
				if rt.Weight <= 0 {
					continue
				}
				resolved, ok := config.ResolveModelTarget(aliasReader, rt.Model)
				if !ok {
					continue
				}
				entries = append(entries, routeEntry{
					target: resolved,
					weight: rt.Weight,
				})
			}
			if len(entries) > 0 {
				return p.pickOrdered(model, entries), true
			}
		}
	}

	target, ok := config.ResolveModelTarget(store, requestedModel)
	if !ok {
		return nil, false
	}
	return []config.ModelTarget{target}, true
}

func (p *Planner) pickOrdered(routeKey string, entries []routeEntry) []config.ModelTarget {
	if len(entries) == 1 {
		return []config.ModelTarget{entries[0].target}
	}

	sigBuilder := strings.Builder{}
	for i, e := range entries {
		if i > 0 {
			sigBuilder.WriteByte('|')
		}
		sigBuilder.WriteString(e.target.Canonical)
		sigBuilder.WriteByte(':')
		sigBuilder.WriteString(itoa(e.weight))
	}
	sig := sigBuilder.String()

	p.mu.Lock()
	defer p.mu.Unlock()

	st, ok := p.states[routeKey]
	if !ok || st.signature != sig || len(st.nodes) != len(entries) {
		nodes := make([]smoothNode, len(entries))
		for i, e := range entries {
			nodes[i] = smoothNode{
				model:  e.target.Canonical,
				weight: e.weight,
			}
		}
		st = &routeState{signature: sig, nodes: nodes}
		p.states[routeKey] = st
	}

	totalWeight := 0
	bestIdx := 0
	for i := range st.nodes {
		st.nodes[i].currentWeight += st.nodes[i].weight
		totalWeight += st.nodes[i].weight
		if i == 0 || st.nodes[i].currentWeight > st.nodes[bestIdx].currentWeight {
			bestIdx = i
		}
	}
	st.nodes[bestIdx].currentWeight -= totalWeight

	ordered := make([]config.ModelTarget, 0, len(entries))
	ordered = append(ordered, entries[bestIdx].target)

	rest := make([]routeEntry, 0, len(entries)-1)
	for i, e := range entries {
		if i == bestIdx {
			continue
		}
		rest = append(rest, e)
	}
	sort.SliceStable(rest, func(i, j int) bool {
		return rest[i].weight > rest[j].weight
	})
	for _, e := range rest {
		ordered = append(ordered, e.target)
	}
	return ordered
}

// StaticCanonical returns the static canonical model identifier corresponding to
// what the client requested (ignoring weighted route randomization), used for API
// key model allowlist checks.
func StaticCanonical(store config.ModelAliasReader, requestedModel string) string {
	trimmed := strings.ToLower(strings.TrimSpace(requestedModel))
	if trimmed == "" {
		return ""
	}
	if target, ok := config.ResolveModelTarget(aliasOnlyReader{reader: store}, trimmed); ok && target.Canonical != "" {
		return strings.ToLower(strings.TrimSpace(target.Canonical))
	}
	return trimmed
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	buf := [20]byte{}
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
