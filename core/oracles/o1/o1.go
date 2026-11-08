// Package o1 is the reference differential: every engine answer must equal the
// ReBAC-Core verdict, modulo the limit lattice and the profile's relaxations.
// Units with negation through a cycle are judged by the well-founded reference
// instead, see wellfounded.go.
package o1

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Family is O1.
type Family struct{}

// New returns the family.
func New() base.Family { return Family{} }

// ID implements base.Family.
func (Family) ID() string { return "O1" }

// Derive implements base.Family: O1 needs no extra executions.
func (Family) Derive(ir.Unit, ir.Profile) ([]base.Derivation, error) { return nil, nil }

// Evaluate implements base.Family.
func (Family) Evaluate(in base.Input) (base.Result, error) {
	wf := in.Ref == nil && in.RefWF != nil
	if wf {
		in.Ref = cycleFree{in.RefWF} // for Report: resolves cycle_free facts only
	}
	v, err := base.NewView("O1", in)
	if err != nil {
		return base.Result{}, err
	}
	e := &eval{v: v, groups: map[string]*group{}}
	if wf {
		e.wf = &wellFounded{facts: map[string]wfAnswer{}, promised: promisesFailClosed(in.Ctx.Profile)}
	}
	for _, s := range v.Seqs {
		if v.Own(s) {
			e.seq(s)
		}
	}
	res := base.Result{}
	for _, k := range e.order {
		d, err := v.Report(e.groups[k].f)
		if err == nil && e.groups[k].f.Invariant == undefinedFailClosed {
			d = resolveUndefined(d, e.groups[k].f.Enum)
		}
		if err != nil {
			return base.Result{}, err
		}
		res.Discrepancies = append(res.Discrepancies, d)
	}
	res.Measurements = v.Measurements()
	return res, nil
}

// group collects the observations of one wrong answer: the same query wrong
// in the same direction under several configs or repeats is one discrepancy.
type group struct{ f base.Finding }

type eval struct {
	v      *base.View
	groups map[string]*group
	order  []string
	wf     *wellFounded // nil on admitted units
}

func (e *eval) seq(s *base.Seq) {
	v := e.v
	switch {
	case s.Q.Kind == "expand":
		v.Meter.AddN("skipped_expand", "", len(s.Answers)) // structural; O3 resolves it
		return
	case !s.Fresh.Exact:
		v.Meter.AddN("skipped_stale_permitted", "", len(s.Answers))
		return
	case s.AmbiguousCtx:
		v.Meter.AddN("skipped_ambiguous_batch_context", "", len(s.Answers))
		return
	}
	for _, a := range s.Answers {
		switch {
		case a.Out.Err != nil && base.Rejected(a.Out.Err):
			v.Meter.Add("skipped_engine_rejected", a.Out.Err.Class)
		case a.Out.Err != nil:
			// An error is never a wrong verdict; O6 judges errors.
			v.Meter.Add("error_vs_answer", a.Out.Err.Class)
		case e.wf != nil:
			e.wellFounded(s, a)
		case a.Out.IsPoint:
			e.point(s, a)
		case a.Out.Dec.Enum != nil:
			e.enum(s, a)
		}
	}
}

func (e *eval) point(s *base.Seq, a base.Answer) {
	f, ok := base.FactOf(s.St, s.Q, nil)
	if !ok {
		return
	}
	truth, _, ok, why := e.v.RefPoint(f.St, f.Subj, f.Rel, f.Obj, f.CtxTuples)
	if !ok {
		e.v.Meter.Add(why, "")
		return
	}
	e.v.Meter.Add("comparisons", s.API())
	if a.Out.V == truth {
		return
	}
	if e.v.Rx.Reflexive && f.Subj.Relation != "" {
		e.v.Meter.Add("relaxed_reflexive_userset", "")
		return
	}
	e.add("O1.ref_equal", s, a, f, base.PointClaim(a.Out))
}

// enum checks the limit lattice item by item against point verdicts:
// complete ⇒ items = truth, otherwise items ⊆ truth. COND members decide
// nothing (an engine may evaluate, list or drop them).
func (e *eval) enum(s *base.Seq, a base.Answer) {
	v := e.v
	if v.In.Ref == nil || s.St.Ambiguous {
		why := "skipped_not_admitted"
		if v.In.Ref != nil {
			why = "skipped_ambiguous_state"
		}
		v.Meter.Add(why, "")
		return
	}
	full := s.Q
	full.Limit, full.PageSize, full.Streaming = nil, nil, nil
	ref, _, err := v.In.Ref.Evaluate(s.St.Module, s.St.Tuples, full)
	if err != nil || ref.Error != nil || ref.Enum == nil {
		v.Meter.Add("skipped_reference_refused", "")
		return
	}
	v.Meter.Add("comparisons", s.API())
	cands := base.Candidates(s.St, s.Q, a.Out, base.Outcome{Dec: ref.Decision})
	for _, it := range cands {
		f, ok := base.FactOf(s.St, s.Q, &it)
		if !ok {
			continue
		}
		truth, _, ok, why := v.RefPoint(f.St, f.Subj, f.Rel, f.Obj, f.CtxTuples)
		if !ok {
			v.Meter.Add(why, "enumeration_item")
			continue
		}
		m := base.Member(v.Rx, s.Q, a.Out, it)
		if m == base.Unknown || (m == base.Yes) == (truth != semantics.Deny) {
			continue
		}
		if v.Rx.Reflexive && f.Subj.Relation != "" {
			v.Meter.Add("relaxed_reflexive_userset", "enumeration_item")
			continue
		}
		e.add("O1.ref_enum_lattice", s, a, f, base.MemberClaim(m == base.Yes))
		return // one disputed item per answer is enough
	}
}

func (e *eval) add(inv string, s *base.Seq, a base.Answer, f base.Fact, c base.Claim) {
	k := inv + "|" + s.UnitID + "|" + s.API() + "|" + string(base.CanonJSON(s.Q)) + "|" + c.V.String()
	g := e.groups[k]
	if g == nil {
		g = &group{base.Finding{Invariant: inv, U: s.U, API: s.API(), Fact: &f, Claims: []base.Claim{c}, Enum: c.Member}}
		e.groups[k] = g
		e.order = append(e.order, k)
	}
	g.f.Obs = append(g.f.Obs, a.Obs)
}
