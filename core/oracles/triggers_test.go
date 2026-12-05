package oracles_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/testkit"
)

// Hand-written trigger units for the mechanisms of the CVE reproductions. They are modelled
// on known bugs, so derived_from_bug is set: validation material only.

func thisE() ir.Expr                { return ir.Expr{Op: ir.OpThis} }
func compE(r string) ir.Expr        { return ir.Expr{Op: ir.OpComputed, Relation: r} }
func arrowE(ts, r string) ir.Expr   { return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: r} }
func unionE(a ...ir.Expr) ir.Expr   { return ir.Expr{Op: ir.OpUnion, Args: a} }
func interE(a ...ir.Expr) ir.Expr   { return ir.Expr{Op: ir.OpIntersect, Args: a} }
func minusE(a, b ir.Expr) ir.Expr   { return ir.Expr{Op: ir.OpExclude, Base: &a, Subtract: &b} }
func sref(t string) ir.SubjRef      { return ir.SubjRef{Type: t} }
func uref(t, r string) ir.SubjRef   { return ir.SubjRef{Type: t, Relation: r} }
func subj(t, id string) ir.Subject  { return ir.Subject{Type: t, ID: id} }
func obj(t, id string) ir.ObjectRef { return ir.ObjectRef{Type: t, ID: id} }

func wref(t string) ir.SubjRef {
	yes := true
	return ir.SubjRef{Type: t, Wildcard: &yes}
}

func rel(n string, e ir.Expr, allowed ...ir.SubjRef) ir.RelDef {
	if allowed == nil {
		allowed = []ir.SubjRef{}
	}
	return ir.RelDef{Name: n, Allowed: allowed, Expr: e}
}

func typ(n string, rs ...ir.RelDef) ir.TypeDef {
	if rs == nil {
		rs = []ir.RelDef{}
	}
	return ir.TypeDef{Name: n, Relations: rs}
}

func tup(o ir.ObjectRef, r string, s ir.Subject) ir.Tuple {
	return ir.Tuple{Object: o, Relation: r, Subject: s}
}

func checkQ(s ir.Subject, r string, o ir.ObjectRef) ir.Query {
	return ir.Query{Kind: "check", Subject: &s, Relation: r, Object: &o}
}

func listO(s ir.Subject, r, t string) ir.Query {
	return ir.Query{Kind: "list_objects", Subject: &s, Relation: r, ObjectType: t}
}

func listS(o ir.ObjectRef, r, t string) ir.Query {
	return ir.Query{Kind: "list_subjects", Object: &o, Relation: r, SubjectType: t}
}

func withCtx(q ir.Query, kv ...string) ir.Query {
	q.Context = ir.Context{}
	for i := 0; i < len(kv); i += 2 {
		b, _ := json.Marshal(kv[i+1])
		q.Context[kv[i]] = b
	}
	return q
}

func unitOf(t testing.TB, bug bool, tuples []ir.Tuple, qs []ir.Query, types ...ir.TypeDef) ir.Unit {
	t.Helper()
	u := ir.Unit{Module: ir.Module{IRVersion: ir.IRVersion, Types: types}, Tuples: tuples, Queries: qs}
	return finish(t, bug, u)
}

func finish(t testing.TB, bug bool, u ir.Unit) ir.Unit {
	t.Helper()
	u.Provenance.DerivedFromBug = bug
	u, ok := testkit.Finish(u)
	if !ok {
		t.Fatalf("ill-formed test unit: %v", ir.TypecheckUnit(u))
	}
	return u
}

var (
	u1, u2 = subj("user", "u1"), subj("user", "u2")
	d1, d2 = obj("doc", "d1"), obj("doc", "d2")
)

