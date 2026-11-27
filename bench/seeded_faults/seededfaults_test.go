package seededfaults

import (
	"bytes"
	stdctx "context"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/adapters/toy"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

var updateFlag = flag.Bool("update", false, "rewrite catalogue.json, triggers/ and the evidence files")

// --- rendering the definitions --------------------------------------------------

func build(d definition) (ir.Unit, error) {
	u := ir.Unit{
		UnitVersion: ir.UnitVersion, Module: d.module, Tuples: tuples(d.tuples...),
		Opseq: d.ops, Queries: d.queries, IRTier: ir.TierPortable,
		Provenance: ir.Provenance{
			Generator: "seeded_fault_probe", GeneratorRules: []string{d.ID},
			ShapeVector: shape(d), DerivedFromBug: true,
		},
	}
	if u.Opseq == nil {
		u.Opseq = []ir.Op{}
	}
	_, err := ir.Stratify(u.Module)
	u.AdmittedStratified = err == nil
	u.UnitID, err = ir.UnitID(u)
	return u, err
}

// shape fills the mandatory shape vector. It is bookkeeping only (the
// generator's coverage never sees these units).
func shape(d definition) ir.ShapeVector {
	s := ir.ShapeVector{Operators: map[string]int{}, Recursion: "none", Wildcard: "none", Condition: "none", Fanout: "f1"}
	var walk func(e ir.Expr) int
	walk = func(e ir.Expr) int {
		s.Operators[string(e.Op)]++
		depth := 0
		for _, a := range e.Args {
			depth = max(depth, walk(a))
		}
		if e.Op == ir.OpExclude {
			depth = max(walk(*e.Base), walk(*e.Subtract))
		}
		return depth + 1
	}
	for _, t := range d.module.Types {
		for _, r := range t.Relations {
			s.MaxDepth = max(s.MaxDepth, walk(r.Expr))
			for _, a := range r.Allowed {
				if a.Wildcard != nil {
					s.Wildcard = "plain"
				}
				if a.Condition != "" {
					s.Condition = "on_direct"
				}
				if a.Type == t.Name && a.Relation == r.Name {
					s.Recursion = "self_userset"
				}
			}
		}
	}
	class := map[string]string{"check": "point", "batch_check": "batch", "list_objects": "enumerate", "list_subjects": "enumerate"}
	for _, q := range d.queries {
		if c := class[q.Kind]; !slices.Contains(s.QueryClass, c) {
			s.QueryClass = append(s.QueryClass, c)
		}
	}
	return s
}

func render(t *testing.T, v any) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func checkFile(t *testing.T, path string, want []byte) {
	t.Helper()
	if *updateFlag {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is out of date; run: go test ./bench/seeded_faults -update", path)
	}
}

// TestGenerated keeps the committed JSON equal to the definitions.
func TestGenerated(t *testing.T) {
	c := Catalogue{Engine: "toy", ConfigKeyPrefix: "fault.", RunMode: "validation"}
	want := map[string]bool{}
	for i, d := range definitions() {
		d.Number = fmt.Sprintf("SF-%02d", i+1)
		u, err := build(d)
		if err != nil {
			t.Fatalf("%s: %v", d.ID, err)
		}
		checkFile(t, d.Trigger.Unit, render(t, u))
		want[filepath.Base(d.Trigger.Unit)] = true
		c.Faults = append(c.Faults, d.Fault)
		c.Faults[i].Number = d.Number
	}
	checkFile(t, "catalogue.json", render(t, c))
	found, err := filepath.Glob("triggers/*.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		if !want[filepath.Base(f)] {
			t.Errorf("stray trigger file %s", f)
		}
	}
}

// --- catalogue consistency -------------------------------------------------------

