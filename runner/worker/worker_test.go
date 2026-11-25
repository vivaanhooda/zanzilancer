package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/adapters/ref"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// The test binary is its own worker. Its "engine" is the reference, plus
// subjects that make a Check misbehave.
func TestMain(m *testing.M) {
	MaybeChildCleanup(func(e ir.EngineRef) (contract.Adapter, bool) {
		if e.Version == "absent" {
			return nil, false
		}
		return double{ref.NewAt("test")}, true
	}, func(context.Context) error {
		// Leaves a mark.
		return os.WriteFile(os.Getenv("ZL_TEST_CLEANUP_MARK"), nil, 0o600)
	})
	os.Exit(m.Run())
}

// refusal is an adapter's typed refusal, as the real adapters define them.
type refusal struct{ code string }

func (r *refusal) Error() string { return "engine refused " + r.code }
func (r *refusal) EngineRefusal() ir.DecisionError {
	return ir.DecisionError{Class: "invalid_input", EngineCode: r.code}
}

// Write refuses a tuple whose subject is "refused", after applying the
// others (OpenFGA is not atomic), wrapped as an adapter would.
func (i *instance) Write(ctx context.Context, ts []contract.Tuple) (contract.Token, error) {
	for _, t := range ts {
		if t["subject"].(map[string]any)["id"] == "refused" {
			return "", fmt.Errorf("adapter: %w", errors.Join(errors.New("1 of 1"), &refusal{"BAD_TUPLE"}))
		}
	}
	return i.Instance.Write(ctx, ts)
}

type double struct{ contract.Adapter }

func (d double) Start(ctx context.Context, mode string, cfg contract.Config) (contract.Instance, error) {
	if cfg["start"] == "fails" {
		return nil, errors.New("no")
	}
	in, err := d.Adapter.Start(ctx, "inproc", nil) // "container" runs in process too
	return &instance{Instance: in}, err
}

type instance struct {
	contract.Instance
	calls []string
}

var hog [][]byte

func (i *instance) Check(ctx context.Context, q contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	s := q["subject"].(map[string]any)["id"]
	switch s {
	case "sleep":
		time.Sleep(time.Hour)
	case "child": // a helper process that outlives the engine call
		_ = exec.Command("sleep", "3600").Run()
	case "alloc":
		for {
			b := make([]byte, 16<<20)
			for n := range b {
				b[n] = 1
			}
			hog = append(hog, b)
			time.Sleep(5 * time.Millisecond)
		}
	case "memenv":
		if os.Getenv(EnvEngineMemoryMiB) != "333" {
			os.Exit(8)
		}
	case "exit":
		os.Exit(7)
	case "panic":
		panic("engine bug")
	case "goerror":
		return nil, errors.New("adapter bug")
	}
	i.calls = append(i.calls, s.(string))
	return i.Instance.Check(ctx, q, c, tok)
}

// LoadModel and Reset must not happen between a base unit and its co-located
// units; the first call of the instance is LoadModel.
func (i *instance) LoadModel(ctx context.Context, m contract.Module) (string, error) {
	if len(i.calls) > 0 {
		os.Exit(9)
	}
	return i.Instance.LoadModel(ctx, m)
}

const unitJSON = `{"unit_version":"zl-unit/3","unit_id":"u_0000000000000001","seed":1,
"module":{"ir_version":"zl-ir/3","types":[{"name":"user","relations":[]},{"name":"doc","relations":[{"name":"viewer","allowed":[{"type":"user"}],"expr":{"op":"this"}}]}]},
"tuples":[{"object":{"type":"doc","id":"d"},"relation":"viewer","subject":{"type":"user","id":"a"}}],
"opseq":[{"op":"query","query":{"kind":"check","subject":{"type":"user","id":"b"},"relation":"viewer","object":{"type":"doc","id":"d"}}},
 {"op":"write","tuples":[{"object":{"type":"doc","id":"d"},"relation":"viewer","subject":{"type":"user","id":"b"}}]},
 {"op":"advance_clock","advance_ns":5},
 {"op":"delete","tuples":[{"object":{"type":"doc","id":"d"},"relation":"viewer","subject":{"type":"user","id":"b"}}]},
 {"op":"barrier","token_ref":"op:1"}],
"queries":[{"kind":"check","subject":{"type":"user","id":"b"},"relation":"viewer","object":{"type":"doc","id":"d"},"consistency":{"mode":"at_exact_snapshot","token_ref":"op:1"}},
 {"kind":"batch_check","items":[{"kind":"check","subject":{"type":"user","id":"a"},"relation":"viewer","object":{"type":"doc","id":"d"}},{"kind":"check","subject":{"type":"user","id":"b"},"relation":"viewer","object":{"type":"doc","id":"d"}}]},
 {"kind":"list_objects","subject":{"type":"user","id":"a"},"relation":"viewer","object_type":"doc"}],
"admitted_stratified":true,"provenance":{"generator":"handwritten","generator_rules":[],"shape_vector":{"operators":{},"max_depth":1,"recursion":"none","wildcard":"none","condition":"none","fanout":"f1","query_class":[]},"derived_from_bug":false},"ir_tier":"portable"}`

