// Package o4 is the metamorphic family: model rewrites that must preserve
// every answer, and changes that may move answers in one direction only.
package o4

import (
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// Family is O4.
type Family struct{}

// New returns the family.
func New() base.Family { return Family{} }

// ID implements base.Family.
func (Family) ID() string { return "O4" }

// Evaluate compares each derived unit with the base unit, config by config
// and repeat by repeat.
func (Family) Evaluate(in base.Input) (base.Result, error) {
	v, err := base.NewView("O4", in)
	if err != nil {
		return base.Result{}, err
	}
	e := &eval{v: v}
	for i := range in.Derived {
		if strings.HasPrefix(in.Derived[i].ID, "O4.") {
			e.derivation(&in.Derived[i])
		}
	}
	res := base.Result{}
	for _, f := range e.out {
		d, err := v.Report(f)
		if err != nil {
			return base.Result{}, err
		}
		res.Discrepancies = append(res.Discrepancies, d)
	}
	res.Measurements = v.Measurements()
	return res, nil
}

type eval struct {
	v   *base.View
	out []base.Finding
}

// rewriteName is the <rewrite> part of "O4.<rewrite>#<n>".
func rewriteName(id string) string {
	name := strings.TrimPrefix(id, "O4.")
	if i := strings.IndexByte(name, '#'); i >= 0 {
		name = name[:i]
	}
	return name
}

func invariant(d *base.Derivation) string {
	switch d.Expect {
	case base.ExpectUp:
		return "O4.monotone_up"
	case base.ExpectDown:
		return "O4.monotone_down"
	case base.ExpectSubset, base.ExpectSuperset:
		return "O4.limit_grow"
	}
	return "O4.preserve_" + rewriteName(d.ID)
}

func (e *eval) derivation(d *base.Derivation) {
	v := e.v
	ran := false
	for _, s := range v.Seqs {
		// Only final queries are mapped; s is the base side.
		if !s.U.Base || s.Source != "final" {
			continue
		}
		for qi, bi := range d.QueryMap {
			if bi != s.Query {
				continue
			}
			slot := s.Slot
			slot.UnitID, slot.Query = d.Unit.UnitID, qi
			t := v.Lookup(slot)
			if t == nil {
				continue
			}
			ran = true
			if !s.Fresh.Exact || !t.Fresh.Exact {
				v.Meter.Add("skipped_stale_permitted", "")
				continue
			}
			e.pair(d, s, t)
		}
	}
	if !ran {
		v.Meter.Add("skipped_not_run", rewriteName(d.ID)) // rejected by the engine or the planner
	}
}

func (e *eval) pair(d *base.Derivation, s, t *base.Seq) {
	v := e.v
	inv := invariant(d)
	for _, x := range s.Answers {
		y, ok := t.At(x.Repeat)
		if !ok {
			continue
		}
		yo := y.Out
		if rewriteName(d.ID) == "alpha_rename" {
			yo = renameBack(yo)
		}
		f := base.Finding{Invariant: inv, U: s.U, Related: []string{d.Unit.UnitID}, API: s.API(), Obs: []ir.Observation{x.Obs, y.Obs}, Enum: !x.Out.IsPoint}
		var item *ir.Subject
		switch d.Expect {
		case base.ExpectEqual:
			c := base.Compare(v.Rx, s.St, s.Q, x.Out, yo, false, true)
			switch c.Rel {
			case base.RelErrVsAnswer:
				v.Meter.Add("error_vs_answer", inv)
				continue
			case base.RelIncomparable:
				v.Meter.Add("skipped_incomparable", inv)
				continue
			}
			v.Meter.Add("comparisons", inv)
			if c.Rel == base.RelEqual {
				continue
			}
			item = c.Item
			f.Claims = []base.Claim{base.PointClaim(x.Out), base.PointClaim(yo)}
			if item != nil {
				f.Claims = []base.Claim{base.MemberClaim(c.AHas), base.MemberClaim(!c.AHas)}
			}
			f.MajorityOK, f.Split, f.Votes = true, true, e.votes(s, x.Repeat, item)
			if fact, ok := base.FactOf(s.St, s.Q, item); ok {
				f.Fact = &fact
			}
		default:
			lo, hi := x.Out, yo // expected lo ⊑ hi
			if d.Expect == base.ExpectDown || d.Expect == base.ExpectSubset {
				lo, hi = yo, x.Out
			}
			holds, decided, it := base.LessEq(v.Rx, t.St, s.Q, lo, hi)
			if !decided {
				v.Meter.Add("error_vs_answer", inv)
				continue
			}
			v.Meter.Add("comparisons", inv)
			if holds {
				continue
			}
			item = it
			e.directional(&f, d, s, t, x.Out, yo, item)
		}
		e.out = append(e.out, f)
		return // one discrepancy per derivation and query is enough
	}
}

// directional sets the disputed fact. Base and derived are different models,
// so there is one truth per side: the side the reference contradicts is the
// wrong one. If it contradicts neither or cannot decide, the direction stays
// unresolved; the majority has no say across different models.
func (e *eval) directional(f *base.Finding, d *base.Derivation, s, t *base.Seq, bo, do base.Outcome, item *ir.Subject) {
	claim := func(o base.Outcome, q ir.Query) base.Claim {
		if item == nil {
			return base.PointClaim(o)
		}
		return base.MemberClaim(base.Member(e.v.Rx, q, o, *item) == base.Yes)
	}
	bf, ok1 := base.FactOf(s.St, s.Q, item)
	df, ok2 := base.FactOf(t.St, t.Q, item)
	if !ok1 || !ok2 {
		return
	}
	f.Claims, f.Fact = []base.Claim{claim(bo, s.Q)}, &bf
	dc := claim(do, t.Q)
	if truth, _, ok, _ := e.v.RefPoint(df.St, df.Subj, df.Rel, df.Obj, df.CtxTuples); ok && !dc.Agrees(truth) {
		f.Claims, f.Fact = []base.Claim{dc}, &df
	}
}

// votes are the other configs' answers to the base query.
func (e *eval) votes(s *base.Seq, repeat int, item *ir.Subject) []base.Claim {
	var out []base.Claim
	for _, o := range e.v.Seqs {
		if o.Slot == s.Slot || !o.U.Base || o.Build != s.Build || o.Source != s.Source || o.Query != s.Query || o.Item != s.Item ||
			!o.Fresh.Exact || !e.v.Pair(s.Config, o.Config, s).OK {
			continue
		}
		a, ok := o.At(repeat)
		switch {
		case !ok || a.Out.Err != nil:
		case a.Out.IsPoint:
			out = append(out, base.PointClaim(a.Out))
		case item != nil && a.Out.Dec.Enum != nil:
			if m := base.Member(e.v.Rx, o.Q, a.Out, *item); m != base.Unknown {
				out = append(out, base.MemberClaim(m == base.Yes))
			}
		}
	}
	return out
}

// renamePrefix marks every name and id of the α-renamed unit. A prefix is
// reversible without a table and keeps identifiers legal on every engine.
const renamePrefix = "zlr"

func renameBack(o base.Outcome) base.Outcome {
	if o.Dec.Enum == nil {
		return o
	}
	back := func(xs []ir.Subject) []ir.Subject {
		out := make([]ir.Subject, len(xs))
		for i, s := range xs {
			out[i] = ir.Subject{Type: strings.TrimPrefix(s.Type, renamePrefix), ID: strings.TrimPrefix(s.ID, renamePrefix),
				Relation: strings.TrimPrefix(s.Relation, renamePrefix), Wildcard: s.Wildcard}
		}
		return out
	}
	e := *o.Dec.Enum
	e.Items = back(e.Items)
	e.Excluded = append([]ir.EnumExcluded(nil), e.Excluded...)
	for i := range e.Excluded {
		e.Excluded[i].Subjects = back(e.Excluded[i].Subjects)
	}
	o.Dec.Enum = &e
	return o
}
