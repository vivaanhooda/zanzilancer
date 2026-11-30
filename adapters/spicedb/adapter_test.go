package spicedb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/authzed/spicedb/pkg/cmd"
	"github.com/authzed/spicedb/pkg/cmd/server"
	"github.com/spf13/cobra"
	"go.uber.org/goleak"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
)

func TestProfileCopyIsVerbatim(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot, "docs/profiles/spicedb.profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, profileJSON) {
		t.Fatal("spicedb.profile.json differs from docs/profiles/spicedb.profile.json; copy it over")
	}
}

func TestProfile(t *testing.T) {
	p, err := ProfileTyped()
	if err != nil {
		t.Fatal(err)
	}
	if p.ProfileVersion != ir.ProfileVersion || p.PinnedCommit != EngineCommit {
		t.Fatalf("version %s, commit %s", p.ProfileVersion, p.PinnedCommit)
	}
	a := New()
	if len(a.ConfigAxes()) != len(p.Axes) {
		t.Fatal("ConfigAxes differ from the profile")
	}
	for _, ax := range p.Axes {
		if axisSetters[ax.ID] == nil {
			t.Errorf("axis %s has no setter", ax.ID)
		}
	}
	// D20: every relaxation is a registered one, and the profile is accepted.
	known := oracles.RelaxationIDs()
	for _, r := range p.Relaxations {
		if known[r.ID] != r.Weakening {
			t.Errorf("relaxation %s: weakening %q, registry %q", r.ID, r.Weakening, known[r.ID])
		}
	}
	if err := oracles.ValidateProfile(p); err != nil {
		t.Error(err)
	}
	if len(axisSetters) != len(p.Axes) {
		t.Errorf("%d setters for %d axes", len(axisSetters), len(p.Axes))
	}
}

