package oracles_test

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/testkit"
)

// injection is one fault of the engine double. predict lists the families
// that must catch it and deny those that must not (from the K2 memo, or from
// the definition of the fault).
type injection struct {
	name    string
	source  string
	fault   testkit.Fault
	units   func(testing.TB) []ir.Unit
	seeds   int // additional generated units
	predict []string
	deny    []string
}

func one(f func(testing.TB) ir.Unit) func(testing.TB) []ir.Unit {
	return func(t testing.TB) []ir.Unit { return []ir.Unit{f(t)} }
}

func injections() []injection {
	set := one(setUnit)
	return []injection{
		// Mechanisms from the CVE reproductions.
		{name: "cache_key_collision", source: "CVE-2026-33729", fault: testkit.Fault{CacheKeyCollides: true}, units: one(contextUnit), predict: []string{"O2", "O3"}, deny: []string{"O1", "O4"}},
		{name: "list_objects_skips_userset", source: "GHSA-9m7r", fault: testkit.Fault{ListDropsUserset: true}, units: one(arrowUnit), predict: []string{"O3", "O4"}, deny: []string{"O2"}},
		{name: "cycle_on_subtract_empty", source: "CVE-2024-31452 t3", fault: testkit.Fault{Mutant: testkit.SubtractOverCycleEmpty}, units: one(cycleUnit), deny: []string{"O1", "O2", "O3", "O4", "O5", "O6"}},
		{name: "depth_error_fails_open_base", source: "CVE-2024-31452 d1", fault: testkit.Fault{DepthFailsOpen: true}, units: func(t testing.TB) []ir.Unit { return []ir.Unit{depthUnit(t, true)} }, predict: []string{"O2", "O3", "O4"}},
		{name: "depth_error_fails_open_subtract", source: "CVE-2024-31452 d2", fault: testkit.Fault{DepthFailsOpen: true}, units: func(t testing.TB) []ir.Unit { return []ir.Unit{depthUnit(t, false)} }, predict: []string{"O2", "O4"}},
		// Semantic mutants of the reference evaluator.
		{name: "exclude_ignores_subtract", source: "reference mutant 1", fault: testkit.Fault{Mutant: testkit.ExcludeIgnoresSubtract}, units: set, seeds: 60, predict: []string{"O1"}},
		{name: "intersect_is_union", source: "reference mutant 2", fault: testkit.Fault{Mutant: testkit.IntersectIsUnion}, units: set, seeds: 60, predict: []string{"O1"}},
		{name: "no_userset_expansion", source: "reference mutant 3", fault: testkit.Fault{Mutant: testkit.NoUsersetExpand}, units: set, seeds: 60, predict: []string{"O1"}},
		{name: "wildcard_matches_userset", source: "reference mutant 4", fault: testkit.Fault{Mutant: testkit.WildcardMatchesUserset}, units: one(wildcardUsersetUnit), seeds: 60, predict: []string{"O1"}},
		{name: "partial_target_contributes", source: "reference mutant 5", fault: testkit.Fault{Mutant: testkit.PartialTargetContributes}, units: one(partialUnit), seeds: 60, predict: []string{"O1"}},
		{name: "one_round_fixpoint", source: "reference mutant 6", fault: testkit.Fault{Mutant: testkit.OneRoundFixpoint}, units: one(recursionUnit), seeds: 60, predict: []string{"O1"}},
		{name: "subtract_over_cycle_is_empty", source: "reference mutant 7", fault: testkit.Fault{Mutant: testkit.SubtractOverCycleEmpty}, units: one(stratCycleUnit), seeds: 60, predict: []string{"O1"}},
		{name: "userset_tupleset_expands", source: "reference mutant 8", fault: testkit.Fault{Mutant: testkit.UsersetTuplesetExpands}, units: one(partialUnit), seeds: 60, predict: []string{"O1"}},
		// Engine-layer mechanisms.
		{name: "list_objects_drops_arrow_operand", source: "enumeration", fault: testkit.Fault{ListDropsArrow: true}, units: one(arrowBodyUnit), predict: []string{"O1", "O3", "O4"}, deny: []string{"O2"}},
		{name: "batch_drops_context", source: "CVE-2026-34972 class", fault: testkit.Fault{BatchNoContext: true}, units: one(contextUnit), predict: []string{"O3"}, deny: []string{"O2"}},
		{name: "batch_dedup_ignores_context", source: "CVE-2026-34972 class", fault: testkit.Fault{BatchDedup: true}, units: one(contextUnit), predict: []string{"O3"}, deny: []string{"O2"}},
		{name: "cache_stale_after_write", source: "state", fault: testkit.Fault{StaleAfterWrite: true}, units: func(t testing.TB) []ir.Unit { return []ir.Unit{stateUnit(t, false)} }, predict: []string{"O1", "O2", "O5"}},
		{name: "cached_answer_differs", source: "first call vs cached", fault: testkit.Fault{CacheNegatedHit: true}, units: set, predict: []string{"O1", "O2", "O3"}},
		{name: "snapshot_token_ignored", source: "state", fault: testkit.Fault{SnapshotIgnored: true}, units: func(t testing.TB) []ir.Unit { return []ir.Unit{stateUnit(t, true)} }, predict: []string{"O5"}},
		{name: "plan_b_ignores_subtract", source: "planner", fault: testkit.Fault{PlanBExclusion: true}, units: set, predict: []string{"O1", "O2"}},
		{name: "stream_drops_item", source: "GHSA-5278 class", fault: testkit.Fault{StreamDropsLast: true}, units: set, predict: []string{"O3"}},
		{name: "page_boundary_drops_item", source: "pagination", fault: testkit.Fault{PageDropsLast: true}, units: set, predict: []string{"O3"}},
		{name: "expand_drops_tuple", source: "expand", fault: testkit.Fault{ExpandDropsTuple: true}, units: set, predict: []string{"O3"}, deny: []string{"O1"}},
		{name: "list_subjects_no_exclusions", source: "enumeration", fault: testkit.Fault{NoExclusions: true}, units: one(wildcardUnit), predict: []string{"O1", "O3"}},
		{name: "union_first_two_operands", source: "operand order", fault: testkit.Fault{Mutant: testkit.UnionFirstOperandOnly}, units: set, predict: []string{"O1", "O4"}},
		{name: "subtract_matches_cancel", source: "reducer", fault: testkit.Fault{Mutant: testkit.SubtractParity}, units: one(cancelUnit), seeds: 60, predict: []string{"O1", "O4"}},
		{name: "name_dependent_answer", source: "shape-keyed plan", fault: testkit.Fault{EmptyIfNamed: "zlr"}, units: set, predict: []string{"O4"}},
		{name: "unused_type_changes_answer", source: "shape-keyed plan", fault: testkit.Fault{EmptyIfNamed: "zldead"}, units: set, predict: []string{"O4"}},
		{name: "split_restriction_changes_answer", source: "shape-keyed plan", fault: testkit.Fault{EmptyIfNamed: "zls"}, units: set, predict: []string{"O4"}},
		{name: "duplicate_operand_changes_answer", source: "shape-keyed plan", fault: testkit.Fault{EmptyIfDuplicate: true}, units: set, predict: []string{"O4"}},
		{name: "limited_list_invents_item", source: "limits", fault: testkit.Fault{NarrowInvents: true}, units: one(limitUnit), predict: []string{"O4"}},
		{name: "panic", source: "robustness", fault: testkit.Fault{Panics: true}, units: set, predict: []string{"O6"}},
		{name: "unbounded", source: "robustness", fault: testkit.Fault{Hangs: true}, units: set, predict: []string{"O6"}},
		{name: "limit_flips", source: "robustness", fault: testkit.Fault{LimitFlips: true}, units: set, predict: []string{"O2", "O6"}},
	}
}

