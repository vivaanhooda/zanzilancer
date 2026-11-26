package toy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// No-fault soundness: with every fault off, the toy engine agrees with the
// reference (core/semantics) under every configuration.
//
// The reference does not evaluate conditions (condition support is not built yet): a conditioned tuple is
// COND. So the test first resolves conditions itself, with the hand-written
// testNu: a satisfied tuple loses its condition, an unsatisfied one is dropped,
// and an undecided one stays conditioned. The reference answers on the result.

const agreementUnits = 2500

var evidencePath = filepath.Join("..", "..", "bench", "seeded_faults", "evidence", "no_fault_agreement.json")

// allConfigs is the full cross product of the profile's axes.
func allConfigs() []engineConfig {
	var out []engineConfig
	for _, cache := range []bool{false, true} {
		for _, strategy := range []string{strategyAuto, strategyA, strategyB} {
			for _, dedupe := range []bool{false, true} {
				for _, page := range []int{1, 2, 100} {
					for _, streaming := range []bool{false, true} {
						for _, limit := range []int{25, 100} {
							out = append(out, engineConfig{cache, strategy, dedupe, page, streaming, limit})
						}
					}
				}
			}
		}
	}
	return out
}

// testNu evaluates tinyConditions without the engine's condition code.
func testNu(t ir.Tuple, request ir.Context) string {
	if t.Condition == nil {
		return "ALLOW"
	}
	get := func(name string, out any) bool {
		v, ok := t.Condition.Context[name]
		if !ok {
			v, ok = request[name]
		}
		return ok && json.Unmarshal(v, out) == nil
	}
	holds := false
	switch t.Condition.Name {
	case "c_min":
		var x int
		if !get("x", &x) {
			return "COND"
		}
		holds = x >= 3
	case "c_in":
		var s string
		var l []string
		if !get("s", &s) || !get("l", &l) {
			return "COND"
		}
		holds = slices.Contains(l, s)
	}
	if holds {
		return "ALLOW"
	}
	return "DENY"
}

// reduceModule adds an unconditioned twin for every conditioned type
// restriction, and a "pad" type whose tuples keep the subjects of dropped
// tuples in the reference's candidate set for list_subjects.
func reduceModule(m ir.Module) ir.Module {
	out := m
	out.Types = nil
	pad := ir.RelDef{Name: "pad", Expr: ir.Expr{Op: ir.OpThis}}
	for _, t := range m.Types {
		nt := ir.TypeDef{Name: t.Name, Relations: []ir.RelDef{}}
		pad.Allowed = append(pad.Allowed, ir.SubjRef{Type: t.Name})
		for _, r := range t.Relations {
			allowed := []ir.SubjRef{}
			seen := map[string]bool{}
			for _, a := range r.Allowed {
				twin := a
				twin.Condition = ""
				for _, x := range []ir.SubjRef{a, twin} {
					if k := string(raw(x)); !seen[k] {
						seen[k] = true
						allowed = append(allowed, x)
					}
				}
			}
			r.Allowed = allowed
			nt.Relations = append(nt.Relations, r)
		}
		out.Types = append(out.Types, nt)
	}
	out.Types = append(out.Types, ir.TypeDef{Name: "zz_pad", Relations: []ir.RelDef{pad}})
	return out
}

func reduceTuples(ts []ir.Tuple, ctx ir.Context) []ir.Tuple {
	var out []ir.Tuple
	for _, t := range ts {
		switch testNu(t, ctx) {
		case "ALLOW":
			t.Condition = nil
			out = append(out, t)
		case "COND":
			out = append(out, t)
		default:
			if !t.Subject.Wildcard && t.Subject.Relation == "" {
				out = append(out, ir.Tuple{Object: ir.ObjectRef{Type: "zz_pad", ID: "p"}, Relation: "pad", Subject: t.Subject})
			}
		}
	}
	return out
}

