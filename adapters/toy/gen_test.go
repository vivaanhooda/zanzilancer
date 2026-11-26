package toy

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// tinyUnit is one generated no-fault case: a module, a graph written in two
// steps (so that snapshots matter), tuples that are written and deleted
// again, and queries.
type tinyUnit struct {
	module        ir.Module
	first, second []ir.Tuple
	junk          []ir.Tuple
	queries       []tinyQuery
}

// tinyQuery runs at the head, or at the snapshot after the first write.
type tinyQuery struct {
	ir.Query
	atFirst bool
}

type tinyGen struct {
	r        *rand.Rand
	m        ir.Module
	extended bool
	withCond bool
	graph    []ir.Tuple
}

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func raw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

var tinyIDs = []string{"a", "b", "B"}

// tinyConditions are the conditions of every conditioned unit. testNu in
// agreement_test.go evaluates them with hand-written Go, not with the engine.
var tinyConditions = []ir.CondDef{
	{
		Name: "c_min", Params: []ir.CondParam{{Name: "x", Type: "int"}},
		Body: ir.BoolExpr{Op: ">=", Args: []ir.BoolExpr{{Param: "x"}, {Lit: raw(3)}}},
	},
	{
		Name: "c_in", Params: []ir.CondParam{{Name: "s", Type: "string"}, {Name: "l", Type: "list_string"}},
		Body: ir.BoolExpr{Op: "in", Args: []ir.BoolExpr{{Param: "s"}, {Param: "l"}}},
	},
}

func (g *tinyGen) context() ir.Context {
	c := ir.Context{}
	if g.r.IntN(2) == 0 {
		c["x"] = raw(g.r.IntN(6))
	}
	if g.r.IntN(2) == 0 {
		c["s"] = raw(pick(g.r, []string{"p", "q", "p,q"}))
	}
	if g.r.IntN(2) == 0 {
		c["l"] = raw(pick(g.r, [][]string{{}, {"p"}, {"p", "q"}, {"p,q"}}))
	}
	return c
}

// relNames are the relations of every object type. Tupleset relations ("up",
// "home") hold objects; the rest hold subjects.
var (
	tuplesets = []string{"up", "home"}
	plainRels = []string{"r0", "r1", "r2", "r3"}
	objTypes  = []string{"group", "folder", "doc"}
)

func generateTiny(seed uint64) tinyUnit {
	g := &tinyGen{r: rand.New(rand.NewPCG(seed, 0x703f))}
	g.extended = g.r.IntN(5) == 0
	g.withCond = g.r.IntN(2) == 0
	nRels := 2 + g.r.IntN(len(plainRels)-1)
	g.m = ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}}}}
	if g.withCond {
		g.m.Conditions = tinyConditions
	}
	for _, t := range objTypes {
		td := ir.TypeDef{Name: t}
		for _, ts := range tuplesets {
			allowed := []ir.SubjRef{{Type: pick(g.r, objTypes)}}
			if g.extended && g.r.IntN(2) == 0 {
				allowed = append(allowed, ir.SubjRef{Type: "group", Relation: "r0"})
			}
			if g.extended && g.r.IntN(3) == 0 {
				allowed = append(allowed, ir.SubjRef{Type: "user"}) // user has no relations
			}
			td.Relations = append(td.Relations, ir.RelDef{Name: ts, Allowed: g.dedupe(g.maybeConditioned(allowed)), Expr: ir.Expr{Op: ir.OpThis}})
		}
		for i := range nRels {
			rd := ir.RelDef{Name: plainRels[i], Allowed: []ir.SubjRef{}, Expr: g.expr(i, nRels, 2)}
			if ir.ContainsThis(&rd.Expr) {
				rd.Allowed = g.allowed(nRels)
			}
			td.Relations = append(td.Relations, rd)
		}
		g.m.Types = append(g.m.Types, td)
	}
	u := tinyUnit{module: g.m}
	for range 8 + g.r.IntN(40) {
		t, ok := g.tuple()
		if !ok {
			continue
		}
		switch g.r.IntN(5) {
		case 0:
			u.junk = append(u.junk, t)
		case 1, 2:
			u.first = append(u.first, t)
		default:
			u.second = append(u.second, t)
		}
	}
	// A key is written at most once: rewriting a key with another condition
	// is the documented duplicate_tuple_write relaxation.
	seen := map[string]bool{}
	for _, ts := range []*[]ir.Tuple{&u.first, &u.second, &u.junk} {
		*ts = slices.DeleteFunc(*ts, func(t ir.Tuple) bool {
			k := ir.TupleString(t)
			dup := seen[k]
			seen[k] = true
			return dup
		})
	}
	g.graph = slices.Concat(u.first, u.second)
	for range 10 {
		u.queries = append(u.queries, g.query(nRels))
	}
	return u
}