// TestDetectionMatrix injects one fault at a time and compares the families
// that report with the prediction. The committed matrix is its output.
func TestDetectionMatrix(t *testing.T) {
	fams := []string{"O1", "O2", "O3", "O4", "O5", "O6"}
	var b strings.Builder
	b.WriteString("# Injection x family: discrepancies on the hand-written trigger unit(s), then units detected among the\n")
	b.WriteString("# generated ones. '*' marks a predicted detection, '!' a predicted non-detection (K2 memo or fault definition).\n")
	fmt.Fprintf(&b, "%-34s %-21s", "injection", "modelled on")
	for _, f := range fams {
		fmt.Fprintf(&b, " %8s", f)
	}
	b.WriteString("  invariants\n")
	for _, in := range injections() {
		if raceEnabled {
			in.seeds = 0 // the generated part is covered by the normal run
		}
		e := &testkit.Engine{Fault: in.fault}
		count, gen := map[string]int{}, map[string]int{}
		invs := map[string]bool{}
		p := testkit.Profile()
		for _, u := range in.units(t) {
			// The trigger must be silent without the fault.
			clean, rs := runUnit(t, &testkit.Engine{}, u, p, 2)
			if len(testkit.Invariants(rs)) > 0 {
				t.Errorf("%s: the perfect engine is flagged: %v", in.name, testkit.Invariants(rs))
			}
			faulty, rs := runUnit(t, e, u, p, 2)
			if mustJSON(clean.Obs) == mustJSON(faulty.Obs) {
				t.Errorf("%s: the fault does not manifest on its trigger", in.name) // a non-detection would be vacuous
			}
			for f, r := range rs {
				count[f] += len(r.Discrepancies)
			}
			for k := range testkit.Invariants(rs) {
				invs[k] = true
			}
		}
		var mu sync.Mutex
		parallel(in.seeds, func(seed int) {
			_, rs := runUnit(t, e, testkit.Unit(uint64(seed)+1), p, 2)
			mu.Lock()
			defer mu.Unlock()
			for f, r := range rs {
				if len(r.Discrepancies) > 0 {
					gen[f]++
				}
			}
		})
		fmt.Fprintf(&b, "%-34s %-21s", in.name, in.source)
		for _, f := range fams {
			mark := ""
			if slices.Contains(in.predict, f) {
				mark = "*"
				if count[f] == 0 {
					t.Errorf("%s: predicted family %s reports nothing (invariants %v)", in.name, f, sortedKeys(invs))
				}
			}
			if slices.Contains(in.deny, f) {
				mark = "!"
				if count[f] > 0 {
					t.Errorf("%s: family %s must not report (invariants %v)", in.name, f, sortedKeys(invs))
				}
			}
			cell := fmt.Sprintf("%d%s", count[f], mark)
			if in.seeds > 0 {
				cell = fmt.Sprintf("%d%s/%d", count[f], mark, gen[f])
			}
			fmt.Fprintf(&b, " %8s", cell)
		}
		fmt.Fprintf(&b, "  %s\n", strings.Join(sortedKeys(invs), " "))
	}
	if raceEnabled {
		return
	}
	golden(t, "testdata/detection_matrix.txt", b.String())
}

