package testkit

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// Unit returns the seeded unit of a seed. Units are tiny and cover: arrows,
// usersets, wildcards, set operations, conditions with context pairs in both
// orders, contextual tuples, extended features, non-stratified modules,
// limited and paginated lists, batches with duplicates, and opseqs with
// writes, deletes and freshness-demanding queries.
func Unit(seed uint64) ir.Unit {
	g := &gen{r: rand.New(rand.NewPCG(seed, seed^0x5a4c)), seed: seed}
	for {
		// Non-stratified modules are kept, but not as the largest group.
		if u, ok := g.unit(); ok && (u.AdmittedStratified || g.chance(25)) {
			return u
		}
	}
}

type gen struct {
	r    *rand.Rand
	seed uint64
}

func (g *gen) n(k int) int                 { return g.r.IntN(k) }
func (g *gen) chance(pct int) bool         { return g.n(100) < pct }
func pick[T any](g *gen, xs []T) T         { return xs[g.n(len(xs))] }
func yes() *bool                           { b := true; return &b }
func this() ir.Expr                        { return ir.Expr{Op: ir.OpThis} }
func comp(r string) ir.Expr                { return ir.Expr{Op: ir.OpComputed, Relation: r} }
func arrow(ts, r string) ir.Expr           { return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: r} }
func op(o ir.ExprOp, a ...ir.Expr) ir.Expr { return ir.Expr{Op: o, Args: a} }
func minus(a, b ir.Expr) ir.Expr           { return ir.Expr{Op: ir.OpExclude, Base: &a, Subtract: &b} }

// The module template: users; groups with nested members; folders with
// parents; docs. Relation bodies are random, names and types are fixed.
func (g *gen) module() ir.Module {
	cond := g.chance(30)
	user := func() []ir.SubjRef {
		out := []ir.SubjRef{{Type: "user"}}
		if g.chance(25) {
			out = append(out, ir.SubjRef{Type: "user", Wildcard: yes()})
		}
		if cond && g.chance(60) {
			out = append(out, ir.SubjRef{Type: "user", Condition: "cnd"})
		}
		return out
	}
	withGroup := func(a []ir.SubjRef) []ir.SubjRef {
		if g.chance(60) {
			a = append(a, ir.SubjRef{Type: "group", Relation: "member"})
		}
		return a
	}
	m := ir.Module{IRVersion: ir.IRVersion}
	parentAllowed := []ir.SubjRef{{Type: "folder"}}
	if g.chance(25) {
		parentAllowed = append(parentAllowed, ir.SubjRef{Type: "group"}) // makes arrows partial or not by body
	}
	if g.chance(15) {
		parentAllowed = append(parentAllowed, ir.SubjRef{Type: "group", Relation: "member"})
	}
	if cond {
		m.Conditions = []ir.CondDef{{Name: "cnd", Params: []ir.CondParam{{Name: "ctxa", Type: "string"}},
			Body: ir.BoolExpr{Op: "==", Args: []ir.BoolExpr{{Param: "ctxa"}, {Lit: json.RawMessage(`"x"`)}}}}}
	}
	rel := func(n string, a []ir.SubjRef, e ir.Expr) ir.RelDef {
		if a == nil {
			a = []ir.SubjRef{}
		}
		return ir.RelDef{Name: n, Allowed: a, Expr: e}
	}
	group := ir.TypeDef{Name: "group", Relations: []ir.RelDef{rel("member", withGroup(user()), this())}}
	folder := ir.TypeDef{Name: "folder", Relations: []ir.RelDef{
		rel("parent", []ir.SubjRef{{Type: "folder"}}, this()),
		rel("viewer", withGroup(user()), this()),
		rel("banned", user(), this()),
	}}
	folder.Relations = append(folder.Relations, rel("view", nil, g.body("viewer", "banned", "view", "view", 0)))
	doc := ir.TypeDef{Name: "doc", Relations: []ir.RelDef{
		rel("parent", parentAllowed, this()),
		rel("viewer", withGroup(user()), this()),
		rel("banned", withGroup(user()), this()),
		rel("editor", withGroup(user()), this()),
	}}
	if g.chance(20) { // mixed direct relation, `this` first
		doc.Relations[3].Expr = op(ir.OpUnion, this(), comp("viewer"))
	}
	target := "view"
	if g.chance(20) {
		target = "viewer"
	}
	doc.Relations = append(doc.Relations,
		rel("view", nil, g.body("viewer", "banned", "edit", target, 0)),
		rel("edit", nil, g.body("editor", "banned", "viewer", target, 1)))
	m.Types = []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}}, group, folder, doc}
	return m
}