// reference answers q on g with conditions resolved by testNu.
func reference(t *testing.T, u tinyUnit, g []ir.Tuple, q ir.Query) []ir.Decision {
	t.Helper()
	ask := func(q ir.Query) ir.Decision {
		m, tuples, extra := u.module, g, q.ContextualTuples
		if q.Kind != "expand" { // expand lists stored tuples whatever their condition
			m = reduceModule(m)
			tuples, extra = reduceTuples(g, q.Context), reduceTuples(extra, q.Context)
		}
		q.ContextualTuples = extra
		d, _, err := semantics.Evaluate(m, tuples, q)
		if err != nil {
			t.Fatalf("reference refused a generated query: %v", err)
		}
		return d.Decision
	}
	if q.Kind != "batch_check" {
		return []ir.Decision{ask(q)}
	}
	var out []ir.Decision
	for _, it := range q.Items {
		merged := ir.Context{}
		for _, c := range []ir.Context{q.Context, it.Context} {
			for k, v := range c {
				merged[k] = v
			}
		}
		it.Context = merged
		it.ContextualTuples = slices.Concat(q.ContextualTuples, it.ContextualTuples)
		out = append(out, ask(it))
	}
	return out
}

// answer runs q on the engine at a revision.
func answer(e *engine, q ir.Query, rev int64) []ir.Decision {
	o := e.options(q, struct {
		Limit     int
		PageSize  int
		Streaming bool
	}{})
	switch q.Kind {
	case "check":
		return []ir.Decision{e.check(q, rev, "check", false)}
	case "batch_check":
		return e.batchCheck(q, rev)
	case "list_objects":
		return []ir.Decision{e.listObjects(q, rev, o)}
	case "list_subjects":
		return []ir.Decision{e.listSubjects(q, rev, o)}
	}
	return []ir.Decision{e.expand(q, rev)}
}

// render is the comparable part of a decision: everything but the page count,
// the duplicate count and the hashes.
func render(ds []ir.Decision) string {
	var b strings.Builder
	for _, d := range ds {
		switch {
		case d.Error != nil:
			fmt.Fprintf(&b, "error %s; ", d.Error.Class)
		case d.Verdict != nil:
			fmt.Fprintf(&b, "%s; ", *d.Verdict)
		case d.Enum != nil:
			fmt.Fprintf(&b, "%s %s %s", d.Enum.Partiality, raw(d.Enum.Items), raw(d.Enum.Excluded))
			verdicts := d.Enum.ItemVerdicts
			if verdicts == nil {
				// The reference omits item_verdicts when every item is ALLOW.
				verdicts = slices.Repeat([]string{"ALLOW"}, len(d.Enum.Items))
			}
			fmt.Fprintf(&b, " %v; ", verdicts)
		default:
			fmt.Fprintf(&b, "%s; ", raw(d.ExpandTree))
		}
	}
	return b.String()
}

func startTiny(t *testing.T, u tinyUnit, cfg engineConfig) (e *engine, firstRev int64) {
	t.Helper()
	e = newEngine(cfg, nil)
	if _, err := e.loadModel(u.module); err != nil {
		t.Fatal(err)
	}
	for _, ts := range [][]ir.Tuple{u.first, u.second, u.junk} {
		if err := e.checkWritable(ts); err != nil {
			t.Fatal(err)
		}
	}
	firstRev = e.store.write(u.first, e.clock.now)
	e.store.write(u.junk, e.clock.now)
	e.store.write(u.second, e.clock.now)
	e.store.remove(u.junk, e.clock.now)
	return e, firstRev
}

// agreementEvidence is the committed summary.
type agreementEvidence struct {
	RunMode               string         `json:"run_mode"`
	Units                 int            `json:"units_admitted"`
	NotStratified         int            `json:"units_not_stratified"`
	Seeds                 [2]uint64      `json:"seed_range"`
	Extended              int            `json:"units_extended_tier"`
	Conditioned           int            `json:"units_with_conditions"`
	Configs               int            `json:"configs"`
	RepeatsPerQuery       int            `json:"repeats_per_query"`
	ConfigsPerUnit        int            `json:"configs_per_unit"`
	Queries               map[string]int `json:"queries_by_kind"`
	ReferenceVerdicts     map[string]int `json:"reference_point_verdicts"`
	Comparisons           int            `json:"comparisons"`
	Disagreements         int            `json:"disagreements"`
	NotStratifiedCompared int            `json:"not_stratified_cross_config_comparisons"`
	NotStratifiedDiffer   int            `json:"not_stratified_cross_config_differences"`
	NotStratifiedErrors   int            `json:"not_stratified_negation_cycle_answers"`
}