// TestDefaultsMirrorServe compares the in-process configuration under the
// profile's defaults with what `spicedb serve` sets with no flags. Every
// difference must be one of the documented embedding deviations.
func TestDefaultsMirrorServe(t *testing.T) {
	var serve server.Config
	c := &cobra.Command{Use: "serve"}
	if err := cmd.RegisterServeFlags(c, &serve); err != nil {
		t.Fatal(err)
	}
	p, _ := ProfileTyped()
	s, err := parseConfig(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &inprocBackend{cfg: s}
	ours, err := b.serverConfig()
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{ // serverConfig's comment explains each one
		"GRPCServer": true, "DispatchServer": true, "HTTPGateway": true, "MetricsAPI": true, "PresharedSecureKey": true,
		"OTel": true, "SilentlyDisableTelemetry": true, "TelemetryEndpoint": true, "EnableMemoryProtectionMiddleware": true,
		"DispatchCacheConfig": true, "ClusterDispatchCacheConfig": true,
	}
	x, y := reflect.ValueOf(serve), reflect.ValueOf(*ours)
	for i := range x.NumField() {
		n := x.Type().Field(i).Name
		xf, yf := x.Field(i), y.Field(i)
		if n == "DatastoreConfig" {
			if a, b := serve.DatastoreConfig.RevisionQuantization, ours.DatastoreConfig.RevisionQuantization; a != b {
				t.Errorf("quantization: serve %v, adapter %v", a, b)
			}
			if a, b := serve.DatastoreConfig.Engine, ours.DatastoreConfig.Engine; a != b {
				t.Errorf("engine: serve %v, adapter %v", a, b)
			}
			if a, b := serve.DatastoreConfig.GCWindow, ours.DatastoreConfig.GCWindow; a != b {
				t.Errorf("gc window: serve %v, adapter %v", a, b)
			}
			continue
		}
		if allowed[n] || xf.Kind() == reflect.Func || (xf.Kind() == reflect.Slice && xf.Len() == 0 && yf.Len() == 0) {
			continue
		}
		if !reflect.DeepEqual(xf.Interface(), yf.Interface()) {
			t.Errorf("%s: serve %+v, adapter %+v", n, xf.Interface(), yf.Interface())
		}
	}
	for _, v := range []struct{ serve, ours server.CacheConfig }{
		{serve.DispatchCacheConfig, ours.DispatchCacheConfig}, {serve.ClusterDispatchCacheConfig, ours.ClusterDispatchCacheConfig}} {
		if v.serve.Enabled != v.ours.Enabled || v.serve.Name != v.ours.Name {
			t.Errorf("cache: serve %+v, adapter %+v", v.serve, v.ours)
		}
	}
}

// TestEveryAxisValueAnswers starts every axis value and checks one decision of
// each API, so a flag that breaks the server cannot go unnoticed.
func TestEveryAxisValueAnswers(t *testing.T) {
	p, _ := ProfileTyped()
	q := ir.Query{Kind: "check", Subject: subj("user", "ann"), Relation: "viewer", Object: obj("doc", "d1")}
	lq := ir.Query{Kind: "list_objects", Subject: subj("user", "ann"), Relation: "viewer", ObjectType: "doc"}
	sq := ir.Query{Kind: "list_subjects", Object: obj("doc", "d1"), Relation: "viewer", SubjectType: "user"}
	for _, ax := range p.Axes {
		for _, v := range ax.Values {
			inst := start(t, contract.Config{ax.ID: v})
			load(t, inst, plainModule(), plainTuples)
			c := full
			if ax.ID == "request.consistency" {
				c = nil // let the axis decide
			}
			for _, x := range []struct {
				q    ir.Query
				want string
			}{{q, "ALLOW"}, {lq, "{doc:d1}"}, {sq, "{user:ann}"}} {
				ds, err := run(testCtx(t), inst, x.q, c)
				if err != nil {
					t.Fatalf("%s=%v: %v", ax.ID, v, err)
				}
				stale := c == nil && v == "minimize_latency" // may legitimately read an older snapshot
				if got := key(x.q, ds); got != x.want && !stale {
					t.Errorf("%s=%v %s: got %s, want %s", ax.ID, v, x.q.Kind, got, x.want)
				}
			}
			if err := inst.Close(); err != nil {
				t.Errorf("%s=%v: close: %v", ax.ID, v, err)
			}
		}
	}
}

func TestConfigRejected(t *testing.T) {
	for _, cfg := range []contract.Config{{"no_such_axis": true}, {"dispatch_chunk_size": 7}, {"dispatch_cache.enabled": "yes"}, {"datastore.engine": "postgres"}} {
		if _, err := New().Start(testCtx(t), ModeInproc, cfg); err == nil {
			t.Errorf("accepted %v", cfg)
		}
	}
	if _, err := New().Start(testCtx(t), "emulated", nil); err == nil {
		t.Error("accepted an unknown mode")
	}
}

func TestExcludedSubjects(t *testing.T) {
	inst := start(t, nil)
	load(t, inst, wildcardModule(), wildcardTuples)
	d := mustRun(t, inst, ir.Query{Kind: "list_subjects", Object: obj("doc", "d1"), Relation: "viewer", SubjectType: "user"})[0]
	if d.Enum == nil || len(d.Enum.Excluded) != 1 {
		t.Fatalf("no exclusions: %+v", d.Enum)
	}
	ex := d.Enum.Excluded[0]
	if !d.Enum.Items[ex.WildcardIndex].Wildcard {
		t.Errorf("index %d is not the wildcard item", ex.WildcardIndex)
	}
	want := []ir.Subject{{Type: "user", ID: "eve"}, {Type: "user", ID: "mallory"}}
	if !reflect.DeepEqual(ex.Subjects, want) {
		t.Errorf("excluded %v, want %v", ex.Subjects, want)
	}
}

// TestEncodedNames uses short, reserved, underscore-terminated and prefixed
// names and ids with '.' and '@' through translation and every API.
func TestEncodedNames(t *testing.T) {
	m := ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{
		{Name: "u", Relations: []ir.RelDef{}},
		{Name: "zlx_d_", Relations: []ir.RelDef{
			{Name: "nil", Allowed: []ir.SubjRef{{Type: "zlx_d_"}}, Expr: this()},
			{Name: "r", Allowed: []ir.SubjRef{{Type: "u", Condition: "if"}, {Type: "u"}, {Type: "zlx_d_", Relation: "with"}}, Expr: union(this(), arrow("nil", "r"))},
			{Name: "with", Allowed: []ir.SubjRef{}, Expr: computed("r")},
			{Name: "zlt_x", Allowed: []ir.SubjRef{{Type: "u"}}, Expr: union(this(), computed("with"))},
		}}},
		Conditions: []ir.CondDef{{Name: "if", Params: []ir.CondParam{{Name: "x", Type: "int"}, {Name: "in", Type: "list_int"}},
			Body: ir.BoolExpr{Op: "in", Args: []ir.BoolExpr{{Param: "x"}, {Param: "in"}}}}}}
	if native, _, eq, err := TranslateTyped(m); err != nil || !eq {
		t.Fatalf("equal=%v err=%v\n%s", eq, err, native)
	}
	inst := start(t, nil)
	d1, d2 := obj("zlx_d_", "a.b@c"), obj("zlx_d_", "D=2|+-")
	load(t, inst, m, []ir.Tuple{
		tup(d1, "nil", ir.Subject{Type: "zlx_d_", ID: d2.ID}),
		tup(d2, "r", ir.Subject{Type: "u", ID: "ann@x.y"}),
		{Object: *d1, Relation: "r", Subject: ir.Subject{Type: "u", ID: "b"}, Condition: &ir.TupleCondition{Name: "if",
			Context: ir.Context{"in": json.RawMessage(`[1, 9007199254740993]`)}}},
	})
	check := func(id string, c ir.Context, want string) {
		t.Helper()
		q := ir.Query{Kind: "check", Subject: subj("u", id), Relation: "zlt_x", Object: d1, Context: c}
		if got := key(q, mustRun(t, inst, q)); got != want {
			t.Errorf("%s: got %s, want %s", id, got, want)
		}
	}
	check("ann@x.y", nil, "ALLOW")
	check("b", ir.Context{"x": json.RawMessage("1")}, "ALLOW")
	check("b", ir.Context{"x": json.RawMessage("2")}, "DENY")
	check("b", ir.Context{"x": json.RawMessage("9007199254740993")}, "ALLOW") // not a double
	check("b", ir.Context{"x": json.RawMessage("9007199254740992")}, "DENY")
	q := ir.Query{Kind: "check", Subject: subj("u", "b"), Relation: "r", Object: d1}
	if d := mustRun(t, inst, q)[0]; d.Verdict == nil || *d.Verdict != "COND" || d.Residual != "missing:x" {
		t.Errorf("unbound parameter: %+v", d)
	}
	lo := ir.Query{Kind: "list_objects", Subject: subj("u", "ann@x.y"), Relation: "with", ObjectType: "zlx_d_"}
	if got := key(lo, mustRun(t, inst, lo)); got != "{zlx_d_:D=2|+-,zlx_d_:a.b@c}" {
		t.Errorf("list_objects: %s", got)
	}
	ls := ir.Query{Kind: "list_subjects", Object: d1, Relation: "r", SubjectType: "u"}
	if got := key(ls, mustRun(t, inst, ls)); got != "{u:ann@x.y,u:b(COND)}" {
		t.Errorf("list_subjects: %s", got)
	}
	ex := mustRun(t, inst, ir.Query{Kind: "expand", Object: d1, Relation: "zlt_x"})[0]
	b, _ := json.Marshal(ex.ExpandTree)
	if ex.ExpandTree == nil || strings.Contains(string(b), splitPrefix+encPrefix) {
		t.Errorf("expand: %s", b)
	}
}

