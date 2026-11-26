package toy

import (
	"context"
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// TestIndependence: engine code never imports the reference evaluator, and
// uses nothing of core/ir's stratification.
func TestIndependence(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"ir.Stratify(", "ir.DepEdges("} {
			if strings.Contains(string(src), banned) {
				t.Errorf("%s calls %s)", p, banned)
			}
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			if strings.Contains(path, "zanzilancer/") && !strings.HasSuffix(path, "/core/ir") &&
				!strings.HasSuffix(path, "/adapters/profile/contract") {
				t.Errorf("%s imports %s", p, path)
			}
		}
	}
}

// TestErrorsAreConfigurationIndependent: apart from resolve_limit, no axis
// changes any answer, errors included. Low limits and ill-typed context
// values make errors frequent.
func TestErrorsAreConfigurationIndependent(t *testing.T) {
	units := uint64(400)
	if raceEnabled {
		units = 40
	}
	errorsSeen, compared := 0, 0
	for seed := uint64(1); seed <= units; seed++ {
		u := generateTiny(seed + 1_000_000)
		for i := range u.queries {
			if u.queries[i].Context["x"] != nil && i%2 == 0 {
				u.queries[i].Context["x"] = json.RawMessage(`"not an int"`)
			}
		}
		for limit := 1; limit <= 4; limit++ {
			want := make([]string, len(u.queries))
			for n, cfg := range allConfigs() {
				if cfg.resolveLimit != 25 || (int(seed)+n)%5 != 0 {
					continue
				}
				cfg.resolveLimit = limit
				e, _ := startTiny(t, u, cfg)
				for range 2 {
					for i, q := range u.queries {
						got := render(answer(e, q.Query, e.store.head))
						if want[i] == "" {
							want[i] = got
						}
						compared++
						if strings.Contains(got, "error") {
							errorsSeen++
						}
						if got != want[i] {
							t.Fatalf("seed %d config %+v query %s\n got %s\nwant %s\n%s", seed, cfg, raw(q.Query), got, want[i], u)
						}
					}
				}
			}
		}
	}
	t.Logf("%d answers compared, %d with an error", compared, errorsSeen)
	if errorsSeen == 0 {
		t.Error("no errors occurred")
	}
}

// TestFaultsOnGeneratedUnits runs every fault over generated units under
// rotating configurations. No fault may crash or hang the engine: the faults
// are wrong answers, not robustness bugs. It also proves that the agreement
// comparison has teeth, i.e. that faults in the evaluators, the read layer and
// the enumerations change answers on the very units the agreement test uses.
// (Which oracle family detects which fault is the seeded-fault validation run's question.)
func TestFaultsOnGeneratedUnits(t *testing.T) {
	seeds := uint64(1500)
	if raceEnabled {
		seeds = 60
	}
	visible := map[FaultID]int{}
	configs := allConfigs()
	for seed := uint64(1); seed <= seeds; seed++ {
		u := generateTiny(seed)
		cfg := configs[int(seed*7)%len(configs)]
		good, firstRev := startTiny(t, u, cfg)
		var want []string
		for _, q := range u.queries {
			want = append(want, render(answer(good, q.Query, good.store.head)))
		}
		for _, id := range Faults() {
			bad, _ := startTiny(t, u, cfg)
			bad.fault = faultSet{id: true}
			differs := false
			for _, q := range u.queries {
				answer(bad, q.Query, firstRev) // warms the cache at an older revision
			}
			for i, q := range u.queries {
				differs = differs || render(answer(bad, q.Query, bad.store.head)) != want[i]
			}
			if differs {
				visible[id]++
			}
		}
	}
	t.Logf("units (of %d) on which a fault changes an answer: %s", seeds, raw(visible))
	if raceEnabled {
		return
	}
	for _, id := range []FaultID{
		FaultCacheKeyOmitsRevision, FaultCacheKeyOmitsContext, FaultCaseInsensitiveID, FaultWildcardUsersetQuery,
		FaultInlineExclusion, FaultPlannerShapeKey, FaultCaveatedArrowBranch,
		FaultLOIntersection, FaultLOPageBoundary, FaultReverseIndexTombstone,
		FaultLSVisitedKey, FaultBatchMisaligned, FaultBatchDropsContext,
	} {
		if visible[id] == 0 {
			t.Errorf("%s never changes an answer", id)
		}
	}
}

