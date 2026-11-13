// Package o5 is the basic state family: read-your-writes, revocation and
// snapshot stability, for queries that demand freshness. Staleness under a
// mode that permits it is measured, never reported.
//
// It needs no specification. The folded unit loads the state an opseq ends in
// directly, without any history; a query that demanded freshness after the
// history must answer as it does there.
package o5

import (
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Family is O5.
type Family struct{}

// New returns the family.
func New() base.Family { return Family{} }

// ID implements base.Family.
func (Family) ID() string { return "O5" }

const foldedPrefix = "O5.folded_state#"

// Derive returns the folded unit, or nothing for a unit without mutations or
// with an ambiguous final state.
func (Family) Derive(u ir.Unit, p ir.Profile) ([]base.Derivation, error) {
	st := base.StateAt(u, len(u.Opseq))
	if st.Mutations == 0 || st.Ambiguous {
		return nil, nil
	}
	x := base.CloneUnit(u)
	x.Module, x.Tuples, x.Opseq = st.Module, append([]ir.Tuple{}, st.Tuples...), []ir.Op{}
	qmap := make([]int, len(x.Queries))
	for i := range x.Queries {
		// Tokens refer to opseq entries that no longer exist. The cold answer
		// is the yardstick, so it reads at head wherever the engine can promise
		// that: the folded unit's initial load can be missed by a stale read too.
		f := base.FreshnessOf(p, nil, u, u.Queries[i], len(u.Opseq))
		qmap[i] = i
		if f.Pinned && f.Cursor != len(u.Opseq) {
			qmap[i] = -1 // pinned to an earlier state
		}
		x.Queries[i] = atHead(p, x.Queries[i])
	}
	x, err := base.Seal(x, "o5:folded_state")
	if err != nil {
		return nil, err
	}
	if base.Accepts(p, u, x) != "" {
		return nil, nil
	}
	return []base.Derivation{{ID: foldedPrefix + "0", Unit: x, QueryMap: qmap, Expect: base.ExpectEqual}}, nil
}

func atHead(p ir.Profile, q ir.Query) ir.Query {
	q.Consistency = nil
	for _, m := range p.ConsistencyModes {
		if m.Promise == "linearizable_reads" {
			q.Consistency = &ir.Consistency{Mode: m.Mode}
		}
	}
	if q.Items != nil {
		items := append([]ir.Query{}, q.Items...)
		for i := range items {
			items[i].Consistency = nil // the batch's applies
		}
		q.Items = items
	}
	return q
}

// Evaluate implements base.Family.
func (Family) Evaluate(in base.Input) (base.Result, error) {
	v, err := base.NewView("O5", in)
	if err != nil {
		return base.Result{}, err
	}
	e := &eval{v: v}
	for _, s := range v.Seqs {
		if s.U.Base && s.U.State(s.Cursor).Mutations > 0 {
			e.visible(s)
		}
	}
	e.snapshots()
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

// folded returns the folded unit's sequence for s, nil if it was not run.
func (e *eval) folded(s *base.Seq) *base.Seq {
	if s.Source != "final" {
		return nil
	}
	for i := range e.v.In.Derived {
		d := &e.v.In.Derived[i]
		if len(d.ID) < len(foldedPrefix) || d.ID[:len(foldedPrefix)] != foldedPrefix {
			continue
		}
		for qi, bi := range d.QueryMap {
			if bi == s.Query {
				slot := s.Slot
				slot.UnitID, slot.Query = d.Unit.UnitID, qi
				return e.v.Lookup(slot)
			}
		}
	}
	return nil
}

// visible checks that a fresh answer reflects every op before it.
func (e *eval) visible(s *base.Seq) {
	cold := e.folded(s)
	for _, a := range s.Answers {
		var wrong bool
		var claims []base.Claim
		var obs []ir.Observation
		var item *ir.Subject
		var related []string
		switch {
		case cold != nil && !cold.Fresh.Exact:
			e.v.Meter.Add("skipped_stale_permitted", "")
			continue
		case cold != nil:
			c, ok := cold.At(a.Repeat)
			if !ok {
				continue
			}
			cmp := base.Compare(e.v.Rx, s.U.State(s.Cursor), s.Q, a.Out, c.Out, false, true)
			switch cmp.Rel {
			case base.RelErrVsAnswer:
				e.v.Meter.Add("error_vs_answer", "")
				continue
			case base.RelIncomparable:
				e.v.Meter.Add("skipped_incomparable", "")
				continue
			}
			wrong, item = cmp.Rel == base.RelDiff, cmp.Item
			claims = []base.Claim{base.PointClaim(a.Out)}
			if item != nil {
				claims = []base.Claim{base.MemberClaim(cmp.AHas)}
			}
			obs = []ir.Observation{a.Obs, c.Obs}
			related = []string{cold.UnitID}
		case a.Out.IsPoint:
			// Opseq queries have no folded partner. Stale means: equal to the
			// reference at an earlier state, different at the current one.
			stale, decided := e.staleByReference(s, a)
			if !decided {
				continue
			}
			wrong, claims, obs = stale, []base.Claim{base.PointClaim(a.Out)}, []ir.Observation{a.Obs}
		default:
			continue
		}
		if !s.Fresh.Exact || !s.Fresh.Demanded {
			if wrong {
				e.v.Meter.Add("stale_under_minimize_latency", "")
			}
			e.v.Meter.Add("skipped_freshness_not_demanded", "")
			continue
		}
		if s.Fresh.Pinned && s.Fresh.Cursor != s.Cursor {
			continue // answers for an earlier state on purpose
		}
		e.v.Meter.Add("comparisons", "")
		if !wrong {
			continue
		}
		f := base.Finding{Invariant: invariant(s, claims), U: s.U, API: s.API(), Obs: obs, Related: related,
			Claims: claims, Enum: !a.Out.IsPoint}
		if fact, ok := base.FactOf(s.U.State(s.Cursor), s.Q, item); ok {
			f.Fact = &fact
		}
		e.out = append(e.out, f)
		return
	}
}

// invariant: a grant that survives a removal is a revocation failure; every
// other missed effect is a read-your-writes failure.
func invariant(s *base.Seq, cs []base.Claim) string {
	st := s.U.State(s.Cursor)
	grants := len(cs) > 0 && cs[0].OK && cs[0].V != semantics.Deny
	if st.Removals && grants {
		return "O5.revocation"
	}
	return "O5.read_your_writes"
}

func (e *eval) staleByReference(s *base.Seq, a base.Answer) (stale, decided bool) {
	ref := func(n int) (semantics.Verdict, bool) {
		f, ok := base.FactOf(s.U.State(n), s.Q, nil)
		if !ok {
			return 0, false
		}
		v, _, ok, why := e.v.RefPoint(f.St, f.Subj, f.Rel, f.Obj, f.CtxTuples)
		if !ok {
			e.v.Meter.Add(why, "")
		}
		return v, ok
	}
	now, ok := ref(s.Cursor)
	if !ok {
		return false, false
	}
	if a.Out.V == now {
		return false, true
	}
	for n := s.Cursor - 1; n >= 0; n-- {
		if v, ok := ref(n); ok && v == a.Out.V {
			return true, true
		}
	}
	return false, false // wrong, but not a stale answer: O1's finding
}

// snapshots: queries pinned to one revision agree whatever was written since.
func (e *eval) snapshots() {
	v := e.v
	for _, op := range v.In.Unit.Opseq {
		if op.Op == "update_model" {
			return // no engine promises schema-pinned snapshots
		}
	}
	groups := map[string][]*base.Seq{}
	var order []string
	for _, s := range v.Seqs {
		if !s.U.Base || !s.Fresh.Pinned || s.AmbiguousCtx {
			continue
		}
		k := fmt.Sprintf("%s|%s|%s|%s", s.Build, s.Config, s.API(), base.CanonJSON(s.Q))
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], s)
	}
	for _, k := range order {
		e.snapshot(groups[k])
	}
}