func TestNameMapping(t *testing.T) {
	seen := map[string]string{}
	for _, n := range []string{"a", "ab", "abc", "ab_", "a__", "nil", "with", "zlx_a", "zlx_az", "zlx_zlx_azz", "zlt_abc", "zlt_a", "self", "x_y"} {
		e, err := encName(n)
		if err != nil {
			t.Fatal(err)
		}
		if o, dup := seen[e]; dup {
			t.Errorf("%q and %q both map to %q", n, o, e)
		}
		seen[e] = n
		if d := decName(e); d != n {
			t.Errorf("%q -> %q -> %q", n, e, d)
		}
		s, err := splitName(n)
		if d, ok := decRel(s); err != nil || !ok || d != n {
			t.Errorf("split %q -> %q -> %q", n, s, d)
		}
	}
	if _, err := encName(strings.Repeat("a", 63) + "_"); err == nil {
		t.Error("an unencodable name was accepted")
	}
	for _, id := range []string{"a.b", "a@b", "d", "a|=+-b", "@.@."} {
		if d := decID(encID(id)); d != id {
			t.Errorf("id %q -> %q", id, d)
		}
	}
}

func TestPaging(t *testing.T) {
	var ts []ir.Tuple
	for _, id := range []string{"d1", "d2", "d3", "d4", "d5"} {
		ts = append(ts, tup(obj("doc", id), "viewer", ir.Subject{Type: "user", ID: "ann"}))
	}
	q := ir.Query{Kind: "list_objects", Subject: subj("user", "ann"), Relation: "viewer", ObjectType: "doc"}
	for _, cfg := range []contract.Config{{}, {"experimental_lookup_resources_version": "lr3"}} {
		inst := start(t, cfg)
		load(t, inst, wildcardModule(), ts)
		for _, x := range []struct {
			p     contract.Page
			items int
			part  string
		}{
			{contract.Page{}, 5, "complete"}, {contract.Page{PageSize: 2}, 5, "complete"}, {contract.Page{PageSize: 5}, 5, "complete"},
			{contract.Page{Limit: 3}, 3, "limited"}, {contract.Page{Limit: 5}, 5, "complete"},
			{contract.Page{Limit: 3, PageSize: 2}, 3, "limited"}, {contract.Page{Limit: 5, PageSize: 1}, 5, "complete"},
			{contract.Page{Streaming: true}, 5, "complete"},
		} {
			dm, err := inst.ListObjects(testCtx(t), mustMap(t, q), x.p, full, "")
			if err != nil {
				t.Fatal(err)
			}
			var d ir.Decision
			if err := fromMap(dm, &d); err != nil {
				t.Fatal(err)
			}
			if d.Enum == nil || len(d.Enum.Items) != x.items || d.Enum.Partiality != x.part {
				t.Errorf("%v %+v: got %+v", cfg, x.p, d.Enum)
			}
		}
	}
}