// --- adapter ----------------------------------------------------------------------

func start(t *testing.T, cfg contract.Config) contract.Instance {
	t.Helper()
	in, err := New().Start(context.Background(), "inproc", cfg)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func toMap(t *testing.T, v any) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw(v), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestProfile(t *testing.T) {
	p, err := ProfileTyped()
	if err != nil {
		t.Fatal(err)
	}
	a := New()
	if p.Engine != a.Name() || !strings.HasPrefix(a.Version(), "seeded-") {
		t.Errorf("engine %q, name %q, version %q", p.Engine, a.Name(), a.Version())
	}
	if _, ok := Resolve(ir.EngineRef{Name: "toy", Version: a.Version()}); !ok {
		t.Error("own version does not resolve")
	}
	for _, v := range []string{"ref-" + buildCommit(), VersionPrefix + strings.Repeat("f", 40), VersionPrefix} {
		if _, ok := Resolve(ir.EngineRef{Name: "toy", Version: v}); ok {
			t.Errorf("version %s resolves", v)
		}
	}
	codes := map[string]string{}
	for _, e := range p.ErrorMap {
		codes[e.EngineCode] = e.Class
	}
	for code, class := range errorClass {
		if codes[code] != class {
			t.Errorf("error_map[%s] = %q, engine uses %q", code, codes[code], class)
		}
	}
	if len(codes) != len(errorClass) {
		t.Errorf("error_map has %d codes, engine has %d", len(codes), len(errorClass))
	}
	if len(a.ConfigAxes()) != len(p.Axes) {
		t.Error("ConfigAxes differs from the profile")
	}
	n := 1
	for _, x := range a.ConfigAxes() {
		n *= len(x.Values)
		for _, v := range x.Values {
			if _, err := a.Start(context.Background(), "inproc", contract.Config{x.ID: v}); err != nil {
				t.Errorf("%s=%v rejected: %v", x.ID, v, err)
			}
		}
	}
	if n != len(allConfigs()) {
		t.Errorf("profile spans %d configurations, the agreement test covers %d", n, len(allConfigs()))
	}
}

func TestStartRejects(t *testing.T) {
	for _, cfg := range []contract.Config{
		{"nope": true}, {"cache.enabled": "yes"}, {"list.page_size": 7}, {"fault.nope": true}, {"fault.batch_drops_item_context": 1},
	} {
		if _, err := New().Start(context.Background(), "inproc", cfg); err == nil {
			t.Errorf("%v accepted", cfg)
		}
	}
	if _, err := New().Start(context.Background(), "container", nil); err == nil {
		t.Error("container mode accepted")
	}
	// Any numeric representation of an allowed value is fine.
	start(t, contract.Config{"list.page_size": 2, "resolve_limit": json.Number("100")})
}

func TestTranslateRoundTrips(t *testing.T) {
	in := start(t, nil)
	for seed := uint64(1); seed <= 200; seed++ {
		tr, err := in.Translate(toMap(t, generateTiny(seed).module))
		if err != nil || !tr.Equal {
			t.Fatalf("seed %d: equal=%v err=%v", seed, tr.Equal, err)
		}
	}
	if _, err := in.Translate(contract.Module{"ir_version": "zl-ir/3", "types": []any{}, "bogus": 1}); err == nil {
		t.Error("unknown module key accepted")
	}
}

// smallModel: doc.viewer [user, user:*].
func smallModel() ir.Module {
	yes := true
	return ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{
		{Name: "user", Relations: []ir.RelDef{}},
		{Name: "doc", Relations: []ir.RelDef{{Name: "viewer", Expr: ir.Expr{Op: ir.OpThis},
			Allowed: []ir.SubjRef{{Type: "user"}, {Type: "user", Wildcard: &yes}}}}},
	}}
}

func viewerTuple(doc, user string) contract.Tuple {
	return contract.Tuple{"object": map[string]any{"type": "doc", "id": doc}, "relation": "viewer",
		"subject": map[string]any{"type": "user", "id": user}}
}

func viewerCheck(doc, user string) contract.Query {
	q := viewerTuple(doc, user)
	q["kind"] = "check"
	return q
}

