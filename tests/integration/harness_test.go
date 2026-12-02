package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/adapters/ref"
	"github.com/VivaanHooda/zanzilancer/core/generate"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner"
	"github.com/VivaanHooda/zanzilancer/runner/manifest"
	"github.com/VivaanHooda/zanzilancer/runner/store"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

const commit = "00112233445566778899aabbccddeeff00112233"

var cleanTool = manifest.Tool{Commit: commit, Known: true}

// The test binary is its own worker.
func TestMain(m *testing.M) {
	worker.MaybeChild(func(e ir.EngineRef) (contract.Adapter, bool) {
		a := ref.NewAt(commit)
		switch e.Version {
		case "ref-" + commit:
			return a, true
		case "seeded-" + commit:
			return faulty{a, e.Version, flip}, true
		case "double-" + commit: // any engine name; test stores only
			return renamed{faulty{a, e.Version, misbehave}, e.Name, ""}, true
		case "v1.0.5", "v2.0.0": // a versioned double whose profile covers 1.0.x
			return renamed{faulty{a, e.Version, misbehave}, e.Name, ">=1.0.0 <1.1.0"}, true
		}
		return nil, false
	})
	os.Exit(m.Run())
}

// faulty is the reference with a wrapped Check.
type faulty struct {
	contract.Adapter
	version string
	check   func(contract.Query, contract.Decision)
}

func (f faulty) Version() string { return f.version }

func (f faulty) Start(ctx context.Context, mode string, c contract.Config) (contract.Instance, error) {
	in, err := f.Adapter.Start(ctx, mode, c)
	return faultyInstance{in, f.check}, err
}

type faultyInstance struct {
	contract.Instance
	check func(contract.Query, contract.Decision)
}

// refusal is an adapter's typed refusal of a write (worker.Refusal).
type refusal struct{}

func (refusal) Error() string { return "engine refused the tuple" }
func (refusal) EngineRefusal() ir.DecisionError {
	return ir.DecisionError{Class: "invalid_input", EngineCode: "TEST_REFUSED"}
}

