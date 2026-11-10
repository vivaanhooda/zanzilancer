// Package o2 is the configuration differential (declared-equivalent configs
// must agree) and repeat stability (identical queries at an unchanged state
// must agree).
package o2

import (
	"fmt"
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// Family is O2.
type Family struct{}

// New returns the family.
func New() base.Family { return Family{} }

// ID implements base.Family.
func (Family) ID() string { return "O2" }

// Derive implements base.Family: the planner already runs every config.
func (Family) Derive(ir.Unit, ir.Profile) ([]base.Derivation, error) { return nil, nil }

// Evaluate implements base.Family.
func (Family) Evaluate(in base.Input) (base.Result, error) {
	v, err := base.NewView("O2", in)
	if err != nil {
		return base.Result{}, err
	}
	var fs []base.Finding
	fs = append(fs, configs(v)...)
	fs = append(fs, consistency(v)...)
	fs = append(fs, repeats(v)...)
	res := base.Result{}
	for _, f := range fs {
		d, err := v.Report(f)
		if err != nil {
			return base.Result{}, err
		}
		res.Discrepancies = append(res.Discrepancies, d)
	}
	res.Measurements = v.Measurements()
	return res, nil
}

// clash is one disagreeing pair of answers.
type clash struct {
	cmp  base.Comparison
	a, b base.Answer
}

// firstClash compares two sequences repeat by repeat.
func firstClash(v *base.View, s, t *base.Seq, modulo bool) (clash, bool) {
	for _, x := range s.Answers {
		y, ok := t.At(x.Repeat)
		if !ok {
			continue
		}
		c := base.Compare(v.Rx, s.St, s.Q, x.Out, y.Out, modulo, false)
		switch c.Rel {
		case base.RelDiff:
			v.Meter.Add("comparisons", "")
			return clash{c, x, y}, true
		case base.RelErrVsAnswer:
			v.Meter.Add("error_vs_answer", "")
		case base.RelIncomparable:
			v.Meter.Add("skipped_incomparable", "")
		default:
			v.Meter.Add("comparisons", "")
		}
	}
	return clash{}, false
}

func finding(inv string, v *base.View, s *base.Seq, c clash, pair string) base.Finding {
	f := base.Finding{Invariant: inv, U: s.U, API: s.API(), AxisPair: pair, Obs: []ir.Observation{c.a.Obs, c.b.Obs},
		Enum: !c.a.Out.IsPoint, MajorityOK: true, Claims: claims(c)}
	if fact, ok := base.FactOf(s.St, s.Q, c.cmp.Item); ok {
		f.Fact = &fact
	}
	return f
}

func claims(c clash) []base.Claim {
	if c.cmp.Item != nil {
		return []base.Claim{base.MemberClaim(c.cmp.AHas), base.MemberClaim(!c.cmp.AHas)}
	}
	return []base.Claim{base.PointClaim(c.a.Out), base.PointClaim(c.b.Out)}
}

// configs compares every query across equivalent configs. A wrong config
// disagrees with many others; only the pairs that differ in the fewest axes
// are reported, because they name the responsible axis.
func configs(v *base.View) []base.Finding {
	type key struct {
		unit, build, source string
		query, item         int
	}
	groups := map[key][]*base.Seq{}
	var order []key
	for _, s := range v.Seqs {
		if !v.Own(s) {
			continue
		}
		k := key{s.UnitID, s.Build, s.Source, s.Query, s.Item}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], s)
	}
	var out []base.Finding
	for _, k := range order {
		ss := groups[k]
		var found []base.Finding
		var axes []int
		least := 0
		for i, s := range ss {
			if !s.Fresh.Exact {
				v.Meter.Add("skipped_stale_permitted", "")
				continue
			}
			for _, t := range ss[i+1:] {
				if !t.Fresh.Exact || s.Fresh.Cursor != t.Fresh.Cursor {
					v.Meter.Add("skipped_stale_permitted", "")
					continue
				}
				p := v.Pair(s.Config, t.Config, s)
				if !p.OK {
					v.Meter.Add(p.Why, "")
					continue
				}
				c, bad := firstClash(v, s, t, p.ModuloErrors)
				if !bad {
					continue
				}
				f := finding("O2.config_equal", v, s, c, p.Pair)
				f.Votes = votes(v, ss, s, t, c)
				found = append(found, f)
				axes = append(axes, len(p.Axes))
				if least == 0 || len(p.Axes) < least {
					least = len(p.Axes)
				}
			}
		}
		for i, f := range found {
			if axes[i] == least {
				out = append(out, f)
			}
		}
	}
	return out
}

