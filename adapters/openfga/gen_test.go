package openfga

import (
	"math/rand/v2"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// A small seeded generator for the O1 agreement test (test code; the campaign
// generator is core/generate). It never reads bench/. Units are portable and
// condition-free; `this` may be nested or repeated, data is
// acyclic, and most subjects and objects come from the same few ids so that queries hit.

type gen struct{ *rand.Rand }

func newGen(seed uint64) gen { return gen{rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))} }

func (g gen) chance(pct int) bool { return g.IntN(100) < pct }

func choose[T any](g gen, xs []T) T { return xs[g.IntN(len(xs))] }

var ids = map[string][]string{"user": {"u1", "u2", "u3"}, "group": {"g1", "g2", "g3"}, "folder": {"f1", "f2", "f3"}, "doc": {"d1", "d2"}}

// unit generates one module with its tuples and queries.
func (g gen) unit() (ir.Module, []ir.Tuple, []ir.Query) {
	m := g.module()
	var tuples []ir.Tuple
	seen := map[string]bool{}
	for range 4 + g.IntN(14) {
		if x, ok := g.tuple(m); ok && !seen[ir.TupleString(x)] {
			seen[ir.TupleString(x)] = true
			tuples = append(tuples, x)
		}
	}
	return m, tuples, g.queries(m, tuples)
}

// module: group.member and folder.parent/doc.parent are always direct (they
// serve as tuplesets and usersets); the rest get random rewrites.
func (g gen) module() ir.Module {
	group := ir.TypeDef{Name: "group", Relations: []ir.RelDef{
		{Name: "member", Expr: ir.Expr{Op: ir.OpThis}, Allowed: g.subjects(true)},
		{Name: "banned", Expr: ir.Expr{Op: ir.OpThis}, Allowed: []ir.SubjRef{{Type: "user"}}},
	}}
	folder := ir.TypeDef{Name: "folder", Relations: []ir.RelDef{
		{Name: "parent", Expr: ir.Expr{Op: ir.OpThis}, Allowed: []ir.SubjRef{{Type: "folder"}}},
	}}
	doc := ir.TypeDef{Name: "doc", Relations: []ir.RelDef{
		{Name: "parent", Expr: ir.Expr{Op: ir.OpThis}, Allowed: []ir.SubjRef{{Type: "folder"}}},
	}}
	for _, td := range []*ir.TypeDef{&folder, &doc} {
		var prior []string
		for _, rel := range []string{"blocked", "editor", "viewer"} {
			r := ir.RelDef{Name: rel, Allowed: []ir.SubjRef{}}
			r.Expr = g.expr(prior, 2+g.IntN(2), rel == "blocked")
			if ir.ContainsThis(&r.Expr) {
				r.Allowed = g.subjects(false)
			}
			td.Relations = append(td.Relations, r)
			prior = append(prior, rel)
		}
	}
	return ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}}, group, folder, doc}}
}

func (g gen) subjects(nested bool) []ir.SubjRef {
	out := []ir.SubjRef{{Type: "user"}}
	if g.chance(30) {
		yes := true
		out = append(out, ir.SubjRef{Type: "user", Wildcard: &yes})
	}
	if g.chance(60) && (!nested || g.chance(50)) {
		out = append(out, ir.SubjRef{Type: "group", Relation: "member"})
	}
	return out
}

// expr: arrows target folder relations, so a folder relation may recurse
// through its parent. Stratification is checked by the caller.
func (g gen) expr(prior []string, depth int, direct bool) ir.Expr {
	if direct || depth == 0 || g.chance(25) {
		switch n := g.IntN(10); {
		case direct || n < 5:
			return ir.Expr{Op: ir.OpThis}
		case n < 7 && len(prior) > 0:
			return ir.Expr{Op: ir.OpComputed, Relation: choose(g, prior)}
		default:
			return ir.Expr{Op: ir.OpArrow, Tupleset: "parent", Relation: choose(g, []string{"blocked", "editor", "viewer"})}
		}
	}
	sub := func() ir.Expr { return g.expr(prior, depth-1, false) }
	if g.chance(30) {
		b, s := sub(), sub()
		return ir.Expr{Op: ir.OpExclude, Base: &b, Subtract: &s}
	}
	op := ir.OpUnion
	if g.chance(35) {
		op = ir.OpIntersect
	}
	e := ir.Expr{Op: op}
	for range 2 + g.IntN(2) {
		e.Args = append(e.Args, sub())
	}
	return e
}

func (g gen) tuple(m ir.Module) (ir.Tuple, bool) {
	td := choose(g, m.Types[1:])
	r := choose(g, td.Relations)
	if len(r.Allowed) == 0 {
		return ir.Tuple{}, false
	}
	a := choose(g, r.Allowed)
	s := ir.Subject{Type: a.Type, ID: choose(g, ids[a.Type]), Relation: a.Relation}
	if a.Wildcard != nil {
		s = ir.Subject{Type: a.Type, Wildcard: true}
	}
	x := tup(td.Name, choose(g, ids[td.Name]), r.Name, s)
	// OpenFGA refuses a tuple of a userset in itself (profile
	// features.self_referential_tuple).
	self := s == (ir.Subject{Type: td.Name, ID: x.Object.ID, Relation: r.Name})
	// Object-to-object edges go from a higher id to a lower one, so data is
	// acyclic (interfaces §4: CyclicData is off by default).
	return x, !self && (s.Type != td.Name || s.ID < x.Object.ID)
}

func (g gen) queries(m ir.Module, tuples []ir.Tuple) []ir.Query {
	var out []ir.Query
	point := func() ir.Query {
		td := choose(g, m.Types[1:])
		r := choose(g, td.Relations)
		s := user(choose(g, ids["user"]))
		switch n := g.IntN(20); {
		case n == 0:
			s = ir.Subject{Type: "group", ID: choose(g, ids["group"]), Relation: "member"}
		case n == 1:
			s = user("stranger")
		case n == 2 && len(tuples) > 0: // the subject of some tuple, as it is
			if x := choose(g, tuples).Subject; !x.Wildcard {
				s = x
			}
		}
		return check(s, r.Name, td.Name, choose(g, ids[td.Name]))
	}
	for range 8 {
		out = append(out, point())
	}
	batch := ir.Query{Kind: "batch_check"}
	for range 4 {
		batch.Items = append(batch.Items, point())
	}
	out = append(out, batch)
	for i := range 3 {
		td := choose(g, m.Types[1:])
		s, streaming := user(choose(g, ids["user"])), i == 2
		out = append(out, ir.Query{Kind: "list_objects", Subject: &s, Relation: choose(g, td.Relations).Name, ObjectType: td.Name, Streaming: &streaming})
	}
	for range 2 {
		td := choose(g, m.Types[1:])
		out = append(out, ir.Query{Kind: "list_subjects", Relation: choose(g, td.Relations).Name,
			Object: &ir.ObjectRef{Type: td.Name, ID: choose(g, ids[td.Name])}, SubjectType: "user"})
	}
	return out
}