func TestInstanceLifecycle(t *testing.T) {
	ctx := context.Background()
	in := start(t, contract.Config{"cache.enabled": true})
	verdict := func(c contract.Consistency, tok contract.Token) any {
		t.Helper()
		d, err := in.Check(ctx, viewerCheck("1", "al"), c, tok)
		if err != nil {
			t.Fatal(err)
		}
		if e, ok := d["error"].(map[string]any); ok {
			return e["engine_code"]
		}
		return d["verdict"]
	}
	load := func() {
		t.Helper()
		if _, err := in.LoadModel(ctx, toMap(t, smallModel())); err != nil {
			t.Fatal(err)
		}
	}
	if got := verdict(nil, ""); got != codeInvalidQuery {
		t.Errorf("check without a model: %v", got)
	}
	if _, err := in.Write(ctx, []contract.Tuple{viewerTuple("1", "al")}); err == nil {
		t.Error("write without a model accepted")
	}
	load()
	empty, err := in.Delete(ctx, []contract.Tuple{viewerTuple("1", "al")}) // deleting nothing is a no-op
	if err != nil {
		t.Fatal(err)
	}
	written, err := in.Touch(ctx, []contract.Tuple{viewerTuple("1", "al")})
	if err != nil || written == empty {
		t.Fatalf("token %q after %q, err %v", written, empty, err)
	}
	exact := contract.Consistency{"mode": "at_exact_snapshot"}
	fresh := contract.Consistency{"mode": "at_least_as_fresh"}
	for _, c := range []struct {
		cons contract.Consistency
		tok  contract.Token
		want any
	}{
		{nil, "", "ALLOW"}, {fresh, written, "ALLOW"}, {fresh, empty, "ALLOW"},
		{exact, empty, "DENY"}, {exact, written, "ALLOW"},
		{exact, "", codeInvalidToken}, {exact, "toy:99", codeInvalidToken}, {fresh, "junk", codeInvalidToken},
	} {
		if got := verdict(c.cons, c.tok); got != c.want {
			t.Errorf("%v %q: got %v, want %v", c.cons, c.tok, got, c.want)
		}
	}
	if _, err := in.Write(ctx, []contract.Tuple{{"object": map[string]any{"type": "doc", "id": "1"}, "relation": "viewer",
		"subject": map[string]any{"type": "doc", "id": "1"}}}); err == nil {
		t.Error("inadmissible tuple accepted")
	}
	clock, ok := in.Clock()
	if !ok {
		t.Fatal("no injected clock")
	}
	t0 := clock.Now()
	clock.Advance(time.Hour)
	if !clock.Now().Equal(t0.Add(time.Hour)) || verdict(nil, "") != "ALLOW" {
		t.Error("advancing the clock changed an answer, or did not advance")
	}
	if err := in.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	load()
	if got := verdict(nil, ""); got != "DENY" || !clock.Now().Equal(t0) {
		t.Errorf("after reset: %v at %v", got, clock.Now())
	}
}

func TestInvalidQueriesAreData(t *testing.T) {
	ctx := context.Background()
	in := start(t, nil)
	if _, err := in.LoadModel(ctx, toMap(t, smallModel())); err != nil {
		t.Fatal(err)
	}
	q := viewerCheck("1", "al")
	q["relation"] = "viewer!base" // hidden stages cannot be queried
	d, err := in.Check(ctx, q, nil, "")
	if err != nil || d["error"] == nil || d["verdict"] != nil {
		t.Errorf("got %v, %v", d, err)
	}
	if _, err := in.Check(ctx, contract.Query{"kind": "check", "bogus": 1}, nil, ""); err == nil {
		t.Error("a malformed query document is a harness error")
	}
	ds, err := in.BatchCheck(ctx, contract.Query{"kind": "batch_check",
		"items": []any{viewerCheck("1", "al"), q}}, nil, "")
	if err != nil || len(ds) != 2 || ds[0]["verdict"] != "DENY" || ds[1]["error"] == nil {
		t.Errorf("batch: %v, %v", ds, err)
	}
}

