package o1_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/testkit"
	"github.com/VivaanHooda/zanzilancer/core/oracles/o1"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

type wfRef struct{}

func (wfRef) EvaluateWF(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.WFDecision, error) {
	return semantics.EvaluateWF(m, g, q)
}

func promising() ir.Profile {
	p := testkit.Profile()
	p.Features["negative_cycle"] = ir.Support{Level: "supported", Note: "fail_closed", Evidence: []string{"https://example.org/doc"}}
	return p
}

var (
	jon  = ir.Subject{Type: "user", ID: "jon"}
	doc1 = ir.ObjectRef{Type: "document", ID: "1"}
	doc2 = ir.ObjectRef{Type: "document", ID: "2"}
)

func tuple(o ir.ObjectRef, rel string, s ir.Subject) ir.Tuple {
	return ir.Tuple{Object: o, Relation: rel, Subject: s}
}

var (
	self   = ir.Subject{Type: "document", ID: "1", Relation: "viewer"}
	viewer = tuple(doc1, "viewer", jon)
	loop   = tuple(doc1, "restricted", self)
)

// example is D23's unit: viewer = [user] but not restricted. Its trigger is
// CVE-2024-31452's, so it is marked as derived from a bug.
func example(t testing.TB, tuples []ir.Tuple, qs ...ir.Query) ir.Unit {
	t.Helper()
	this := ir.Expr{Op: ir.OpThis}
	u := ir.Unit{Module: ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}},
		{Name: "document", Relations: []ir.RelDef{
			{Name: "viewer", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpExclude, Base: &this, Subtract: &ir.Expr{Op: ir.OpComputed, Relation: "restricted"}}},
			{Name: "restricted", Allowed: []ir.SubjRef{{Type: "user"}, {Type: "document", Relation: "viewer"}}, Expr: this},
		}}}}, Tuples: tuples, Queries: qs}
	u.Provenance.DerivedFromBug = true
	u, ok := testkit.Finish(u)
	if !ok || u.AdmittedStratified {
		t.Fatalf("bad unit: %v", ir.TypecheckUnit(u))
	}
	return u
}

func checkQ(s ir.Subject, rel string, o ir.ObjectRef) ir.Query {
	return ir.Query{Kind: "check", Subject: &s, Relation: rel, Object: &o}
}

func point(v string) ir.Decision {
	return ir.Decision{API: "check", Verdict: &v, RawSHA256: strings.Repeat("0", 64)}
}

func failed(class string) ir.Decision {
	return ir.Decision{API: "check", Error: &ir.DecisionError{Class: class}, RawSHA256: strings.Repeat("0", 64)}
}

func list(ids ...string) ir.Decision {
	items := []ir.Subject{}
	for _, i := range ids {
		items = append(items, ir.Subject{Type: "document", ID: i})
	}
	return ir.Decision{API: "list_objects", Enum: &ir.Enum{Items: items, Partiality: "complete", Pages: 1}, RawSHA256: strings.Repeat("0", 64)}
}

// answers is an Input in which the engine gives ds, one per query of u.
func answers(u ir.Unit, p ir.Profile, ds ...ir.Decision) oracles.Input {
	cfg := contract.Config{"plan": "a"}
	id := testkit.ConfigID(cfg)
	in := oracles.Input{Ctx: oracles.Context{Manifest: testkit.Manifest("validation"), Profile: p}, Unit: u,
		Configs: map[string]contract.Config{id: cfg}, RefWF: wfRef{}}
	for i, d := range ds {
		in.Obs = append(in.Obs, ir.Observation{ObsID: fmt.Sprintf("o_%016x", i), CampaignID: testkit.Campaign, UnitID: u.UnitID,
			EngineBuildID: "toy@test", ConfigID: id, QueryIndex: i, RepeatIndex: 1, Decision: d})
	}
	return in
}

func evaluate(t testing.TB, in oracles.Input) (oracles.Result, map[string]int) {
	t.Helper()
	r, err := o1.New().Evaluate(in)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int{}
	for _, x := range r.Measurements {
		m[x.Kind] += x.Count
	}
	return r, m
}

