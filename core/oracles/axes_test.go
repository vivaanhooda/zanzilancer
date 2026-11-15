package oracles_test

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/testkit"
)

const repo = "../.."

func loadProfile(t testing.TB, path string) ir.Profile {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p ir.Profile
	if err := ir.UnmarshalStrict(b, &p); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return p
}

func profilePaths(t testing.TB) []string {
	t.Helper()
	var out []string
	for _, g := range []string{"docs/profiles/*.profile.json", "adapters/*/*.profile.json"} {
		m, err := filepath.Glob(filepath.Join(repo, g))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, m...)
	}
	if len(out) < 2 {
		t.Fatalf("found only %v", out)
	}
	return out
}

// TestEveryConditionalAxisIsAccountedFor (D19): the registry fails closed on
// an unknown or edited condition, and this test makes that loud.
func TestEveryConditionalAxisIsAccountedFor(t *testing.T) {
	for _, path := range profilePaths(t) {
		p := loadProfile(t, path)
		if err := oracles.ValidateProfile(p); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		for _, a := range p.Axes {
			if a.Preserving != "conditional" {
				continue
			}
			reg, np := base.Registered(p.Engine, a), base.NotPlanned(p.Engine, a.ID) != ""
			if reg == np {
				t.Errorf("%s: conditional axis %s: registered %v, not planned %v (exactly one must hold); condition sha256 %s.\n"+
					"Re-read the condition and update the registry in core/oracles/internal/base/axes.go", path, a.ID, reg, np, base.ConditionSHA(a.Condition))
			}
		}
	}
}

func TestAxisPlannable(t *testing.T) {
	ofga, sdb := loadProfile(t, repo+"/docs/profiles/openfga.profile.json"), loadProfile(t, repo+"/docs/profiles/spicedb.profile.json")
	static, state := setUnit(t), stateUnit(t, false)
	minimize, fully := base.CloneUnit(state), base.CloneUnit(state)
	for i := range minimize.Queries {
		minimize.Queries[i].Consistency = &ir.Consistency{Mode: "minimize_latency"}
		fully.Queries[i].Consistency = &ir.Consistency{Mode: "fully_consistent"}
	}
	minimize.Opseq = minimize.Opseq[2:] // no query before the writes
	fully.Opseq = fully.Opseq[2:]
	edited := ofga
	edited.Axes = append([]ir.ProfileAxis{}, ofga.Axes...)
	for i := range edited.Axes {
		if edited.Axes[i].Preserving == "conditional" {
			edited.Axes[i].Condition += " (edited)"
		}
	}
	other := ofga
	other.Engine = "permify"
	for _, c := range []struct {
		name      string
		p         ir.Profile
		axis      string
		u         ir.Unit
		ok, known bool
	}{
		{"preserving axis", ofga, "experimentals.pipeline_list_objects", state, true, true},
		{"cache, static unit", ofga, "check_query_cache.enabled", static, true, true},
		{"cache, fresh after writes", ofga, "check_query_cache.enabled", fully, true, true},
		{"cache, stale after writes", ofga, "check_query_cache.enabled", minimize, false, true},
		{"consistency, stale after writes", ofga, "request.consistency", minimize, false, true},
		{"weighted graph, exclusion without wildcard", ofga, "experimentals.weighted_graph_check", static, true, true},
		{"weighted graph, exclusion and wildcard", ofga, "experimentals.weighted_graph_check", wildcardUnit(t), false, true},
		{"not planned", ofga, "datastore.engine", static, false, true},
		{"undeclared axis", ofga, "no.such.axis", static, false, false},
		{"edited condition", edited, "check_query_cache.enabled", static, false, false},
		{"other engine, same text", other, "check_query_cache.enabled", static, false, false},
		{"quantization can be met by a fully consistent config", sdb, "datastore.revision_quantization", static, true, true},
		{"quantization, query insists on minimize_latency", sdb, "datastore.revision_quantization", minimize, false, true},
		{"consistency can be met without a window", sdb, "request.consistency", static, true, true},
	} {
		if ok, known := oracles.AxisPlannable(c.p, c.axis, c.u); ok != c.ok || known != c.known {
			t.Errorf("%s: got (%v, %v), want (%v, %v)", c.name, ok, known, c.ok, c.known)
		}
	}
}

// spicedbConfigs flips SpiceDB's freshness axes.
func spicedbConfigs() []contract.Config {
	var out []contract.Config
	for _, c := range []string{"minimize_latency", "fully_consistent", "at_least_as_fresh"} {
		for _, w := range []string{"0s", "5s"} {
			out = append(out, contract.Config{"request.consistency": c, "datastore.revision_quantization": w})
		}
	}
	return out
}

// TestStaleInitialLoad: a minimize_latency read that misses the initial load
// (it is a write inside the quantization window) must not be reported by any
// family. The engine double makes every other such read miss it. The control
// run shows the double does produce wrong answers: take the window out of the
// profile and the same observations are reported.
func TestStaleInitialLoad(t *testing.T) {
	sdb := loadProfile(t, repo+"/docs/profiles/spicedb.profile.json")
	blind := sdb
	blind.Axes = nil
	for _, a := range sdb.Axes {
		if a.ID != "datastore.revision_quantization" {
			blind.Axes = append(blind.Axes, a)
		}
	}
	fams := oracles.Registry()
	var mu sync.Mutex
	var discs []string
	control, compared, skipped := 0, 0, 0
	n := 60
	if raceEnabled {
		n = 10
	}
	parallel(n, func(i int) {
		u := testkit.Unit(uint64(i) + 1)
		in, err := testkit.Run(&testkit.Engine{Style: testkit.Style{StaleWindow: true}}, u, sdb, fams, spicedbConfigs(), 2)
		if err != nil {
			t.Error(err)
			return
		}
		rs, err := testkit.Evaluate(in, fams)
		if err != nil {
			t.Error(err)
			return
		}
		ctl := in
		ctl.Ctx.Profile = blind
		cs, err := testkit.Evaluate(ctl, fams)
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, r := range rs {
			for _, d := range r.Discrepancies {
				discs = append(discs, testkit.Describe(d))
			}
			for _, m := range r.Measurements {
				switch {
				case m.Family == "O2" && m.Kind == "comparisons":
					compared += m.Count
				case m.Kind == "skipped_stale_permitted":
					skipped += m.Count
				}
			}
		}
		for _, r := range cs {
			control += len(r.Discrepancies)
		}
	})
	if len(discs) > 0 {
		t.Errorf("%d false positives, e.g. %s", len(discs), strings.Join(discs[:min(len(discs), 5)], "; "))
	}
	if control == 0 || compared == 0 || skipped == 0 {
		t.Errorf("vacuous: control %d, O2 comparisons %d, skipped %d", control, compared, skipped)
	}
	t.Logf("0 reported; control without the window %d; O2 comparisons %d; stale-permitted skips %d", control, compared, skipped)
}