func load(t *testing.T) Catalogue {
	t.Helper()
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCatalogueMatchesEngine(t *testing.T) {
	c := load(t)
	if n := len(c.Faults); n < 25 || n > 30 {
		t.Errorf("%d faults, want 25 to 30", n)
	}
	var ids []toy.FaultID
	for _, f := range c.Faults {
		ids = append(ids, toy.FaultID(f.ID))
		if f.Mechanism == "" || f.ModelledOn == "" || len(f.ExpectedFamilies) == 0 {
			t.Errorf("%s: incomplete entry", f.ID)
		}
		if (f.ModelledOn == noAdvisory) != (f.Fidelity == "class") {
			t.Errorf("%s: modelled_on %q does not fit fidelity %q", f.ID, f.ModelledOn, f.Fidelity)
		}
		if !slices.Contains([]string{"direct", "variant", "analogue", "class"}, f.Fidelity) {
			t.Errorf("%s: fidelity %q", f.ID, f.Fidelity)
		}
		if f.Fidelity != "class" {
			// Every cited advisory was read in Stage 0.
			raw := f.ModelledOn
			if raw == "CVE-2024-31452" {
				raw = "GHSA-8cph-m685-6v6r"
			}
			if raw == "CVE-2026-33729" {
				raw = "GHSA-h6c8-cww8-35hf"
			}
			p := filepath.Join("..", "authzbugbench", "stage0", "_sources", "advisories", raw+".json")
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s: no Stage-0 advisory record for %s", f.ID, f.ModelledOn)
			}
		}
	}
	if !reflect.DeepEqual(ids, toy.Faults()) {
		t.Errorf("catalogue ids\n%v\nengine ids\n%v", ids, toy.Faults())
	}
}

// TestOneSitePerFault finds every use of a fault constant in the engine: there
// must be exactly one, in the catalogued function.
func TestOneSitePerFault(t *testing.T) {
	dir := filepath.Join("..", "..", "adapters", "toy")
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	constOf := map[string]string{} // constant name -> fault id
	sites := map[string][]string{} // constant name -> file:function
	fset := token.NewFileSet()
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, s := range d.Specs {
					v, ok := s.(*ast.ValueSpec)
					if !ok || len(v.Names) != 1 || len(v.Values) != 1 || !strings.HasPrefix(v.Names[0].Name, "Fault") {
						continue
					}
					if lit, ok := v.Values[0].(*ast.BasicLit); ok {
						if constOf[v.Names[0].Name], err = strconv.Unquote(lit.Value); err != nil {
							t.Fatal(err)
						}
					}
				}
			case *ast.FuncDecl:
				ast.Inspect(d, func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok && strings.HasPrefix(id.Name, "Fault") && id.Name != "FaultID" && id.Name != "Faults" {
						sites[id.Name] = append(sites[id.Name], "adapters/toy/"+filepath.Base(p)+":"+d.Name.Name)
					}
					return true
				})
			}
		}
	}
	got := map[string][]string{}
	for name, where := range sites {
		got[constOf[name]] = where
	}
	for _, f := range load(t).Faults {
		if !reflect.DeepEqual(got[f.ID], []string{f.Site}) {
			t.Errorf("%s: used at %v, catalogue says %s", f.ID, got[f.ID], f.Site)
		}
	}
}

// TestTriggersAreQuarantined: triggers are well-formed, bug-derived probes.
func TestTriggersAreQuarantined(t *testing.T) {
	for _, f := range load(t).Faults {
		u, err := f.TriggerUnit()
		if err != nil {
			t.Fatal(err)
		}
		if !u.Provenance.DerivedFromBug || u.Provenance.Generator != "seeded_fault_probe" {
			t.Errorf("%s: trigger is not marked as bug-derived", f.ID)
		}
		if vs := ir.TypecheckUnit(u); len(vs) > 0 {
			t.Errorf("%s: %v", f.ID, vs)
		}
		if id, err := ir.UnitID(u); err != nil || id != u.UnitID {
			t.Errorf("%s: unit id %s, want %s (%v)", f.ID, u.UnitID, id, err)
		}
	}
}