// TestExampleNeedsThePromise: an engine that answers ALLOW on the example is
// a discrepancy under a promising profile, else only measured.
func TestExampleNeedsThePromise(t *testing.T) {
	lo := ir.Query{Kind: "list_objects", Subject: &jon, Relation: "viewer", ObjectType: "document"}
	u := example(t, []ir.Tuple{viewer, loop}, checkQ(jon, "viewer", doc1),
		ir.Query{Kind: "batch_check", Items: []ir.Query{checkQ(jon, "viewer", doc1)}}, lo)
	e := &testkit.Engine{Fault: testkit.Fault{Mutant: testkit.SubtractOverCycleEmpty}} // reads the cycle as "not restricted"
	run := func(p ir.Profile) (oracles.Result, map[string]int) {
		in, err := testkit.Run(e, u, p, []oracles.Family{o1.New()}, testkit.Configs(), 2)
		if err != nil {
			t.Fatal(err)
		}
		in.RefWF = wfRef{}
		return evaluate(t, in)
	}
	const n = 5 * 2 // configs × repeats
	r, m := run(promising())
	apis := map[string]bool{}
	for _, d := range r.Discrepancies {
		apis[d.Signature.API] = true
		direction, class := "false_allow", "F1"
		if d.Signature.API == "list_objects" {
			direction, class = "over_report", "F3"
		}
		if d.InvariantID != "O1.undefined_fail_closed" || d.Family != "O1" || d.Direction != direction || d.ReferenceVerdict != nil ||
			d.ResolvedBy != "O1" || d.FaultClass != class || d.Signature.Direction != direction || d.Signature.Invariant != d.InvariantID ||
			d.UnitID != u.UnitID || len(d.ObservationIDs) != n || d.DiscID != o1.DiscID(d) {
			t.Errorf("record %+v", d)
		}
	}
	if len(r.Discrepancies) != 3 || !apis["check"] || !apis["batch_check_item"] || !apis["list_objects"] {
		t.Errorf("%d discrepancies over %v", len(r.Discrepancies), apis)
	}
	if m["undefined_allow_promised_fail_closed"] != 3*n || m["undefined_allow"] != 0 {
		t.Errorf("measurements %v", m)
	}

	// Every weaker form of the promise is none.
	for name, s := range map[string]ir.Support{
		"level relaxed":     {Level: "relaxed", Note: "fail_closed", Evidence: []string{"https://example.org/doc"}},
		"level unsupported": {Level: "unsupported", Note: "fail_closed", Evidence: []string{"https://example.org/doc"}},
		"no note":           {Level: "supported", Evidence: []string{"https://example.org/doc"}},
		"other note":        {Level: "supported", Note: "fails closed", Evidence: []string{"https://example.org/doc"}},
		"no evidence":       {Level: "supported", Note: "fail_closed"},
		"no key":            {},
	} {
		p := testkit.Profile()
		if name != "no key" {
			p.Features["negative_cycle"] = s
		}
		r, m := run(p)
		if len(r.Discrepancies) != 0 || m["undefined_allow"] != 3*n {
			t.Errorf("%s: %d discrepancies, %v", name, len(r.Discrepancies), m)
		}
	}
}

