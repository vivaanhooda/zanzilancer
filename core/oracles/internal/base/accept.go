package base

import (
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Accepts reports why profile p would reject derived, "" if it would not.
//
// Two kinds of constraint apply. Features the profile declares unsupported are
// absolute. The structural constraints the engines enforce on schemas (P-1,
// P-4, P-5, P-6 in docs/research/reachability-and-false-positives.md) are relative: a property the
// base unit has, the derived unit must keep. Relative checks need no
// per-engine feature names, and a base unit the engine accepts stays accepted.
func Accepts(p ir.Profile, baseUnit, derived ir.Unit) string {
	if vs := ir.TypecheckUnit(derived); len(vs) > 0 {
		return "typecheck: " + vs[0].String()
	}
	_, used := ir.Typecheck(derived.Module, ir.Extended)
	for _, f := range used {
		if !Supports(p, string(f)) {
			return "unsupported feature " + string(f)
		}
	}
	if !Supports(p, "nil") && hasOp(derived.Module, ir.OpNil) {
		return "unsupported feature nil"
	}
	for _, c := range structural {
		if c.holds(baseUnit.Module) && !c.holds(derived.Module) {
			return "structural constraint " + c.name
		}
	}
	return ""
}

// structural are the schema constraints of P-1 and P-4…P-6.
var structural = []struct {
	name  string
	holds func(ir.Module) bool
}{
	{"one_this_per_relation", func(m ir.Module) bool {
		return eachRel(m, func(_ string, r *ir.RelDef) bool { return countThis(&r.Expr) <= 1 })
	}},
	{"this_first_operand", func(m ir.Module) bool {
		return eachRel(m, func(_ string, r *ir.RelDef) bool { return thisLeftmost(&r.Expr) })
	}},
	{"tupleset_is_direct", tuplesetsDirect},
	{"every_relation_has_entrypoint", allEntrypoints},
	{"no_computed_cycle", noComputedCycle},
	{"no_wildcard_via_userset", noWildcardViaUserset},
}

func eachRel(m ir.Module, f func(string, *ir.RelDef) bool) bool {
	for _, t := range m.Types {
		for i := range t.Relations {
			if !f(t.Name, &t.Relations[i]) {
				return false
			}
		}
	}
	return true
}

func countThis(e *ir.Expr) int {
	n := 0
	WalkExpr(e, func(x *ir.Expr) {
		if x.Op == ir.OpThis {
			n++
		}
	})
	return n
}

// thisLeftmost: a `this` occurs only on the leftmost spine (P-4: the DSL
// accepts a direct restriction only as the first operand).
func thisLeftmost(e *ir.Expr) bool {
	switch e.Op {
	case ir.OpUnion, ir.OpIntersect:
		for i := range e.Args {
			if i > 0 && ir.ContainsThis(&e.Args[i]) {
				return false
			}
		}
		return len(e.Args) == 0 || thisLeftmost(&e.Args[0])
	case ir.OpExclude:
		return !ir.ContainsThis(e.Subtract) && thisLeftmost(e.Base)
	}
	return true
}

// Tuplesets returns the relations of m that some arrow uses as its tupleset.
func Tuplesets(m ir.Module) map[ir.RelKey]bool {
	used := map[ir.RelKey]bool{}
	eachRel(m, func(t string, r *ir.RelDef) bool {
		WalkExpr(&r.Expr, func(e *ir.Expr) {
			if e.Op == ir.OpArrow {
				used[ir.RelKey{Type: t, Relation: e.Tupleset}] = true
			}
		})
		return true
	})
	return used
}

func tuplesetsDirect(m ir.Module) bool {
	ts := Tuplesets(m)
	return eachRel(m, func(t string, r *ir.RelDef) bool {
		return !ts[ir.RelKey{Type: t, Relation: r.Name}] || r.Expr.Op == ir.OpThis
	})
}

// allEntrypoints: every relation can be satisfied by some tuple (P-5, "no
// entrypoints"). Both operands of an exclusion need one.
func allEntrypoints(m ir.Module) bool {
	ix := ir.NewIndex(&m)
	has := map[ir.RelKey]bool{}
	for changed := true; changed; {
		changed = false
		eachRel(m, func(t string, r *ir.RelDef) bool {
			k := ir.RelKey{Type: t, Relation: r.Name}
			if !has[k] && entry(&r.Expr, t, r, ix, has) {
				has[k], changed = true, true
			}
			return true
		})
	}
	return eachRel(m, func(t string, r *ir.RelDef) bool { return has[ir.RelKey{Type: t, Relation: r.Name}] })
}

func entry(e *ir.Expr, typ string, r *ir.RelDef, ix *ir.Index, has map[ir.RelKey]bool) bool {
	switch e.Op {
	case ir.OpThis:
		for _, a := range r.Allowed {
			if a.Relation == "" || has[ir.RelKey{Type: a.Type, Relation: a.Relation}] {
				return true
			}
		}
	case ir.OpComputed:
		return has[ir.RelKey{Type: typ, Relation: e.Relation}]
	case ir.OpArrow:
		if ts := ix.Rels[ir.RelKey{Type: typ, Relation: e.Tupleset}]; ts != nil {
			for _, a := range ts.Allowed {
				if has[ir.RelKey{Type: a.Type, Relation: e.Relation}] {
					return true
				}
			}
		}
	case ir.OpUnion:
		for i := range e.Args {
			if entry(&e.Args[i], typ, r, ix, has) {
				return true
			}
		}
	case ir.OpIntersect:
		for i := range e.Args {
			if !entry(&e.Args[i], typ, r, ix, has) {
				return false
			}
		}
		return true
	case ir.OpExclude:
		return entry(e.Base, typ, r, ix, has) && entry(e.Subtract, typ, r, ix, has)
	}
	return false
}

// noComputedCycle: no cycle of computed references on one object (P-5
// "potential loop", P-6 "cycle in permissions").
func noComputedCycle(m ir.Module) bool {
	succ := map[ir.RelKey][]ir.RelKey{}
	eachRel(m, func(t string, r *ir.RelDef) bool {
		WalkExpr(&r.Expr, func(e *ir.Expr) {
			if e.Op == ir.OpComputed {
				k := ir.RelKey{Type: t, Relation: r.Name}
				succ[k] = append(succ[k], ir.RelKey{Type: t, Relation: e.Relation})
			}
		})
		return true
	})
	const grey, black = 1, 2
	color := map[ir.RelKey]int{}
	var visit func(ir.RelKey) bool
	visit = func(k ir.RelKey) bool {
		color[k] = grey
		for _, n := range succ[k] {
			if color[n] == grey || (color[n] == 0 && !visit(n)) {
				return false
			}
		}
		color[k] = black
		return true
	}
	for k := range succ {
		if color[k] == 0 && !visit(k) {
			return false
		}
	}
	return true
}

// noWildcardViaUserset (P-1): no allowed entry T#r whose r can reach a wildcard.
func noWildcardViaUserset(m ir.Module) bool {
	ix := ir.NewIndex(&m)
	succ := map[ir.RelKey][]ir.RelKey{}
	for _, d := range ir.DepEdges(m) {
		succ[d.From] = append(succ[d.From], d.To)
	}
	reach := func(k ir.RelKey) bool {
		seen, work := map[ir.RelKey]bool{k: true}, []ir.RelKey{k}
		for len(work) > 0 {
			c := work[len(work)-1]
			work = work[:len(work)-1]
			if r := ix.Rels[c]; r != nil {
				for _, a := range r.Allowed {
					if a.Wildcard != nil {
						return true
					}
				}
			}
			for _, n := range succ[c] {
				if !seen[n] {
					seen[n] = true
					work = append(work, n)
				}
			}
		}
		return false
	}
	return eachRel(m, func(_ string, r *ir.RelDef) bool {
		for _, a := range r.Allowed {
			if a.Relation != "" && reach(ir.RelKey{Type: a.Type, Relation: a.Relation}) {
				return false
			}
		}
		return true
	})
}

// CloneUnit deep-copies u.
func CloneUnit(u ir.Unit) ir.Unit {
	out := u
	out.Module = CloneModule(u.Module)
	out.Tuples = append([]ir.Tuple{}, u.Tuples...)
	out.Opseq = append([]ir.Op{}, u.Opseq...)
	out.Queries = append([]ir.Query{}, u.Queries...)
	return out
}

// CloneModule deep-copies types, relations and expressions.
func CloneModule(m ir.Module) ir.Module {
	out := m
	out.Types = make([]ir.TypeDef, len(m.Types))
	for i, t := range m.Types {
		nt := ir.TypeDef{Name: t.Name, Relations: make([]ir.RelDef, len(t.Relations))}
		for j, r := range t.Relations {
			nt.Relations[j] = ir.RelDef{Name: r.Name, Allowed: append([]ir.SubjRef{}, r.Allowed...), Expr: CloneExpr(r.Expr)}
		}
		out.Types[i] = nt
	}
	return out
}

// CloneExpr deep-copies e.
func CloneExpr(e ir.Expr) ir.Expr {
	out := e
	if e.Args != nil {
		out.Args = make([]ir.Expr, len(e.Args))
		for i := range e.Args {
			out.Args[i] = CloneExpr(e.Args[i])
		}
	}
	if e.Base != nil {
		b := CloneExpr(*e.Base)
		out.Base = &b
	}
	if e.Subtract != nil {
		s := CloneExpr(*e.Subtract)
		out.Subtract = &s
	}
	return out
}

// RelDefOf returns the definition of typ#rel in m, nil if absent.
func RelDefOf(m *ir.Module, typ, rel string) *ir.RelDef {
	for i := range m.Types {
		if m.Types[i].Name != typ {
			continue
		}
		for j := range m.Types[i].Relations {
			if m.Types[i].Relations[j].Name == rel {
				return &m.Types[i].Relations[j]
			}
		}
	}
	return nil
}

// Seal recomputes the derived bookkeeping of a rewritten unit: stratification
// flag, provenance and unit id. The tier and derived_from_bug are inherited.
func Seal(u ir.Unit, rule string) (ir.Unit, error) {
	_, err := ir.Stratify(u.Module)
	u.AdmittedStratified = err == nil
	u.Example = nil
	u.Provenance.WitnessTarget = nil
	u.Provenance.GeneratorRules = append(append([]string{}, u.Provenance.GeneratorRules...), rule)
	id, err := ir.UnitID(u)
	if err != nil {
		return u, fmt.Errorf("oracles: %s: %w", rule, err)
	}
	u.UnitID = id
	return u, nil
}
