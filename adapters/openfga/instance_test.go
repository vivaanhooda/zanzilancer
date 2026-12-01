package openfga

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

func detail(t *testing.T, in contract.Instance) map[string]any {
	t.Helper()
	s, ok := in.Coverage()
	if !ok {
		t.Fatal("no coverage in-process")
	}
	return s.Detail
}

func counter(t *testing.T, in contract.Instance, name string) int64 {
	t.Helper()
	return detail(t, in)[name].(int64)
}

// The tests that read counters must not run in parallel with other instances:
// OpenFGA's metrics are process-wide (package comment).

func TestHigherConsistencyBypassesCheckCache(t *testing.T) {
	in := startInprocT(t, contract.Config{"check_query_cache.enabled": true})
	load(t, in, tiny(), []ir.Tuple{tup("doc", "d1", "viewer", user("u1"))})
	q := check(user("u1"), "viewer", "doc", "d1")
	for range 3 {
		ask(t, in, q, "fully_consistent")
	}
	if n := counter(t, in, "check_cache_hits"); n != 0 {
		t.Errorf("fully_consistent hit the cache %d times", n)
	}
	for range 3 {
		ask(t, in, q, "minimize_latency")
	}
	if n := counter(t, in, "check_cache_hits"); n == 0 {
		t.Error("minimize_latency never hit the cache")
	}
	// After a delete the cached answer is stale. Order matters: a
	// fully_consistent read skips the cache but refreshes the entry.
	if _, err := in.Delete(t.Context(), []contract.Tuple{mapOf(t, tup("doc", "d1", "viewer", user("u1")))}); err != nil {
		t.Fatal(err)
	}
	if got := verdict(ask(t, in, q, "minimize_latency")[0]); got != "ALLOW" {
		t.Errorf("minimize_latency within the TTL: %s, want the stale ALLOW", got)
	}
	if got := verdict(ask(t, in, q, "fully_consistent")[0]); got != "DENY" {
		t.Errorf("fully_consistent after delete: %s", got)
	}
}

// The query cache answers repeats first, so the iterator cache needs a config
// of its own (found by the reachability probe).
func TestIteratorCacheConfig(t *testing.T) {
	members := []ir.Tuple{tup("doc", "d1", "viewer", ir.Subject{Type: "group", ID: "g1", Relation: "member"}),
		tup("group", "g1", "member", user("u1"))}
	for _, c := range []struct {
		cfg  contract.Config
		hits bool
	}{
		{contract.Config{"check_iterator_cache.enabled": true, "list_objects_iterator_cache.enabled": true}, true},
		{nil, false},
	} {
		in := startInprocT(t, c.cfg)
		load(t, in, tiny(), members)
		var n int64
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			ask(t, in, check(user("u1"), "viewer", "doc", "d1"), "")
			if n = counter(t, in, "iterator_cache_hits"); n > 0 || !c.hits && time.Until(deadline) < 4500*time.Millisecond {
				break // entries are filled in the background
			}
		}
		if (n > 0) != c.hits {
			t.Errorf("%v: %d iterator cache hits", c.cfg, n)
		}
		_ = in.Close()
	}
}

func TestCoverageCountsPlannerAndResets(t *testing.T) {
	in := startInprocT(t, nil)
	g := newGen(7)
	selected := false
	for range 60 {
		m, tuples, queries := g.unit()
		if _, err := ir.Stratify(m); err != nil {
			continue
		}
		if err := in.Reset(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := detail(t, in)["planner_keys"].(int); n != 0 {
			t.Fatalf("%d planner keys survive a Reset", n)
		}
		if _, err := in.LoadModel(t.Context(), mapOf(t, m)); err != nil {
			continue
		}
		load(t, in, m, tuples)
		for _, q := range queries {
			ask(t, in, q, "")
		}
		for _, n := range detail(t, in)["planner_strategies"].(map[string]any) {
			selected = selected || n.(int) > 0
		}
	}
	if !selected {
		t.Error("no planner selection seen")
	}
}

func TestPlannerReflection(t *testing.T) {
	b := &inproc{settings: mustResolve(t, nil)}
	if err := b.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.close() }()
	if _, err := plannerSelections(b.srv); err != nil {
		t.Error(err)
	}
}

