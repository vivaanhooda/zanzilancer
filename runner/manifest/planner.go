package manifest

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner/matrix"
)

// plannerPolicy is generator_policy.planner: per engine name, how its
// configurations are chosen. It is part of policy_sha, so a campaign's
// matrix choices are recorded with it. The generator ignores the key.
//
//	"planner": {"spicedb": {"baseline": {"request.consistency": "fully_consistent"},
//	                        "axes": ["dispatch_cache.enabled"], "singletons_only": true}}
//
// An engine without an entry is planned over all its axes from the profile
// defaults.
type plannerPolicy struct {
	Baseline       map[string]any `json:"baseline,omitempty"`
	Axes           []string       `json:"axes,omitempty"`
	SingletonsOnly bool           `json:"singletons_only,omitempty"`
}

// PlannerOf returns the matrix options of an engine.
func PlannerOf(m ir.Manifest, engine string) (matrix.Options, error) {
	all, err := plannerPolicies(m)
	if err != nil {
		return matrix.Options{}, err
	}
	p := all[engine]
	return matrix.Options{Baseline: p.Baseline, Axes: p.Axes, SingletonsOnly: p.SingletonsOnly}, nil
}

func plannerPolicies(m ir.Manifest) (map[string]plannerPolicy, error) {
	raw, ok := m.GeneratorPolicy["planner"]
	if !ok {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var out map[string]plannerPolicy
	if err := ir.UnmarshalStrict(b, &out); err != nil {
		return nil, fmt.Errorf("generator_policy.planner: %w", err)
	}
	for name := range out {
		if !slices.ContainsFunc(m.Engines, func(e ir.EngineRef) bool { return e.Name == name }) {
			return nil, fmt.Errorf("generator_policy.planner names engine %q, which the campaign does not run", name)
		}
	}
	return out, nil
}