// Write refuses any tuple whose subject id is "refused", after applying the
// others, as OpenFGA does; the adapter wraps it.
func (f faultyInstance) Write(ctx context.Context, ts []contract.Tuple) (contract.Token, error) {
	var keep []contract.Tuple
	refused := false
	for _, t := range ts {
		if t["subject"].(map[string]any)["id"] == "refused" {
			refused = true
			continue
		}
		keep = append(keep, t)
	}
	if !refused {
		return f.Instance.Write(ctx, ts)
	}
	if len(keep) > 0 {
		if _, err := f.Instance.Write(ctx, keep); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("double: 1 tuple rejected: %w", refusal{})
}

func (f faultyInstance) Check(ctx context.Context, q contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	d, err := f.Instance.Check(ctx, q, c, tok)
	f.check(q, d)
	return d, err
}

// flip is the injected fault: every denied Check is allowed.
func flip(_ contract.Query, d contract.Decision) {
	if d["verdict"] == "DENY" {
		d["verdict"] = "ALLOW"
	}
}

var hog [][]byte

// misbehave breaks the limits for two subjects.
func misbehave(q contract.Query, _ contract.Decision) {
	switch q["subject"].(map[string]any)["id"] {
	case "sleeper":
		time.Sleep(time.Hour)
	case "hog":
		for {
			b := make([]byte, 16<<20)
			for i := range b {
				b[i] = 1
			}
			hog = append(hog, b)
			time.Sleep(5 * time.Millisecond)
		}
	}
}

// renamed gives a test double another engine's name.
type renamed struct {
	faulty
	name   string
	vrange string // version_range of the profile, if not the reference's
}

func (r renamed) Name() string { return r.name }
func (r renamed) Profile() contract.Profile {
	p := r.faulty.Profile()
	p["engine"] = r.name
	if r.vrange != "" {
		p["version_range"] = r.vrange
	}
	return p
}

// size is the number of units of an in-process test. Race-built workers are an
// order of magnitude slower, so under -race a prefix of the same seeded units
// runs; TestCommandLine always runs its 200 units, in a normal binary.
func size(n, underRace, full int) int {
	switch {
	case os.Getenv("ZL_FULL") != "":
		return full
	case raceEnabled:
		return underRace
	}
	return n
}

// generated returns n distinct seeded units for the reference engine.
func generated(t *testing.T, seed uint64, n int) []ir.Unit {
	t.Helper()
	prof, err := ref.ProfileTyped()
	if err != nil {
		t.Fatal(err)
	}
	p, err := generate.ArmPolicy(generate.ArmNames()[0], generate.FromProfile(prof))
	if err != nil {
		t.Fatal(err)
	}
	p.Arms = generate.Arms{ShapeCovering: true, Witness: true, StateSeq: true}
	g, rng := generate.New(), rand.New(rand.NewPCG(seed, 1))
	seen := map[string]bool{}
	var out []ir.Unit
	for len(out) < n {
		u, err := g.Next(rng, p)
		if err != nil {
			t.Fatal(err)
		}
		if !seen[u.UnitID] {
			seen[u.UnitID] = true
			out = append(out, u)
		}
	}
	return out
}

func encode(t *testing.T, u ir.Unit) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(u); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// lab is a root directory with one corpus, a denylist and a campaign manifest.
type lab struct {
	root  string
	units []ir.Unit
	m     ir.Manifest
}

func newLab(t *testing.T, units []ir.Unit) *lab {
	t.Helper()
	l := &lab{root: t.TempDir(), units: units}
	var b bytes.Buffer
	for _, u := range units {
		b.Write(encode(t, u))
	}
	for path, data := range map[string][]byte{"units.jsonl": b.Bytes(), manifest.DenylistPath: nil} {
		full := filepath.Join(l.root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	k, n := 3, int64(len(units))
	l.m = ir.Manifest{RunMode: manifest.ModeDev, ToolCommit: commit, Seeds: []int64{1}, Budget: ir.Budget{Units: &n}, KRepeats: &k,
		Engines:         []ir.EngineRef{{Name: "toy", Version: "ref-" + commit, Mode: "inproc", Source: "go:github.com/VivaanHooda/zanzilancer@" + commit}},
		GeneratorPolicy: map[string]any{"executor": map[string]any{"wall_ms": 60000.0, "rss_mib": 2048.0}},
		OracleSet:       []string{"O1", "O2", "O3", "O4", "O5", "O6"}, CorpusInputs: []ir.CorpusInput{{Path: "units.jsonl"}},
		ClockMode: "injected", StartedAt: "2026-12-01T00:00:00Z"}
	for _, u := range units {
		l.m.CorpusInputs[0].DerivedFromBug = l.m.CorpusInputs[0].DerivedFromBug || u.Provenance.DerivedFromBug
	}
	return l
}

// seal fills the corpus hash and the config matrix.
func (l *lab) seal(t *testing.T) manifest.Loaded {
	t.Helper()
	f, err := manifest.ReadCorpus(l.root, "units.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	l.m.CorpusInputs[0].SHA256 = f.SHA
	if l.m.ConfigMatrix, err = runner.Matrix(context.Background(), pool(t), l.m, f.Units); err != nil {
		t.Fatal(err)
	}
	out, err := manifest.Seal(l.m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func pool(t *testing.T) *worker.Pool {
	t.Helper()
	p, err := worker.NewPool(0)
	if err != nil {
		t.Fatal(err)
	}
	p.Poll = 20 * time.Millisecond
	return p
}

func (l *lab) options(t *testing.T) runner.Options {
	t.Helper()
	s, err := store.OpenStore(context.Background(), filepath.Join(t.TempDir(), "s.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return runner.Options{Store: s, Pool: pool(t), Root: l.root, Tool: cleanTool}
}

// execute runs the campaign to its end in a new store.
func (l *lab) execute(t *testing.T) (runner.Options, runner.Summary) {
	t.Helper()
	opts := l.options(t)
	c, err := runner.Open(context.Background(), opts, l.seal(t).Raw)
	if err != nil {
		t.Fatal(err)
	}
	status, sum, err := c.Execute(context.Background())
	if err != nil || status != runner.StatusCompleted {
		t.Fatal(status, err)
	}
	return opts, sum
}

func campaignRow(t *testing.T, s *store.Store) store.Campaign {
	t.Helper()
	cs, err := s.Campaigns(context.Background())
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	return cs[0]
}

func counts(t *testing.T, s *store.Store) store.Counts {
	t.Helper()
	n, err := s.CountsOf(context.Background(), campaignRow(t, s).ID)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// rows dumps the deterministic columns of the observations.
func rows(t *testing.T, s *store.Store) string {
	t.Helper()
	rs, err := s.DB().Query(`SELECT obs_id || ' ' || unit_id || ' ' || config_id || ' ' || COALESCE(revision_token,'-') || ' ' ||
	  COALESCE(clock_ns,'-') || ' ' || decision_json FROM observations ORDER BY obs_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()
	var b strings.Builder
	for rs.Next() {
		var x string
		if err := rs.Scan(&x); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&b, x)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