func TestTokensAndConsistency(t *testing.T) {
	inst := start(t, contract.Config{"datastore.revision_quantization": "0s"})
	m := wildcardModule()
	load(t, inst, m, nil)
	ctx := testCtx(t)
	ann := tup(obj("doc", "d1"), "viewer", ir.Subject{Type: "user", ID: "ann"})
	one := tupleMaps(t, []ir.Tuple{ann})
	t1, err := inst.Write(ctx, one)
	if err != nil || t1 == "" {
		t.Fatalf("%q %v", t1, err)
	}
	if _, err := inst.Write(ctx, one); err == nil {
		t.Error("CREATE of an existing relationship succeeded")
	} else {
		var ee *EngineError
		if !errors.As(err, &ee) || ee.Class != "invalid_input" {
			t.Errorf("want an engine rejection, got %v", err)
		}
	}
	// A repeated tuple in one call keeps its order instead of failing.
	if _, err := inst.Touch(ctx, append(one, one...)); err != nil {
		t.Error(err)
	}
	t2, err := inst.Delete(ctx, one)
	if err != nil || t2 == t1 {
		t.Fatalf("%q %v", t2, err)
	}
	if _, err := inst.Delete(ctx, one); err != nil {
		t.Errorf("deleting a missing tuple: %v", err)
	}
	q := mustMap(t, ir.Query{Kind: "check", Subject: subj("user", "ann"), Relation: "viewer", Object: obj("doc", "d1")})
	for _, x := range []struct {
		mode string
		tok  contract.Token
		want string
	}{{"at_exact_snapshot", t1, "ALLOW"}, {"at_exact_snapshot", t2, "DENY"}, {"at_least_as_fresh", t2, "DENY"},
		{"fully_consistent", "", "DENY"}, {"minimize_latency", "", "DENY"}} {
		d, err := inst.Check(ctx, q, contract.Consistency{"mode": x.mode}, x.tok)
		if err != nil || d["verdict"] != x.want {
			t.Errorf("%s: got %v %v, want %s", x.mode, d["verdict"], err, x.want)
		}
	}
	if _, err := inst.Check(ctx, q, contract.Consistency{"mode": "at_exact_snapshot", "token_ref": "op:0"}, ""); err == nil {
		t.Error("an unresolved token_ref was accepted")
	}
	// An undecodable token is an engine answer, not a harness failure.
	if d, err := inst.Check(ctx, q, contract.Consistency{"mode": "at_exact_snapshot"}, "garbage"); err != nil || d["error"] == nil {
		t.Errorf("garbage token: %v %v", d, err)
	}
}