func unit(t *testing.T) ir.Unit {
	t.Helper()
	var u ir.Unit
	if err := json.Unmarshal([]byte(unitJSON), &u); err != nil {
		t.Fatal(err)
	}
	return u
}

// checkUnit asks one check by the given subject.
func checkUnit(t *testing.T, subject string) ir.Unit {
	u := unit(t)
	u.Opseq = nil
	q := u.Queries[1].Items[0]
	q.Subject = &ir.Subject{Type: "user", ID: subject}
	u.Queries = []ir.Query{q}
	return u
}

func job(u ir.Unit) Job {
	return Job{Engine: ir.EngineRef{Name: "toy", Version: "x", Mode: "inproc"}, K: 3, ClockMode: "injected", Base: u}
}

var generous = Limits{Wall: time.Minute, RSSMiB: 4096}

func pool(t *testing.T) *Pool {
	t.Helper()
	p, err := NewPool(4)
	if err != nil {
		t.Fatal(err)
	}
	p.Poll = 20 * time.Millisecond
	return p
}

func runJob(t *testing.T, p *Pool, j Job, l Limits) ([][]Answer, Failure) {
	t.Helper()
	rs, f, err := p.Run(context.Background(), j, l)
	if err != nil {
		t.Fatal(err)
	}
	out := make([][]Answer, len(rs))
	for i, r := range rs {
		if r.Refused != nil {
			t.Fatalf("unit %d refused: %+v", i, r.Refused)
		}
		out[i] = r.Answers
	}
	return out, f
}

func TestOrderTokensAndState(t *testing.T) {
	u := unit(t)
	got, fail := runJob(t, pool(t), job(u), generous)
	if fail != "" {
		t.Fatal(fail)
	}
	a := got[0]
	// 3 opseq + 3 checks + 3×2 batch items + 3 lists
	if len(a) != 15 {
		t.Fatalf("%d answers", len(a))
	}
	verdicts := ""
	for _, x := range a[:12] {
		verdicts += (*x.Decision.Verdict)[:1]
	}
	// b is denied before the write, allowed in the snapshot after it, and
	// denied again in the final state; a is always allowed.
	if verdicts != "DDD"+"AAA"+"ADADAD" {
		t.Fatal(verdicts)
	}
	if a[0].Source != "opseq" || a[0].OpCursor != 0 || a[3].Source != "final" || a[3].OpCursor != 5 || a[3].Repeat != 1 || a[5].Repeat != 3 {
		t.Fatalf("%+v %+v", a[0].Slot, a[3].Slot)
	}
	if a[7].Item != 1 || a[7].API != "batch_check_item" {
		t.Fatalf("%+v", a[7].Slot)
	}
	// The snapshot query is tagged with op 1's token; the barrier puts the same
	// token in effect for the queries after it.
	if *a[3].Token != *a[6].Token || *a[0].Token == *a[3].Token {
		t.Fatal(*a[0].Token, *a[3].Token, *a[6].Token)
	}
	if *a[3].ClockNS-*a[0].ClockNS != 5 {
		t.Fatal("clock did not advance by 5 ns")
	}
}

