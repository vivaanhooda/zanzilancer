// Package testkit is test support for the oracle families: a seeded unit
// generator, a "perfect engine" that answers with core/semantics, and
// fault-injected variants of it. Only tests import it. The engine under the
// name "toy" here is a test double and never appears in a campaign.
package testkit

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// evaluator answers point questions over one ground state.
type evaluator interface {
	check(s ir.Subject, rel string, o ir.ObjectRef) (semantics.Verdict, string) // error text, "" if none
}

// refEval is core/semantics itself.
type refEval struct{ ev *semantics.Evaluator }

func newRefEval(m ir.Module, g []ir.Tuple) (refEval, error) {
	ev, err := semantics.NewEvaluator(m, g, semantics.Options{NoWitness: true})
	return refEval{ev}, err
}

func (r refEval) check(s ir.Subject, rel string, o ir.ObjectRef) (semantics.Verdict, string) {
	d, _, err := r.ev.Evaluate(ir.Query{Kind: "check", Subject: &s, Relation: rel, Object: &o})
	if err != nil {
		return 0, err.Error()
	}
	if d.Error != nil {
		return 0, d.Error.EngineCode
	}
	v, _ := d.VerdictOf()
	return v, ""
}

// Mutant is a wrong semantics. The first eight mirror the seeded mutants of
// core/semantics (reference evaluator), which are switchable only from that package's own
// tests; the rest serve single oracle relations.
type Mutant int

// Mutants.
const (
	NoMutant Mutant = iota
	ExcludeIgnoresSubtract
	IntersectIsUnion
	NoUsersetExpand
	WildcardMatchesUserset
	PartialTargetContributes
	OneRoundFixpoint
	SubtractOverCycleEmpty
	UsersetTuplesetExpands
	UnionFirstOperandOnly // loses later operands: syntax dependent
	SubtractParity        // an even number of subtracted matches cancels out
	DepthFailsOpen        // a subtract deeper than the limit reads as empty
)

// miniEval is an independent fixpoint evaluator with switchable mutants. It
// also accepts non-stratified modules, under the well-founded semantics with
// undefined read as DENY: a convention that, like an engine's, is total, but
// that does not depend on how the model is written. With NoMutant it agrees with core/semantics, which
// TestMiniEvalMatchesReference checks.
type miniEval struct {
	m      ir.Module
	g      []ir.Tuple
	mut    Mutant
	limit  int // DepthFailsOpen
	strata ir.Strata
	stErr  error
	recur  map[ir.RelKey]bool
}

func newMiniEval(m ir.Module, g []ir.Tuple, mut Mutant, limit int) *miniEval {
	e := &miniEval{m: m, g: g, mut: mut, limit: limit, recur: map[ir.RelKey]bool{}}
	e.strata, e.stErr = ir.Stratify(m)
	// A relation is recursive if it depends on itself, negative edges included.
	succ := map[ir.RelKey][]ir.RelKey{}
	for _, d := range ir.DepEdges(m) {
		succ[d.From] = append(succ[d.From], d.To)
	}
	for k := range succ {
		seen, work := map[ir.RelKey]bool{}, append([]ir.RelKey(nil), succ[k]...)
		for len(work) > 0 {
			n := work[len(work)-1]
			work = work[:len(work)-1]
			if !seen[n] {
				seen[n] = true
				work = append(work, succ[n]...)
			}
		}
		e.recur[k] = seen[k]
	}
	return e
}

type factKey struct {
	rel ir.RelKey
	id  string
}

type table map[factKey]semantics.Verdict

func (e *miniEval) check(s ir.Subject, rel string, o ir.ObjectRef) (semantics.Verdict, string) {
	ids := map[string]map[string]bool{}
	note := func(t, id string) {
		if ids[t] == nil {
			ids[t] = map[string]bool{}
		}
		if id != "" {
			ids[t][id] = true
		}
	}
	note(o.Type, o.ID)
	for _, t := range e.g {
		note(t.Object.Type, t.Object.ID)
		note(t.Subject.Type, t.Subject.ID)
	}
	var tab table
	if e.stErr == nil {
		tab = table{}
		for _, g := range e.strata.Strata {
			e.lfp(tab, tab, tab, s, g, ids)
		}
	} else {
		tab = e.wellFounded(s, ids)
	}
	return tab[factKey{ir.RelKey{Type: o.Type, Relation: rel}, o.ID}], ""
}

// lfp iterates the relations of g to their least fixpoint in tab. Subtract
// sides are read from odd, and subtract sides inside those from even.
func (e *miniEval) lfp(tab, odd, even table, s ir.Subject, g []ir.RelKey, ids map[string]map[string]bool) {
	for round := 0; ; round++ {
		if e.mut == OneRoundFixpoint && round > 0 {
			return
		}
		next := table{}
		for _, k := range g {
			def := base.RelDefOf(&e.m, k.Type, k.Relation)
			for id := range ids[k.Type] {
				if v := e.expr(scope{tab, odd, even}, s, k, id, &def.Expr); v > tab[factKey{k, id}] {
					next[factKey{k, id}] = v
				}
			}
		}
		if len(next) == 0 {
			return
		}
		for f, v := range next {
			tab[f] = v
		}
	}
}

