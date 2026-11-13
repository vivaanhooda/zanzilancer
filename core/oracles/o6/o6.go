// Package o6 is robustness: engine panics, unbounded work and
// nondeterministic limits. Its findings are reported, never claimed as a
// contribution (docs/design.md, O6).
package o6

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// Family is O6.
type Family struct{}

// New returns the family.
func New() base.Family { return Family{} }

// ID implements base.Family.
func (Family) ID() string { return "O6" }

// Derive implements base.Family: no extra executions.
func (Family) Derive(ir.Unit, ir.Profile) ([]base.Derivation, error) { return nil, nil }

// Evaluate implements base.Family.
func (Family) Evaluate(in base.Input) (base.Result, error) {
	v, err := base.NewView("O6", in)
	if err != nil {
		return base.Result{}, err
	}
	var fs []base.Finding
	for _, s := range v.Seqs {
		if v.Own(s) {
			fs = append(fs, errors(v, s)...)
			fs = append(fs, limits(v, s)...)
		}
	}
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

// errors reports at most one panic and one unbounded answer per sequence. A
// resource error the profile declares as a limit is measured. The executor's
// own kills (class harness) never reach an oracle.
func errors(v *base.View, s *base.Seq) []base.Finding {
	var out []base.Finding
	done := map[string]bool{}
	for _, a := range s.Answers {
		v.Meter.Add("comparisons", "")
		e := a.Out.Err
		if e == nil {
			e = a.Obs.Decision.Error
		}
		if e == nil {
			continue
		}
		inv := ""
		switch {
		case e.Class == base.ClassInternal:
			inv = "O6.panic"
		case base.LimitError(e) && !v.Rx.RelaxesLimit(e):
			inv = "O6.unbounded"
		case base.LimitError(e):
			v.Meter.Add("declared_limit_error", e.Class)
		}
		if inv != "" && !done[inv] {
			done[inv] = true
			out = append(out, base.Finding{Invariant: inv, U: s.U, API: s.API(), Obs: []ir.Observation{a.Obs}})
		}
	}
	return out
}

// limits: across the repeats of one query, a resource limit either applies or
// it does not; and an enumeration never exceeds the limit it was given. A
// cycle relaxation covers the first (P-3: cyclic data may end either way).
func limits(v *base.View, s *base.Seq) []base.Finding {
	f := base.Finding{Invariant: "O6.limit_nondeterministic", U: s.U, API: s.API(), Unstable: true}
	var hit, answered *ir.Observation
	for i := range s.Answers {
		a := &s.Answers[i]
		switch {
		case a.Out.Err != nil && a.Out.Err.Class == base.ClassExhausted:
			hit = &a.Obs
		case a.Out.Err == nil:
			answered = &a.Obs
		}
		if e := a.Obs.Decision.Enum; e != nil && s.Q.Limit != nil && len(e.Items) > *s.Q.Limit {
			f.Obs = []ir.Observation{a.Obs}
			return []base.Finding{f}
		}
	}
	if hit == nil || answered == nil {
		return nil
	}
	if v.Rx.CycleIsError {
		v.Meter.Add("limit_flip_relaxed", "")
		return nil
	}
	f.Obs = []ir.Observation{*hit, *answered}
	return []base.Finding{f}
}