// contextUnit is CVE-2026-33729's shape: a conditioned relation asked under
// colliding contexts, in both orders.
func contextUnit(t testing.TB) ir.Unit {
	u := ir.Unit{Module: ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{typ("user"),
		typ("doc", rel("viewer", thisE(), ir.SubjRef{Type: "user", Condition: "ctx_match"}))},
		Conditions: []ir.CondDef{{Name: "ctx_match", Params: []ir.CondParam{{Name: "a", Type: "string"}},
			Body: ir.BoolExpr{Op: "==", Args: []ir.BoolExpr{{Param: "a"}, {Lit: json.RawMessage(`"x"`)}}}}}},
		Tuples: []ir.Tuple{{Object: d1, Relation: "viewer", Subject: u1, Condition: &ir.TupleCondition{Name: "ctx_match"}}}}
	c := checkQ(u1, "viewer", d1)
	allow, deny := withCtx(c, "a", "x", "b", "y"), withCtx(c, "a", "x,'b:'y")
	u.Queries = []ir.Query{allow, deny, allow}
	return finish(t, true, u)
}

// arrowUnit is GHSA-9m7r's shape (extended tier).
func arrowUnit(t testing.TB) ir.Unit {
	su, sys := subj("special_user", "special"), obj("system", "sys")
	return unitOf(t, true,
		[]ir.Tuple{tup(sys, "viewer", ir.Subject{Type: "group", ID: "grp", Relation: "membership"}),
			tup(obj("group", "grp"), "member", u1), tup(obj("user", "u1"), "special_map", su)},
		[]ir.Query{listO(su, "view", "system"), checkQ(su, "view", sys)},
		typ("special_user"),
		typ("user", rel("special_map", thisE(), sref("special_user")), rel("special_user", compE("special_map"))),
		typ("group", rel("member", thisE(), sref("user")), rel("membership", unionE(compE("member"), arrowE("member", "special_user")))),
		typ("system", rel("viewer", thisE(), sref("user"), uref("group", "membership")),
			rel("view", unionE(compE("viewer"), arrowE("viewer", "special_user")))))
}

// cycleUnit is CVE-2024-31452's advisory shape: a negative cycle, so not
// stratified and not O1's.
func cycleUnit(t testing.TB) ir.Unit {
	return unitOf(t, true,
		[]ir.Tuple{tup(d1, "member", u1), tup(d1, "restricted", ir.Subject{Type: "doc", ID: "d1", Relation: "viewer"})},
		[]ir.Query{checkQ(u1, "viewer", d1), listO(u1, "viewer", "doc")},
		typ("user"), typ("doc", rel("member", thisE(), sref("user")), rel("restricted", thisE(), sref("user"), uref("doc", "viewer")),
			rel("viewer", minusE(compE("member"), compE("restricted")))))
}

// stratCycleUnit subtracts a recursive group: stratified, so O1 sees it.
func stratCycleUnit(t testing.TB) ir.Unit {
	g := func(id string) ir.Subject { return ir.Subject{Type: "group", ID: id, Relation: "member"} }
	return unitOf(t, true,
		[]ir.Tuple{tup(d1, "viewer", u1), tup(d1, "parent", subj("group", "g1")), tup(obj("group", "g1"), "member", g("g2")),
			tup(obj("group", "g2"), "member", g("g1")), tup(obj("group", "g2"), "member", u1)},
		[]ir.Query{checkQ(u1, "view", d1), listO(u1, "view", "doc")},
		typ("user"), typ("group", rel("member", thisE(), sref("user"), uref("group", "member"))),
		typ("doc", rel("viewer", thisE(), sref("user")), rel("parent", thisE(), sref("group")),
			rel("view", minusE(compE("viewer"), arrowE("parent", "member")))))
}

// depthUnit is 31452's second trigger (d1): a chain past the resolve limit.
// onBase puts it on the base side of the exclusion, else on the subtract side.
func depthUnit(t testing.TB, onBase bool) ir.Unit {
	rs := []ir.RelDef{rel("restricted", thisE(), sref("user")), rel("direct", thisE(), sref("user"))}
	for i := 1; i < 40; i++ {
		rs = append(rs, rel(fmt.Sprintf("a%d", i), compE(fmt.Sprintf("a%d", i+1))))
	}
	rs = append(rs, rel("a40", thisE(), sref("user")))
	tuples := []ir.Tuple{tup(d1, "direct", u1), tup(d1, "a40", u1)}
	view := minusE(compE("direct"), compE("a1"))
	if onBase {
		tuples = []ir.Tuple{tup(d1, "restricted", u2)}
		view = minusE(compE("a1"), compE("restricted"))
	}
	rs = append(rs, rel("viewer", view))
	return unitOf(t, true, tuples, []ir.Query{checkQ(u1, "viewer", d1), listO(u1, "viewer", "doc")}, typ("user"), typ("doc", rs...))
}