// TestPaging: pages are counted, limits are exact, and "limited" means there
// is more.
func TestPaging(t *testing.T) {
	ctx := context.Background()
	in := start(t, contract.Config{"list.page_size": 2})
	if _, err := in.LoadModel(ctx, toMap(t, smallModel())); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Write(ctx, []contract.Tuple{viewerTuple("1", "al"), viewerTuple("2", "al"), viewerTuple("3", "al")}); err != nil {
		t.Fatal(err)
	}
	q := contract.Query{"kind": "list_objects", "subject": map[string]any{"type": "user", "id": "al"},
		"relation": "viewer", "object_type": "doc"}
	for _, c := range []struct {
		page       contract.Page
		items      int
		partiality string
		pages      float64
	}{
		{contract.Page{}, 3, "complete", 2},
		{contract.Page{PageSize: 1}, 3, "complete", 3},
		{contract.Page{Limit: 2}, 2, "limited", 2},
		{contract.Page{Limit: 3}, 3, "complete", 2},
		{contract.Page{Limit: 2, Streaming: true}, 2, "limited", 1},
	} {
		d, err := in.ListObjects(ctx, q, c.page, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		e := d["enum"].(map[string]any)
		if len(e["items"].([]any)) != c.items || e["partiality"] != c.partiality || e["pages"] != c.pages {
			t.Errorf("%+v: %v", c.page, e)
		}
	}
}

func TestConditionValues(t *testing.T) {
	lit := func(s, kind string) ir.BoolExpr { return ir.BoolExpr{Lit: json.RawMessage(s), Kind: kind} }
	p := ir.BoolExpr{Param: "p"}
	o := func(op string, a ...ir.BoolExpr) ir.BoolExpr { return ir.BoolExpr{Op: op, Args: a} }
	for _, c := range []struct {
		typ, value string
		body       ir.BoolExpr
		want       string
	}{
		{"int", `3`, o("<=", p, lit(`3`, "")), "ALLOW"},
		{"int", `3`, o("!=", p, lit(`3`, "int")), "DENY"},
		{"int", `3.5`, o("==", p, lit(`3`, "")), "error"},
		{"string", `"abc"`, o("starts_with", p, lit(`"ab"`, "")), "ALLOW"},
		{"string", `"abc"`, o("ends_with", p, lit(`"ab"`, "")), "DENY"},
		{"string", `"abc"`, o("in", p, ir.BoolExpr{List: []ir.BoolExpr{lit(`"x"`, ""), lit(`"abc"`, "")}}), "ALLOW"},
		{"string", `"abc"`, o("==", p, lit(`1`, "")), "error"},
		{"bool", `false`, o("!", p), "ALLOW"},
		{"bool", `true`, o("||", p, o("==", lit(`1`, ""), lit(`"x"`, ""))), "ALLOW"}, // short-circuit
		{"bool", `true`, o("&&", p, p), "ALLOW"},
		{"duration", `"90s"`, o(">", p, lit(`"1m"`, "duration")), "ALLOW"},
		{"timestamp", `"2026-01-02T00:00:00Z"`, o("<", p, lit(`"2026-01-01T00:00:00Z"`, "timestamp")), "DENY"},
		{"list_int", `[1,2]`, o("in", lit(`2`, ""), p), "ALLOW"},
		{"list_string", `["a"]`, o("==", p, ir.BoolExpr{List: []ir.BoolExpr{lit(`"a"`, "")}}), "ALLOW"},
		{"list_string", `[["a"]]`, o("==", p, p), "error"},
	} {
		def := &ir.CondDef{Name: "c", Params: []ir.CondParam{{Name: "p", Type: c.typ}}, Body: c.body}
		v, err := evalCondition(def, nil, ir.Context{"p": json.RawMessage(c.value)})
		got := v.String()
		if err != nil {
			got = "error"
		}
		if got != c.want {
			t.Errorf("%s %s %s: got %s (%v), want %s", c.typ, c.value, raw(c.body), got, err, c.want)
		}
		if v, err := evalCondition(def, nil, nil); err != nil || v != cond {
			t.Errorf("unbound: %v, %v", v, err)
		}
		if err == nil {
			// The tuple's value wins over the request's.
			v2, err := evalCondition(def, ir.Context{"p": json.RawMessage(c.value)}, ir.Context{"p": json.RawMessage(`{}`)})
			if err != nil || v2 != v {
				t.Errorf("tuple context did not win: %v, %v", v2, err)
			}
		}
	}
}