func TestErrors(t *testing.T) {
	inst := start(t, nil)
	load(t, inst, wildcardModule(), wildcardTuples)
	ctx := testCtx(t)
	class := func(q ir.Query, want string) {
		t.Helper()
		d := mustRun(t, inst, q)[0]
		if d.Error == nil || d.Error.Class != want || d.Verdict != nil {
			t.Errorf("%+v: got %+v, want class %s", q, d.Error, want)
		}
	}
	class(ir.Query{Kind: "check", Subject: subj("user", "a"), Relation: "nothere", Object: obj("doc", "d1")}, "invalid_input")
	class(ir.Query{Kind: "check", Subject: subj("user", "a"), Relation: "viewer", Object: obj("ghost", "d1")}, "invalid_input")
	class(ir.Query{Kind: "check", Subject: &ir.Subject{Type: "user", Wildcard: true}, Relation: "viewer", Object: obj("doc", "d1")}, "unsupported_feature")
	class(ir.Query{Kind: "list_objects", Subject: subj("user", "a"), Relation: "nothere", ObjectType: "doc"}, "invalid_input")
	class(ir.Query{Kind: "list_subjects", Object: obj("doc", "d1"), Relation: "nothere", SubjectType: "user"}, "invalid_input")
	class(ir.Query{Kind: "expand", Object: obj("doc", "d1"), Relation: "nothere"}, "invalid_input")

	// Cyclic data: max depth exceeded is resource_exhausted (cycle_is_error).
	g := ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}},
		{Name: "group", Relations: []ir.RelDef{{Name: "member", Allowed: []ir.SubjRef{{Type: "user"}, {Type: "group", Relation: "member"}}, Expr: this()}}}}}
	load(t, inst, wildcardModule(), nil)
	inst2 := start(t, nil)
	load(t, inst2, g, []ir.Tuple{tup(obj("group", "g1"), "member", ir.Subject{Type: "group", ID: "g2", Relation: "member"}),
		tup(obj("group", "g2"), "member", ir.Subject{Type: "group", ID: "g1", Relation: "member"})})
	d := mustRun(t, inst2, ir.Query{Kind: "check", Subject: subj("user", "a"), Relation: "member", Object: obj("group", "g1")})[0]
	if d.Error == nil || d.Error.Class != "resource_exhausted" {
		t.Errorf("cycle: %+v", d.Error)
	}

	// Model rejections are engine errors with a class.
	bad := ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: "doc", Relations: []ir.RelDef{
		{Name: "aaa", Allowed: []ir.SubjRef{}, Expr: computed("bbb")}, {Name: "bbb", Allowed: []ir.SubjRef{}, Expr: computed("aaa")}}}}}
	_, err := start(t, nil).LoadModel(ctx, mustMap(t, bad))
	var ee *EngineError
	if !errors.As(err, &ee) || ee.Class != "unsupported_feature" {
		t.Errorf("permission cycle: %v", err)
	}

	// Contextual tuples have no translation.
	q := mustMap(t, ir.Query{Kind: "check", Subject: subj("user", "a"), Relation: "viewer", Object: obj("doc", "d1"), ContextualTuples: wildcardTuples})
	if _, err := inst.Check(ctx, q, full, ""); !errors.Is(err, ErrNoTranslation) {
		t.Errorf("contextual tuples: %v", err)
	}
}

