package config

import (
	"fmt"
	"slices"
	"strings"
)

// ModelRouteTarget defines one weighted destination model inside a model_routes rule.
type ModelRouteTarget struct {
	Model  string `json:"model"`
	Weight int    `json:"weight"`
}

// ModelRouteReader exposes configured weighted model routing rules.
type ModelRouteReader interface {
	ModelRoutes() map[string][]ModelRouteTarget
}

func (c *Config) normalizeModelRoutes() {
	if c == nil {
		return
	}
	if len(c.ModelRoutes) == 0 {
		c.ModelRoutes = nil
		return
	}
	routes := make(map[string][]ModelRouteTarget, len(c.ModelRoutes))
	for rawKey, rawTargets := range c.ModelRoutes {
		key := strings.TrimSpace(lower(rawKey))
		if key == "" || len(rawTargets) == 0 {
			continue
		}
		cleaned := make([]ModelRouteTarget, 0, len(rawTargets))
		for _, t := range rawTargets {
			cleaned = append(cleaned, ModelRouteTarget{
				Model:  strings.TrimSpace(lower(t.Model)),
				Weight: t.Weight,
			})
		}
		routes[key] = cleaned
	}
	if len(routes) == 0 {
		c.ModelRoutes = nil
	} else {
		c.ModelRoutes = routes
	}
}

func cloneModelRoutes(in map[string][]ModelRouteTarget) map[string][]ModelRouteTarget {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]ModelRouteTarget, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}
	return out
}

// ValidateModelRoutes validates weighted model routing rules without allowing
// recursive route-to-route references.
func ValidateModelRoutes(routes map[string][]ModelRouteTarget, aliases map[string]string) error {
	if len(routes) == 0 {
		return nil
	}
	aliasReader := modelAliasesMap(aliases)
	for rawSource, targets := range routes {
		source := strings.TrimSpace(lower(rawSource))
		if source == "" {
			return fmt.Errorf("model_routes source model cannot be empty")
		}
		if len(targets) == 0 {
			return fmt.Errorf("model_routes[%q] must contain at least one target", source)
		}
		seen := make(map[string]struct{}, len(targets))
		totalWeight := 0
		for i, t := range targets {
			model := strings.TrimSpace(lower(t.Model))
			if model == "" {
				return fmt.Errorf("model_routes[%q][%d].model cannot be empty", source, i)
			}
			if _, dup := seen[model]; dup {
				return fmt.Errorf("model_routes[%q] contains duplicate target model %q", source, model)
			}
			seen[model] = struct{}{}
			if t.Weight < 0 || t.Weight > 1000000 {
				return fmt.Errorf("model_routes[%q][%d].weight must be between 0 and 1000000", source, i)
			}
			if _, ok := ResolveModelTarget(aliasReader, model); !ok {
				return fmt.Errorf("model_routes[%q][%d].model %q is not a supported model or alias", source, i, model)
			}
			totalWeight += t.Weight
		}
		if totalWeight <= 0 {
			return fmt.Errorf("model_routes[%q] must have total weight > 0", source)
		}
	}
	return nil
}

// ModelRoutes returns a deep copy of configured weighted model routes.
func (s *Store) ModelRoutes() map[string][]ModelRouteTarget {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneModelRoutes(s.cfg.ModelRoutes)
}
