package ir_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

var examplesDir = filepath.Join("..", "..", "contracts", "v3", "examples")

// exampleTargets maps every contracts/v3/examples file to the Go type it must
// round-trip through.
//
// typed=true: a strict typed mirror in core/ir. Unknown keys are rejected, so
// anything not mirrored fails the test.
// typed=false: the Go type that the frozen adapter contract declares for that
// document (a map alias in contracts/v3/adapter.go). core/ir mirrors
// ir.schema.json, unit.schema.json and (since the reference revision, v3)
// decision.schema.json as typed structs, and (since D17) observation,
// discrepancy, manifest and profile too (records.go). All seven are typed.
var exampleTargets = map[string]struct {
	typed bool
	newV  func() any
}{
	"module.example.json":      {true, func() any { return new(ir.Module) }},
	"unit.example.json":        {true, func() any { return new(ir.Unit) }},
	"decision.example.json":    {true, func() any { return new(ir.Decision) }},
	"profile.example.json":     {true, func() any { return new(ir.Profile) }},
	"observation.example.json": {true, func() any { return new(ir.Observation) }},
	"discrepancy.example.json": {true, func() any { return new(ir.Discrepancy) }},
	"manifest.example.json":    {true, func() any { return new(ir.Manifest) }},
}

// generic decodes JSON into a generic tree. Numbers stay as json.Number, so
// the comparison is exact and does not go through float64.
func generic(t *testing.T, b []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("generic decode: %v", err)
	}
	return v
}

func TestEveryExampleHasATarget(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(examplesDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for _, p := range paths {
		got = append(got, filepath.Base(p))
	}
	for k := range exampleTargets {
		want = append(want, k)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("examples on disk %v != round-trip table %v", got, want)
	}
	if len(got) != 7 {
		t.Fatalf("expected 7 contract examples, found %d", len(got))
	}
}

func TestExamplesRoundTrip(t *testing.T) {
	for name, tgt := range exampleTargets {
		label := strings.TrimSuffix(name, ".example.json")
		if tgt.typed {
			label += "/typed"
		} else {
			label += "/contract-alias"
		}
		t.Run(label, func(t *testing.T) {
			orig, err := os.ReadFile(filepath.Join(examplesDir, name))
			if err != nil {
				t.Fatal(err)
			}
			v := tgt.newV()
			if tgt.typed {
				err = ir.UnmarshalStrict(orig, v)
			} else {
				dec := json.NewDecoder(bytes.NewReader(orig))
				dec.UseNumber()
				err = dec.Decode(v)
			}
			if err != nil {
				t.Fatalf("decode into %T: %v", v, err)
			}
			out, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("encode %T: %v", v, err)
			}
			if a, b := generic(t, orig), generic(t, out); !reflect.DeepEqual(a, b) {
				t.Fatalf("round trip through %T is not semantically equal\n in: %s\nout: %s", v, compact(t, orig), out)
			}
			// Second pass: the output must be a fixed point.
			v2 := tgt.newV()
			if tgt.typed {
				if err := ir.UnmarshalStrict(out, v2); err != nil {
					t.Fatalf("re-decode: %v", err)
				}
				out2, err := json.Marshal(v2)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(out, out2) {
					t.Fatalf("second round trip changed bytes\n1: %s\n2: %s", out, out2)
				}
			}
		})
	}
}