func mustResolve(t *testing.T, cfg contract.Config) *settings {
	t.Helper()
	s, err := resolve(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLimitsAndPartiality(t *testing.T) {
	in := startInprocT(t, nil)
	var tuples []ir.Tuple
	for i := range 7 {
		tuples = append(tuples, tup("doc", fmt.Sprintf("d%d", i), "viewer", user("u1")))
	}
	load(t, in, tiny(), tuples)
	u := user("u1")
	q := mapOf(t, ir.Query{Kind: "list_objects", Subject: &u, Relation: "viewer", ObjectType: "doc"})
	for _, streaming := range []bool{false, true} {
		for limit, want := range map[int]string{0: "7 complete", 3: "3 limited", 7: "7 complete", 9: "7 complete"} {
			d, err := in.ListObjects(t.Context(), q, contract.Page{Limit: limit, Streaming: streaming}, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			dec, err := fromMap[ir.Decision](d)
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%d %s", len(dec.Enum.Items), dec.Enum.Partiality); got != want {
				t.Errorf("streaming %v, limit %d: %s, want %s", streaming, limit, got, want)
			}
		}
	}
}

func TestMayUnderfill(t *testing.T) {
	for _, c := range []struct {
		n    int
		cap  uint32
		took time.Duration
		want bool
	}{{999, 1000, 0, false}, {1000, 1000, 0, true}, {5000, 0, 0, false}, {1, 1000, 2600 * time.Millisecond, false}, {1, 1000, 2700 * time.Millisecond, true}} {
		if got := mayUnderfill(c.n, c.cap, c.took, 3*time.Second); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func condModel() ir.Module {
	m := tiny()
	m.Types[2].Relations[0].Allowed = []ir.SubjRef{{Type: "user", Condition: "cond"}, {Type: "user"}}
	m.Conditions = []ir.CondDef{{Name: "cond", Params: []ir.CondParam{{Name: "a", Type: "int"}},
		Body: ir.BoolExpr{Op: "==", Args: []ir.BoolExpr{{Param: "a"}, {Lit: json.RawMessage("1")}}}}}
	return m
}

func conditioned(cx ir.Context) ir.Tuple {
	x := tup("doc", "d1", "viewer", user("u1"))
	x.Condition = &ir.TupleCondition{Name: "cond", Context: cx}
	return x
}

func TestContextAndContextualTuples(t *testing.T) {
	in := startInprocT(t, nil)
	load(t, in, condModel(), []ir.Tuple{conditioned(nil)})
	q := check(user("u1"), "viewer", "doc", "d1")
	for cx, want := range map[string]string{"1": "ALLOW", "2": "DENY", "": "ERROR(invalid_input)"} {
		if q.Context = nil; cx != "" {
			q.Context = ir.Context{"a": json.RawMessage(cx)}
		}
		ds := ask(t, in, q, "")
		if got := verdict(ds[0]); got != want {
			t.Errorf("a=%s: %s, want %s", cx, got, want)
		}
		// A per-item error equals a whole-request error.
		b := ask(t, in, ir.Query{Kind: "batch_check", Items: []ir.Query{q, check(user("u2"), "viewer", "doc", "d1")}}, "")
		if verdict(b[0]) != want || verdict(b[1]) != "DENY" || b[0].API != apiBatchItem {
			t.Errorf("a=%s: batch %s, %s", cx, verdict(b[0]), verdict(b[1]))
		}
		if e := ds[0].Error; e != nil && (e.EngineCode != "Code(2000):missing context parameters" || b[0].Error.EngineCode != e.EngineCode) {
			t.Errorf("engine codes %q, batch %q", e.EngineCode, b[0].Error.EngineCode)
		}
	}
	q = check(user("u9"), "viewer", "doc", "d1")
	q.ContextualTuples = []ir.Tuple{tup("doc", "d1", "viewer", user("u9"))}
	if got := verdict(ask(t, in, q, "")[0]); got != "ALLOW" {
		t.Errorf("contextual tuple: %s", got)
	}
	if got := verdict(ask(t, in, ir.Query{Kind: "batch_check", Items: []ir.Query{q}}, "")[0]); got != "ALLOW" {
		t.Errorf("contextual tuple in a batch item: %s", got)
	}
	// Tuple context wins over request context (contracts/v3 rule 9).
	if err := in.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	load(t, in, condModel(), []ir.Tuple{conditioned(ir.Context{"a": json.RawMessage("1")})})
	q = check(user("u1"), "viewer", "doc", "d1")
	q.Context = ir.Context{"a": json.RawMessage("2")}
	if got := verdict(ask(t, in, q, "")[0]); got != "ALLOW" {
		t.Errorf("tuple context 1, request context 2: %s", got)
	}
}

func TestContextNumbersMustBeExact(t *testing.T) {
	for raw, ok := range map[string]bool{"1": true, "9007199254740992": true, "9007199254740993": false, `{"x":[9007199254740993]}`: false, "0.1": true, `"9007199254740993"`: true} {
		if _, err := toStruct(ir.Context{"a": json.RawMessage(raw)}); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestWriteSemantics(t *testing.T) {
	in := startInprocT(t, nil)
	plain := tup("doc", "d1", "viewer", user("u1"))
	// First write wins; the refused duplicate does not stop the last tuple.
	bad := load(t, in, condModel(), []ir.Tuple{plain, plain, tup("doc", "d2", "viewer", user("u1"))})
	if len(bad) != 1 || bad[0].Index != 1 || bad[0].Class != "invalid_input" {
		t.Errorf("rejections %+v", bad)
	}
	if got := verdict(ask(t, in, check(user("u1"), "viewer", "doc", "d2"), "")[0]); got != "ALLOW" {
		t.Errorf("tuple after the refused one: %s", got)
	}
	if tok, err := in.Touch(t.Context(), []contract.Tuple{mapOf(t, plain)}); err != nil || tok != "" {
		t.Errorf("touch of an equal tuple: %q, %v", tok, err)
	}
	var rej *Rejection
	if _, err := in.Touch(t.Context(), []contract.Tuple{mapOf(t, conditioned(nil))}); !errors.As(err, &rej) || rej.EngineCode != "Aborted" {
		t.Errorf("touch with another condition: %v", err)
	}
	if _, err := in.Delete(t.Context(), []contract.Tuple{mapOf(t, conditioned(nil))}); err != nil {
		t.Errorf("delete by key: %v", err)
	}
	if _, err := in.Delete(t.Context(), []contract.Tuple{mapOf(t, plain)}); !errors.As(err, &rej) || rej.Op != "delete" {
		t.Errorf("delete of a missing tuple: %v", err)
	}
}

func TestUnsupportedConsistency(t *testing.T) {
	in := startInprocT(t, nil)
	load(t, in, tiny(), nil)
	q := check(user("u1"), "viewer", "doc", "d1")
	for _, mode := range []string{"at_least_as_fresh", "at_exact_snapshot"} {
		if got := verdict(ask(t, in, q, mode)[0]); got != "ERROR(unsupported_feature)" {
			t.Errorf("%s: %s", mode, got)
		}
		if ds := ask(t, in, ir.Query{Kind: "batch_check", Items: []ir.Query{q, q}}, mode); len(ds) != 2 || ds[1].Error == nil {
			t.Errorf("%s: batch %+v", mode, ds)
		}
	}
}

func TestExpand(t *testing.T) {
	in := startInprocT(t, nil)
	m := withRelation("x", union(computed("viewer"), this))
	load(t, in, m, []ir.Tuple{tup("doc", "d1", "x", user("u2")), tup("doc", "d1", "x", user("u1"))})
	d := ask(t, in, ir.Query{Kind: "expand", Relation: "x", Object: &ir.ObjectRef{Type: "doc", ID: "d1"}}, "")[0]
	got, _ := json.Marshal(d.ExpandTree)
	want := `{"kind":"union","children":[{"kind":"leaf_computed","object":{"type":"doc","id":"d1"},"relation":"viewer"},` +
		`{"kind":"leaf_subjects","object":{"type":"doc","id":"d1"},"relation":"x","subjects":[{"type":"user","id":"u1"},{"type":"user","id":"u2"}]}]}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestResetIsEmptyAndCold(t *testing.T) {
	in := startInprocT(t, contract.Config{"check_query_cache.enabled": true})
	answers(t, in)
	if err := in.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Check(t.Context(), mapOf(t, check(user("u1"), "viewer", "doc", "d1")), nil, ""); err == nil {
		t.Error("the model survived a Reset")
	}
	load(t, in, tiny(), nil)
	if got := verdict(ask(t, in, check(user("u1"), "viewer", "doc", "d1"), "")[0]); got != "DENY" {
		t.Errorf("tuples or cached answers survived a Reset: %s", got)
	}
	if n := counter(t, in, "check_cache_hits"); n != 0 {
		t.Errorf("%d cache hits right after a Reset", n)
	}
}

// TestInstancesAreIndependent: no state leaks between Starts, also under -race.
func TestInstancesAreIndependent(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 8 {
		in := startInprocT(t, contract.Config{"check_query_cache.enabled": i%2 == 0})
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := user(fmt.Sprintf("u%d", i))
			load(t, in, tiny(), []ir.Tuple{tup("doc", "d1", "viewer", s)})
			for j := range 8 {
				want := "DENY"
				if i == j {
					want = "ALLOW"
				}
				if got := verdict(ask(t, in, check(user(fmt.Sprintf("u%d", j)), "viewer", "doc", "d1"), "")[0]); got != want {
					t.Errorf("instance %d, user %d: %s", i, j, got)
				}
			}
		}()
	}
	wg.Wait()
}

func TestHarnessFailuresAreGoErrors(t *testing.T) {
	in := startInprocT(t, nil)
	load(t, in, tiny(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d, err := in.Check(ctx, mapOf(t, check(user("u1"), "viewer", "doc", "d1")), nil, ""); err == nil {
		t.Errorf("cancelled caller got %v", d)
	}
	if _, err := in.Check(t.Context(), contract.Query{"kind": "check", "surprise": 1}, nil, ""); err == nil {
		t.Error("an unknown query field was accepted")
	}
	if _, err := in.Expand(t.Context(), mapOf(t, check(user("u1"), "viewer", "doc", "d1")), nil, ""); err == nil {
		t.Error("expand took a check query")
	}
}

func TestErrorClassification(t *testing.T) {
	for _, c := range []struct {
		code  uint32
		msg   string
		class string
		name  string
	}{
		{2000, "tuple is missing context parameters '[x]'", "invalid_input", "Code(2000):missing context parameters"},
		{2000, "other", "invalid_input", "Code(2000)"},
		{2002, "too complex", "resource_exhausted", "Code(2002)"},
		{2056, "x: potential loop", "unsupported_feature", "Code(2056):potential loop"},
		{2056, "something new", "invalid_input", "Code(2056)"},
		{4004, "deadline", "timeout", "Code(4004)"},
		{uint32(codes.Unimplemented), "unknown method", "unsupported_feature", "Unimplemented"},
		{9999, "unmapped", "internal", "Code(9999)"},
	} {
		if d := decisionError(codeName(c.code), c.msg); d.Class != c.class || d.EngineCode != c.name {
			t.Errorf("%d %q: %+v", c.code, c.msg, d)
		}
	}
	if st, err := engineStatus(t.Context(), status.Error(codes.Unavailable, "gone")); err == nil || st != nil {
		t.Error("a lost connection passed for an answer")
	}
	if st, err := engineStatus(t.Context(), context.DeadlineExceeded); err != nil || st.Code() != codes.DeadlineExceeded {
		t.Errorf("engine timeout: %v, %v", st, err)
	}
}

// TestDepthLimitIsAnError: a lower resolve_node_limit turns an answer into
// resource_exhausted, never into another answer.
func TestDepthLimitIsAnError(t *testing.T) {
	m := tiny()
	m.Types[1].Relations[0].Allowed = append(m.Types[1].Relations[0].Allowed, ir.SubjRef{Type: "group", Relation: "member"})
	m.Types[1].Relations[0].Expr = exclude(this, computed("banned"))
	m.Types[1].Relations = append(m.Types[1].Relations, ir.RelDef{Name: "banned", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: this})
	tuples := []ir.Tuple{tup("group", "g0", "member", user("u1"))}
	for i := range 12 {
		tuples = append(tuples, tup("group", fmt.Sprintf("g%d", i+1), "member", ir.Subject{Type: "group", ID: fmt.Sprintf("g%d", i), Relation: "member"}))
	}
	for limit, want := range map[int]string{5: "ERROR(resource_exhausted)", 100: "ALLOW"} {
		in := startInprocT(t, contract.Config{"resolve_node_limit": limit})
		load(t, in, m, tuples)
		if got := verdict(ask(t, in, check(user("u1"), "member", "group", "g12"), "")[0]); got != want {
			t.Errorf("limit %d: %s, want %s", limit, got, want)
		}
	}
}