func (e *eval) snapshot(ss []*base.Seq) {
	for i, s := range ss {
		for _, t := range ss[i+1:] {
			if s.Cursor == t.Cursor {
				continue // plain repetition is O2's
			}
			for _, x := range s.Answers {
				for _, y := range t.Answers {
					c := base.Compare(e.v.Rx, s.St, s.Q, x.Out, y.Out, false, true)
					if c.Rel == base.RelErrVsAnswer {
						e.v.Meter.Add("error_vs_answer", "snapshot")
						continue
					}
					e.v.Meter.Add("comparisons", "snapshot")
					if c.Rel != base.RelDiff {
						continue
					}
					f := base.Finding{Invariant: "O5.snapshot_stable", U: s.U, API: s.API(), Obs: []ir.Observation{x.Obs, y.Obs},
						Unstable: true, Enum: !x.Out.IsPoint, Claims: []base.Claim{base.PointClaim(x.Out), base.PointClaim(y.Out)}}
					if c.Item != nil {
						f.Claims = []base.Claim{base.MemberClaim(c.AHas), base.MemberClaim(!c.AHas)}
					}
					if fact, ok := base.FactOf(s.St, s.Q, c.Item); ok {
						f.Fact = &fact
					}
					e.out = append(e.out, f)
					return
				}
			}
		}
	}
}
