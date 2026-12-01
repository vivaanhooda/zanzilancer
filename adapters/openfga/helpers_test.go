package openfga

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

const repoRoot = "../.."

// writeEvidence writes a generated evidence file when ZL_EVIDENCE=1. Plain
// test runs leave the committed files alone.
func writeEvidence(t *testing.T, name string, content []byte) {
	t.Helper()
	if os.Getenv("ZL_EVIDENCE") != "1" {
		return
	}
	if err := os.WriteFile(filepath.Join("evidence", name), content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readUnit(t *testing.T, path string) ir.Unit {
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

func mapOf(t testing.TB, v any) map[string]any {
	t.Helper()
	m, err := toMap(v)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func startInprocT(t testing.TB, cfg contract.Config) contract.Instance {
	t.Helper()
	in, err := New().Start(context.Background(), "inproc", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() })
	return in
}

// load installs a unit's model and tuples. Refused tuples are returned, not
// fatal: they are engine answers.
func load(t testing.TB, in contract.Instance, m ir.Module, tuples []ir.Tuple) []TupleRejection {
	t.Helper()
	ctx := context.Background()
	if _, err := in.LoadModel(ctx, mapOf(t, m)); err != nil {
		t.Fatal(err)
	}
	maps := make([]contract.Tuple, len(tuples))
	for i, x := range tuples {
		maps[i] = mapOf(t, x)
	}
	_, err := in.Write(ctx, maps)
	var we *WriteError
	if errors.As(err, &we) {
		return we.Rejected
	}
	if err != nil {
		t.Fatal(err)
	}
	return nil
}

// ask runs one query through the contract and decodes its decisions (one per
// item for a batch).
func ask(t testing.TB, in contract.Instance, q ir.Query, mode string) []ir.Decision {
	t.Helper()
	ctx, m := context.Background(), mapOf(t, q)
	var c contract.Consistency
	if mode != "" {
		c = contract.Consistency{"mode": mode}
	}
	var ds []contract.Decision
	var d contract.Decision
	var err error
	switch q.Kind {
	case "check":
		d, err = in.Check(ctx, m, c, "")
	case "batch_check":
		ds, err = in.BatchCheck(ctx, m, c, "")
	case "list_objects":
		d, err = in.ListObjects(ctx, m, contract.Page{}, c, "")
	case "list_subjects":
		d, err = in.ListSubjects(ctx, m, contract.Page{}, c, "")
	case "expand":
		d, err = in.Expand(ctx, m, c, "")
	default:
		t.Fatalf("unknown query kind %q", q.Kind)
	}
	if err != nil {
		t.Fatalf("%s: %v", q.Kind, err)
	}
	if ds == nil {
		ds = []contract.Decision{d}
	}
	out := make([]ir.Decision, len(ds))
	for i, x := range ds {
		if out[i], err = fromMap[ir.Decision](x); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func verdict(d ir.Decision) string {
	switch {
	case d.Error != nil:
		return "ERROR(" + d.Error.Class + ")"
	case d.Verdict != nil:
		return *d.Verdict
	}
	return "-"
}

// tiny is doc.viewer = [user, user:*, group#member], group.member = [user].
func tiny() ir.Module {
	yes := true
	return ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{
		{Name: "user", Relations: []ir.RelDef{}},
		{Name: "group", Relations: []ir.RelDef{{Name: "member", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpThis}}}},
		{Name: "doc", Relations: []ir.RelDef{{Name: "viewer", Expr: ir.Expr{Op: ir.OpThis},
			Allowed: []ir.SubjRef{{Type: "user"}, {Type: "user", Wildcard: &yes}, {Type: "group", Relation: "member"}}}}},
	}}
}

func tup(typ, id, rel string, s ir.Subject) ir.Tuple {
	return ir.Tuple{Object: ir.ObjectRef{Type: typ, ID: id}, Relation: rel, Subject: s}
}

func user(id string) ir.Subject { return ir.Subject{Type: "user", ID: id} }

func check(s ir.Subject, rel, typ, id string) ir.Query {
	return ir.Query{Kind: "check", Subject: &s, Relation: rel, Object: &ir.ObjectRef{Type: typ, ID: id}}
}
