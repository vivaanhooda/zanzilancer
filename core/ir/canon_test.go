package ir

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files under testdata/")

// TestStage0UnitIDs re-derives the unit_id of every migrated Stage-0 unit
// (the CVE reproductions and the settings study, zl-unit/3) with the v3 canonical form, which never
// reorders tuples, and requires it to equal the id each file carries. The
// table is the golden file testdata/stage0_unit_ids.txt (-update).
func TestStage0UnitIDs(t *testing.T) {
	var paths []string
	for _, g := range []string{"../../bench/authzbugbench/stage0/*/unit*.json", "../../bench/stage0/nasty/*.unit.json", "../../bench/stage0/nasty/probes/*.unit.json"} {
		ps, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, ps...)
	}
	sort.Strings(paths)
	if len(paths) != 15 {
		t.Fatalf("want 15 Stage-0 units, found %d", len(paths))
	}
	var b strings.Builder
	b.WriteString("# unit_id re-derivation of the Stage-0 units with the v3 canonical form (core/ir.UnitIDFromJSON)\n")
	b.WriteString("# columns: path | unit_version | carried | derived | verdict\n")
	match := 0
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var head struct {
			UnitID      string `json:"unit_id"`
			UnitVersion string `json:"unit_version"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			t.Fatal(err)
		}
		id, err := UnitIDFromJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		if head.UnitVersion == UnitVersion {
			var u Unit
			if err := UnmarshalStrict(raw, &u); err != nil {
				t.Errorf("%s: not a strict zl-unit/3 document: %v", p, err)
			} else if vs := TypecheckUnit(u); len(vs) > 0 {
				t.Errorf("%s: %v", p, vs)
			}
		}
		verdict := "MATCH"
		switch {
		case id == head.UnitID:
			match++
		case head.UnitVersion != UnitVersion:
			verdict = "NOT MIGRATED (" + head.UnitVersion + ", id from its own era)"
		default:
			verdict = "MISMATCH"
			t.Errorf("%s: carries %s, v3 canonical form gives %s", p, head.UnitID, id)
		}
		rel := strings.TrimPrefix(filepath.ToSlash(p), "../../")
		fmt.Fprintf(&b, "%s | %s | %s | %s | %s\n", rel, head.UnitVersion, head.UnitID, id, verdict)
	}
	fmt.Fprintf(&b, "# summary: %d/%d carried ids equal the v3 canonical id\n", match, len(paths))
	golden(t, "testdata/stage0_unit_ids.txt", b.String())
}

func golden(t *testing.T, path, got string) {
	t.Helper()
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s is stale (run go test ./core/ir -run %s -update):\n--- got\n%s", path, t.Name(), got)
	}
}

func mustJSON(t *testing.T, s string) Module {
	t.Helper()
	var m Module
	if err := UnmarshalStrict([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCanonicalizeFlattensSortsDedups(t *testing.T) {
	a := mustJSON(t, `{"ir_version":"zl-ir/3","types":[
	 {"name":"user","relations":[]},
	 {"name":"doc","relations":[
	  {"name":"z","allowed":[],"expr":{"op":"nil"}},
	  {"name":"viewer","allowed":[{"type":"user","wildcard":true},{"type":"user"}],
	   "expr":{"op":"union","args":[{"op":"computed","relation":"z"},
	     {"op":"union","args":[{"op":"this"},{"op":"computed","relation":"z"}]}]}},
	  {"name":"x","allowed":[],"expr":{"op":"exclude","base":{"op":"computed","relation":"z"},"subtract":{"op":"intersect","args":[{"op":"nil"},{"op":"nil"}]}}}]}]}`)
	got, err := CanonicalModuleJSON(a)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ir_version":"zl-ir/3","types":[{"name":"doc","relations":[` +
		`{"allowed":[{"type":"user"},{"type":"user","wildcard":true}],"expr":{"args":[{"op":"computed","relation":"z"},{"op":"this"}],"op":"union"},"name":"viewer"},` +
		`{"allowed":[],"expr":{"base":{"op":"computed","relation":"z"},"op":"exclude","subtract":{"op":"nil"}},"name":"x"},` +
		`{"allowed":[],"expr":{"op":"nil"},"name":"z"}]},{"name":"user","relations":[]}]}`
	if string(got) != want {
		t.Fatalf("canonical form:\n got %s\nwant %s", got, want)
	}
	// Idempotent, and Canonicalize round-trips to the same bytes.
	c, err := Canonicalize(a)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := CanonicalModuleJSON(c)
	if string(again) != want {
		t.Fatalf("not idempotent: %s", again)
	}
}