// --- running triggers -------------------------------------------------------------

// toMap converts a typed record into the contract's map form.
func toMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func toMaps(t *testing.T, ts []ir.Tuple) []contract.Tuple {
	var out []contract.Tuple
	for _, x := range ts {
		out = append(out, toMap(t, x))
	}
	return out
}

// summary is the comparable form of a decision: the verdict, the sorted item
// ids ("*" for a wildcard), or "error:<class>".
func summary(t *testing.T, d contract.Decision) string {
	t.Helper()
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var typed ir.Decision
	if err := json.Unmarshal(b, &typed); err != nil {
		t.Fatal(err)
	}
	switch {
	case typed.Error != nil:
		return "error:" + typed.Error.Class
	case typed.Verdict != nil:
		return *typed.Verdict
	}
	var ids []string
	for _, s := range typed.Enum.Items {
		if s.Wildcard {
			ids = append(ids, "*")
		} else {
			ids = append(ids, s.ID)
		}
	}
	return strings.Join(ids, ",")
}

// runUnit plays a unit on a fresh instance through the public adapter
// interface and returns the probe's answers, one per repeat of the query list.
func runUnit(t *testing.T, f Fault, cfg contract.Config, repeats int) []string {
	t.Helper()
	ctx := stdctx.Background()
	u, err := f.TriggerUnit()
	if err != nil {
		t.Fatal(err)
	}
	inst, err := toy.New().Start(ctx, "inproc", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close() }()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", f.ID, err)
		}
	}
	tokens := map[string]contract.Token{}
	ask := func(q ir.Query, item int) string {
		var cons contract.Consistency
		var tok contract.Token
		if q.Consistency != nil {
			cons, tok = toMap(t, q.Consistency), tokens[q.Consistency.TokenRef]
		}
		m := toMap(t, q)
		var page contract.Page
		if q.Streaming != nil {
			page.Streaming = *q.Streaming
		}
		var d contract.Decision
		var err error
		switch q.Kind {
		case "check":
			d, err = inst.Check(ctx, m, cons, tok)
		case "batch_check":
			var ds []contract.Decision
			ds, err = inst.BatchCheck(ctx, m, cons, tok)
			must(err)
			d = ds[item]
		case "list_objects":
			d, err = inst.ListObjects(ctx, m, page, cons, tok)
		case "list_subjects":
			d, err = inst.ListSubjects(ctx, m, page, cons, tok)
		default:
			t.Fatalf("unexpected query kind %s", q.Kind)
		}
		must(err)
		return summary(t, d)
	}
	_, err = inst.LoadModel(ctx, toMap(t, u.Module))
	must(err)
	if len(u.Tuples) > 0 {
		_, err = inst.Write(ctx, toMaps(t, u.Tuples))
		must(err)
	}
	for i, op := range u.Opseq {
		var tok contract.Token
		var err error
		switch op.Op {
		case "write":
			tok, err = inst.Write(ctx, toMaps(t, op.Tuples))
		case "delete":
			tok, err = inst.Delete(ctx, toMaps(t, op.Tuples))
		case "update_model":
			_, err = inst.LoadModel(ctx, toMap(t, *op.Module))
		case "query":
			ask(*op.Query, 0)
		default:
			t.Fatalf("unexpected op %s", op.Op)
		}
		must(err)
		tokens["op:"+strconv.Itoa(i)] = tok
	}
	var out []string
	for range repeats {
		for i, q := range u.Queries {
			got := ask(q, f.Trigger.ProbeItem)
			if i == f.Trigger.ProbeQuery {
				out = append(out, got)
			}
		}
	}
	return out
}