// TestMiniEvalMatchesReference: the double that carries the mutants is the
// reference when no mutant is on, so a detection is due to the mutant alone.
func TestMiniEvalMatchesReference(t *testing.T) {
	n, bad := 0, 0
	for seed := uint64(1); seed <= 600; seed++ {
		u := testkit.Unit(seed)
		if !u.AdmittedStratified {
			continue
		}
		c, d, err := testkit.CompareMini(u)
		if err != nil {
			t.Fatal(err)
		}
		n, bad = n+c, bad+d
	}
	if bad > 0 || n < 3000 {
		t.Fatalf("%d disagreements in %d comparisons", bad, n)
	}
	t.Logf("0 disagreements in %d comparisons", n)
}

// TestRegisteredInvariants: every invariant of discrepancy.schema.json that
// this package implements is reported by some injection.
func TestRegisteredInvariants(t *testing.T) {
	if raceEnabled {
		t.Skip("covered by the normal run")
	}
	got := map[string]bool{}
	for _, in := range injections() {
		for _, u := range in.units(t) {
			_, rs := runUnit(t, &testkit.Engine{Fault: in.fault}, u, testkit.Profile(), 2)
			for k := range testkit.Invariants(rs) {
				got[k] = true
			}
		}
	}
	want := []string{"O1.ref_equal", "O1.ref_enum_lattice", "O2.config_equal", "O2.repeat_stable",
		"O3.list_objects_vs_check", "O3.list_subjects_vs_check", "O3.batch_vs_check", "O3.expand_vs_list_subjects", "O3.stream_vs_unary", "O3.page_vs_unary",
		"O4.preserve_extract_relation", "O4.preserve_inline_relation", "O4.preserve_duplicate_branch", "O4.preserve_commute", "O4.preserve_alpha_rename",
		"O4.preserve_reassociate", "O4.preserve_split_type_restriction", "O4.preserve_dead_definition", "O4.monotone_up", "O4.monotone_down", "O4.limit_grow",
		"O5.read_your_writes", "O5.revocation", "O5.snapshot_stable", "O6.panic", "O6.unbounded", "O6.limit_nondeterministic"}
	var missing []string
	for _, w := range want {
		if !got[w] {
			missing = append(missing, w)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("no injection triggers %v", missing)
	}
}
