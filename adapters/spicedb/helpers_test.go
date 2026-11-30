package spicedb

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

const repoRoot = "../.."

var full = contract.Consistency{"mode": "fully_consistent"}

func testCtx(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func mustMap(t testing.TB, v any) map[string]any {
	t.Helper()
	m, err := toMap(v)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func tupleMaps(t testing.TB, ts []ir.Tuple) []contract.Tuple {
	t.Helper()
	out := make([]contract.Tuple, len(ts))
	for i := range ts {
		out[i] = mustMap(t, ts[i])
	}
	return out
}

func start(t testing.TB, cfg contract.Config) contract.Instance {
	t.Helper()
	inst, err := New().Start(testCtx(t), ModeInproc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := inst.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return inst
}

func load(t testing.TB, inst contract.Instance, m ir.Module, ts []ir.Tuple) contract.Token {
	t.Helper()
	ctx := testCtx(t)
	if _, err := inst.LoadModel(ctx, mustMap(t, m)); err != nil {
		t.Fatal(err)
	}
	if len(ts) == 0 {
		return ""
	}
	tok, err := inst.Touch(ctx, tupleMaps(t, ts))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// run issues one query; a batch_check yields one decision per item.
func run(ctx context.Context, inst contract.Instance, q ir.Query, c contract.Consistency) ([]ir.Decision, error) {
	qm, err := toMap(q)
	if err != nil {
		return nil, err
	}
	var ds []contract.Decision
	one := func(d contract.Decision, e error) { ds, err = []contract.Decision{d}, e }
	switch q.Kind {
	case "check":
		one(inst.Check(ctx, qm, c, ""))
	case "batch_check":
		ds, err = inst.BatchCheck(ctx, qm, c, "")
	case "list_objects":
		one(inst.ListObjects(ctx, qm, contract.Page{}, c, ""))
	case "list_subjects":
		one(inst.ListSubjects(ctx, qm, contract.Page{}, c, ""))
	case "expand":
		one(inst.Expand(ctx, qm, c, ""))
	}
	if err != nil {
		return nil, err
	}
	out := make([]ir.Decision, len(ds))
	for i, d := range ds {
		if err := fromMap(d, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func mustRun(t testing.TB, inst contract.Instance, q ir.Query) []ir.Decision {
	t.Helper()
	ds, err := run(testCtx(t), inst, q, full)
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// key renders a decision in the notation of the settings-study result files.
func key(q ir.Query, ds []ir.Decision) string {
	var parts []string
	for _, d := range ds {
		parts = append(parts, key1(d))
	}
	if q.Kind == "batch_check" {
		return "[" + strings.Join(parts, ",") + "]"
	}
	return parts[0]
}

func key1(d ir.Decision) string {
	switch {
	case d.Error != nil:
		code, _, _ := strings.Cut(d.Error.EngineCode, ":")
		return "ERROR(" + code + ")"
	case d.Verdict != nil:
		return *d.Verdict
	case d.Enum != nil:
		xs := []string{}
		for i, s := range d.Enum.Items {
			x := ir.SubjectString(s)
			if d.Enum.ItemVerdicts != nil && d.Enum.ItemVerdicts[i] == "COND" {
				x += "(COND)"
			}
			xs = append(xs, x)
		}
		slices.Sort(xs)
		return "{" + strings.Join(xs, ",") + "}"
	}
	return "TREE"
}

func readUnit(t testing.TB, path string) ir.Unit {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var u ir.Unit
	if err := ir.UnmarshalStrict(b, &u); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return u
}

func readJSON(t testing.TB, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

// evidence writes a generated file when ZL_EVIDENCE=1 (`go test` alone never
// touches the tree).
func evidence(t testing.TB, name string, b []byte) {
	t.Helper()
	if os.Getenv("ZL_EVIDENCE") == "" {
		return
	}
	if err := os.MkdirAll("testdata/evidence", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("testdata/evidence", name), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func yes() *bool { b := true; return &b }

func obj(typ, id string) *ir.ObjectRef { return &ir.ObjectRef{Type: typ, ID: id} }
func subj(typ, id string) *ir.Subject  { return &ir.Subject{Type: typ, ID: id} }
func this() ir.Expr                    { return ir.Expr{Op: ir.OpThis} }
func computed(r string) ir.Expr        { return ir.Expr{Op: ir.OpComputed, Relation: r} }
func arrow(ts, r string) ir.Expr       { return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: r} }
func union(xs ...ir.Expr) ir.Expr      { return ir.Expr{Op: ir.OpUnion, Args: xs} }
func exclude(base, sub ir.Expr) ir.Expr {
	return ir.Expr{Op: ir.OpExclude, Base: &base, Subtract: &sub}
}
func tup(o *ir.ObjectRef, r string, s ir.Subject) ir.Tuple {
	return ir.Tuple{Object: *o, Relation: r, Subject: s}
}

// wildcardModule: doc#viewer = (user | user:*) - banned, a split relation.
func wildcardModule() ir.Module {
	return ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{
		{Name: "user", Relations: []ir.RelDef{}},
		{Name: "doc", Relations: []ir.RelDef{
			{Name: "banned", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: this()},
			{Name: "viewer", Allowed: []ir.SubjRef{{Type: "user"}, {Type: "user", Wildcard: yes()}}, Expr: exclude(this(), computed("banned"))},
		}},
	}}
}

var wildcardTuples = []ir.Tuple{
	tup(obj("doc", "d1"), "viewer", ir.Subject{Type: "user", Wildcard: true}),
	tup(obj("doc", "d1"), "banned", ir.Subject{Type: "user", ID: "eve"}),
	tup(obj("doc", "d1"), "banned", ir.Subject{Type: "user", ID: "mallory"}),
}

// plainModule: no wildcard and no split; every configuration answers alike.
func plainModule() ir.Module {
	return ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{
		{Name: "user", Relations: []ir.RelDef{}},
		{Name: "doc", Relations: []ir.RelDef{{Name: "editor", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: this()},
			{Name: "viewer", Allowed: []ir.SubjRef{}, Expr: computed("editor")}}},
	}}
}

var plainTuples = []ir.Tuple{tup(obj("doc", "d1"), "editor", ir.Subject{Type: "user", ID: "ann"})}