// TestTriggers: with the fault on, the probe shows the wrong answer; with it
// off, the right one, in every repeat and under every single-axis change.
func TestTriggers(t *testing.T) {
	c := load(t)
	for _, f := range c.Faults {
		t.Run(f.ID, func(t *testing.T) {
			if f.Trigger.FaultOff == f.Trigger.FaultOn {
				t.Fatal("the trigger does not distinguish the fault")
			}
			if got := runUnit(t, f, c.Config(f, true), 1)[0]; got != f.Trigger.FaultOn {
				t.Errorf("fault on: got %q, want %q", got, f.Trigger.FaultOn)
			}
			for _, cfg := range flips(t, c.Config(f, false)) {
				for rep, got := range runUnit(t, f, cfg, 3) {
					// The higher resolve_limit answers the depth triggers:
					// the subject is blocked.
					resolved := strings.HasPrefix(f.Trigger.FaultOff, "error:") && cfg["resolve_limit"] == 100.0 &&
						(got == "DENY" || got == "")
					if got != f.Trigger.FaultOff && !resolved {
						t.Errorf("fault off, config %v, repeat %d: got %q, want %q", cfg, rep+1, got, f.Trigger.FaultOff)
					}
				}
			}
		})
	}
}

// flips returns cfg and every configuration that differs from it in one axis.
func flips(t *testing.T, cfg contract.Config) []contract.Config {
	t.Helper()
	out := []contract.Config{cfg}
	for _, x := range toy.New().ConfigAxes() {
		for _, v := range x.Values {
			next := contract.Config{}
			for k, w := range cfg {
				next[k] = w
			}
			next[x.ID] = v
			out = append(out, next)
		}
	}
	return out
}

// triggerEvidence is one row of evidence/trigger_matrix.json.
type triggerEvidence struct {
	Number   string `json:"number"`
	ID       string `json:"id"`
	FaultOff string `json:"fault_off"`
	FaultOn  string `json:"fault_on"`
	// AxesSensitive lists the axes along which the faulty engine's answer to
	// the probe changes (answer against answer; errors are not counted).
	AxesSensitive []string `json:"axes_sensitive"`
	// RepeatUnstable: three repeats under the trigger config disagree.
	RepeatUnstable   bool     `json:"repeat_unstable"`
	ExpectedFamilies []string `json:"expected_families"`
}

// TestTriggerEvidence records, for every trigger, along which axes the faulty
// engine is inconsistent, and checks that an O2 prediction has at least that
// basis. It is not the seeded-fault validation run: no oracle is involved.
func TestTriggerEvidence(t *testing.T) {
	c := load(t)
	var rows []triggerEvidence
	for _, f := range c.Faults {
		row := triggerEvidence{Number: f.Number, ID: f.ID, AxesSensitive: []string{}, ExpectedFamilies: f.ExpectedFamilies}
		row.FaultOff = runUnit(t, f, c.Config(f, false), 1)[0]
		base := runUnit(t, f, c.Config(f, true), 3)
		row.FaultOn = base[0]
		for _, a := range base {
			row.RepeatUnstable = row.RepeatUnstable || a != base[0]
		}
		for _, x := range toy.New().ConfigAxes() {
			for _, v := range x.Values {
				cfg := contract.Config(c.Config(f, true))
				cfg[x.ID] = v
				got := runUnit(t, f, cfg, 1)[0]
				if got != base[0] && !strings.HasPrefix(got, "error:") && !slices.Contains(row.AxesSensitive, x.ID) {
					row.AxesSensitive = append(row.AxesSensitive, x.ID)
				}
			}
		}
		o2Basis := row.RepeatUnstable || len(row.AxesSensitive) > 0
		if o2 := slices.Contains(f.ExpectedFamilies, "O2"); o2 != o2Basis {
			t.Errorf("%s: O2 predicted=%v, but axes %v, repeat unstable=%v", f.ID, o2, row.AxesSensitive, row.RepeatUnstable)
		}
		rows = append(rows, row)
	}
	checkFile(t, filepath.Join("evidence", "trigger_matrix.json"), render(t, map[string]any{
		"run_mode": "validation", "derived_from_bug": true, "faults": len(rows), "rows": rows,
	}))
}
