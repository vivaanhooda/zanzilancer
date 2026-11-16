package oracles_test

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/testkit"
)

// soundnessUnits is the number of seeded units of the soundness run
// (oracle acceptance: at least 5,000).
const soundnessUnits = 5200

// parallel runs f for 0..n-1 on all cores.
func parallel(n int, f func(i int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				f(i)
			}
		}()
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

// tally accumulates results over units.
type tally struct {
	mu       sync.Mutex
	discs    []string
	meas     map[string]int
	units    int
	obs      int
	derived  map[string]int
	features map[string]int
}

func newTally() *tally {
	return &tally{meas: map[string]int{}, derived: map[string]int{}, features: map[string]int{}}
}

func (t *tally) add(u ir.Unit, in oracles.Input, rs map[string]oracles.Result) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.units++
	t.obs += len(in.Obs)
	for _, d := range in.Derived {
		t.derived[strings.SplitN(d.ID, "#", 2)[0]]++
	}
	if !u.AdmittedStratified {
		t.features["non-stratified"]++
	}
	if u.IRTier == ir.TierExtended {
		t.features["extended tier"]++
	}
	if len(u.Opseq) > 0 {
		t.features["opseq"]++
	}
	if len(u.Module.Conditions) > 0 {
		t.features["conditions"]++
	}
	for _, f := range sortedKeys(rs) {
		for _, d := range rs[f].Discrepancies {
			t.discs = append(t.discs, fmt.Sprintf("seed %d: %s", u.Seed, testkit.Describe(d)))
		}
		for _, m := range rs[f].Measurements {
			t.meas[m.Family+" "+m.Kind] += m.Count
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (t *tally) report(title string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nunits %d, observations %d, discrepancies %d\n", title, t.units, t.obs, len(t.discs))
	for _, k := range sortedKeys(t.features) {
		fmt.Fprintf(&b, "  units with %-28s %d\n", k, t.features[k])
	}
	for _, k := range sortedKeys(t.derived) {
		fmt.Fprintf(&b, "  derived %-31s %d\n", k, t.derived[k])
	}
	for _, k := range sortedKeys(t.meas) {
		fmt.Fprintf(&b, "  measured %-30s %d\n", k, t.meas[k])
	}
	return b.String()
}

// golden compares got with the committed file, or rewrites it when
// ZL_WRITE_EVIDENCE is set.
func golden(t *testing.T, path, got string) {
	t.Helper()
	if os.Getenv("ZL_WRITE_EVIDENCE") != "" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Errorf("%s is stale; regenerate with ZL_WRITE_EVIDENCE=1 go test ./core/oracles\n got:\n%s", path, got)
	}
}

func runUnit(t *testing.T, e *testkit.Engine, u ir.Unit, p ir.Profile, k int) (oracles.Input, map[string]oracles.Result) {
	t.Helper()
	fams := oracles.Registry()
	in, err := testkit.Run(e, u, p, fams, testkit.Configs(), k)
	if err != nil {
		t.Errorf("seed %d: %v", u.Seed, err)
		return in, nil
	}
	rs, err := testkit.Evaluate(in, fams)
	if err != nil {
		t.Errorf("seed %d: %v", u.Seed, err)
	}
	return in, rs
}

// TestSoundnessPerfectEngine: against an engine that answers with
// core/semantics under every config, no family reports anything.
func TestSoundnessPerfectEngine(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(400))
	// The full run takes minutes and runs on request; its numbers are the
	// committed file. Every other run covers a prefix of the same seeds.
	n := 120
	if testing.Short() || raceEnabled {
		n = 15
	}
	if os.Getenv("ZL_FULL") != "" {
		n = soundnessUnits
	}
	var out strings.Builder
	for _, c := range []struct {
		name  string
		p     ir.Profile
		style testkit.Style
	}{
		{"perfect engine, no relaxations", testkit.Profile(), testkit.Style{}},
		{"deviating engine, all relaxations declared", testkit.RelaxedProfile(), testkit.Style{CondIsError: true, Reflexive: true, HideExclusions: true, CycleErrors: true}},
		{"engine that never lists wildcards, all relaxations declared", testkit.RelaxedProfile(), testkit.Style{HideWildcard: true}},
	} {
		tl := newTally()
		parallel(n, func(i int) {
			u := testkit.Unit(uint64(i) + 1)
			in, rs := runUnit(t, &testkit.Engine{Style: c.style}, u, c.p, 2)
			tl.add(u, in, rs)
		})
		sort.Strings(tl.discs)
		if len(tl.discs) > 0 {
			t.Errorf("%s: %d discrepancies, first: %v", c.name, len(tl.discs), tl.discs[:min(len(tl.discs), 12)])
		}
		out.WriteString(tl.report(c.name) + "\n")
	}
	if n == soundnessUnits {
		golden(t, "testdata/soundness.txt", out.String())
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