func (g *tinyGen) dedupe(rs []ir.SubjRef) []ir.SubjRef {
	var out []ir.SubjRef
	seen := map[string]bool{}
	for _, r := range rs {
		k := string(raw(r))
		if !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
	}
	return out
}

func (g *tinyGen) maybeConditioned(rs []ir.SubjRef) []ir.SubjRef {
	for i := range rs {
		if g.withCond && g.r.IntN(3) == 0 {
			rs[i].Condition = pick(g.r, tinyConditions).Name
		}
	}
	return rs
}

func (g *tinyGen) allowed(nRels int) []ir.SubjRef {
	yes := true
	out := []ir.SubjRef{{Type: "user"}}
	for range g.r.IntN(4) {
		switch g.r.IntN(3) {
		case 0:
			out = append(out, ir.SubjRef{Type: pick(g.r, []string{"user", "user", "group"}), Wildcard: &yes})
		case 1:
			out = append(out, ir.SubjRef{Type: pick(g.r, objTypes), Relation: plainRels[g.r.IntN(nRels)]})
		default:
			out = append(out, ir.SubjRef{Type: pick(g.r, objTypes)})
		}
	}
	return g.dedupe(g.maybeConditioned(out))
}

// expr generates a rewrite for relation i. Subtract operands mostly refer to
// lower relations, so most modules are stratified.
func (g *tinyGen) expr(i, nRels, depth int) ir.Expr {
	if depth == 0 || g.r.IntN(3) == 0 {
		return g.leaf(i, nRels)
	}
	switch g.r.IntN(4) {
	case 0, 1:
		op := ir.OpUnion
		if g.r.IntN(3) == 0 {
			op = ir.OpIntersect
		}
		e := ir.Expr{Op: op}
		for range 2 + g.r.IntN(2) {
			e.Args = append(e.Args, g.expr(i, nRels, depth-1))
		}
		return e
	case 2:
		base, sub := g.expr(i, nRels, depth-1), g.leaf(i, max(i, 1))
		return ir.Expr{Op: ir.OpExclude, Base: &base, Subtract: &sub}
	}
	return g.leaf(i, nRels)
}

func (g *tinyGen) leaf(i, relBound int) ir.Expr {
	rel := plainRels[g.r.IntN(relBound)]
	switch g.r.IntN(8) {
	case 0, 1, 2:
		return ir.Expr{Op: ir.OpThis}
	case 3, 4:
		if i > 0 {
			return ir.Expr{Op: ir.OpComputed, Relation: plainRels[g.r.IntN(i)]}
		}
		return ir.Expr{Op: ir.OpThis}
	case 5, 6:
		return ir.Expr{Op: ir.OpArrow, Tupleset: pick(g.r, tuplesets), Relation: rel}
	}
	if g.r.IntN(4) == 0 {
		return ir.Expr{Op: ir.OpNil}
	}
	return ir.Expr{Op: ir.OpThis}
}

func (g *tinyGen) relation(typ, rel string) *ir.RelDef {
	for i := range g.m.Types {
		if g.m.Types[i].Name != typ {
			continue
		}
		for j := range g.m.Types[i].Relations {
			if g.m.Types[i].Relations[j].Name == rel {
				return &g.m.Types[i].Relations[j]
			}
		}
	}
	return nil
}

func (g *tinyGen) tuple() (ir.Tuple, bool) {
	typ := pick(g.r, objTypes)
	rel := pick(g.r, append(append([]string{}, tuplesets...), plainRels...))
	rd := g.relation(typ, rel)
	if rd == nil || len(rd.Allowed) == 0 {
		return ir.Tuple{}, false
	}
	a := pick(g.r, rd.Allowed)
	t := ir.Tuple{Object: ir.ObjectRef{Type: typ, ID: pick(g.r, tinyIDs)}, Relation: rel}
	if a.Wildcard != nil && *a.Wildcard {
		t.Subject = ir.Subject{Type: a.Type, Wildcard: true}
	} else {
		t.Subject = ir.Subject{Type: a.Type, ID: pick(g.r, tinyIDs), Relation: a.Relation}
	}
	if a.Condition != "" {
		t.Condition = &ir.TupleCondition{Name: a.Condition}
		if g.r.IntN(2) == 0 {
			t.Condition.Context = g.context()
		}
	}
	return t, true
}

