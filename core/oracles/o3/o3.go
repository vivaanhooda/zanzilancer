// Package o3 is API redundancy: the public decision APIs must agree on a
// fixed state, modulo the limit lattice.
//
// Every pair it compares comes from one engine process and one cache
// lifetime (the CVE reproductions): the base unit's queries and those of the co-located
// derivation that Derive returns. Answers from other configs or processes are
// never paired here; that is O2's job.
package o3

import (
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Family is O3.
type Family struct{}

// New returns the family.
func New() base.Family { return Family{} }

// ID implements base.Family.
func (Family) ID() string { return "O3" }

// Evaluate implements base.Family.
func (Family) Evaluate(in base.Input) (base.Result, error) {
	v, err := base.NewView("O3", in)
	if err != nil {
		return base.Result{}, err
	}
	e := &eval{v: v, pools: map[string]*pool{}}
	for _, s := range v.Seqs {
		e.add(s)
	}
	for _, k := range e.order {
		e.pool(e.pools[k])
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

// pool is one process, one config, one state.
type pool struct {
	checks, batch, objs, subs, expands []*base.Seq
}

type eval struct {
	v     *base.View
	pools map[string]*pool
	order []string
	out   []base.Finding
}

func (e *eval) add(s *base.Seq) {
	v := e.v
	if !v.Pooled(s) {
		return
	}
	switch {
	case !s.Fresh.Exact:
		v.Meter.Add("skipped_stale_permitted", "")
		return
	case s.AmbiguousCtx:
		v.Meter.Add("skipped_ambiguous_batch_context", "")
		return
	}
	k := fmt.Sprintf("%s|%s|%d", s.Build, s.Config, s.Mutations())
	p := e.pools[k]
	if p == nil {
		p = &pool{}
		e.pools[k] = p
		e.order = append(e.order, k)
	}
	switch {
	case s.Item >= 0:
		p.batch = append(p.batch, s)
	case s.Q.Kind == "check":
		p.checks = append(p.checks, s)
	case s.Q.Kind == "list_objects":
		p.objs = append(p.objs, s)
	case s.Q.Kind == "list_subjects":
		p.subs = append(p.subs, s)
	case s.Q.Kind == "expand":
		p.expands = append(p.expands, s)
	}
}

func (e *eval) pool(p *pool) {
	// Re-issues of one question all take part: a poisoned answer may appear
	// in only one of them. Each (question pair, invariant) is reported once.
	done := map[string]bool{}
	once := func(inv string, a, b *base.Seq, f func() bool) {
		k := inv + "|" + question(a) + "|" + question(b)
		if !done[k] && f() {
			done[k] = true
		}
	}
	for _, c := range p.checks {
		if c.Q.Subject == nil || c.Q.Object == nil {
			continue
		}
		for _, b := range p.batch {
			if samePoint(c, b) {
				once("O3.batch_vs_check", c, b, func() bool { return e.batch(c, b) })
			}
		}
		for _, l := range p.objs {
			if c.Q.Relation == l.Q.Relation && c.Q.Object.Type == l.Q.ObjectType && *c.Q.Subject == *l.Q.Subject && c.CtxKey() == l.CtxKey() {
				once("O3.list_objects_vs_check", c, l, func() bool {
					return e.member("O3.list_objects_vs_check", c, l, ir.Subject{Type: c.Q.Object.Type, ID: c.Q.Object.ID})
				})
			}
		}
		for _, l := range p.subs {
			if c.Q.Relation == l.Q.Relation && *c.Q.Object == *l.Q.Object && c.Q.Subject.Type == l.Q.SubjectType &&
				c.Q.Subject.Relation == l.Q.SubjectRelation && c.CtxKey() == l.CtxKey() {
				if c.Q.Subject.Wildcard {
					e.v.Meter.Add("skipped_wildcard_subject", "") // engines differ on T:* as a query subject
					continue
				}
				once("O3.list_subjects_vs_check", c, l, func() bool { return e.member("O3.list_subjects_vs_check", c, l, *c.Q.Subject) })
			}
		}
	}
	for _, ls := range [][]*base.Seq{p.objs, p.subs} {
		for i, a := range ls {
			for _, b := range ls[i+1:] {
				if inv := variant(a.Q, b.Q); inv != "" {
					once(inv, a, b, func() bool { return e.variants(inv, a, b) })
				}
			}
		}
	}
	e.expand(p)
}

func question(s *base.Seq) string {
	k := string(base.CanonJSON(s.Q))
	if s.Item >= 0 {
		k += fmt.Sprintf("#%d", s.Item)
	}
	return k
}

func samePoint(a, b *base.Seq) bool {
	return b.Q.Subject != nil && b.Q.Object != nil && *a.Q.Subject == *b.Q.Subject && *a.Q.Object == *b.Q.Object &&
		a.Q.Relation == b.Q.Relation && a.CtxKey() == b.CtxKey()
}

// pairs calls f for every repeat both sequences have, until f reports.
func pairs(a, b *base.Seq, f func(x, y base.Answer) bool) bool {
	for _, x := range a.Answers {
		if y, ok := b.At(x.Repeat); ok && f(x, y) {
			return true
		}
	}
	return false
}

func (e *eval) batch(c, b *base.Seq) bool {
	return pairs(c, b, func(x, y base.Answer) bool {
		cmp := base.Compare(e.v.Rx, c.St, c.Q, x.Out, y.Out, true, true)
		if cmp.Rel == base.RelErrVsAnswer {
			e.v.Meter.Add("error_vs_answer", "batch")
			return false
		}
		e.v.Meter.Add("comparisons", "O3.batch_vs_check")
		if cmp.Rel != base.RelDiff {
			return false
		}
		f := base.Finding{Invariant: "O3.batch_vs_check", U: c.U, API: "check|batch_check_item", Obs: []ir.Observation{x.Obs, y.Obs},
			Claims: []base.Claim{base.PointClaim(x.Out), base.PointClaim(y.Out)}, Votes: e.votes(c), MajorityOK: true, Split: true}
		if fact, ok := base.FactOf(c.St, c.Q, nil); ok {
			f.Fact = &fact
		}
		e.related(&f, b)
		e.out = append(e.out, f)
		return true
	})
}

// member compares a check with the membership of its object (or subject) in
// an enumeration: item listed ⇔ verdict ≠ DENY.
func (e *eval) member(inv string, c, l *base.Seq, item ir.Subject) bool {
	return pairs(c, l, func(x, y base.Answer) bool {
		if x.Out.Err != nil || y.Out.Err != nil || !x.Out.IsPoint || y.Out.Dec.Enum == nil {
			e.v.Meter.Add("error_vs_answer", inv)
			return false
		}
		m := base.Member(e.v.Rx, l.Q, y.Out, item)
		if m == base.Unknown {
			e.v.Meter.Add("skipped_partial", inv)
			return false
		}
		e.v.Meter.Add("comparisons", inv)
		if (m == base.Yes) == (x.Out.V != semantics.Deny) {
			return false
		}
		if e.v.Rx.Reflexive && c.Q.Subject.Relation != "" {
			e.v.Meter.Add("relaxed_reflexive_userset", "")
			return false
		}
		f := base.Finding{Invariant: inv, U: c.U, API: "check|" + l.API(), Obs: []ir.Observation{x.Obs, y.Obs}, Enum: true,
			Claims: []base.Claim{base.PointClaim(x.Out), base.MemberClaim(m == base.Yes)}, Votes: e.votes(c), MajorityOK: x.Out.V != semantics.Cond, Split: true}
		if fact, ok := base.FactOf(c.St, c.Q, nil); ok {
			f.Fact = &fact
		}
		e.related(&f, l)
		e.out = append(e.out, f)
		return true
	})
}

// votes are the other configs' answers to check c, one per config.
func (e *eval) votes(c *base.Seq) []base.Claim {
	var out []base.Claim
	voted := map[string]bool{c.Config: true}
	for _, s := range e.v.Seqs {
		if voted[s.Config] || s.Build != c.Build || !e.v.Pooled(s) || s.Item >= 0 || s.Q.Kind != "check" ||
			!s.Fresh.Exact || s.Mutations() != c.Mutations() || !samePoint(c, s) || !e.v.Pair(c.Config, s.Config, c).OK {
			continue
		}
		if a := s.Answers[0]; a.Out.IsPoint {
			voted[s.Config] = true
			out = append(out, base.PointClaim(a.Out))
		}
	}
	return out
}

func (e *eval) related(f *base.Finding, other *base.Seq) {
	if other.UnitID != f.U.Unit.UnitID {
		f.Related = []string{other.UnitID}
	}
}

// variant names the invariant that two enumerations of the same question
// must satisfy, "" if they ask different questions.
func variant(a, b ir.Query) string {
	strip := func(q ir.Query) string {
		q.Streaming, q.PageSize, q.Limit, q.Consistency = nil, nil, nil, nil
		return string(base.CanonJSON(q))
	}
	if strip(a) != strip(b) {
		return ""
	}
	stream := func(q ir.Query) bool { return q.Streaming != nil && *q.Streaming }
	size := func(q ir.Query) int {
		if q.PageSize == nil {
			return 0
		}
		return *q.PageSize
	}
	switch {
	case stream(a) != stream(b):
		return "O3.stream_vs_unary"
	case size(a) != size(b):
		return "O3.page_vs_unary"
	}
	return "" // same transport: repeat stability (O2) or limits (O4)
}

func (e *eval) variants(inv string, a, b *base.Seq) bool {
	return pairs(a, b, func(x, y base.Answer) bool {
		cmp := base.Compare(e.v.Rx, a.St, a.Q, x.Out, y.Out, true, true)
		switch cmp.Rel {
		case base.RelErrVsAnswer:
			e.v.Meter.Add("error_vs_answer", inv)
			return false
		case base.RelIncomparable:
			e.v.Meter.Add("skipped_partial", inv)
			return false
		}
		e.v.Meter.Add("comparisons", inv)
		if cmp.Rel != base.RelDiff || cmp.Item == nil {
			return false
		}
		f := base.Finding{Invariant: inv, U: a.U, API: a.API(), Obs: []ir.Observation{x.Obs, y.Obs}, Enum: true,
			Claims: []base.Claim{base.MemberClaim(cmp.AHas), base.MemberClaim(!cmp.AHas)}}
		if fact, ok := base.FactOf(a.St, a.Q, cmp.Item); ok {
			f.Fact = &fact
		}
		e.related(&f, b)
		e.out = append(e.out, f)
		return true
	})
}