func TestWallClockMode(t *testing.T) {
	j := job(checkUnit(t, "a"))
	j.ClockMode = "wall"
	a, _ := runJob(t, pool(t), j, generous)
	if a[0][0].ClockNS != nil || a[0][0].Decision.Error != nil {
		t.Fatal("clock recorded in wall mode")
	}
	a, _ = runJob(t, pool(t), func() Job { j := job(unit(t)); j.ClockMode = "wall"; return j }(), generous)
	if a[0][0].Decision.Error != nil || a[0][3].Decision.Error == nil || a[0][3].Decision.Error.Class != "harness" {
		t.Fatal("advance_clock without an injected clock must end in harness errors")
	}
}

func TestCoLocatedRunsInTheSameInstance(t *testing.T) {
	j := job(unit(t))
	d := unit(t)
	d.UnitID = "u_0000000000000002"
	d.Queries = append(d.Queries[:1:1], checkUnit(t, "b").Queries...)
	j.CoLocated = []ir.Unit{d}
	got, fail := runJob(t, pool(t), j, generous)
	if fail != "" || len(got) != 2 || len(got[1]) != 6 {
		t.Fatal(fail, len(got))
	}
	// State carried over: b's snapshot is ALLOW, b now is DENY.
	if *got[1][0].Decision.Verdict != "ALLOW" || *got[1][3].Decision.Verdict != "DENY" || got[1][0].Source != "final" || got[1][0].OpCursor != 5 {
		t.Fatalf("%+v", got[1])
	}
}

func TestLimitsAndCrashes(t *testing.T) {
	p := pool(t)
	for _, c := range []struct {
		subject string
		lim     Limits
		want    Failure
	}{
		{"sleep", Limits{700 * time.Millisecond, 4096}, FailWall},
		{"child", Limits{700 * time.Millisecond, 4096}, FailWall},
		{"alloc", Limits{time.Minute, 200}, FailRSS},
		{"exit", generous, FailCrash},
		{"panic", generous, FailCrash},
	} {
		t.Run(c.subject, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			a, fail := runJob(t, p, job(checkUnit(t, c.subject)), c.lim)
			if fail != c.want || time.Since(start) > 30*time.Second {
				t.Fatalf("%q after %v", fail, time.Since(start))
			}
			if len(a[0]) != 3 {
				t.Fatalf("%d answers", len(a[0]))
			}
			for _, x := range a[0] {
				want := ir.Decision{API: "check", RawSHA256: emptySHA, Error: &ir.DecisionError{Class: "harness"}}
				if !reflect.DeepEqual(x.Decision, want) || x.LatencyUS != 0 || x.Token != nil || x.ClockNS != nil {
					t.Fatalf("more than the class: %+v", x)
				}
			}
			// The pool carries on.
			if b, f := runJob(t, p, job(checkUnit(t, "a")), generous); f != "" || *b[0][0].Decision.Verdict != "ALLOW" {
				t.Fatal("pool is broken after a kill")
			}
		})
	}
}

func TestGoErrorIsHarnessForThatQueryOnly(t *testing.T) {
	u := checkUnit(t, "goerror")
	u.Queries = append(u.Queries, checkUnit(t, "a").Queries...)
	a, fail := runJob(t, pool(t), job(u), generous)
	if fail != "" || a[0][0].Decision.Error.Class != "harness" || *a[0][3].Decision.Verdict != "ALLOW" {
		t.Fatalf("%v %+v", fail, a)
	}
}

func TestFailedStart(t *testing.T) {
	j := job(checkUnit(t, "a"))
	j.Config = contract.Config{"start": "fails"}
	a, fail := runJob(t, pool(t), j, generous)
	if fail != "" || a[0][0].Decision.Error.Class != "harness" {
		t.Fatal(fail)
	}
}

func TestCancelledContextRecordsNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	a, _, err := pool(t).Run(ctx, job(checkUnit(t, "sleep")), generous)
	if err == nil || a != nil {
		t.Fatal("a cancelled job returned answers")
	}
}