// TestNoFaultAgreement covers all configurations over the run; ZL_TOY_FULL=1
// runs every unit under every configuration and rewrites the evidence file.
func TestNoFaultAgreement(t *testing.T) {
	configs := allConfigs()
	full := os.Getenv("ZL_TOY_FULL") == "1"
	perUnit := 6
	repeats, units := 3, agreementUnits
	switch {
	case full:
		perUnit = len(configs)
	case raceEnabled:
		perUnit, repeats, units = 1, 2, 300
	}
	ev := agreementEvidence{
		RunMode: "dev", Configs: len(configs), RepeatsPerQuery: repeats, ConfigsPerUnit: perUnit,
		Queries: map[string]int{}, ReferenceVerdicts: map[string]int{},
	}
	offset := 0
	for seed := uint64(1); ev.Units < units; seed++ {
		ev.Seeds = [2]uint64{1, seed}
		u := generateTiny(seed)
		vs, feats := ir.Typecheck(u.module, ir.Extended)
		if len(vs) > 0 {
			t.Fatalf("seed %d: generator produced an ill-formed module: %v", seed, vs)
		}
		_, err := ir.Stratify(u.module)
		admitted := err == nil
		if err != nil && !errors.Is(err, ir.ErrNotStratified) {
			t.Fatal(err)
		}
		graphs := map[bool][]ir.Tuple{true: u.first, false: slices.Concat(u.first, u.second)}
		want := make([]string, len(u.queries))
		if admitted {
			ev.Units++
			if len(feats) > 0 {
				ev.Extended++
			}
			if len(u.module.Conditions) > 0 {
				ev.Conditioned++
			}
			for i, q := range u.queries {
				ds := reference(t, u, graphs[q.atFirst], q.Query)
				want[i] = render(ds)
				ev.Queries[q.Kind]++
				for _, d := range ds {
					if d.Verdict != nil {
						ev.ReferenceVerdicts[*d.Verdict]++
					}
				}
			}
		} else {
			ev.NotStratified++
		}
		for range perUnit {
			cfg := configs[offset%len(configs)]
			// 7 is coprime to the number of configurations, so a partial run
			// still visits all of them.
			offset += 7
			e, firstRev := startTiny(t, u, cfg)
			for rep := range repeats {
				for i, q := range u.queries {
					rev := e.store.head
					if q.atFirst {
						rev = firstRev
					}
					got := render(answer(e, q.Query, rev))
					if !admitted {
						// No reference: all configurations must agree.
						ev.NotStratifiedCompared++
						if strings.Contains(got, "unsupported_feature") {
							ev.NotStratifiedErrors++
						}
						if want[i] == "" {
							want[i] = got
						}
					} else {
						ev.Comparisons++
					}
					if got == want[i] {
						continue
					}
					if admitted {
						ev.Disagreements++
					} else {
						ev.NotStratifiedDiffer++
					}
					t.Errorf("seed %d config %+v repeat %d query %s atFirst=%v\n got %s\nwant %s\n%s",
						seed, cfg, rep, raw(q.Query), q.atFirst, got, want[i], u)
					if ev.Disagreements+ev.NotStratifiedDiffer > 3 {
						t.FailNow()
					}
				}
			}
		}
	}
	if offset/7 < len(configs) {
		t.Fatalf("coverage too low: %+v", ev)
	}
	t.Logf("%s", raw(ev))
	if full && !t.Failed() {
		writeEvidence(t, evidencePath, ev)
	}
}

func writeEvidence(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