// wellFounded alternates under- and overestimates until the underestimate
// is stable.
func (e *miniEval) wellFounded(s ir.Subject, ids map[string]map[string]bool) table {
	var all []ir.RelKey
	for _, t := range e.m.Types {
		for _, r := range t.Relations {
			all = append(all, ir.RelKey{Type: t.Name, Relation: r.Name})
		}
	}
	under, over := table{}, table{}
	for n := 0; ; n++ {
		next := table{}
		e.lfp(next, under, over, s, all, ids) // overestimate: subtracts too little
		over = next
		next = table{}
		e.lfp(next, over, under, s, all, ids)
		if maps.Equal(next, under) || n > 100 { // a mutant need not converge
			return under
		}
		under = next
	}
}

// scope is the tables an expression reads: pos for itself, odd for a subtract
// side, even for a subtract side inside that one.
type scope struct{ pos, odd, even table }

func (c scope) subtract() scope { return scope{c.odd, c.even, c.odd} }

func nu(t ir.Tuple) semantics.Verdict {
	if t.Condition != nil {
		return semantics.Cond
	}
	return semantics.Allow
}

func (e *miniEval) tuples(k ir.RelKey, id string) []ir.Tuple {
	var out []ir.Tuple
	for _, t := range e.g {
		if t.Object.Type == k.Type && t.Object.ID == id && t.Relation == k.Relation {
			out = append(out, t)
		}
	}
	return out
}

func (e *miniEval) expr(c scope, s ir.Subject, k ir.RelKey, id string, x *ir.Expr) semantics.Verdict {
	look := func(t, r, i string) semantics.Verdict { return c.pos[factKey{ir.RelKey{Type: t, Relation: r}, i}] }
	v := semantics.Deny
	switch x.Op {
	case ir.OpThis:
		for _, t := range e.tuples(k, id) {
			ts := t.Subject
			switch {
			case ts == s:
				v = semantics.Join(v, nu(t))
			case ts.Wildcard:
				if !s.Wildcard && s.Type == ts.Type && (s.Relation == "" || e.mut == WildcardMatchesUserset) {
					v = semantics.Join(v, nu(t))
				}
			case ts.Relation != "" && e.mut != NoUsersetExpand:
				v = semantics.Join(v, semantics.Meet(nu(t), look(ts.Type, ts.Relation, ts.ID)))
			}
		}
	case ir.OpComputed:
		v = look(k.Type, x.Relation, id)
	case ir.OpArrow:
		for _, t := range e.tuples(ir.RelKey{Type: k.Type, Relation: x.Tupleset}, id) {
			switch {
			case e.mut == UsersetTuplesetExpands && t.Subject.Relation != "":
				for _, m := range e.tuples(ir.RelKey{Type: t.Subject.Type, Relation: t.Subject.Relation}, t.Subject.ID) {
					if m.Subject.Relation == "" && !m.Subject.Wildcard {
						v = semantics.Join(v, semantics.Meet(semantics.Meet(nu(t), nu(m)), look(m.Subject.Type, x.Relation, m.Subject.ID)))
					}
				}
			case base.RelDefOf(&e.m, t.Subject.Type, x.Relation) == nil:
				if e.mut == PartialTargetContributes {
					v = semantics.Join(v, nu(t))
				}
			default:
				v = semantics.Join(v, semantics.Meet(nu(t), look(t.Subject.Type, x.Relation, t.Subject.ID)))
			}
		}
	case ir.OpUnion:
		for i := range x.Args {
			if e.mut == UnionFirstOperandOnly && i > 1 {
				break
			}
			v = semantics.Join(v, e.expr(c, s, k, id, &x.Args[i]))
		}
	case ir.OpIntersect:
		if e.mut == IntersectIsUnion {
			return e.expr(c, s, k, id, &ir.Expr{Op: ir.OpUnion, Args: x.Args})
		}
		v = semantics.Allow
		for i := range x.Args {
			v = semantics.Meet(v, e.expr(c, s, k, id, &x.Args[i]))
		}
	case ir.OpExclude:
		b := e.expr(c, s, k, id, x.Base)
		sub := e.expr(c.subtract(), s, k, id, x.Subtract)
		switch {
		case e.mut == ExcludeIgnoresSubtract:
			return b
		case e.mut == SubtractOverCycleEmpty && e.reachesRecursive(k.Type, x.Subtract):
			return b
		case e.mut == SubtractParity && e.matches(x.Subtract, k, id, s)%2 == 0:
			return b
		case e.mut == DepthFailsOpen && (e.chain(k.Type, x.Subtract, 0) > e.limit || e.chain(k.Type, x.Base, 0) > e.limit):
			if e.chain(k.Type, x.Base, 0) > e.limit && b == semantics.Deny {
				return semantics.Allow // the error on the base is swallowed
			}
			return b
		}
		v = semantics.Meet(b, semantics.Not(sub))
	}
	return v
}

