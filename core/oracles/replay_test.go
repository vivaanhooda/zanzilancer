package oracles_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/testkit"
)

// The replay fixture converts the recorded CVE-2026-33729 reproduction logs to observations.
// The logs were recorded by hand-driven runs of OpenFGA v1.13.0 and v1.13.1;
// this is test data under run_mode replay (derived_from_bug), never a campaign.

type logRec struct {
	API      string `json:"api"`
	Label    string `json:"label"`
	Phase    string `json:"phase"`
	Scenario string `json:"scenario"`
	Repeat   int    `json:"repeat_index"`
	Verdict  string `json:"verdict"`
	Request  struct {
		Context     ir.Context `json:"context"`
		Consistency string     `json:"consistency"`
	} `json:"request"`
}

func readLog(t testing.TB, label string) []logRec {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo, "bench/authzbugbench/stage0/cve-2026-33729/logs", label+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []logRec
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r logRec
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.Phase == "query" {
			out = append(out, r)
		}
	}
	return out
}

func benchUnit(t testing.TB) ir.Unit {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repo, "bench/authzbugbench/stage0/cve-2026-33729/unit.json"))
	if err != nil {
		t.Fatal(err)
	}
	var u ir.Unit
	if err := ir.UnmarshalStrict(b, &u); err != nil {
		t.Fatal(err)
	}
	return u
}

// queryOf rebuilds the IR query of a log record.
func (r logRec) query(t testing.TB) ir.Query {
	c := checkQ(u1, "viewer", ir.ObjectRef{Type: "document", ID: "d1"})
	ctx1 := withCtx(c, "a", "x", "b", "y")
	ctx2 := withCtx(c, "a", "x,'b:'y")
	var q ir.Query
	switch r.API {
	case "check":
		q = c
		q.Context = r.Request.Context
	case "list_objects":
		q = listO(u1, "viewer", "document")
		q.Context = r.Request.Context
	case "batch_check":
		q = ir.Query{Kind: "batch_check", Items: []ir.Query{ctx2}}
		if strings.Contains(r.Label, "ctx1") {
			q.Items = []ir.Query{ctx1, ctx2}
		}
	default:
		t.Fatalf("unexpected api %s", r.API)
	}
	if r.Request.Consistency == "HIGHER_CONSISTENCY" {
		q.Consistency = &ir.Consistency{Mode: "fully_consistent"}
	}
	return q
}

// decisions converts the recorded verdict.
func (r logRec) decisions(t testing.TB) []ir.Decision {
	point := func(api, v string) ir.Decision {
		if v != "ALLOW" && v != "DENY" {
			t.Fatalf("unexpected verdict %q", v)
		}
		return ir.Decision{API: api, Verdict: &v, RawSHA256: hex64}
	}
	switch r.API {
	case "check":
		return []ir.Decision{point("check", r.Verdict)}
	case "list_objects":
		items := []ir.Subject{}
		if s := strings.Trim(r.Verdict, "[]"); s != "" {
			for _, o := range strings.Split(s, ",") {
				typ, id, _ := strings.Cut(strings.TrimSpace(o), ":")
				items = append(items, subj(typ, id))
			}
		}
		return []ir.Decision{enumD("list_objects", "complete", items...)}
	}
	var out []ir.Decision
	for _, kv := range strings.Split(r.Verdict, ";") {
		_, v, _ := strings.Cut(kv, "=")
		out = append(out, point("batch_check_item", v))
	}
	return out
}