// stateUnit writes, revokes and asks with demanded freshness; with pinned, it
// asks at an old snapshot before and after later writes.
func stateUnit(t testing.TB, pinned bool) ir.Unit {
	q := checkQ(u1, "viewer", d1)
	fresh := q
	fresh.Consistency = &ir.Consistency{Mode: "fully_consistent"}
	u := ir.Unit{Module: ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{typ("user"), typ("doc", rel("viewer", thisE(), sref("user")))}},
		Tuples: []ir.Tuple{tup(d1, "viewer", u1)}}
	if pinned {
		snap := q
		snap.Consistency = &ir.Consistency{Mode: "at_exact_snapshot", TokenRef: "op:0"}
		u.Opseq = []ir.Op{{Op: "write", Tuples: []ir.Tuple{tup(d2, "viewer", u1)}}, {Op: "query", Query: &snap},
			{Op: "delete", Tuples: []ir.Tuple{tup(d1, "viewer", u1)}}, {Op: "query", Query: &snap}}
		u.Queries = []ir.Query{snap}
		return finish(t, true, u)
	}
	q2 := checkQ(u1, "viewer", d2)
	fresh2 := q2
	fresh2.Consistency = fresh.Consistency
	u.Opseq = []ir.Op{{Op: "query", Query: &q}, {Op: "query", Query: &q2},
		{Op: "delete", Tuples: []ir.Tuple{tup(d1, "viewer", u1)}}, {Op: "write", Tuples: []ir.Tuple{tup(d2, "viewer", u1)}}}
	u.Queries = []ir.Query{fresh, fresh2}
	return finish(t, true, u)
}

// setUnit has every set operator over direct relations and groups.
func setUnit(t testing.TB) ir.Unit {
	gm := func(id string) ir.Subject { return ir.Subject{Type: "group", ID: id, Relation: "member"} }
	f1 := obj("folder", "f1")
	return unitOf(t, false,
		[]ir.Tuple{tup(d1, "viewer", u1), tup(d1, "editor", u1), tup(d1, "banned", u2), tup(d1, "viewer", u2), tup(d2, "viewer", gm("g1")),
			tup(obj("group", "g1"), "member", u2), tup(d2, "parent", subj("folder", "f1")), tup(f1, "viewer", u1), tup(d1, "parent", subj("folder", "f1"))},
		[]ir.Query{checkQ(u1, "view", d1), checkQ(u2, "view", d1), checkQ(u1, "both", d1), checkQ(u2, "both", d1), checkQ(u1, "all", d2), checkQ(u2, "all", d2),
			listO(u1, "all", "doc"), listO(u2, "view", "doc"), listS(d1, "view", "user"), listS(d2, "all", "user"), listS(d1, "all", "user"),
			{Kind: "expand", Object: &d1, Relation: "view"}},
		typ("user"), typ("group", rel("member", thisE(), sref("user"))),
		typ("folder", rel("viewer", thisE(), sref("user"))),
		typ("doc", rel("parent", thisE(), sref("folder")), rel("viewer", thisE(), sref("user"), uref("group", "member")),
			rel("editor", thisE(), sref("user")), rel("banned", thisE(), sref("user")),
			rel("view", minusE(compE("viewer"), compE("banned"))), rel("both", interE(compE("viewer"), compE("editor"))),
			rel("all", unionE(compE("viewer"), compE("editor"), arrowE("parent", "viewer")))))
}

// wildcardUnit excludes a subject from a wildcard.
func wildcardUnit(t testing.TB) ir.Unit {
	return unitOf(t, false,
		[]ir.Tuple{tup(d1, "viewer", ir.Subject{Type: "user", Wildcard: true}), tup(d1, "banned", u1), tup(d1, "viewer", u2)},
		[]ir.Query{checkQ(u1, "view", d1), listS(d1, "view", "user")},
		typ("user"), typ("doc", rel("viewer", thisE(), sref("user"), wref("user")), rel("banned", thisE(), sref("user")),
			rel("view", minusE(compE("viewer"), compE("banned")))))
}

