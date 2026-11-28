// Package runner plans and executes campaigns: it selects configurations and
// derived units for each unit, runs them in worker processes, stores the
// observations and evaluates the oracles (docs/design/interfaces.md §2).
package runner

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/runner/ids"
	"github.com/VivaanHooda/zanzilancer/runner/matrix"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

// Plan is everything to execute for one unit on one engine.
type Plan struct {
	Unit    ir.Unit
	Derived []oracles.Derivation // CoLocate ones share the base unit's worker and cache lifetime
	Engine  string
	Mode    string // inproc | container
	Configs []contract.Config
	K       int
}

// Planner makes plans. Plan is deterministic given the planner's seed.
type Planner interface {
	Plan(u ir.Unit, prof ir.Profile, fams []oracles.Family, k int) (Plan, error)
}

// ErrUnsupported: the profile does not support an extended feature the unit
// uses. The unit is skipped on that engine.
var ErrUnsupported = errors.New("runner: unit uses a feature the engine does not support")

// AxisPlanner is the planner of Algorithm 3.
type AxisPlanner struct {
	Engine   ir.EngineRef
	Seed     int64
	KRepeats int            // manifest k_repeats, the lower bound of every plan's K
	Faults   []string       // manifest seeded_fault_set, switched on in every config
	Matrix   matrix.Options // manifest generator_policy.planner for this engine
	// Omissions counts, per axis and reason, the units for which an axis was
	// left at its default.
	Omissions map[matrix.Omission]int
}

// Plan implements Planner.
func (p *AxisPlanner) Plan(u ir.Unit, prof ir.Profile, fams []oracles.Family, k int) (Plan, error) {
	out := Plan{Unit: u, Engine: p.Engine.Name, Mode: p.Engine.Mode, K: max(k, p.KRepeats, 1)}
	for _, f := range u.Provenance.ExtendedFeatures {
		if prof.Features[string(f)].Level != "supported" {
			return out, fmt.Errorf("%w: %s", ErrUnsupported, f)
		}
	}
	cfgs, om, err := matrix.Select(prof, func(axis string) (bool, bool) { return oracles.AxisPlannable(prof, axis, u) }, p.Seed, p.Matrix)
	if err != nil {
		return out, err
	}
	if p.Omissions == nil {
		p.Omissions = map[matrix.Omission]int{}
	}
	for _, o := range om {
		p.Omissions[o]++
	}
	// Seeded faults are Config keys of the toy engine, not axes: they are the
	// same in every config, so O2 never compares across them.
	for _, c := range cfgs {
		for _, f := range p.Faults {
			c["fault."+f] = true
		}
	}
	out.Configs = cfgs
	for _, f := range fams {
		ds, err := f.Derive(u, prof)
		if err != nil {
			return out, fmt.Errorf("runner: %s: derive: %w", f.ID(), err)
		}
		for _, d := range ds {
			if err := checkDerivation(u, d); err != nil {
				return out, err
			}
			out.Derived = append(out.Derived, d)
		}
	}
	return out, nil
}

// checkDerivation rejects derived units the executor could not run faithfully.
func checkDerivation(u ir.Unit, d oracles.Derivation) error {
	if id, err := ir.UnitID(d.Unit); err != nil || id != d.Unit.UnitID {
		return fmt.Errorf("runner: derivation %s of %s: unit_id %s is not its hash", d.ID, u.UnitID, d.Unit.UnitID)
	}
	if u.Provenance.DerivedFromBug && !d.Unit.Provenance.DerivedFromBug {
		return fmt.Errorf("runner: derivation %s of %s drops derived_from_bug", d.ID, u.UnitID)
	}
	if !d.CoLocate {
		return nil
	}
	a, err := ids.Canonical([]any{u.Module, u.Tuples, u.Opseq})
	if err != nil {
		return err
	}
	b, err := ids.Canonical([]any{d.Unit.Module, d.Unit.Tuples, d.Unit.Opseq})
	if err != nil {
		return err
	}
	if string(a) != string(b) {
		return fmt.Errorf("runner: co-located derivation %s of %s changes the state", d.ID, u.UnitID)
	}
	return nil
}

// group is the units one worker process runs.
type group struct {
	base      ir.Unit
	coLocated []ir.Unit
}

// groups lists a plan's worker processes (per config): the base unit with its
// co-located derivations, then each other derived unit in a fresh worker.
// obs_id does not depend on the derivation, so a unit derived twice runs once;
// a co-located run is the one kept.
func (p Plan) groups() []group {
	seen := map[string]bool{p.Unit.UnitID: true}
	first := group{base: p.Unit}
	for _, d := range p.Derived {
		if d.CoLocate && !seen[d.Unit.UnitID] {
			seen[d.Unit.UnitID] = true
			first.coLocated = append(first.coLocated, d.Unit)
		}
	}
	out := []group{first}
	for _, d := range p.Derived {
		if !d.CoLocate && !seen[d.Unit.UnitID] {
			seen[d.Unit.UnitID] = true
			out = append(out, group{base: d.Unit})
		}
	}
	return out
}

// Counts is the size of a set of plans.
type Counts struct {
	BaseUnits    int `json:"base_units"`
	DerivedUnits int `json:"derived_units"`
	Workers      int `json:"workers"`
	// Issued counts query issuances (queries × configs × k); Observations
	// counts stored rows, where a batch is one row per item.
	Issued           int `json:"issued"`
	Observations     int `json:"observations"`
	BaseIssued       int `json:"base_issued"`
	BaseObservations int `json:"base_observations"`
}

func (c *Counts) addGroup(g group, configs, k int, isBase bool) {
	c.Workers += configs
	c.DerivedUnits += len(g.coLocated)
	if isBase {
		c.BaseUnits++
	} else {
		c.DerivedUnits++
	}
	for i, u := range append([]ir.Unit{g.base}, g.coLocated...) {
		slots := worker.Slots(u, k, i > 0)
		issued := 0
		for _, s := range slots {
			if s.Item <= 0 {
				issued++
			}
		}
		c.Observations += len(slots) * configs
		c.Issued += issued * configs
		if isBase && i == 0 {
			c.BaseObservations += len(slots) * configs
			c.BaseIssued += issued * configs
		}
	}
}

// FamiliesOf picks the families named by the manifest's oracle set.
func FamiliesOf(all []oracles.Family, set []string) ([]oracles.Family, error) {
	var out []oracles.Family
	var have []string
	for _, f := range all {
		have = append(have, f.ID())
		if slices.Contains(set, f.ID()) {
			out = append(out, f)
		}
	}
	if len(out) != len(set) {
		return nil, fmt.Errorf("runner: oracle_set %v, available %s", set, strings.Join(have, ","))
	}
	return out, nil
}