// replay builds the Input of one scenario from the cache-on and cache-off
// logs of a version. The α-renamed scenario s5 stands in for O4's
// alpha_rename derivation of s1: it asks s1's two checks of the renamed model.
func replay(t testing.TB, version, scenario string) oracles.Input {
	t.Helper()
	p := loadProfile(t, repo+"/docs/profiles/openfga.profile.json")
	u := benchUnit(t)
	u.Opseq, u.Queries = []ir.Op{}, nil
	index := map[string]int{}
	for _, r := range readLog(t, version+".cache-on") {
		if r.Scenario == scenario && r.Repeat == 1 {
			index[r.Label] = len(u.Queries)
			u.Queries = append(u.Queries, r.query(t))
		}
	}
	if len(u.Queries) == 0 {
		t.Fatalf("no scenario %s", scenario)
	}
	u.Provenance.WitnessTarget = nil
	u = finish(t, true, u)
	m := testkit.Manifest("replay")
	in := oracles.Input{Ctx: oracles.Context{Manifest: m, Profile: p}, Unit: u, Configs: map[string]contract.Config{}, Ref: testkit.Ref{}}
	var alpha *oracles.Derivation
	for _, f := range oracles.Registry() {
		ds, err := f.Derive(u, p)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			if strings.HasPrefix(d.ID, "O4.alpha_rename") {
				in.Derived = append(in.Derived, d)
				alpha = &in.Derived[len(in.Derived)-1]
			}
		}
	}
	if alpha == nil {
		t.Fatal("no alpha_rename derivation")
	}
	n := 0
	add := func(cfg contract.Config, unit string, q int, r logRec) {
		id := testkit.ConfigID(cfg)
		in.Configs[id] = cfg
		for i, d := range r.decisions(t) {
			n++
			o := ir.Observation{ObsID: fmt.Sprintf("o_%016x", n), CampaignID: m.CampaignID, UnitID: unit, EngineBuildID: "openfga@" + version,
				ConfigID: id, QueryIndex: q, RepeatIndex: r.Repeat, Decision: d}
			if r.API == "batch_check" {
				o.BatchItemIndex = &i
			}
			in.Obs = append(in.Obs, o)
		}
	}
	for label, on := range map[string]bool{"cache-off": false, "cache-on": true} {
		cfg := contract.Config{"check_query_cache.enabled": on}
		for _, r := range readLog(t, version+"."+label) {
			switch r.Scenario {
			case scenario:
				add(cfg, u.UnitID, index[r.Label], r)
			case "s5_o4_alpha_renamed":
				if q, ok := index[r.Label]; ok && scenario == "s1_poison_allow" {
					add(cfg, alpha.Unit.UnitID, q, r)
				}
			}
		}
	}
	return in
}

// TestReplayCVE202633729 reproduces the K2 memo: O2 and O3 flag the recorded
// answers of the vulnerable version, O4 does not, and the fixed version is clean.
func TestReplayCVE202633729(t *testing.T) {
	for _, c := range []struct {
		version, scenario string
		want              []string
	}{
		{"vuln-v1.13.0", "s1_poison_allow", []string{"O2.config_equal", "O3.batch_vs_check", "O3.list_objects_vs_check"}},
		{"vuln-v1.13.0", "s2_poison_deny", []string{"O2.config_equal", "O3.list_objects_vs_check"}},
		// The log has c2=ALLOW with the cache off as well (the README's table says
		// DENY), while Check says DENY there, so O3 flags that config too.
		{"vuln-v1.13.0", "s3_batch_fresh", []string{"O2.config_equal", "O3.batch_vs_check"}},
		{"vuln-v1.13.0", "s4_control_nocollide", nil},
		{"fixed-v1.13.1", "s1_poison_allow", nil},
		{"fixed-v1.13.1", "s2_poison_deny", nil},
		{"fixed-v1.13.1", "s3_batch_fresh", nil},
		{"fixed-v1.13.1", "s4_control_nocollide", nil},
	} {
		in := replay(t, c.version, c.scenario)
		rs, err := testkit.Evaluate(in, oracles.Registry())
		if err != nil {
			t.Fatal(err)
		}
		if got := sortedKeys(testkit.Invariants(rs)); strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("%s %s: got %v, want %v", c.version, c.scenario, got, c.want)
		}
		for _, r := range rs {
			for _, d := range r.Discrepancies {
				if d.ResolvedBy != "none" { // two configs, conditions: nothing can resolve the direction
					t.Errorf("%s %s: resolved by %s", c.version, c.scenario, testkit.Describe(d))
				}
				if d.RunMode != "replay" {
					t.Errorf("run_mode %s", d.RunMode)
				}
			}
		}
		if c.scenario == "s1_poison_allow" {
			n := 0
			for _, m := range rs["O4"].Measurements {
				if m.Kind == "comparisons" {
					n += m.Count
				}
			}
			if n == 0 {
				t.Errorf("%s: O4 compared nothing, its silence would be vacuous", c.version)
			}
			t.Logf("%s: O4 compared %d answer pairs with the recorded α-renamed run", c.version, n)
		}
	}
}