// matches counts the tuples on the subtracted relation that name s directly.
func (e *miniEval) matches(x *ir.Expr, k ir.RelKey, id string, s ir.Subject) int {
	if x.Op != ir.OpComputed {
		return 1
	}
	n := 0
	for _, t := range e.tuples(ir.RelKey{Type: k.Type, Relation: x.Relation}, id) {
		if t.Subject == s || (t.Subject.Wildcard && t.Subject.Type == s.Type) {
			n++
		}
	}
	return n
}

// chain is the length of the computed chain starting at x.
func (e *miniEval) chain(typ string, x *ir.Expr, n int) int {
	if x.Op != ir.OpComputed || n > 200 {
		return n
	}
	def := base.RelDefOf(&e.m, typ, x.Relation)
	return e.chain(typ, &def.Expr, n+1)
}

func (e *miniEval) reachesRecursive(typ string, x *ir.Expr) bool {
	found := false
	base.WalkExpr(x, func(y *ir.Expr) {
		switch y.Op {
		case ir.OpComputed:
			found = found || e.recur[ir.RelKey{Type: typ, Relation: y.Relation}]
		case ir.OpArrow:
			if ts := base.RelDefOf(&e.m, typ, y.Tupleset); ts != nil {
				for _, a := range ts.Allowed {
					found = found || e.recur[ir.RelKey{Type: a.Type, Relation: y.Relation}]
				}
			}
		}
	})
	return found
}

// ground resolves conditions under a request context: a fully bound condition
// makes its tuple unconditional or drops it; an unbound one stays conditional
// (COND). The perfect engine thereby evaluates conditions, which
// core/semantics does not do yet. Tuple context wins (contracts/v3 rule 9).
func ground(m ir.Module, g []ir.Tuple, ctx ir.Context) (ir.Module, []ir.Tuple) {
	if len(m.Conditions) == 0 {
		return m, g
	}
	gm := base.CloneModule(m)
	for ti := range gm.Types {
		for ri := range gm.Types[ti].Relations {
			r := &gm.Types[ti].Relations[ri]
			have := map[string]bool{}
			for _, a := range r.Allowed {
				have[string(base.CanonJSON(a))] = true
			}
			for _, a := range append([]ir.SubjRef{}, r.Allowed...) {
				if a.Condition == "" {
					continue
				}
				a.Condition = ""
				if k := string(base.CanonJSON(a)); !have[k] {
					have[k] = true
					r.Allowed = append(r.Allowed, a)
				}
			}
		}
	}
	var out []ir.Tuple
	for _, t := range g {
		if t.Condition == nil {
			out = append(out, t)
			continue
		}
		switch evalCondition(m, *t.Condition, ctx) {
		case semantics.Allow:
			t.Condition = nil
			out = append(out, t)
		case semantics.Cond:
			out = append(out, t)
		}
	}
	return gm, out
}

func evalCondition(m ir.Module, c ir.TupleCondition, ctx ir.Context) semantics.Verdict {
	for _, d := range m.Conditions {
		if d.Name != c.Name {
			continue
		}
		env := map[string]any{}
		for _, p := range d.Params {
			raw, ok := c.Context[p.Name]
			if !ok {
				raw, ok = ctx[p.Name]
			}
			if !ok {
				return semantics.Cond
			}
			var v any
			if json.Unmarshal(raw, &v) != nil {
				return semantics.Cond
			}
			env[p.Name] = v
		}
		if truth, _ := evalBool(d.Body, env).(bool); truth {
			return semantics.Allow
		}
		return semantics.Deny
	}
	return semantics.Cond
}

func evalBool(b ir.BoolExpr, env map[string]any) any {
	switch {
	case b.Param != "":
		return env[b.Param]
	case b.Op != "":
		var a []any
		for _, x := range b.Args {
			a = append(a, evalBool(x, env))
		}
		switch b.Op {
		case "==":
			return fmt.Sprint(a[0]) == fmt.Sprint(a[1])
		case "!=":
			return fmt.Sprint(a[0]) != fmt.Sprint(a[1])
		case "&&":
			return a[0] == true && a[1] == true
		case "||":
			return a[0] == true || a[1] == true
		case "!":
			return a[0] != true
		}
		return false
	}
	var v any
	_ = json.Unmarshal(b.Lit, &v)
	return v
}

// CompareMini compares the mutant carrier, with no mutant on, to
// core/semantics on every check of u's queries.
func CompareMini(u ir.Unit) (compared, bad int, err error) {
	st := base.StateAt(u, len(u.Opseq))
	ref, err := newRefEval(st.Module, st.Tuples)
	if err != nil {
		return 0, 0, err
	}
	mini := newMiniEval(st.Module, st.Tuples, NoMutant, 0)
	for _, q := range u.Queries {
		if q.Kind != "check" {
			continue
		}
		for _, id := range pools[q.Object.Type] {
			o := ir.ObjectRef{Type: q.Object.Type, ID: id}
			a, _ := ref.check(*q.Subject, q.Relation, o)
			b, _ := mini.check(*q.Subject, q.Relation, o)
			compared++
			if a != b {
				bad++
			}
		}
	}
	return compared, bad, nil
}