// body is a random rewrite over the named relations.
func (g *gen) body(direct, banned, other, up string, depth int) ir.Expr {
	leaf := func() ir.Expr {
		switch k := g.n(10); {
		case k < 4:
			return comp(direct)
		case k < 7:
			return arrow("parent", up)
		case k < 9:
			return comp(other)
		case k == 9 && g.chance(10):
			return ir.Expr{Op: ir.OpNil}
		}
		return comp(banned)
	}
	if depth > 2 || g.chance(15) {
		return leaf()
	}
	sub := func() ir.Expr { return g.body(direct, banned, other, up, depth+1) }
	switch g.n(6) {
	case 0, 1:
		return op(ir.OpUnion, sub(), sub())
	case 2:
		return op(ir.OpUnion, sub(), sub(), leaf())
	case 3:
		return op(ir.OpIntersect, sub(), sub())
	case 4:
		return minus(sub(), comp(banned))
	}
	return minus(sub(), sub())
}

var pools = map[string][]string{"user": {"u1", "u2", "u3"}, "group": {"g1", "g2"}, "folder": {"f1", "f2"}, "doc": {"d1", "d2"}}

func ctxOf(v string) ir.Context {
	b, _ := json.Marshal(v)
	return ir.Context{"ctxa": b}
}

// tuple draws a tuple on a random direct relation.
func (g *gen) tuple(m ir.Module) ir.Tuple {
	for {
		td := m.Types[1+g.n(len(m.Types)-1)]
		r := td.Relations[g.n(len(td.Relations))]
		if len(r.Allowed) == 0 {
			continue
		}
		a := pick(g, r.Allowed)
		t := ir.Tuple{Object: ir.ObjectRef{Type: td.Name, ID: pick(g, pools[td.Name])}, Relation: r.Name}
		if a.Wildcard != nil {
			t.Subject = ir.Subject{Type: a.Type, Wildcard: true}
		} else {
			t.Subject = ir.Subject{Type: a.Type, ID: pick(g, pools[a.Type]), Relation: a.Relation}
		}
		if a.Condition != "" {
			t.Condition = &ir.TupleCondition{Name: a.Condition}
			if g.chance(30) {
				t.Condition.Context = ctxOf(pick(g, []string{"x", "y"}))
			}
		}
		return t
	}
}

func (g *gen) subject(m ir.Module) ir.Subject {
	if g.chance(12) {
		return ir.Subject{Type: "group", ID: pick(g, pools["group"]), Relation: "member"}
	}
	if g.chance(5) {
		return ir.Subject{Type: "user", ID: "stranger"}
	}
	return ir.Subject{Type: "user", ID: pick(g, pools["user"])}
}

func (g *gen) check(m ir.Module) ir.Query {
	s := g.subject(m)
	td := pick(g, []string{"doc", "doc", "folder"})
	rels := map[string][]string{"doc": {"view", "view", "edit", "viewer", "editor"}, "folder": {"view", "viewer"}}[td]
	q := ir.Query{Kind: "check", Subject: &s, Relation: pick(g, rels), Object: &ir.ObjectRef{Type: td, ID: pick(g, pools[td])}}
	if len(m.Conditions) > 0 && g.chance(50) {
		q.Context = ctxOf(pick(g, []string{"x", "y", "x,'b:'y"}))
	}
	return q
}

func (g *gen) queries(m ir.Module) []ir.Query {
	var qs []ir.Query
	for range 3 + g.n(3) {
		qs = append(qs, g.check(m))
	}
	if len(m.Conditions) > 0 { // context pairs in both orders
		for _, vs := range [][]string{{"x", "y"}, {"y", "x"}} {
			c := qs[0]
			c.Context = ctxOf(vs[0])
			d := qs[0]
			d.Context = ctxOf(vs[1])
			qs = append(qs, c, d)
		}
	}
	if g.chance(25) {
		c := g.check(m)
		for range 8 {
			if t := g.tuple(m); t.Condition == nil {
				c.ContextualTuples = []ir.Tuple{t}
				break
			}
		}
		qs = append(qs, c)
	}
	a, b := g.check(m), g.check(m)
	qs = append(qs, ir.Query{Kind: "batch_check", Items: []ir.Query{a, b, a}})
	lo := ir.Query{Kind: "list_objects", Subject: qs[0].Subject, Relation: qs[0].Relation, ObjectType: qs[0].Object.Type, Context: qs[0].Context}
	ls := ir.Query{Kind: "list_subjects", Object: qs[1].Object, Relation: qs[1].Relation, SubjectType: "user"}
	if g.chance(20) {
		ls.SubjectType, ls.SubjectRelation = "group", "member"
	}
	if g.chance(30) {
		one := 1
		lo.Limit = &one
	}
	qs = append(qs, lo, ls, ir.Query{Kind: "expand", Object: qs[1].Object, Relation: qs[1].Relation})
	return qs
}