// TestClasses: one answer at a time, under a promising profile.
func TestClasses(t *testing.T) {
	restricted := tuple(doc1, "restricted", jon)
	ann := tuple(doc2, "viewer", jon)
	check := checkQ(jon, "viewer", doc1)
	lo := ir.Query{Kind: "list_objects", Subject: &jon, Relation: "viewer", ObjectType: "document"}
	ls := ir.Query{Kind: "list_subjects", Object: &doc1, Relation: "viewer", SubjectType: "user"}
	reflexive := checkQ(self, "viewer", doc1)
	relaxed := promising()
	relaxed.Relaxations = append(relaxed.Relaxations, ir.Relaxation{ID: "reflexive_userset", API: "check", Weakening: "reflexive_allow"})
	limited := list("1")
	limited.Enum.Partiality = "limited"
	condItem := list("1")
	condItem.Enum.ItemVerdicts = []string{"COND"}
	for _, c := range []struct {
		name   string
		p      ir.Profile
		tuples []ir.Tuple
		q      ir.Query
		d      ir.Decision
		want   string // "invariant direction reference_verdict", "" = none
		kinds  string // measurements
	}{
		{"undefined, ALLOW", promising(), []ir.Tuple{viewer, loop}, check, point("ALLOW"), "O1.undefined_fail_closed false_allow -", "undefined_allow_promised_fail_closed=1"},
		{"undefined, DENY", promising(), []ir.Tuple{viewer, loop}, check, point("DENY"), "", "undefined_deny=1"},
		{"undefined, COND", promising(), []ir.Tuple{viewer, loop}, check, point("COND"), "", "undefined_cond=1"},
		{"undefined, limit error", promising(), []ir.Tuple{viewer, loop}, check, failed("resource_exhausted"), "", "error_vs_answer=1"},
		{"undefined, internal error", promising(), []ir.Tuple{viewer, loop}, check, failed("internal"), "", "error_vs_answer=1"},
		{"undefined, rejected", promising(), []ir.Tuple{viewer, loop}, check, failed("invalid_input"), "", "skipped_engine_rejected=1"},
		{"definite, right", promising(), []ir.Tuple{viewer, loop, restricted}, check, point("DENY"), "", "definite_equal=1"},
		{"definite, wrong", promising(), []ir.Tuple{viewer, loop, restricted}, check, point("ALLOW"), "", "definite_differs=1"},
		{"cycle-free, right", promising(), []ir.Tuple{viewer}, check, point("ALLOW"), "", "comparisons_cycle_free=1"},
		{"cycle-free, false deny", testkit.Profile(), []ir.Tuple{viewer}, check, point("DENY"), "O1.ref_equal false_deny ALLOW", "comparisons_cycle_free=1"},
		{"cycle-free, false allow", testkit.Profile(), []ir.Tuple{viewer, restricted}, check, point("ALLOW"), "O1.ref_equal false_allow DENY", "comparisons_cycle_free=1"},
		{"reflexive userset, strict", promising(), []ir.Tuple{viewer}, reflexive, point("ALLOW"), "O1.ref_equal false_allow DENY", "comparisons_cycle_free=1"},
		{"reflexive userset, relaxed", relaxed, []ir.Tuple{viewer}, reflexive, point("ALLOW"), "", "comparisons_cycle_free=1 relaxed_reflexive_userset=1"},
		{"list, all classes right", promising(), []ir.Tuple{viewer, loop, ann}, lo, list("2"), "", "comparisons_cycle_free=1 undefined_deny=1"},
		{"list, undefined item", promising(), []ir.Tuple{viewer, loop, ann}, lo, list("1", "2"), "O1.undefined_fail_closed over_report -", "comparisons_cycle_free=1 undefined_allow_promised_fail_closed=1"},
		{"list, undefined item listed as COND", promising(), []ir.Tuple{viewer, loop}, lo, condItem, "", "undefined_cond=1"},
		{"list, cycle-free item missing", promising(), []ir.Tuple{viewer, loop, ann}, lo, list(), "O1.ref_enum_lattice under_report ALLOW", "comparisons_cycle_free=1 undefined_deny=1"},
		{"list, invented item", promising(), []ir.Tuple{viewer}, lo, list("1", "9"), "O1.ref_enum_lattice over_report DENY", "comparisons_cycle_free=1"},
		{"list, limited", promising(), []ir.Tuple{viewer, loop, ann}, lo, limited, "O1.undefined_fail_closed over_report -", "undefined_allow_promised_fail_closed=1"},
		{"list, definite item", promising(), []ir.Tuple{viewer, loop, restricted}, lo, list("1"), "", "definite_differs=1"},
		{"list_subjects", promising(), []ir.Tuple{viewer}, ls, ir.Decision{API: "list_subjects", Enum: &ir.Enum{Items: []ir.Subject{}, Partiality: "complete", Pages: 1}}, "", "skipped_not_admitted=1"},
	} {
		in := answers(example(t, c.tuples, c.q), c.p, c.d)
		r, m := evaluate(t, in)
		got := ""
		for _, d := range r.Discrepancies {
			ref := "-"
			if d.ReferenceVerdict != nil {
				ref = *d.ReferenceVerdict
			}
			got = strings.TrimSpace(got + " " + d.InvariantID + " " + d.Direction + " " + ref)
			if d.ResolvedBy != "O1" || d.DiscID != o1.DiscID(d) {
				t.Errorf("%s: record %+v", c.name, d)
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		var kinds []string
		for k, n := range m {
			kinds = append(kinds, fmt.Sprintf("%s=%d", k, n))
		}
		sort.Strings(kinds)
		if k := strings.Join(kinds, " "); k != c.kinds {
			t.Errorf("%s: measured %q, want %q", c.name, k, c.kinds)
		}
		// Without the well-founded reference O1 does what it did before.
		in.RefWF = nil
		if r, m := evaluate(t, in); len(r.Discrepancies) != 0 || m["skipped_not_admitted"] != boolInt(c.d.Error == nil) {
			t.Errorf("%s: without RefWF: %d discrepancies, %v", c.name, len(r.Discrepancies), m)
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// TestConditionsAreSkipped: a conditioned tuple that matters.
func TestConditionsAreSkipped(t *testing.T) {
	u := example(t, []ir.Tuple{viewer}, checkQ(jon, "viewer", doc1), ir.Query{Kind: "list_objects", Subject: &jon, Relation: "viewer", ObjectType: "document"})
	u.Module.Conditions = []ir.CondDef{{Name: "c", Params: []ir.CondParam{{Name: "x", Type: "bool"}}, Body: ir.BoolExpr{Param: "x"}}}
	u.Module.Types[1].Relations[0].Allowed = []ir.SubjRef{{Type: "user"}, {Type: "user", Condition: "c"}}
	u.Tuples = []ir.Tuple{viewer}
	u.Tuples[0].Condition = &ir.TupleCondition{Name: "c"}
	u, ok := testkit.Finish(u)
	if !ok {
		t.Fatal(ir.TypecheckUnit(u))
	}
	r, m := evaluate(t, answers(u, promising(), point("ALLOW"), list("1")))
	if len(r.Discrepancies) != 0 || m["skipped_wf_unsupported"] != 2 || len(m) != 1 {
		t.Errorf("%d discrepancies, %v", len(r.Discrepancies), m)
	}
}

const soundnessUnits = 5200 // the units of core/oracles TestSoundnessPerfectEngine

// TestSoundnessWithWellFoundedReference repeats O1's part of the oracle
// soundness run with RefWF set, under a promising profile. Stratified units
// must give the same result with and without it. The full run takes minutes
// and runs on request (ZL_FULL); its numbers are the committed file.
func TestSoundnessWithWellFoundedReference(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(400))
	n := 40
	if testing.Short() || raceEnabled {
		n = 15
	}
	if os.Getenv("ZL_FULL") != "" {
		n = soundnessUnits
	}
	relaxed := promising()
	relaxed.Relaxations = testkit.RelaxedProfile().Relaxations
	var out strings.Builder
	for _, c := range []struct {
		name  string
		p     ir.Profile
		style testkit.Style
	}{
		{"perfect engine, no relaxations", promising(), testkit.Style{}},
		{"deviating engine, all relaxations declared", relaxed, testkit.Style{CondIsError: true, Reflexive: true, HideExclusions: true, CycleErrors: true}},
		{"engine that never lists wildcards, all relaxations declared", relaxed, testkit.Style{HideWildcard: true}},
	} {
		var mu sync.Mutex
		units, skipped, discs := 0, 0, 0
		with := map[string]int{}
		parallel(n, func(i int) {
			u := testkit.Unit(uint64(i) + 1)
			in, err := testkit.Run(&testkit.Engine{Style: c.style}, u, c.p, oracles.Registry(), testkit.Configs(), 2)
			if err != nil {
				t.Error(err)
				return
			}
			before, b := evaluate(t, in)
			in.RefWF = wfRef{}
			after, a := evaluate(t, in)
			mu.Lock()
			defer mu.Unlock()
			discs += len(after.Discrepancies)
			for _, d := range after.Discrepancies {
				t.Errorf("seed %d: %s", u.Seed, testkit.Describe(d))
			}
			if u.AdmittedStratified {
				if mustJSON(before) != mustJSON(after) {
					t.Errorf("seed %d: a stratified unit is judged differently", u.Seed)
				}
				return
			}
			units++
			skipped += b["skipped_not_admitted"]
			for k, v := range a {
				if k != "harness_observations" && v != b[k] {
					with[k] += v - b[k]
				}
			}
			if _, ok := a["skipped_not_admitted"]; !ok {
				with["skipped_not_admitted"] -= b["skipped_not_admitted"]
			}
		})
		fmt.Fprintf(&out, "%s\nunits %d, of them non-stratified %d, discrepancies %d\n", c.name, n, units, discs)
		fmt.Fprintf(&out, "  O1 skipped_not_admitted without RefWF  %d\nchange on non-stratified units with RefWF\n", skipped)
		for _, k := range slices.Sorted(maps.Keys(with)) {
			fmt.Fprintf(&out, "  %-38s %+d\n", k, with[k])
		}
		out.WriteString("\n")
		if n == soundnessUnits && with["comparisons_cycle_free"] == 0 {
			t.Error("no new comparison")
		}
	}
	t.Log("\n" + out.String())
	if n != soundnessUnits {
		return
	}
	const path = "testdata/wf_soundness.txt"
	if os.Getenv("ZL_WRITE_EVIDENCE") != "" {
		if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if want, err := os.ReadFile(path); err != nil || string(want) != out.String() {
		t.Errorf("%s is stale (%v)", path, err)
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func parallel(n int, f func(i int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.NumCPU() {
		wg.Go(func() {
			for i := range next {
				f(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}
