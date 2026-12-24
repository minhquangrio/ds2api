package modelroute

import (
	"net/http"
	"strings"

	"ds2api/internal/auth"
	"ds2api/internal/config"
)

// Plan represents a single-resolution weighted routing plan for one HTTP request.
type Plan struct {
	RequestedModel string
	QuotaModel     string
	Candidates     []config.ModelTarget
	AuthCandidates []auth.RouteCandidate
}

type routeAuthResolver interface {
	Determine(req *http.Request) (*auth.RequestAuth, error)
	DetermineRoute(req *http.Request, candidates []auth.RouteCandidate) (*auth.RequestAuth, int, error)
	DetermineRouteFrom(req *http.Request, candidates []auth.RouteCandidate, startIdx int) (*auth.RequestAuth, int, error)
}

type basicAuthResolver interface {
	Determine(req *http.Request) (*auth.RequestAuth, error)
}

// BuildPlan resolves ordered weighted route candidates once for requestedModel.
func BuildPlan(store config.ModelAliasReader, requestedModel string) (Plan, bool) {
	trimmed := strings.TrimSpace(requestedModel)
	targets, ok := DefaultPlanner().Plan(store, trimmed)
	if !ok || len(targets) == 0 {
		return Plan{
			RequestedModel: trimmed,
			QuotaModel:     StaticCanonical(store, trimmed),
		}, false
	}
	authCands := make([]auth.RouteCandidate, len(targets))
	for i, t := range targets {
		tier := ""
		if t.Provider == "grok" {
			tier = config.GrokRequiredTier(t.Canonical)
		}
		authCands[i] = auth.RouteCandidate{
			Provider:   t.Provider,
			TargetTier: tier,
			Canonical:  t.Canonical,
		}
	}
	quotaModel := StaticCanonical(store, trimmed)
	if quotaModel == "" {
		quotaModel = targets[0].Canonical
	}
	return Plan{
		RequestedModel: trimmed,
		QuotaModel:     quotaModel,
		Candidates:     targets,
		AuthCandidates: authCands,
	}, true
}

// Acquire acquires auth for the first available candidate starting at startIdx.
func (p Plan) Acquire(authResolver any, r *http.Request, startIdx int) (*auth.RequestAuth, config.ModelTarget, int, error) {
	if len(p.Candidates) <= startIdx {
		if basic, ok := authResolver.(basicAuthResolver); ok && basic != nil {
			a, err := basic.Determine(r)
			return a, config.ModelTarget{}, -1, err
		}
		return nil, config.ModelTarget{}, -1, auth.ErrNoProviderAccount
	}

	if routeAuth, ok := authResolver.(routeAuthResolver); ok && routeAuth != nil {
		a, chosenIdx, err := routeAuth.DetermineRouteFrom(r, p.AuthCandidates, startIdx)
		if err != nil {
			return nil, config.ModelTarget{}, -1, err
		}
		chosen := p.Candidates[chosenIdx]
		applyProviderHeaders(r, chosen)
		return a, chosen, chosenIdx, nil
	}

	chosen := p.Candidates[startIdx]
	applyProviderHeaders(r, chosen)
	if basic, ok := authResolver.(basicAuthResolver); ok && basic != nil {
		a, err := basic.Determine(r)
		if err != nil {
			return nil, config.ModelTarget{}, -1, err
		}
		return a, chosen, startIdx, nil
	}
	return nil, config.ModelTarget{}, -1, auth.ErrNoProviderAccount
}

func applyProviderHeaders(r *http.Request, target config.ModelTarget) {
	if r == nil || target.Provider == "" {
		return
	}
	r.Header.Set("X-Ds2-Target-Provider", target.Provider)
	if target.Provider == "grok" {
		r.Header.Set("X-Ds2-Target-Tier", config.GrokRequiredTier(target.Canonical))
	} else {
		r.Header.Del("X-Ds2-Target-Tier")
	}
}