// TestCancellation: a cancelled caller is a harness error; an expired deadline
// is a timeout decision.
func TestCancellation(t *testing.T) {
	inst := start(t, nil)
	load(t, inst, wildcardModule(), wildcardTuples)
	q := mustMap(t, ir.Query{Kind: "check", Subject: subj("user", "a"), Relation: "viewer", Object: obj("doc", "d1")})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := inst.Check(ctx, q, full, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	d, err := inst.Check(ctx, q, full, "")
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := d["error"].(map[string]any); e["class"] != "timeout" {
		t.Errorf("deadline: %v", d)
	}
}

func TestCoverage(t *testing.T) {
	q := ir.Query{Kind: "list_objects", Subject: subj("user", "ann"), Relation: "viewer", ObjectType: "doc"}
	cq := ir.Query{Kind: "check", Subject: subj("user", "ann"), Relation: "viewer", Object: obj("doc", "d1")}
	for _, x := range []struct {
		cfg  contract.Config
		path string
		hits bool
	}{
		{contract.Config{}, "lr2", true},
		{contract.Config{"dispatch_cache.enabled": false}, "lr2", false},
		{contract.Config{"experimental_lookup_resources_version": "lr3"}, "lr3", true},
		{contract.Config{"experimental_query_plan": []any{"check", "lr", "ls"}}, "query_plan", true},
		{contract.Config{"dispatch.topology": "cluster_dispatch"}, "lr2", true},
	} {
		inst := start(t, x.cfg)
		load(t, inst, wildcardModule(), wildcardTuples)
		for range 3 {
			mustRun(t, inst, cq)
			mustRun(t, inst, q)
		}
		s, ok := inst.Coverage()
		if !ok {
			t.Fatal("no coverage in-process")
		}
		paths := s.Detail["lookup_resources_paths"].(map[string]int)
		dc := s.Detail["dispatch_cache"].(map[string]any)
		t.Logf("%v: paths %v, dispatch cache %v, cluster %v, dispatched %v", x.cfg, paths, dc, s.Detail["cluster_dispatch_cache"], s.Detail["dispatched_operations"])
		if paths[x.path] != 3 {
			t.Errorf("%v: paths %v, want %s", x.cfg, paths, x.path)
		}
		if hits := dc["hits"].(float64) > 0; hits != x.hits {
			t.Errorf("%v: dispatch cache %v, want hits=%v", x.cfg, dc, x.hits)
		}
		if x.cfg["dispatch.topology"] != nil && s.Detail["cluster_dispatch_cache"].(map[string]any)["misses"].(float64) == 0 {
			t.Errorf("cluster topology never reached the cluster dispatch cache")
		}
		if err := inst.Reset(testCtx(t)); err != nil {
			t.Fatal(err)
		}
		if s, _ := inst.Coverage(); s.Detail["dispatched_operations"] != 0 || s.Detail["dispatch_cache"].(map[string]any)["cost_added_bytes"].(float64) != 0 {
			t.Errorf("Reset kept state: %v", s.Detail)
		}
	}
}

func TestResetEmptiesTheStore(t *testing.T) {
	inst := start(t, nil)
	load(t, inst, wildcardModule(), wildcardTuples)
	if err := inst.Reset(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	q := ir.Query{Kind: "check", Subject: subj("user", "ann"), Relation: "viewer", Object: obj("doc", "d1")}
	if d := mustRun(t, inst, q)[0]; d.Error == nil {
		t.Errorf("the schema survived Reset: %+v", d)
	}
	load(t, inst, wildcardModule(), nil)
	if d := mustRun(t, inst, q)[0]; d.Verdict == nil || *d.Verdict != "DENY" {
		t.Errorf("tuples survived Reset: %+v", d)
	}
}

// TestNoGoroutineLeak runs whole lifecycles in every topology, including a
// stream abandoned at its limit and a cancelled call, and checks that nothing
// is left behind.
func TestNoGoroutineLeak(t *testing.T) {
	// One lifecycle first: package-level workers the engine starts once per
	// process are not leaks of an instance.
	lifecycle := func(cfg contract.Config) {
		ctx := testCtx(t)
		inst, err := New().Start(ctx, ModeInproc, cfg)
		if err != nil {
			t.Fatal(err)
		}
		load(t, inst, wildcardModule(), wildcardTuples)
		mustRun(t, inst, ir.Query{Kind: "check", Subject: subj("user", "ann"), Relation: "viewer", Object: obj("doc", "d1")})
		one := 1
		mustRun(t, inst, ir.Query{Kind: "list_objects", Subject: subj("user", "ann"), Relation: "viewer", ObjectType: "doc", Limit: &one})
		mustRun(t, inst, ir.Query{Kind: "list_subjects", Object: obj("doc", "d1"), Relation: "viewer", SubjectType: "user", Limit: &one})
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, _ = run(cctx, inst, ir.Query{Kind: "list_objects", Subject: subj("user", "ann"), Relation: "viewer", ObjectType: "doc"}, full)
		if err := inst.Reset(ctx); err != nil {
			t.Fatal(err)
		}
		if err := inst.Close(); err != nil {
			t.Fatal(err)
		}
		if err := inst.Close(); err != nil {
			t.Errorf("second Close: %v", err)
		}
	}
	cfgs := []contract.Config{{}, {"dispatch.topology": "cluster_dispatch"}, {"watchable_schema_cache.enabled": true},
		{"experimental_query_plan": []string{"check", "lr", "ls"}}}
	lifecycle(contract.Config{})
	ignore := goleak.IgnoreCurrent()
	for _, cfg := range cfgs {
		lifecycle(cfg)
		if err := goleak.Find(ignore); err != nil {
			t.Errorf("%v: %v", cfg, err)
		}
	}
}

// TestDispatchCacheUnderFullConsistency measures dispatch-cache hits with the
// axis request.consistency=fully_consistent (the campaign baseline) and static
// state: each accepted Stage-0 unit is loaded once, then its queries run three
// times. The cache must be reached with it on and silent with it off.
func TestDispatchCacheUnderFullConsistency(t *testing.T) {
	base := filepath.Join(repoRoot, "bench/stage0/nasty")
	paths, _ := filepath.Glob(filepath.Join(base, "*.unit.json"))
	probes, _ := filepath.Glob(filepath.Join(base, "probes", "*.unit.json"))
	type row struct {
		Unit                  string
		Hits, Misses, Cost    float64
		HitsOff, MissesOff    float64
		CachedOps, DispatchOp int
	}
	var rows []row
	measure := func(u ir.Unit, on bool) (hits, misses, cost float64, cached, dispatched int, ok bool) {
		inst := start(t, contract.Config{"request.consistency": "fully_consistent", "dispatch_cache.enabled": on})
		defer func() { _ = inst.Close() }()
		if _, err := inst.LoadModel(testCtx(t), mustMap(t, u.Module)); err != nil {
			var ee *EngineError
			if !errors.As(err, &ee) {
				t.Fatal(err)
			}
			return
		}
		for _, x := range u.Tuples {
			if _, err := inst.Touch(testCtx(t), tupleMaps(t, []ir.Tuple{x})); err != nil {
				t.Fatal(err)
			}
		}
		for range 3 {
			for _, q := range u.Queries {
				if _, err := run(testCtx(t), inst, q, nil); err != nil { // the axis decides
					t.Fatal(err)
				}
			}
		}
		s, _ := inst.Coverage()
		dc := s.Detail["dispatch_cache"].(map[string]any)
		return dc["hits"].(float64), dc["misses"].(float64), dc["cost_added_bytes"].(float64),
			s.Detail["cached_operations"].(int), s.Detail["dispatched_operations"].(int), true
	}
	withHits := 0
	for _, p := range append(paths, probes...) {
		u := readUnit(t, p)
		r := row{Unit: strings.TrimSuffix(filepath.Base(p), ".unit.json")}
		var ok bool
		if r.Hits, r.Misses, r.Cost, r.CachedOps, r.DispatchOp, ok = measure(u, true); !ok {
			continue
		}
		r.HitsOff, r.MissesOff, _, _, _, _ = measure(u, false)
		if r.Hits > 0 {
			withHits++
		}
		if r.HitsOff != 0 || r.MissesOff != 0 {
			t.Errorf("%s: the disabled cache counted %v hits, %v misses", r.Unit, r.HitsOff, r.MissesOff)
		}
		rows = append(rows, r)
	}
	if withHits == 0 {
		t.Error("no dispatch-cache hit under fully_consistent: the baseline does not reach the cache")
	}
	b, err := json.MarshalIndent(map[string]any{"generated_by": "TestDispatchCacheUnderFullConsistency", "config": "request.consistency=fully_consistent, static state, k=3",
		"units": len(rows), "units_with_hits_cache_on": withHits, "rows": rows}, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d of %d units hit the dispatch cache", withHits, len(rows))
	evidence(t, "dispatch_cache_fully_consistent.json", append(b, '\n'))
}