func (g *tinyGen) subject(nRels int) *ir.Subject {
	switch g.r.IntN(8) {
	case 0:
		return &ir.Subject{Type: "user", Wildcard: true}
	case 1:
		return &ir.Subject{Type: pick(g.r, objTypes), ID: pick(g.r, tinyIDs), Relation: plainRels[g.r.IntN(nRels)]}
	case 2:
		return &ir.Subject{Type: pick(g.r, objTypes), ID: pick(g.r, tinyIDs)}
	}
	return &ir.Subject{Type: "user", ID: pick(g.r, tinyIDs)}
}

// aim picks the subject and object of a check. Random pairs are almost always
// DENY, so most checks look for a pair the reference does not deny.
func (g *tinyGen) aim(q *ir.Query, nRels int, object func() *ir.ObjectRef) {
	q.Subject, q.Object = g.subject(nRels), object()
	ev, err := semantics.NewEvaluator(g.m, g.graph, semantics.Options{NoWitness: true})
	if err != nil || g.r.IntN(4) == 0 {
		return
	}
	for range 40 {
		v, err := ev.Check(*q.Subject, ir.RelKey{Type: q.Object.Type, Relation: q.Relation}, q.Object.ID)
		if err != nil || v != semantics.Deny {
			return
		}
		q.Subject, q.Object, q.Relation = g.subject(nRels), object(), plainRels[g.r.IntN(nRels)]
	}
}

func (g *tinyGen) query(nRels int) tinyQuery {
	q := ir.Query{Relation: plainRels[g.r.IntN(nRels)]}
	object := func() *ir.ObjectRef { return &ir.ObjectRef{Type: pick(g.r, objTypes), ID: pick(g.r, tinyIDs)} }
	if g.withCond {
		q.Context = g.context()
	}
	if g.r.IntN(3) == 0 {
		for range 1 + g.r.IntN(2) {
			if t, ok := g.tuple(); ok {
				q.ContextualTuples = append(q.ContextualTuples, t)
			}
		}
	}
	switch g.r.IntN(7) {
	case 0, 1, 2:
		q.Kind = "check"
		g.aim(&q, nRels, object)
	case 3:
		q.Kind, q.Relation = "batch_check", ""
		for range 1 + g.r.IntN(4) {
			it := ir.Query{Kind: "check", Relation: plainRels[g.r.IntN(nRels)]}
			g.aim(&it, nRels, object)
			if g.withCond && g.r.IntN(2) == 0 {
				it.Context = g.context()
			}
			q.Items = append(q.Items, it)
			if g.r.IntN(2) == 0 {
				q.Items = append(q.Items, it)
			}
		}
	case 4:
		q.Kind, q.Subject, q.ObjectType = "list_objects", g.subject(nRels), pick(g.r, objTypes)
	case 5:
		q.Kind, q.Object, q.SubjectType = "list_subjects", object(), "user"
		if g.r.IntN(3) == 0 {
			q.SubjectType = pick(g.r, objTypes)
			if g.r.IntN(2) == 0 {
				q.SubjectRelation = plainRels[g.r.IntN(nRels)]
			}
		}
	default:
		q.Kind, q.Object = "expand", object()
	}
	if strings.HasPrefix(q.Kind, "list_") && g.r.IntN(3) == 0 {
		limit := 1 + g.r.IntN(3)
		q.Limit = &limit
	}
	return tinyQuery{q, g.r.IntN(4) == 0}
}

func (u tinyUnit) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "module %s\n", raw(u.module))
	for _, p := range []struct {
		name string
		ts   []ir.Tuple
	}{{"first", u.first}, {"second", u.second}, {"junk", u.junk}} {
		for _, t := range p.ts {
			fmt.Fprintf(&b, "%s %s %s\n", p.name, ir.TupleString(t), raw(t.Condition))
		}
	}
	return b.String()
}