// votes are the other configs' answers to the disputed question.
func votes(v *base.View, ss []*base.Seq, s, t *base.Seq, c clash) []base.Claim {
	var out []base.Claim
	for _, o := range ss {
		if o == s || o == t || !o.Fresh.Exact || !v.Pair(s.Config, o.Config, s).OK {
			continue
		}
		a, ok := o.At(c.a.Repeat)
		if !ok || a.Out.Err != nil {
			continue
		}
		switch {
		case a.Out.IsPoint:
			out = append(out, base.PointClaim(a.Out))
		case c.cmp.Item != nil && a.Out.Dec.Enum != nil:
			if m := base.Member(v.Rx, o.Q, a.Out, *c.cmp.Item); m != base.Unknown {
				out = append(out, base.MemberClaim(m == base.Yes))
			}
		}
	}
	return out
}

// consistency compares the same query under different request consistency
// modes inside one process. OpenFGA's HIGHER_CONSISTENCY bypasses its caches,
// so this exposes a poisoned cache without a second config (the CVE reproductions). It
// applies only if the profile declares the axis and both answers must reflect
// the same state.
func consistency(v *base.View) []base.Finding {
	p := v.In.Ctx.Profile
	var axis *ir.ProfileAxis
	for i := range p.Axes {
		if p.Axes[i].ID == "request.consistency" {
			axis = &p.Axes[i]
		}
	}
	// Both answers must reflect one known state (sameQuestion requires it),
	// which implies every registered condition of this axis.
	if axis == nil || axis.Preserving == "not_preserving" || (axis.Preserving == "conditional" && !base.Registered(p.Engine, *axis)) {
		return nil
	}
	var out []base.Finding
	for _, ss := range sameQuestion(v, func(q ir.Query) ir.Query { q.Consistency = nil; return q }) {
		found := false // one pair per question
		for i, s := range ss {
			for _, t := range ss[i+1:] {
				if found {
					break
				}
				ms, mt := base.Mode(p, v.Config(s.Config), s.Q), base.Mode(p, v.Config(t.Config), t.Q)
				if ms == mt {
					continue
				}
				if c, bad := firstClash(v, s, t, false); bad {
					out = append(out, finding("O2.config_equal", v, s, c, "request.consistency="+min(ms, mt)+"|"+max(ms, mt)))
					found = true
				}
			}
		}
	}
	return out
}

// sameQuestion groups the pooled sequences (one process, one cache lifetime)
// that ask the same question at the same state through the same API. norm
// removes the part of the query that may differ.
func sameQuestion(v *base.View, norm func(ir.Query) ir.Query) [][]*base.Seq {
	groups := map[string][]*base.Seq{}
	var order []string
	for _, s := range v.Seqs {
		if !v.Pooled(s) {
			continue
		}
		if !s.Fresh.Exact {
			continue // counted by configs
		}
		k := fmt.Sprintf("%s|%s|%s|%d|%s", s.Build, s.Config, s.API(), s.Mutations(), base.CanonJSON(norm(s.Q)))
		if s.Item >= 0 {
			// An item's answer may depend on its batch; keep batches apart.
			k += fmt.Sprintf("|%d|%s", s.Item, base.CanonJSON(s.Whole))
		}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], s)
	}
	out := make([][]*base.Seq, 0, len(order))
	for _, k := range order {
		out = append(out, groups[k])
	}
	return out
}

// repeats checks that the full sequence of answers to one question in one
// process is constant: the k repeats and any later re-issue of the query.
func repeats(v *base.View) []base.Finding {
	var out []base.Finding
	for _, ss := range sameQuestion(v, func(q ir.Query) ir.Query { return q }) {
		type tagged struct {
			s *base.Seq
			a base.Answer
		}
		var all []tagged
		for _, s := range ss {
			for _, a := range s.Answers {
				all = append(all, tagged{s, a})
			}
		}
		var bad *clash
		for i := range all {
			for j := i + 1; j < len(all) && bad == nil; j++ {
				c := base.Compare(v.Rx, all[i].s.St, all[i].s.Q, all[i].a.Out, all[j].a.Out, false, false)
				switch c.Rel {
				case base.RelDiff:
					bad = &clash{c, all[i].a, all[j].a}
				case base.RelErrVsAnswer:
					v.Meter.Add("error_vs_answer", "repeat")
				}
			}
		}
		v.Meter.AddN("comparisons", "repeat", max(len(all)-1, 0))
		if bad == nil {
			continue
		}
		f := finding("O2.repeat_stable", v, all[0].s, *bad, "")
		f.Unstable, f.MajorityOK = true, false
		f.Obs = nil
		for _, t := range all { // the sequence is the evidence, not just the pair
			f.Obs = append(f.Obs, t.a.Obs)
		}
		out = append(out, f)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].U.Base && !out[j].U.Base })
	return out
}
