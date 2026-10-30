package generate

import (
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// The naive random arm: random well-typed modules, random tuples over tiny id
// pools, random queries. It knows nothing about engines, verdicts or shapes.
// It is the RQ4 baseline, so it is kept deliberately plain.

var (
	naiveTypes = []string{tDoc, tFold, tGroup}
	naiveRels  = []string{"member", "viewer", "parent"}
)

const naiveDepth = 3

// naiveModule draws a module and repairs it to rule 3 of IR well-formedness
// (allowed is non-empty iff the body contains `this`).
func naiveModule(r *rand.Rand, extended bool) ir.Module {
	m := ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: tUser, Relations: []ir.RelDef{}}}}
	chosen := shuffled(r, naiveTypes)[:1+r.IntN(len(naiveTypes))]
	slices.Sort(chosen)
	for _, t := range chosen {
		td := ir.TypeDef{Name: t}
		for _, n := range shuffled(r, naiveRels)[:1+r.IntN(len(naiveRels))] {
			td.Relations = append(td.Relations, ir.RelDef{Name: n, Allowed: []ir.SubjRef{}})
		}
		m.Types = append(m.Types, td)
	}
	cond := chance(r, 0.2)
	if cond {
		m.Conditions = []ir.CondDef{{Name: condFlag, Params: []ir.CondParam{{Name: "flag", Type: "bool"}}, Body: ir.BoolExpr{Param: "flag"}}}
	}
	for ti := 1; ti < len(m.Types); ti++ {
		for ri := range m.Types[ti].Relations {
			rd := &m.Types[ti].Relations[ri]
			if !chance(r, 0.75) {
				continue // a pure rewrite
			}
			onlyObjects := chance(r, 0.35) // usable as a tupleset
			for range 1 + r.IntN(3) {
				a := ir.SubjRef{Type: pick(r, chosen)}
				if !onlyObjects {
					t := pick(r, m.Types)
					a.Type = t.Name
					switch {
					case len(t.Relations) > 0 && chance(r, 0.45):
						a.Relation = pick(r, t.Relations).Name
					case chance(r, 0.2):
						a = wildcardRef(t.Name, "")
					}
				}
				if cond && chance(r, 0.2) {
					a.Condition = condFlag
				}
				if !slices.ContainsFunc(rd.Allowed, func(b ir.SubjRef) bool { return subjRefString(a) == subjRefString(b) }) {
					rd.Allowed = append(rd.Allowed, a)
				}
			}
		}
	}
	for ti := 1; ti < len(m.Types); ti++ {
		for ri := range m.Types[ti].Relations {
			rd := &m.Types[ti].Relations[ri]
			e := naiveExpr(r, &m, &m.Types[ti], len(rd.Allowed) > 0, 1, extended)
			if len(rd.Allowed) > 0 && !ir.ContainsThis(&e) {
				e = pick(r, []ir.Expr{eThis(), eExclude(eThis(), e), eNary(ir.OpIntersect, eThis(), e), eNary(ir.OpUnion, eThis(), e)})
			}
			rd.Expr = e
		}
	}
	return m
}

func naiveExpr(r *rand.Rand, m *ir.Module, t *ir.TypeDef, direct bool, depth int, extended bool) ir.Expr {
	if depth < naiveDepth && chance(r, 0.55) {
		sub := func() ir.Expr { return naiveExpr(r, m, t, direct, depth+1, extended) }
		switch k := r.IntN(10); {
		case k < 4:
			return eNary(ir.OpUnion, sub(), sub())
		case k < 7:
			return eNary(ir.OpIntersect, sub(), sub())
		}
		return eExclude(sub(), sub())
	}
	switch k := r.IntN(100); {
	case k < 30 && direct:
		return eThis()
	case k < 62:
		if a, ok := naiveArrow(r, m, t, extended); ok {
			return a
		}
	case k < 65:
		return ir.Expr{Op: ir.OpNil}
	}
	return eComputed(pick(r, t.Relations).Name)
}

// naiveArrow draws an arrow that is well-formed in the unit's tier.
func naiveArrow(r *rand.Rand, m *ir.Module, t *ir.TypeDef, extended bool) (ir.Expr, bool) {
	ix := ir.NewIndex(m)
	var cands []ir.Expr
	for _, ts := range t.Relations {
		if len(ts.Allowed) == 0 || slices.ContainsFunc(ts.Allowed, isWild) {
			continue
		}
		for _, n := range naiveRels {
			feats := ix.ArrowFeatures(t.Name, ts.Name, n)
			if len(feats) == 0 || extended {
				cands = append(cands, eArrow(ts.Name, n))
			}
		}
	}
	if len(cands) == 0 {
		return ir.Expr{}, false
	}
	return pick(r, cands), true
}

// randomTuples draws up to n tuples over pools of at most perType ids per
// type. Unless cyclic is set, tuples that would make the data cyclic are dropped.
func randomTuples(r *rand.Rand, m ir.Module, n, perType int, cyclic bool) []ir.Tuple {
	type slot struct {
		k ir.RelKey
		a ir.SubjRef
	}
	var slots []slot
	for _, t := range m.Types {
		for _, rd := range t.Relations {
			for _, a := range rd.Allowed {
				if a.Condition != condCtx {
					slots = append(slots, slot{ir.RelKey{Type: t.Name, Relation: rd.Name}, a})
				}
			}
		}
	}
	if len(slots) == 0 {
		return []ir.Tuple{}
	}
	out := []ir.Tuple{}
	id := func(typ string) string { return fmt.Sprintf("%s%d", typ, 1+r.IntN(perType)) }
	for range n {
		s := pick(r, slots)
		t := makeTuple(ir.ObjectRef{Type: s.k.Type, ID: id(s.k.Type)}, s.k.Relation, s.a, id(s.a.Type), originNoise)
		if tupleIndex(out, t) >= 0 {
			continue
		}
		if !cyclic && HasDataCycle(m, append(out[:len(out):len(out)], t)) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// randomCheck draws a check over the same id pools.
func randomCheck(r *rand.Rand, m ir.Module, perType int) ir.Query {
	var types []ir.TypeDef
	for _, t := range m.Types {
		if len(t.Relations) > 0 && t.Name != tSquad {
			types = append(types, t)
		}
	}
	t := pick(r, types)
	id := func(typ string) string { return fmt.Sprintf("%s%d", typ, 1+r.IntN(perType)) }
	return checkQuery(ir.Subject{Type: tUser, ID: id(tUser)}, pick(r, t.Relations).Name, ir.ObjectRef{Type: t.Name, ID: id(t.Name)})
}

// naiveQueries draws 8 checks and enumerations, plus a batch of the checks.
func naiveQueries(r *rand.Rand, m ir.Module, perType int) []ir.Query {
	var qs, items []ir.Query
	for i := range 8 {
		q := randomCheck(r, m, perType)
		switch k := r.IntN(10); {
		case i == 0 || k < 6:
			items = append(items, q)
		case k < 8:
			q = ir.Query{Kind: "list_objects", Subject: q.Subject, Relation: q.Relation, ObjectType: q.Object.Type}
		case k < 9:
			q = ir.Query{Kind: "list_subjects", Object: q.Object, Relation: q.Relation, SubjectType: tUser}
		default:
			q = ir.Query{Kind: "expand", Object: q.Object, Relation: q.Relation}
		}
		qs = append(qs, q)
	}
	if chance(r, 0.5) {
		qs = append(qs, ir.Query{Kind: "batch_check", Items: items})
	}
	return qs
}