func TestExcludeNeverReordered(t *testing.T) {
	a := mustJSON(t, `{"ir_version":"zl-ir/3","types":[{"name":"d","relations":[
	 {"name":"a","allowed":[],"expr":{"op":"exclude","base":{"op":"computed","relation":"b"},"subtract":{"op":"computed","relation":"a"}}},
	 {"name":"b","allowed":[],"expr":{"op":"nil"}}]}]}`)
	b := mustJSON(t, `{"ir_version":"zl-ir/3","types":[{"name":"d","relations":[
	 {"name":"a","allowed":[],"expr":{"op":"exclude","base":{"op":"computed","relation":"a"},"subtract":{"op":"computed","relation":"b"}}},
	 {"name":"b","allowed":[],"expr":{"op":"nil"}}]}]}`)
	ca, _ := CanonicalModuleJSON(a)
	cb, _ := CanonicalModuleJSON(b)
	if string(ca) == string(cb) {
		t.Fatal("exclude operands were reordered")
	}
}

func testUnit(tuples []Tuple) Unit {
	return Unit{
		UnitVersion: UnitVersion, UnitID: "u_ignored", Seed: 18446744073709551615,
		Module: Module{IRVersion: IRVersion, Types: []TypeDef{
			{Name: "user", Relations: []RelDef{}},
			{Name: "doc", Relations: []RelDef{{Name: "viewer", Allowed: []SubjRef{{Type: "user"}}, Expr: Expr{Op: OpThis}}}},
		}},
		Tuples:  tuples,
		Opseq:   []Op{},
		Queries: []Query{{Kind: "check", Subject: &Subject{Type: "user", ID: "zed"}, Relation: "viewer", Object: &ObjectRef{Type: "doc", ID: "d9"}}},
		Provenance: Provenance{Generator: "handwritten", GeneratorRules: []string{},
			ShapeVector: ShapeVector{Operators: map[string]int{"this": 1}, Recursion: "none", Wildcard: "none", Condition: "none", Fanout: "f1", QueryClass: []string{"point"}}},
		IRTier:             TierPortable,
		AdmittedStratified: true,
	}
}

