package coverage

import (
	"slices"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

func TestBuildablePairsEqualFeasiblePairs(t *testing.T) {
	feasible, infeasible := Combos(AllFactors(), 2)
	for _, c := range feasible {
		if !Buildable(c.Row()) {
			t.Errorf("feasible pair is not buildable: %s", c)
		}
	}
	t.Logf("pairs: %d feasible, %d infeasible by definition", len(feasible), len(infeasible))
	f3, i3 := Combos(T3Factors(), 3)
	t.Logf("t=3 subset: %d feasible, %d infeasible by definition", len(f3), len(i3))
}

func TestFeasibleHandlesImpliedConflicts(t *testing.T) {
	// No rule names this pair directly: hierarchy recursion forces arrow=yes,
	// which is free, so it must be feasible; with arrow=no it is not.
	r := EmptyRow()
	r[FRecursion], r[FDepth] = RecHierarchy1, Depth1
	if !Feasible(r) {
		t.Error("hierarchy_cycle_1 at depth 1 should be feasible")
	}
	r[FArrow] = No
	if Feasible(r) {
		t.Error("hierarchy recursion without arrow should be infeasible")
	}
	// Implied: depth 1 forbids every operator, so arrow_over=exclude is out.
	r = EmptyRow()
	r[FDepth], r[FArrowOver] = Depth1, OverExclude
	if Feasible(r) {
		t.Error("arrow over exclude at depth 1 should be infeasible")
	}
}

func TestTrackerCountsMultiValuedFactor(t *testing.T) {
	tr := NewPairTracker()
	sv := ir.ShapeVector{Operators: map[string]int{"this": 1}, MaxDepth: 1, Recursion: "none", Wildcard: "plain",
		Condition: "none", Fanout: "f2_4", QueryClass: []string{"batch", "point"}}
	tr.Add(Realise(sv))
	if len(tr.Infeasible) > 0 {
		t.Fatalf("infeasible: %v", tr.Infeasible)
	}
	// 11 single-valued factors: C(11,2) pairs among them, plus 11 per query class.
	if got, _ := tr.Covered(); got != 55+2*11 {
		t.Errorf("covered = %d, want %d", got, 55+22)
	}
	c := Combo{[]int{FWildcard, FQueryClass}, []int{WildPlain, QBatch}}
	if tr.Count(c) != 1 {
		t.Errorf("count(%s) = %d", c, tr.Count(c))
	}
	if covered, total := tr.Covered(); len(tr.Uncovered()) != total-covered {
		t.Error("Uncovered does not complement Covered")
	}
}

func TestRulePathsAbstractNames(t *testing.T) {
	m := ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{
		{Name: "user", Relations: []ir.RelDef{}},
		{Name: "doc", Relations: []ir.RelDef{
			{Name: "viewer", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpThis}},
			{Name: "banned", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpThis}},
			{Name: "can_view", Allowed: []ir.SubjRef{}, Expr: ir.Expr{Op: ir.OpExclude,
				Base: &ir.Expr{Op: ir.OpComputed, Relation: "viewer"}, Subtract: &ir.Expr{Op: ir.OpComputed, Relation: "banned"}}},
		}}}}
	s := ir.Subject{Type: "user", ID: "ann"}
	o := ir.ObjectRef{Type: "doc", ID: "doc1"}
	_, w, err := semantics.Evaluate(m, []ir.Tuple{{Object: o, Relation: "viewer", Subject: s}},
		ir.Query{Kind: "check", Subject: &s, Relation: "can_view", Object: &o})
	if err != nil {
		t.Fatal(err)
	}
	ps := NewPathSet()
	ps.Add(w)
	want := []string{
		"relation/body:exclude/base:computed/computed:relation/body:this/tuple:ALLOW",
		"relation/body:exclude/subtract:computed/computed:relation/body:this/failed:DENY",
	}
	if !slices.Equal(ps.Paths(), want) {
		t.Errorf("paths = %q\nwant    %q", ps.Paths(), want)
	}
	if ps.Add(w) != 0 || ps.Len() != 2 {
		t.Error("second Add of the same witness must add nothing")
	}
}
