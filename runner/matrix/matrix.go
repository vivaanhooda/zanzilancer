// Package matrix selects the configurations a unit runs under (Algorithm 3):
// the default, every singleton flip against it, and extra rows until every
// pair of values of two axes occurs in some configuration.
package matrix

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Reasons an axis is left at the engine's default.
const (
	OmitNotPreserving     = "not_preserving"
	OmitConditionUnknown  = "condition_unknown"
	OmitConditionNotMet   = "condition_not_met"
	OmitNotSettable       = "not_settable"
	OmitDefaultUndeclared = "default_not_among_values"
	OmitNotSelected       = "not_selected" // the campaign varies other axes only
)

// Options are a campaign's choices for the matrix (manifest
// generator_policy.planner).
type Options struct {
	// Baseline replaces the profile default of an axis: the default config has
	// this value, flips are taken against it, and every config carries it if
	// the axis is not varied (D20: SpiceDB request.consistency).
	Baseline map[string]any
	// Axes, if not nil, are the only axes varied; the others are omitted.
	Axes []string
	// SingletonsOnly drops the pairwise rows: the default and its flips.
	SingletonsOnly bool
}

// Plannable says whether a conditional axis may be varied (see
// oracles.AxisPlannable): ok is only meaningful if known.
type Plannable func(axisID string) (ok, known bool)

// Omission is an axis that was not varied.
type Omission struct{ Axis, Reason string }

// axis is one varied axis. values[0] is the default.
type axis struct {
	id     string
	values []any
}

// Active splits p's axes into those to vary and the omissions. Axes that the
// profile does not mark inproc_settable need infrastructure the runner does
// not provide (a database, a cluster), so they are left alone in every mode.
func active(p ir.Profile, plannable Plannable, o Options) (out []axis, om []Omission, err error) {
	for _, a := range p.Axes {
		skip := func(why string) { om = append(om, Omission{a.ID, why}) }
		if v, ok := o.Baseline[a.ID]; ok {
			a.Default = v
		}
		if o.Axes != nil && !slices.Contains(o.Axes, a.ID) {
			skip(OmitNotSelected)
			continue
		}
		switch a.Preserving {
		case "preserving", "preserving_modulo_errors":
		case "not_preserving":
			skip(OmitNotPreserving)
			continue
		case "conditional":
			ok, known := plannable(a.ID)
			if !known {
				skip(OmitConditionUnknown)
				continue
			}
			if !ok {
				skip(OmitConditionNotMet)
				continue
			}
		default:
			return nil, nil, fmt.Errorf("matrix: axis %s: unknown preservation %q", a.ID, a.Preserving)
		}
		if a.InprocSettable == nil || !*a.InprocSettable {
			skip(OmitNotSettable)
			continue
		}
		def := key(a.Default)
		vals := []any{a.Default}
		found := false
		for _, v := range a.Values {
			if key(v) == def {
				found = true
			} else {
				vals = append(vals, v)
			}
		}
		if !found {
			skip(OmitDefaultUndeclared)
			continue
		}
		out = append(out, axis{a.ID, vals})
	}
	slices.SortFunc(out, func(a, b axis) int {
		if a.id < b.id {
			return -1
		}
		return 1
	})
	return out, om, nil
}

// check refuses options that name what the profile does not have.
func (o Options) check(p ir.Profile) error {
	byID := map[string]ir.ProfileAxis{}
	for _, a := range p.Axes {
		byID[a.ID] = a
	}
	for _, id := range o.Axes {
		if _, ok := byID[id]; !ok {
			return fmt.Errorf("matrix: planner axis %q is not in the %s profile", id, p.Engine)
		}
	}
	for id, v := range o.Baseline {
		a, ok := byID[id]
		if !ok {
			return fmt.Errorf("matrix: baseline axis %q is not in the %s profile", id, p.Engine)
		}
		if !slices.ContainsFunc(a.Values, func(x any) bool { return key(x) == key(v) }) {
			return fmt.Errorf("matrix: baseline %s=%v is not one of the axis values", id, v)
		}
	}
	return nil
}

func key(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v) // profile values came from JSON
	}
	return string(b)
}

// pair is (axis a = value i, axis b = value j) with a < b.
type pair struct{ a, i, b, j int }

// Select returns the configurations for p, deterministically for a seed. The
// first is the default; omitted axes are not mentioned in any configuration,
// so the engine keeps them at its own default.
func Select(p ir.Profile, plannable Plannable, seed int64, o Options) ([]contract.Config, []Omission, error) {
	if err := o.check(p); err != nil {
		return nil, nil, err
	}
	axes, om, err := active(p, plannable, o)
	if err != nil {
		return nil, nil, err
	}
	rng := rand.New(rand.NewPCG(uint64(seed), 0x7a6c))
	rows := [][]int{make([]int, len(axes))}
	for a := range axes {
		for v := 1; v < len(axes[a].values); v++ {
			r := make([]int, len(axes))
			r[a] = v
			rows = append(rows, r)
		}
	}
	// Pairs with a default on either side occur in the rows above.
	var open []pair
	for a := range axes {
		if o.SingletonsOnly {
			break
		}
		for b := a + 1; b < len(axes); b++ {
			for i := 1; i < len(axes[a].values); i++ {
				for j := 1; j < len(axes[b].values); j++ {
					open = append(open, pair{a, i, b, j})
				}
			}
		}
	}
	rng.Shuffle(len(open), func(i, j int) { open[i], open[j] = open[j], open[i] })
	for len(open) > 0 {
		row := fill(axes, open, rng)
		rows = append(rows, row)
		open = slices.DeleteFunc(open, func(p pair) bool { return row[p.a] == p.i && row[p.b] == p.j })
	}
	out := make([]contract.Config, len(rows))
	for n, r := range rows {
		c := contract.Config{}
		for id, v := range o.Baseline {
			c[id] = v
		}
		for a, v := range r {
			c[axes[a].id] = axes[a].values[v]
		}
		out[n] = c
	}
	return out, om, nil
}

// fill builds one row around the first open pair: the other axes, in random
// order, take the value that closes the most open pairs (lowest value wins a
// tie).
func fill(axes []axis, open []pair, rng *rand.Rand) []int {
	row := make([]int, len(axes))
	for i := range row {
		row[i] = -1
	}
	row[open[0].a], row[open[0].b] = open[0].i, open[0].j
	for _, a := range rng.Perm(len(axes)) {
		if row[a] >= 0 {
			continue
		}
		gain := make([]int, len(axes[a].values))
		for _, p := range open {
			if p.a == a && row[p.b] == p.j {
				gain[p.i]++
			}
			if p.b == a && row[p.a] == p.i {
				gain[p.j]++
			}
		}
		best := 0
		for v := range gain {
			if gain[v] > gain[best] {
				best = v
			}
		}
		row[a] = best
	}
	return row
}