func TestUnitIDAndShapeHash(t *testing.T) {
	t1 := Tuple{Object: ObjectRef{"doc", "d1"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "alice"}}
	t2 := Tuple{Object: ObjectRef{"doc", "d2"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "bob"}}
	u1, u2 := testUnit([]Tuple{t1, t2}), testUnit([]Tuple{t2, t1})
	id1, err := UnitID(u1)
	if err != nil {
		t.Fatal(err)
	}
	id2, _ := UnitID(u2)
	if id1 == id2 || !strings.HasPrefix(id1, "u_") || len(id1) != 18 {
		t.Fatalf("v3: tuple order is semantics, so it must change the unit id: %s %s", id1, id2)
	}
	if c1, _ := CanonicalUnitJSON(mustMarshal(t, u2)); strings.Index(string(c1), `"id":"d2"`) > strings.Index(string(c1), `"id":"d1"`) {
		t.Fatalf("canonical unit reordered tuples: %s", c1)
	}
	// The shape hash treats tuples as a multiset: order does not matter there.
	if h1, _ := ShapeHash(u1); func() string { h, _ := ShapeHash(u2); return h }() != h1 {
		t.Fatal("shape hash must ignore tuple order")
	}
	u3 := u1
	u3.UnitID = "u_other"
	if id3, _ := UnitID(u3); id3 != id1 {
		t.Fatal("unit_id must not depend on unit_id")
	}
	// α-renamed ids: same shape, different unit id.
	r1 := Tuple{Object: ObjectRef{"doc", "x"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "carol"}}
	r2 := Tuple{Object: ObjectRef{"doc", "y"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "dave"}}
	ur := testUnit([]Tuple{r1, r2})
	ur.Queries[0].Subject.ID = "zz"
	ur.Queries[0].Object.ID = "q"
	h1, err := ShapeHash(u1)
	if err != nil {
		t.Fatal(err)
	}
	hr, _ := ShapeHash(ur)
	if h1 != hr || len(h1) != 64 {
		t.Fatalf("shape hash should be α-invariant: %s vs %s", h1, hr)
	}
	if idr, _ := UnitID(ur); idr == id1 {
		t.Fatal("unit ids of α-renamed units should differ")
	}
	// Changing structure changes the shape hash.
	us := testUnit([]Tuple{t1, {Object: ObjectRef{"doc", "d1"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "bob"}}})
	if hs, _ := ShapeHash(us); hs == h1 {
		t.Fatal("shape hash ignored structure")
	}
	// The input unit is not mutated by hashing.
	if u1.Tuples[0].Object.ID != "d1" || u1.Queries[0].Subject.ID != "zed" {
		t.Fatal("ShapeHash mutated its input")
	}
	// Seed and provenance are outside the shape hash (v3); unit_id still covers them.
	us2 := u1
	us2.Seed = 7
	us2.Provenance.Generator = "naive_random"
	us2.Provenance.GeneratorRules = []string{"other"}
	if h, _ := ShapeHash(us2); h != h1 {
		t.Fatal("shape hash must not depend on seed or provenance")
	}
	if id, _ := UnitID(us2); id == id1 {
		t.Fatal("unit_id must depend on seed")
	}
	// Large uint64 seeds survive (json.Number, not float64).
	c, _ := json.Marshal(u1)
	cj, _ := CanonicalUnitJSON(c)
	if !strings.Contains(string(cj), `"seed":18446744073709551615`) {
		t.Fatalf("seed lost precision: %s", cj)
	}
	if _, err := UnitIDFromJSON([]byte(`[1]`)); err == nil {
		t.Fatal("non-object unit accepted")
	}
	if _, err := UnitIDFromJSON([]byte(`{} {}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestCanonicalNoHTMLEscape: a condition body with ">" stays ">" (v3 README).
func TestCanonicalNoHTMLEscape(t *testing.T) {
	m := mustJSON(t, `{"ir_version":"zl-ir/3","types":[],"conditions":[{"name":"c","params":[{"name":"x","type":"int"}],"body":{"op":">","args":[{"param":"x"},{"lit":1}]}}]}`)
	c, err := CanonicalModuleJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(c), `"op":">"`) || strings.Contains(string(c), `\u003e`) {
		t.Fatalf("HTML-escaped canonical JSON: %s", c)
	}
}

func TestShapeHashOpseqAndBatch(t *testing.T) {
	u := testUnit(nil)
	m := u.Module
	u.Opseq = []Op{
		{Op: "write", Tuples: []Tuple{{Object: ObjectRef{"doc", "w"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "v"}}}},
		{Op: "update_model", Module: &m},
		{Op: "query", Query: &Query{Kind: "batch_check", Items: []Query{{Kind: "check", Subject: &Subject{Type: "user", Wildcard: true}, Relation: "viewer", Object: &ObjectRef{"doc", "w"}}}}},
	}
	u2 := u
	u2.Opseq = []Op{
		{Op: "write", Tuples: []Tuple{{Object: ObjectRef{"doc", "W"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "V"}}}},
		u.Opseq[1],
		{Op: "query", Query: &Query{Kind: "batch_check", Items: []Query{{Kind: "check", Subject: &Subject{Type: "user", Wildcard: true}, Relation: "viewer", Object: &ObjectRef{"doc", "W"}}}}},
	}
	a, err := ShapeHash(u)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := ShapeHash(u2)
	if a != b {
		t.Fatal("shape hash should rename ids in opseq and batch items")
	}
}

func mod(types ...TypeDef) Module { return Module{IRVersion: IRVersion, Types: types} }

func rel(name string, e Expr, allowed ...SubjRef) RelDef {
	if allowed == nil {
		allowed = []SubjRef{}
	}
	return RelDef{Name: name, Allowed: allowed, Expr: e}
}

func this() Expr                  { return Expr{Op: OpThis} }
func computed(r string) Expr      { return Expr{Op: OpComputed, Relation: r} }
func arrow(ts, r string) Expr     { return Expr{Op: OpArrow, Tupleset: ts, Relation: r} }
func union(a ...Expr) Expr        { return Expr{Op: OpUnion, Args: a} }
func exclude(b, s Expr) Expr      { return Expr{Op: OpExclude, Base: &b, Subtract: &s} }
func wild(t string) SubjRef       { yes := true; return SubjRef{Type: t, Wildcard: &yes} }
func userset(t, r string) SubjRef { return SubjRef{Type: t, Relation: r} }

func rules(vs []Violation) string {
	var s []string
	for _, v := range vs {
		s = append(s, v.Rule)
	}
	return strings.Join(s, ",")
}

func TestTypecheckRules(t *testing.T) {
	user := TypeDef{Name: "user", Relations: []RelDef{}}
	good := mod(user, TypeDef{Name: "folder", Relations: []RelDef{rel("viewer", this(), SubjRef{Type: "user"})}},
		TypeDef{Name: "doc", Relations: []RelDef{
			rel("parent", this(), SubjRef{Type: "folder"}),
			rel("viewer", union(this(), arrow("parent", "viewer")), SubjRef{Type: "user"}, wild("user"), userset("folder", "viewer")),
		}})
	if vs, fs := Typecheck(good, Strict); len(vs) != 0 || len(fs) != 0 {
		t.Fatalf("good module: %v %v", vs, fs)
	}

	bad := mod(user, user, TypeDef{Name: "doc", Relations: []RelDef{
		rel("a", this()), // 3: this without allowed
		rel("b", computed("nope"), SubjRef{Type: "user"}), // 2 and 3
		rel("c", arrow("zz", "x")),                        // 2: no tupleset
		rel("c", Expr{Op: OpUnion, Args: []Expr{this()}}, SubjRef{Type: "ghost"}, userset("user", "x"), SubjRef{Type: "user", Condition: "nope"}), // 1, shape, allowed x2, 4
	}})
	bad.IRVersion = "zl-ir/1"
	vs, _ := Typecheck(bad, Strict)
	if got := rules(vs); got != "version,1,3,3,2,2,1,allowed,allowed,4,shape" {
		t.Fatalf("violations: %s\n%v", got, vs)
	}
	for _, v := range vs {
		if v.String() == "" {
			t.Fatal("empty violation string")
		}
	}

	// Tiered rule 2.
	ext := mod(user, TypeDef{Name: "group", Relations: []RelDef{rel("member", this(), SubjRef{Type: "user"})}},
		TypeDef{Name: "doc", Relations: []RelDef{
			rel("parent", this(), SubjRef{Type: "group"}, SubjRef{Type: "user"}, userset("group", "member"), wild("group")),
			rel("viewer", arrow("parent", "member")),
		}})
	// v3: a wildcard in an arrow tupleset is ill-formed in both modes.
	vs, fs := Typecheck(ext, Strict)
	if fmt.Sprint(fs) != "[arrow_target_partial arrow_tupleset_userset]" || rules(vs) != "2,2-portable,2-portable" {
		t.Fatalf("strict: %v %v", vs, fs)
	}
	vs, fs = Typecheck(ext, Extended)
	if rules(vs) != "2" || !strings.Contains(vs[0].Msg, "wildcard") || len(fs) != 2 {
		t.Fatalf("extended: %v %v", vs, fs)
	}
	// A userset entry whose type lacks r' is also a partial target (the
	// relation is dropped, so the target is T:id).
	us := mod(user, TypeDef{Name: "group", Relations: []RelDef{rel("member", this(), SubjRef{Type: "user"})}},
		TypeDef{Name: "doc", Relations: []RelDef{
			rel("parent", this(), userset("group", "member")),
			rel("viewer", arrow("parent", "owner")),
		}})
	if _, fs := Typecheck(us, Extended); fmt.Sprint(fs) != "[arrow_target_partial arrow_tupleset_userset]" {
		t.Fatalf("userset entry lacking r': %v", fs)
	}
	ext.Types[2].Relations[0].Allowed = ext.Types[2].Relations[0].Allowed[:3]
	if vs, fs := Typecheck(ext, Extended); len(vs) != 0 || len(fs) != 2 {
		t.Fatalf("extended without the wildcard: %v %v", vs, fs)
	}
}

func TestCheckTuplesAndUnit(t *testing.T) {
	m := mod(TypeDef{Name: "user", Relations: []RelDef{}}, TypeDef{Name: "doc", Relations: []RelDef{
		rel("viewer", this(), SubjRef{Type: "user"}, wild("user"), userset("doc", "viewer"), SubjRef{Type: "user", Condition: "c"}),
	}})
	m.Conditions = []CondDef{{Name: "c", Params: []CondParam{}}}
	ok := []Tuple{
		{Object: ObjectRef{"doc", "1"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "a"}},
		{Object: ObjectRef{"doc", "1"}, Relation: "viewer", Subject: Subject{Type: "user", Wildcard: true}},
		{Object: ObjectRef{"doc", "1"}, Relation: "viewer", Subject: Subject{Type: "doc", ID: "2", Relation: "viewer"}},
		{Object: ObjectRef{"doc", "1"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "a"}, Condition: &TupleCondition{Name: "c"}},
	}
	if vs := CheckTuples(m, ok); len(vs) != 0 {
		t.Fatal(vs)
	}
	bad := []Tuple{
		{Object: ObjectRef{"doc", ""}, Relation: "viewer", Subject: Subject{Type: "user", ID: "a"}},
		{Object: ObjectRef{"doc", "1"}, Relation: "viewer", Subject: Subject{Type: "user"}},
		{Object: ObjectRef{"doc", "1"}, Relation: "nope", Subject: Subject{Type: "user", ID: "a"}},
		{Object: ObjectRef{"doc", "1"}, Relation: "viewer", Subject: Subject{Type: "doc", ID: "2"}},
		{Object: ObjectRef{"doc", "1"}, Relation: "viewer", Subject: Subject{Type: "user", ID: "a"}, Condition: &TupleCondition{Name: "zz"}},
	}
	if got := rules(CheckTuples(m, bad)); got != "tuple,tuple,tuple,tuple,4,tuple" {
		t.Fatalf("tuple violations: %s", got)
	}

	u := testUnit(nil)
	if vs := TypecheckUnit(u); len(vs) != 0 {
		t.Fatal(vs)
	}
	u.AdmittedStratified = false
	u.IRTier = "weird"
	u.Opseq = []Op{{Op: "write", Tuples: []Tuple{{Object: ObjectRef{"doc", "1"}, Relation: "viewer", Subject: Subject{Type: "doc", ID: "x"}}}}}
	if got := rules(TypecheckUnit(u)); got != "tuple,unit,unit" {
		t.Fatalf("unit: %s", got)
	}
	u.IRTier = TierPortable
	u.AdmittedStratified = true
	u.Provenance.ExtendedFeatures = []ExtendedFeature{FeatArrowTargetPartial}
	u.Opseq = nil
	if got := rules(TypecheckUnit(u)); got != "unit" {
		t.Fatalf("portable listing features: %s", got)
	}
	u.IRTier = TierExtended
	u.Module.Types[1].Relations = append(u.Module.Types[1].Relations, rel("parent", this(), SubjRef{Type: "user"}), rel("v2", arrow("parent", "viewer")))
	u.Provenance.ExtendedFeatures = nil
	if got := rules(TypecheckUnit(u)); got != "unit" {
		t.Fatalf("extended unlisted feature: %s", got)
	}
	u.Provenance.ExtendedFeatures = []ExtendedFeature{FeatArrowTargetPartial}
	if vs := TypecheckUnit(u); len(vs) != 0 {
		t.Fatal(vs)
	}
}

func TestStratify(t *testing.T) {
	user := TypeDef{Name: "user", Relations: []RelDef{}}
	// 31452 shape: viewer -(subtract)-> restricted -(userset document#viewer)-> viewer.
	cyc := mod(user, TypeDef{Name: "document", Relations: []RelDef{
		rel("restricted", this(), SubjRef{Type: "user"}, userset("document", "viewer")),
		rel("viewer", exclude(this(), computed("restricted")), SubjRef{Type: "user"}),
	}})
	_, err := Stratify(cyc)
	var nse *NotStratifiedError
	if !errors.Is(err, ErrNotStratified) || !errors.As(err, &nse) {
		t.Fatalf("want ErrNotStratified, got %v", err)
	}
	if fmt.Sprint(nse.SCC) != "[document#restricted document#viewer]" || !nse.Edge.Negative || !strings.Contains(err.Error(), "subtract") {
		t.Fatalf("bad error: %v", err)
	}

	// A `this` under subtract makes userset edges negative.
	self := mod(TypeDef{Name: "g", Relations: []RelDef{rel("m", exclude(computed("n"), this()), userset("g", "m")), rel("n", Expr{Op: OpNil})}})
	if _, err := Stratify(self); !errors.Is(err, ErrNotStratified) {
		t.Fatalf("this-under-subtract self loop: %v", err)
	}

	// Legal: subtract refers to a lower stratum that has its own (positive) cycle.
	ok := mod(user,
		TypeDef{Name: "folder", Relations: []RelDef{
			rel("blocked", union(this(), arrow("parent", "blocked")), SubjRef{Type: "user"}),
			rel("parent", this(), SubjRef{Type: "folder"}),
		}},
		TypeDef{Name: "doc", Relations: []RelDef{
			rel("parent", this(), SubjRef{Type: "folder"}),
			rel("viewer", exclude(this(), arrow("parent", "blocked")), SubjRef{Type: "user"}),
		}})
	st, err := Stratify(ok)
	if err != nil {
		t.Fatal(err)
	}
	if st.Of[RelKey{"folder", "blocked"}] >= st.Of[RelKey{"doc", "viewer"}] {
		t.Fatalf("topological order broken: %v", st.Strata)
	}
	if len(st.Of) != 4 {
		t.Fatalf("every relation must be in a stratum: %v", st.Of)
	}
	es := DepEdges(ok)
	if fmt.Sprint(es) != "[{doc#viewer folder#blocked true arrow} {folder#blocked folder#blocked false arrow}]" {
		t.Fatalf("edges: %v", es)
	}
	if RelKey.String(RelKey{"a", "b"}) != "a#b" {
		t.Fatal("RelKey.String")
	}
}

func TestStrings(t *testing.T) {
	tu := Tuple{Object: ObjectRef{"doc", "1"}, Relation: "v", Subject: Subject{Type: "g", ID: "x", Relation: "m"}}
	if TupleString(tu) != "doc:1#v@g:x#m" || SubjectString(Subject{Type: "u", Wildcard: true}) != "u:*" {
		t.Fatal("string rendering")
	}
}

func TestDecisionRoundTripNullAndAbsent(t *testing.T) {
	for _, doc := range []string{
		`{"api":"check","verdict":"ALLOW","raw_sha256":"x"}`,
		`{"api":"check","verdict":null,"error":null,"raw_sha256":"x"}`,
		`{"api":"list_objects","raw_sha256":"x","enum":{"items":[],"partiality":"complete","pages":1}}`,
		`{"api":"list_subjects","verdict":null,"enum":{"items":[{"type":"user","wildcard":true}],"partiality":"complete","pages":1,"excluded":[{"wildcard_index":0,"subjects":[{"type":"user","id":"bob"}]}]},"raw_sha256":"x"}`,
		`{"api":"check","verdict":null,"error":{"class":"invalid_input","engine_code":"e"},"raw_sha256":"x","_example":true}`,
	} {
		var d Decision
		if err := UnmarshalStrict([]byte(doc), &d); err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
		out, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		a, b := generic(t, []byte(doc)), generic(t, out)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("round trip:\n in  %s\n out %s", doc, out)
		}
	}
	for _, bad := range []string{`{"api":"check","bogus":1,"raw_sha256":"x"}`, `{"api":"check","verdict":3,"raw_sha256":"x"}`, `{"api":"check","error":{"class":"x","nope":1},"raw_sha256":"x"}`} {
		var d Decision
		if err := UnmarshalStrict([]byte(bad), &d); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	// Built in code: verdict null is emitted, error omitted.
	b, _ := json.Marshal(Decision{API: "list_objects", RawSHA256: "x"})
	if string(b) != `{"api":"list_objects","verdict":null,"raw_sha256":"x"}` {
		t.Fatalf("defaults: %s", b)
	}
}

func generic(t *testing.T, b []byte) any {
	t.Helper()
	g, err := decodeGeneric(b)
	if err != nil {
		t.Fatal(err)
	}
	return g
}