// A refused write refuses the unit and every unit co-located with it; it is
// neither a harness error nor an answer. A plain Go error stays a harness error.
func TestRefusal(t *testing.T) {
	u := unit(t)
	u.Opseq[1].Tuples[0].Subject.ID = "refused"
	j := job(u)
	d := unit(t)
	d.UnitID = "u_0000000000000002"
	j.CoLocated = []ir.Unit{d}
	rs, fail, err := pool(t).Run(context.Background(), j, generous)
	if err != nil || fail != "" || len(rs) != 2 {
		t.Fatal(rs, fail, err)
	}
	for _, r := range rs {
		if r.Refused == nil || r.Refused.EngineCode != "BAD_TUPLE" || len(r.Answers) != 0 {
			t.Fatalf("%+v", r)
		}
	}
	// The same position failing with an error that is not a refusal.
	u.Opseq[1].Tuples[0].Subject.ID, u.Opseq[1].Tuples[0].Relation = "b", "nope"
	got, _ := runJob(t, pool(t), job(u), generous)
	if got[0][3].Decision.Error == nil || got[0][3].Decision.Error.Class != "harness" {
		t.Fatalf("%+v", got[0][3])
	}
}

// After a container-mode worker is killed, the binary runs again in cleanup
// mode, with the memory limit in its environment.
func TestCleanupAfterKill(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	t.Setenv("ZL_TEST_CLEANUP_MARK", mark)
	j := job(checkUnit(t, "a"))
	j.Engine.Mode = "container"
	if _, fail := runJob(t, pool(t), j, generous); fail != "" {
		t.Fatal(fail)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("cleanup ran after a worker that ended normally")
	}
	j = job(checkUnit(t, "sleep"))
	j.Engine.Mode = "container"
	if _, fail := runJob(t, pool(t), j, Limits{700 * time.Millisecond, 333}); fail != FailWall {
		t.Fatal(fail)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatal("no cleanup after the kill")
	}
	// Workers see the memory limit their engine container must get.
	if _, fail := runJob(t, pool(t), job(checkUnit(t, "memenv")), Limits{time.Minute, 333}); fail != "" {
		t.Fatal("limit not passed on")
	}
}

func TestToolCommitMismatch(t *testing.T) {
	// The test binary has no stamp, so it accepts any commit; a stamped binary
	// compares (see child). Here: the description carries the stamp.
	d, err := pool(t).Describe(context.Background(), ir.EngineRef{Name: "toy", Version: "x"}, "abc", generous)
	if err != nil || d.Tool != SelfStamp() {
		t.Fatal(d, err)
	}
}

func TestDescribe(t *testing.T) {
	d, err := pool(t).Describe(context.Background(), ir.EngineRef{Name: "toy", Version: "x"}, "", generous)
	if err != nil || d.Name != "toy" || d.Version != "ref-test" || len(d.Profile.Axes) != 1 {
		t.Fatal(d, err)
	}
	if _, err := pool(t).Describe(context.Background(), ir.EngineRef{Name: "toy", Version: "absent"}, "", generous); err == nil {
		t.Fatal("absent engine described")
	}
}

// acquire never holds more than two containers and one database (D7).
func TestContainerConcurrency(t *testing.T) {
	p, _ := NewPool(8)
	short := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 50*time.Millisecond)
	}
	take := func(j Job) (func(), error) {
		ctx, cancel := short()
		defer cancel()
		return p.acquire(ctx, j)
	}
	c := Job{Engine: ir.EngineRef{Mode: "container"}}
	db := Job{Engine: ir.EngineRef{Mode: "container", Backend: "postgres"}}
	in := Job{Engine: ir.EngineRef{Mode: "inproc"}}
	r1, err1 := take(db)
	r2, err2 := take(c)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if _, err := take(c); err == nil {
		t.Fatal("third container")
	}
	if _, err := take(db); err == nil {
		t.Fatal("second database")
	}
	if r, err := take(in); err != nil {
		t.Fatal("in-process worker blocked by containers")
	} else {
		r()
	}
	r2()
	if _, err := take(db); err == nil {
		t.Fatal("second database")
	}
	r1()
	if r, err := take(db); err != nil {
		t.Fatal("slots were not released")
	} else {
		r()
	}
	if !usesDatabase(Job{Config: contract.Config{"datastore.engine": "postgres"}}) || usesDatabase(Job{Config: contract.Config{"datastore.engine": "memory"}}) {
		t.Fatal("datastore.engine axis")
	}
}