func (g *gen) unit() (ir.Unit, bool) {
	u := ir.Unit{UnitVersion: ir.UnitVersion, Seed: g.seed, Module: g.module(), Tuples: []ir.Tuple{}, Opseq: []ir.Op{}}
	have := map[string]bool{}
	add := func(t ir.Tuple) bool {
		k := ir.TupleString(t)
		if have[k] {
			return false
		}
		have[k] = true
		return true
	}
	for range 6 + g.n(8) {
		if t := g.tuple(u.Module); add(t) {
			u.Tuples = append(u.Tuples, t)
		}
	}
	u.Queries = g.queries(u.Module)
	if g.chance(30) {
		g.opseq(&u, add)
	}
	return Finish(u)
}

func (g *gen) opseq(u *ir.Unit, add func(ir.Tuple) bool) {
	q := g.check(u.Module)
	u.Opseq = append(u.Opseq, ir.Op{Op: "query", Query: &q})
	if len(u.Tuples) > 0 && g.chance(60) {
		u.Opseq = append(u.Opseq, ir.Op{Op: "delete", Tuples: []ir.Tuple{pick(g, u.Tuples)}})
	}
	for range 4 {
		if t := g.tuple(u.Module); add(t) {
			u.Opseq = append(u.Opseq, ir.Op{Op: pick(g, []string{"write", "touch"}), Tuples: []ir.Tuple{t}})
			break
		}
	}
	last := -1
	for i, o := range u.Opseq {
		if base.IsMutation(o) {
			last = i
		}
	}
	if last < 0 {
		return
	}
	token := fmt.Sprintf("op:%d", last)
	modes := []*ir.Consistency{{Mode: "fully_consistent"}, {Mode: "at_least_as_fresh", TokenRef: token}, {Mode: "at_exact_snapshot", TokenRef: token}, nil, {Mode: "minimize_latency"}}
	q2 := q
	q2.Consistency = modes[0]
	u.Opseq = append(u.Opseq, ir.Op{Op: "query", Query: &q2})
	for i := range u.Queries {
		u.Queries[i].Consistency = pick(g, modes)
	}
	q3 := q
	q3.Consistency = modes[0]
	u.Queries = append(u.Queries, q3)
}

// Finish fills the bookkeeping of a hand-built unit and reports whether it
// is well-formed.
func Finish(u ir.Unit) (ir.Unit, bool) {
	u.UnitVersion = ir.UnitVersion
	if u.Opseq == nil {
		u.Opseq = []ir.Op{}
	}
	if u.Tuples == nil {
		u.Tuples = []ir.Tuple{}
	}
	_, feats := ir.Typecheck(u.Module, ir.Extended)
	u.IRTier = ir.TierPortable
	if len(feats) > 0 {
		u.IRTier, u.Provenance.ExtendedFeatures = ir.TierExtended, feats
	}
	_, err := ir.Stratify(u.Module)
	u.AdmittedStratified = err == nil
	if u.Provenance.Generator == "" {
		u.Provenance = ir.Provenance{Generator: "naive_random", GeneratorRules: []string{}, ExtendedFeatures: u.Provenance.ExtendedFeatures,
			DerivedFromBug: u.Provenance.DerivedFromBug,
			ShapeVector:    ir.ShapeVector{Operators: map[string]int{}, Recursion: "none", Wildcard: "none", Condition: "none", Fanout: "f1", QueryClass: []string{"point"}}}
	}
	if vs := ir.TypecheckUnit(u); len(vs) > 0 {
		return u, false
	}
	id, err := ir.UnitID(u)
	u.UnitID = id
	return u, err == nil
}
