package openfga

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

var this = ir.Expr{Op: ir.OpThis}

func computed(r string) ir.Expr { return ir.Expr{Op: ir.OpComputed, Relation: r} }
func union(a ...ir.Expr) ir.Expr {
	return ir.Expr{Op: ir.OpUnion, Args: a}
}
func exclude(b, s ir.Expr) ir.Expr { return ir.Expr{Op: ir.OpExclude, Base: &b, Subtract: &s} }

// withRelation adds doc.<name> = e to tiny().
func withRelation(name string, e ir.Expr) ir.Module {
	m := tiny()
	r := ir.RelDef{Name: name, Allowed: []ir.SubjRef{}, Expr: e}
	if ir.ContainsThis(&e) {
		r.Allowed = []ir.SubjRef{{Type: "user"}}
	}
	m.Types[2].Relations = append(m.Types[2].Relations, r)
	return m
}

func TestRoundTripStage0(t *testing.T) {
	paths, _ := filepath.Glob(filepath.Join(repoRoot, "bench/stage0/nasty/*.unit.json"))
	probes, _ := filepath.Glob(filepath.Join(repoRoot, "bench/stage0/nasty/probes/*.unit.json"))
	if paths = append(paths, probes...); len(paths) != 10 {
		t.Fatalf("%d units, want 10", len(paths))
	}
	for _, p := range paths {
		m := readUnit(t, p).Module
		m.IRVersion = ir.IRVersion // probe pb still says zl-ir/2: v3 has no wildcard tuplesets
		native, _, equal, err := TranslateTyped(m)
		var rej *Rejection
		if err != nil && !errors.As(err, &rej) {
			t.Errorf("%s: %v", filepath.Base(p), err)
		}
		if !equal || native == "" {
			t.Errorf("%s: round trip not equal", filepath.Base(p))
		}
	}
}

func TestRoundTripNestedAndRepeatedThis(t *testing.T) {
	for _, e := range []ir.Expr{
		union(computed("viewer"), this),
		exclude(computed("viewer"), this),
		union(exclude(this, computed("viewer")), exclude(computed("viewer"), this)),
	} {
		if _, _, equal, err := TranslateTyped(withRelation("x", e)); err != nil || !equal {
			t.Errorf("equal %v, err %v", equal, err)
		}
	}
}

func TestRoundTripDetectsDifference(t *testing.T) {
	a, b := withRelation("x", exclude(this, computed("viewer"))), withRelation("x", exclude(computed("viewer"), this))
	if x, y, err := canonicalPair(a, b); err != nil || x == y {
		t.Errorf("swapped exclusion operands compare equal (err %v)", err)
	}
}

func TestRoundTripConditions(t *testing.T) {
	param := func(n string) ir.BoolExpr { return ir.BoolExpr{Param: n} }
	lit := func(s, kind string) ir.BoolExpr { return ir.BoolExpr{Lit: []byte(s), Kind: kind} }
	op := func(o string, a ...ir.BoolExpr) ir.BoolExpr { return ir.BoolExpr{Op: o, Args: a} }
	bodies := []ir.BoolExpr{
		op("&&", op(">", param("n"), lit("-5", "")), op("!", op("==", param("s"), lit(`"a\"b\\<>&\u0001\n"`, "string")))),
		op("||", op("&&", op("in", param("s"), ir.BoolExpr{List: []ir.BoolExpr{lit(`"x"`, ""), lit(`"é😀"`, "")}}), lit("true", "bool")), op("<=", param("n"), lit("3", "int"))),
		op("&&", op("starts_with", param("s"), lit(`"p"`, "")), op("ends_with", param("s"), lit(`"q"`, ""))),
		op("<", param("t"), lit(`"2026-01-01T00:00:00Z"`, "timestamp")),
		op(">=", param("d"), lit(`"90s"`, "duration")),
		op("in", param("n"), param("ns")),
	}
	for i, body := range bodies {
		m := tiny()
		m.Types[2].Relations[0].Allowed[0].Condition = "c"
		m.Conditions = []ir.CondDef{{Name: "c", Body: body, Params: []ir.CondParam{
			{Name: "s", Type: "string"}, {Name: "n", Type: "int"}, {Name: "t", Type: "timestamp"},
			{Name: "d", Type: "duration"}, {Name: "ns", Type: "list_int"}}}}
		if _, back, equal, err := TranslateTyped(m); err != nil || !equal {
			t.Errorf("body %d: equal %v, err %v\nback %+v", i, equal, err, back.Conditions)
		}
	}
}

// TestModelRejections: P-5. Each typesystem rejection is a *Rejection of class
// unsupported_feature, the same from Translate and from the server, and is a
// feature constraint of the profile.
func TestModelRejections(t *testing.T) {
	arrow := ir.Expr{Op: ir.OpArrow, Tupleset: "y", Relation: "viewer"}
	tupleset := withRelation("x", arrow)
	tupleset.Types[2].Relations = append(tupleset.Types[2].Relations,
		ir.RelDef{Name: "y", Allowed: []ir.SubjRef{{Type: "doc"}}, Expr: union(this, computed("viewer"))})
	cycle := withRelation("x", union(this, computed("y")))
	cycle.Types[2].Relations = append(cycle.Types[2].Relations,
		ir.RelDef{Name: "y", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: union(this, computed("x"))})
	loop := withRelation("x", this)
	loop.Types[2].Relations[1].Allowed = []ir.SubjRef{{Type: "doc", Relation: "x"}}
	for feature, c := range map[string]struct {
		m    ir.Module
		code string
	}{
		"invalid_userset_rewrite": {withRelation("x", computed("x")), "invalid userset rewrite definition"},
		"tupleset_not_direct":     {tupleset, "must be a direct relation"},
		"computed_cycle":          {cycle, "cannot contain a cycle"},
		"no_entrypoint":           {loop, "no entrypoints defined|potential loop"},
		"nil":                     {withRelation("x", ir.Expr{Op: ir.OpNil}), "adapter:nil"},
	} {
		if s := engineProfile.typed.Features[feature]; s.Level != "unsupported" {
			t.Errorf("profile features.%s = %q", feature, s.Level)
		}
		_, _, _, terr := TranslateTyped(c.m)
		_, lerr := startInprocT(t, nil).LoadModel(t.Context(), mapOf(t, c.m))
		for _, err := range []error{terr, lerr} {
			var rej *Rejection
			if !errors.As(err, &rej) || rej.Class != classUnsupported || !containsAny(rej.EngineCode, c.code) {
				t.Errorf("%s: got %v", feature, err)
			}
		}
	}
}

func containsAny(s, alternatives string) bool {
	for _, a := range strings.Split(alternatives, "|") {
		if strings.Contains(s, a) {
			return true
		}
	}
	return false
}

func TestTranslateThroughContract(t *testing.T) {
	tr, err := startInprocT(t, nil).Translate(mapOf(t, withRelation("x", union(computed("viewer"), this))))
	if err != nil || !tr.Equal || tr.Diff != "" || tr.RoundTrip["ir_version"] != ir.IRVersion {
		t.Errorf("%+v, %v", tr, err)
	}
}