// arrowBodyUnit has a union whose arrow operand can be extracted.
func arrowBodyUnit(t testing.TB) ir.Unit {
	return unitOf(t, false,
		[]ir.Tuple{tup(d1, "parent", subj("folder", "f1")), tup(obj("folder", "f1"), "viewer", u1), tup(d2, "viewer", u1)},
		[]ir.Query{checkQ(u1, "all", d1), listO(u1, "all", "doc")},
		typ("user"), typ("folder", rel("viewer", thisE(), sref("user"))),
		typ("doc", rel("parent", thisE(), sref("folder")), rel("viewer", thisE(), sref("user")), rel("all", unionE(compE("viewer"), arrowE("parent", "viewer")))))
}

// recursionUnit needs several fixpoint rounds.
func recursionUnit(t testing.TB) ir.Unit {
	g := func(id string) ir.Subject { return ir.Subject{Type: "group", ID: id, Relation: "member"} }
	return unitOf(t, false,
		[]ir.Tuple{tup(d1, "viewer", g("g1")), tup(obj("group", "g1"), "member", g("g2")), tup(obj("group", "g2"), "member", u1)},
		[]ir.Query{checkQ(u1, "viewer", d1), listO(u1, "viewer", "doc")},
		typ("user"), typ("group", rel("member", thisE(), sref("user"), uref("group", "member"))),
		typ("doc", rel("viewer", thisE(), sref("user"), uref("group", "member"))))
}

// wildcardUsersetUnit asks for a userset subject against a wildcard of its type.
func wildcardUsersetUnit(t testing.TB) ir.Unit {
	return unitOf(t, false, []ir.Tuple{tup(d1, "viewer", ir.Subject{Type: "group", Wildcard: true})},
		[]ir.Query{checkQ(ir.Subject{Type: "group", ID: "g1", Relation: "member"}, "viewer", d1)},
		typ("user"), typ("group", rel("member", thisE(), sref("user"))), typ("doc", rel("viewer", thisE(), wref("group"))))
}

// partialUnit has arrows over a partial target and over a userset tupleset.
func partialUnit(t testing.TB) ir.Unit {
	return unitOf(t, false,
		[]ir.Tuple{tup(d1, "parent", subj("group", "g1")), tup(d2, "parent", ir.Subject{Type: "group", ID: "g1", Relation: "member"}),
			tup(obj("group", "g1"), "member", subj("folder", "f1")), tup(obj("folder", "f1"), "viewer", u1)},
		[]ir.Query{checkQ(u1, "view", d1), checkQ(u1, "view", d2)},
		typ("user"), typ("group", rel("member", thisE(), sref("folder"))), typ("folder", rel("viewer", thisE(), sref("user"))),
		typ("doc", rel("parent", thisE(), sref("group"), uref("group", "member"), sref("folder")), rel("view", arrowE("parent", "viewer"))))
}

// limitUnit lists two of three documents.
func limitUnit(t testing.TB) ir.Unit {
	return unitOf(t, false, []ir.Tuple{tup(d1, "viewer", u1), tup(d2, "viewer", u1), tup(obj("doc", "d3"), "viewer", u2)},
		[]ir.Query{listO(u1, "viewer", "doc")},
		typ("user"), typ("doc", rel("viewer", thisE(), sref("user"))))
}

// cancelUnit: a second match can be added to the subtract side.
func cancelUnit(t testing.TB) ir.Unit {
	w := ir.Subject{Type: "user", Wildcard: true}
	return unitOf(t, false, []ir.Tuple{tup(d1, "viewer", w), tup(d1, "banned", u1), tup(d2, "viewer", u1), tup(d2, "banned", u1), tup(d2, "banned", w)},
		[]ir.Query{checkQ(u1, "view", d1), checkQ(u1, "view", d2)},
		typ("user"), typ("doc", rel("viewer", thisE(), sref("user"), wref("user")), rel("banned", thisE(), sref("user"), wref("user")),
			rel("view", minusE(compE("viewer"), compE("banned")))))
}