func compact(t *testing.T, b []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestExampleFlagPreserved(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(examplesDir, "unit.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var u ir.Unit
	if err := ir.UnmarshalStrict(b, &u); err != nil {
		t.Fatal(err)
	}
	if u.Example == nil || !*u.Example || u.Module.Example == nil || !*u.Module.Example {
		t.Fatal("_example flag lost on unit or embedded module")
	}
}

// The typed mirror must refuse inputs it cannot represent, instead of
// silently dropping them.
func TestStrictRejections(t *testing.T) {
	cases := []struct {
		name string
		into any
		doc  string
	}{
		{"unknown module key", &ir.Module{}, `{"ir_version":"zl-ir/1","types":[],"bogus":1}`},
		{"expr unknown op", &ir.Expr{}, `{"op":"xor"}`},
		{"expr missing op", &ir.Expr{}, `{"relation":"r"}`},
		{"expr this with relation", &ir.Expr{}, `{"op":"this","relation":"r"}`},
		{"expr arrow without tupleset", &ir.Expr{}, `{"op":"arrow","relation":"r"}`},
		{"expr exclude without subtract", &ir.Expr{}, `{"op":"exclude","base":{"op":"this"}}`},
		{"expr unknown key", &ir.Expr{}, `{"op":"nil","x":1}`},
		{"subject wildcard with id", &ir.Subject{}, `{"type":"user","id":"a","wildcard":true}`},
		{"subject wildcard false", &ir.Subject{}, `{"type":"user","wildcard":false}`},
		{"subject missing id", &ir.Subject{}, `{"type":"user"}`},
		{"subject missing type", &ir.Subject{}, `{"id":"a"}`},
		{"trailing data", &ir.ObjectRef{}, `{"type":"doc","id":"d"} {}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := ir.UnmarshalStrict([]byte(c.doc), c.into); err == nil {
				t.Fatalf("accepted %s", c.doc)
			}
		})
	}
}

func TestMarshalRejectsMalformedValues(t *testing.T) {
	bad := []any{
		ir.Expr{Op: "xor"},
		ir.Expr{Op: ir.OpThis, Relation: "r"},
		ir.Expr{Op: ir.OpExclude, Base: &ir.Expr{Op: ir.OpThis}},
		ir.Subject{Type: "user", ID: "a", Wildcard: true},
	}
	for _, v := range bad {
		if b, err := json.Marshal(v); err == nil {
			t.Errorf("marshalled malformed %#v as %s", v, b)
		}
	}
}

func TestUnionVariantsRoundTrip(t *testing.T) {
	docs := []string{
		`{"op":"this"}`,
		`{"op":"nil"}`,
		`{"op":"computed","relation":"owner"}`,
		`{"op":"arrow","tupleset":"parent","relation":"viewer"}`,
		`{"op":"intersect","args":[{"op":"this"},{"op":"computed","relation":"a"}]}`,
		`{"op":"exclude","base":{"op":"union","args":[{"op":"this"},{"op":"nil"}]},"subtract":{"op":"computed","relation":"b"}}`,
	}
	for _, d := range docs {
		var e ir.Expr
		if err := ir.UnmarshalStrict([]byte(d), &e); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		out, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(generic(t, []byte(d)), generic(t, out)) {
			t.Errorf("expr round trip: %s -> %s", d, out)
		}
	}
	subs := []string{
		`{"type":"user","id":"alice"}`,
		`{"type":"group","id":"g1","relation":"member"}`,
		`{"type":"user","wildcard":true}`,
	}
	for _, d := range subs {
		var s ir.Subject
		if err := ir.UnmarshalStrict([]byte(d), &s); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		out, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(generic(t, []byte(d)), generic(t, out)) {
			t.Errorf("subject round trip: %s -> %s", d, out)
		}
	}
}

// The v2 unit example is portable-tier only. This checks that the v2
// extended-tier fields also round-trip and stay distinguishable from absent.
func TestExtendedTierRoundTrip(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(examplesDir, "unit.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	doc["ir_tier"] = "extended"
	doc["provenance"].(map[string]any)["extended_features"] = []any{"arrow_tupleset_userset", "arrow_target_partial"}
	in, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var u ir.Unit
	if err := ir.UnmarshalStrict(in, &u); err != nil {
		t.Fatal(err)
	}
	if u.IRTier != ir.TierExtended || len(u.Provenance.ExtendedFeatures) != 2 ||
		u.Provenance.ExtendedFeatures[0] != ir.FeatArrowTuplesetUserset {
		t.Fatalf("extended fields not decoded: tier=%q features=%v", u.IRTier, u.Provenance.ExtendedFeatures)
	}
	out, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(generic(t, in), generic(t, out)) {
		t.Fatalf("extended unit round trip differs:\n in: %s\nout: %s", in, out)
	}

	// The portable example has no extended_features key, and must not gain one.
	var p ir.Unit
	if err := ir.UnmarshalStrict(b, &p); err != nil {
		t.Fatal(err)
	}
	if p.IRTier != ir.TierPortable || p.Provenance.ExtendedFeatures != nil {
		t.Fatalf("portable example: tier=%q features=%v", p.IRTier, p.Provenance.ExtendedFeatures)
	}
}
