package oracles_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/testkit"
)

var hex64 = strings.Repeat("0", 64)

func pointD(v string) ir.Decision {
	return ir.Decision{API: "check", Verdict: &v, RawSHA256: hex64}
}

func errD(class string) ir.Decision {
	return ir.Decision{API: "check", Error: &ir.DecisionError{Class: class}, RawSHA256: hex64}
}

func enumD(api, partiality string, items ...ir.Subject) ir.Decision {
	return ir.Decision{API: api, Enum: &ir.Enum{Items: items, Partiality: partiality, Pages: 1}, RawSHA256: hex64}
}

// hand builds an Input observation by observation.
type hand struct {
	in oracles.Input
	n  int
}

func newHand(u ir.Unit, p ir.Profile, ref bool) *hand {
	h := &hand{in: oracles.Input{Ctx: oracles.Context{Manifest: testkit.Manifest("validation"), Profile: p}, Unit: u, Configs: map[string]contract.Config{}}}
	if ref {
		h.in.Ref = testkit.Ref{}
	}
	return h
}

func (h *hand) obs(cfg contract.Config, query, repeat int, item *int, d ir.Decision) {
	id := testkit.ConfigID(cfg)
	h.in.Configs[id] = cfg
	h.n++
	h.in.Obs = append(h.in.Obs, ir.Observation{ObsID: fmt.Sprintf("o_%016x", h.n), CampaignID: testkit.Campaign, UnitID: h.in.Unit.UnitID,
		EngineBuildID: "toy@test", ConfigID: id, QueryIndex: query, BatchItemIndex: item, RepeatIndex: repeat, Decision: d})
}

func (h *hand) eval(t testing.TB) (map[string]bool, map[string]oracles.Result) {
	t.Helper()
	rs, err := testkit.Evaluate(h.in, oracles.Registry())
	if err != nil {
		t.Fatal(err)
	}
	return testkit.Invariants(rs), rs
}

func measured(rs map[string]oracles.Result, family, kind string) int {
	n := 0
	for _, m := range rs[family].Measurements {
		if m.Kind == kind {
			n += m.Count
		}
	}
	return n
}

// TestErrorLattice: a decision against a limit error is a measurement on a
// preserving_modulo_errors axis or where the profile relaxes it; ALLOW
// against DENY is a violation everywhere (the reachability probe, C1).
func TestErrorLattice(t *testing.T) {
	u := setUnit(t)
	base := contract.Config{"cache.enabled": false, "plan": "a", "resolve_limit": 25}
	flip := func(k string, v any) contract.Config {
		c := contract.Config{}
		for a, b := range base {
			c[a] = b
		}
		c[k] = v
		return c
	}
	modulo, strict := flip("resolve_limit", 100), flip("plan", "b")
	ofga := loadProfile(t, repo+"/docs/profiles/openfga.profile.json")
	wgc := contract.Config{"experimentals.weighted_graph_check": true}
	cyc := testkit.Profile()
	cyc.Relaxations = []ir.Relaxation{{ID: "cycle_is_error", API: "all", Weakening: "error_on_cycle"}}
	for _, c := range []struct {
		name     string
		p        ir.Profile
		ca, cb   contract.Config
		a, b     ir.Decision
		violated bool
		measured bool
	}{
		{"C1: depth error vs answer, weighted graph", ofga, contract.Config{}, wgc, errD("resource_exhausted"), pointD("ALLOW"), false, true},
		{"C1 pair with ALLOW vs DENY", ofga, contract.Config{}, wgc, pointD("DENY"), pointD("ALLOW"), true, false},
		{"limit error vs answer, modulo-errors axis", testkit.Profile(), base, modulo, errD("resource_exhausted"), pointD("ALLOW"), false, true},
		{"ALLOW vs DENY, modulo-errors axis", testkit.Profile(), base, modulo, pointD("DENY"), pointD("ALLOW"), true, false},
		{"limit error vs answer, preserving axis", testkit.Profile(), base, strict, errD("resource_exhausted"), pointD("ALLOW"), true, false},
		{"limit error vs answer, preserving axis, cycle relaxation", cyc, base, strict, errD("resource_exhausted"), pointD("ALLOW"), false, true},
		{"timeout vs answer, preserving axis, cycle relaxation", cyc, base, strict, errD("timeout"), pointD("DENY"), false, true},
		{"internal error vs answer, cycle relaxation", cyc, base, strict, errD("internal"), pointD("DENY"), true, false},
		{"two different errors", testkit.Profile(), base, strict, errD("resource_exhausted"), errD("invalid_input"), false, false},
	} {
		h := newHand(u, c.p, false)
		h.obs(c.ca, 0, 1, nil, c.a)
		h.obs(c.cb, 0, 1, nil, c.b)
		invs, rs := h.eval(t)
		if invs["O2.config_equal"] != c.violated {
			t.Errorf("%s: violated %v, want %v", c.name, invs["O2.config_equal"], c.violated)
		}
		if (measured(rs, "O2", "error_vs_answer") > 0) != c.measured {
			t.Errorf("%s: measured %d, want %v", c.name, measured(rs, "O2", "error_vs_answer"), c.measured)
		}
	}
}

// TestBatchErrorGranularity: a whole-request error equals an error on every item.
func TestBatchErrorGranularity(t *testing.T) {
	q := checkQ(u1, "view", d1)
	s := setUnit(t)
	u := unitOf(t, false, s.Tuples, []ir.Query{{Kind: "batch_check", Items: []ir.Query{q, q}}}, s.Module.Types...)
	a, b := contract.Config{"plan": "a"}, contract.Config{"plan": "b"}
	zero, one := 0, 1
	h := newHand(u, testkit.Profile(), false)
	h.obs(a, 0, 1, nil, errD("invalid_input"))
	h.obs(b, 0, 1, &zero, errD("invalid_input"))
	h.obs(b, 0, 1, &one, errD("invalid_input"))
	if invs, _ := h.eval(t); invs["O2.config_equal"] {
		t.Error("whole-request error differs from per-item errors")
	}
	h = newHand(u, testkit.Profile(), false)
	h.obs(a, 0, 1, nil, errD("invalid_input"))
	h.obs(b, 0, 1, &zero, errD("invalid_input"))
	h.obs(b, 0, 1, &one, pointD("ALLOW"))
	if invs, _ := h.eval(t); !invs["O2.config_equal"] {
		t.Error("an item that answers where the request failed must be reported")
	}
}

// TestLimitLattice: partial results are subsets of the truth, complete ones
// are the truth.
func TestLimitLattice(t *testing.T) {
	u := limitUnit(t) // truth: d1, d2
	cfg := contract.Config{"plan": "a"}
	s := func(ids ...string) []ir.Subject {
		var out []ir.Subject
		for _, i := range ids {
			out = append(out, subj("doc", i))
		}
		return out
	}
	for _, c := range []struct {
		name, partiality string
		items            []ir.Subject
		want             string // direction, "" = no violation
	}{
		{"complete and equal", "complete", s("d1", "d2"), ""},
		{"complete and short", "complete", s("d1"), "under_report"},
		{"complete with an extra", "complete", s("d1", "d2", "d3"), "over_report"},
		{"limited and short", "limited", s("d1"), ""},
		{"limited with an extra", "limited", s("d3"), "over_report"},
		{"continuation pending", "continuation_pending", s(), ""},
	} {
		h := newHand(u, testkit.Profile(), true)
		h.obs(cfg, 0, 1, nil, enumD("list_objects", c.partiality, c.items...))
		_, rs := h.eval(t)
		got := ""
		for _, d := range rs["O1"].Discrepancies {
			got = d.Direction
		}
		if got != c.want {
			t.Errorf("%s: direction %q, want %q", c.name, got, c.want)
		}
	}
}

// TestDirectionResolution: O1 if the reference decides, else a strict
// majority of at least three configs, else none.
func TestDirectionResolution(t *testing.T) {
	u := setUnit(t)
	cfg := func(p string, c bool) contract.Config {
		return contract.Config{"plan": p, "cache.enabled": c, "resolve_limit": 25}
	}
	four := func(ref bool, vs ...string) ir.Discrepancy {
		h := newHand(u, testkit.Profile(), ref)
		for i, v := range vs {
			h.obs(cfg([]string{"a", "b", "a", "b"}[i], i >= 2), 0, 1, nil, pointD(v)) // query 0 is ALLOW
		}
		_, rs := h.eval(t)
		ds := rs["O2"].Discrepancies
		if len(ds) == 0 {
			t.Fatal("no discrepancy")
		}
		return ds[0]
	}
	for _, c := range []struct {
		name                      string
		d                         ir.Discrepancy
		resolved, direction, fail string
	}{
		{"reference", four(true, "ALLOW", "DENY"), "O1", "false_deny", "F2"},
		{"reference beats the majority", four(true, "DENY", "DENY", "DENY", "ALLOW"), "O1", "false_deny", "F2"},
		{"majority", four(false, "ALLOW", "DENY", "ALLOW", "ALLOW"), "majority", "false_deny", "F2"},
		{"two configs are no majority", four(false, "ALLOW", "DENY"), "none", "unresolved", "F5"},
		{"tie", four(false, "ALLOW", "DENY", "ALLOW", "DENY"), "none", "unresolved", "F5"},
	} {
		if c.d.ResolvedBy != c.resolved || c.d.Direction != c.direction || c.d.FaultClass != c.fail {
			t.Errorf("%s: got %s/%s/%s, want %s/%s/%s", c.name, c.d.ResolvedBy, c.d.Direction, c.d.FaultClass, c.resolved, c.direction, c.fail)
		}
	}
	if p := four(true, "ALLOW", "DENY").Signature; p.RulePath == "-" || p.ConfigAxisPair != `plan="a"|"b"` {
		t.Errorf("signature %+v", p)
	}
}

// TestRepeatStableUsesWholeSequence: all k observations are the evidence.
func TestRepeatStableUsesWholeSequence(t *testing.T) {
	h := newHand(setUnit(t), testkit.Profile(), false)
	for r, v := range []string{"ALLOW", "ALLOW", "DENY", "ALLOW"} {
		h.obs(contract.Config{"plan": "a"}, 0, r+1, nil, pointD(v))
	}
	_, rs := h.eval(t)
	ds := rs["O2"].Discrepancies
	if len(ds) != 1 || ds[0].InvariantID != "O2.repeat_stable" || len(ds[0].ObservationIDs) != 4 || ds[0].Direction != "unstable" {
		t.Fatalf("got %+v", ds)
	}
}

// TestHarnessFaults: an inconsistent Input is a Go error, and harness-class
// decisions never reach an oracle.
func TestHarnessFaults(t *testing.T) {
	cfg := contract.Config{"plan": "a"}
	for name, f := range map[string]func(*hand){
		"unknown unit":     func(h *hand) { h.in.Obs[0].UnitID = "u_ffffffffffffffff" },
		"unknown config":   func(h *hand) { h.in.Obs[0].ConfigID = "k_ffffffffffffffff" },
		"other campaign":   func(h *hand) { h.in.Obs[0].CampaignID = "c_ffffffffffffffff" },
		"query range":      func(h *hand) { h.in.Obs[0].QueryIndex = 99 },
		"opseq non-query":  func(h *hand) { h.in.Obs[0].QuerySource = "opseq" },
		"item of a check":  func(h *hand) { i := 0; h.in.Obs[0].BatchItemIndex = &i },
		"query map length": func(h *hand) { h.in.Derived = []oracles.Derivation{{ID: "O4.x#0", Unit: h.in.Unit}} },
	} {
		h := newHand(setUnit(t), testkit.Profile(), false)
		h.obs(cfg, 0, 1, nil, pointD("ALLOW"))
		f(h)
		for _, fam := range oracles.Registry() {
			if _, err := fam.Evaluate(h.in); err == nil {
				t.Errorf("%s: %s accepted it", name, fam.ID())
			}
		}
	}
	h := newHand(setUnit(t), testkit.Profile(), true)
	h.obs(cfg, 0, 1, nil, errD("harness"))
	h.obs(cfg, 0, 2, nil, pointD("ALLOW"))
	if invs, _ := h.eval(t); len(invs) > 0 {
		t.Errorf("a harness error was judged: %v", invs)
	}
}

func TestValidateProfile(t *testing.T) {
	ok := testkit.RelaxedProfile()
	if err := oracles.ValidateProfile(ok); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(*ir.Profile){
		"unknown relaxation": func(p *ir.Profile) { p.Relaxations = []ir.Relaxation{{ID: "made_up", Weakening: "enum_unordered"}} },
		"unknown weakening":  func(p *ir.Profile) { p.Relaxations = []ir.Relaxation{{ID: "enum_unordered", Weakening: "made_up"}} },
		"wrong weakening": func(p *ir.Profile) {
			p.Relaxations = []ir.Relaxation{{ID: "enum_unordered", Weakening: "error_on_cycle"}}
		},
		"axis preservation": func(p *ir.Profile) { p.Axes[0].Preserving = "mostly" },
		"axis values":       func(p *ir.Profile) { p.Axes[0].Values = p.Axes[0].Values[:1] },
		"axis condition":    func(p *ir.Profile) { p.Axes[0].Preserving, p.Axes[0].Condition = "conditional", "" },
		"duplicate axis":    func(p *ir.Profile) { p.Axes = append(p.Axes, p.Axes[0]) },
		"axis class":        func(p *ir.Profile) { p.Axes[0].EquivalenceClass = "" },
	} {
		p := testkit.Profile()
		f(&p)
		if oracles.ValidateProfile(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// TestDiscrepancyRecords: every record of the injected runs is schema-valid
// as returned (discrepancy.schema.json), and ids are deterministic.
func TestDiscrepancyRecords(t *testing.T) {
	if raceEnabled {
		t.Skip("covered by the normal run")
	}
	invariants := regexp.MustCompile(`^O[1-6]\.[a-z0-9_]+$`)
	hexID := regexp.MustCompile(`^[doucu]_[0-9a-f]{16}$`)
	sha := regexp.MustCompile(`^[0-9a-f]{64}$`)
	in := func(s string, set ...string) bool { return strings.Contains("|"+strings.Join(set, "|")+"|", "|"+s+"|") }
	n := 0
	for _, i := range injections() {
		for _, u := range i.units(t) {
			_, rs := runUnit(t, &testkit.Engine{Fault: i.fault}, u, testkit.Profile(), 2)
			_, again := runUnit(t, &testkit.Engine{Fault: i.fault}, u, testkit.Profile(), 2)
			if mustJSON(rs) != mustJSON(again) {
				t.Errorf("%s: evaluation is not deterministic", i.name)
			}
			for fam, r := range rs {
				for _, d := range r.Discrepancies {
					n++
					bad := d.Family != fam || d.RunMode != "validation" || d.CampaignID != testkit.Campaign || len(d.ObservationIDs) == 0 ||
						!invariants.MatchString(d.InvariantID) || !hexID.MatchString(d.DiscID) || !sha.MatchString(d.SignatureSHA) ||
						!sha.MatchString(d.Signature.CanonShapeSHA) || d.Signature.RulePath == "" || d.Signature.ConfigAxisPair == "" ||
						!in(d.Direction, "false_allow", "false_deny", "over_report", "under_report", "unstable", "unresolved") ||
						!in(d.ResolvedBy, "O1", "majority", "none") || !in(d.FaultClass, "F1", "F2", "F3", "F4", "F5", "F6") ||
						(d.ReferenceVerdict != nil && !in(*d.ReferenceVerdict, "ALLOW", "COND", "DENY")) || !in(d.Signature.Direction, d.Direction)
					if bad {
						t.Fatalf("%s: invalid record %s", i.name, mustJSON(d))
					}
				}
			}
		}
	}
	if n < 100 {
		t.Fatalf("only %d records", n)
	}
}

// TestDerivedUnitsAreAccepted: everything Derive returns typechecks, keeps its
// tier and bug provenance, has a unit id of its own, and avoids features the
// profile declares unsupported.
func TestDerivedUnitsAreAccepted(t *testing.T) {
	strict := testkit.Profile()
	for _, f := range []string{"arrow_target_partial", "arrow_tupleset_userset", "nil", "expand", "pagination", "streaming_list", "split_type_restriction"} {
		strict.Features[f] = ir.Support{Level: "unsupported"}
	}
	n, seeds := 0, uint64(300)
	if raceEnabled {
		seeds = 30
	}
	for seed := uint64(1); seed <= seeds; seed++ {
		u := testkit.Unit(seed)
		u.Provenance.DerivedFromBug = seed%2 == 0
		for _, p := range []ir.Profile{testkit.Profile(), strict} {
			ids := map[string]string{u.UnitID: "base"}
			_, baseFeats := ir.Typecheck(u.Module, ir.Extended)
			for _, f := range oracles.Registry() {
				ds, err := f.Derive(u, p)
				if err != nil {
					t.Fatal(err)
				}
				for _, d := range ds {
					n++
					if vs := ir.TypecheckUnit(d.Unit); len(vs) > 0 {
						t.Fatalf("seed %d %s: %v", seed, d.ID, vs)
					}
					if id, _ := ir.UnitID(d.Unit); id != d.Unit.UnitID || d.Unit.IRTier != u.IRTier || d.Unit.Provenance.DerivedFromBug != u.Provenance.DerivedFromBug {
						t.Fatalf("seed %d %s: bookkeeping", seed, d.ID)
					}
					if prev, dup := ids[d.Unit.UnitID]; dup && strings.TrimSuffix(prev, "d") != strings.TrimSuffix(d.ID, "d") {
						t.Fatalf("seed %d: %s and %s share unit id %s", seed, prev, d.ID, d.Unit.UnitID)
					}
					ids[d.Unit.UnitID] = d.ID
					if d.CoLocate != strings.HasPrefix(d.ID, "O3.") {
						t.Fatalf("%s: CoLocate %v", d.ID, d.CoLocate)
					}
					if p.Features["nil"].Level == "unsupported" {
						_, fs := ir.Typecheck(d.Unit.Module, ir.Extended)
						if len(baseFeats) == 0 && len(fs) > 0 || strings.Contains(d.ID, "split_type") {
							t.Fatalf("seed %d %s: uses an unsupported feature", seed, d.ID)
						}
						for _, q := range d.Unit.Queries[len(u.Queries):] {
							if q.Kind == "expand" || q.PageSize != nil || q.Streaming != nil {
								t.Fatalf("%s: unsupported query added", d.ID)
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d derivations checked", n)
}

// TestReflexiveUserset: check(doc:d1#viewer, viewer, doc:d1) is DENY in the
// reference. An engine that says ALLOW is wrong unless its profile declares
// the relaxation; a plain subject is never relaxed. (The generated units do
// not ask reflexive questions, so the soundness run does not cover this.)
func TestReflexiveUserset(t *testing.T) {
	self := ir.Subject{Type: "doc", ID: "d1", Relation: "viewer"}
	u := unitOf(t, false, []ir.Tuple{tup(d1, "viewer", u1)},
		[]ir.Query{checkQ(self, "viewer", d1), checkQ(u2, "viewer", d1)},
		typ("user"), typ("doc", rel("viewer", thisE(), sref("user"), uref("doc", "viewer"))))
	relaxed := testkit.Profile()
	relaxed.Relaxations = []ir.Relaxation{{ID: "reflexive_userset", API: "check", Weakening: "reflexive_allow"}}
	for _, c := range []struct {
		name  string
		p     ir.Profile
		query int
		want  bool
	}{{"undeclared", testkit.Profile(), 0, true}, {"declared", relaxed, 0, false}, {"declared, plain subject", relaxed, 1, true}} {
		h := newHand(u, c.p, true)
		h.obs(contract.Config{"plan": "a"}, c.query, 1, nil, pointD("ALLOW"))
		invs, rs := h.eval(t)
		if invs["O1.ref_equal"] != c.want {
			t.Errorf("%s: reported %v, want %v", c.name, invs["O1.ref_equal"], c.want)
		}
		if (measured(rs, "O1", "relaxed_reflexive_userset") > 0) == c.want {
			t.Errorf("%s: relaxation count wrong", c.name)
		}
	}
	// End to end: the engine double in its reflexive style.
	_, rs := runUnit(t, &testkit.Engine{Style: testkit.Style{Reflexive: true}}, u, relaxed, 2)
	if invs := testkit.Invariants(rs); len(invs) > 0 {
		t.Errorf("reflexive engine reported: %v", invs)
	}
	if measured(rs, "O1", "relaxed_reflexive_userset") == 0 {
		t.Error("the reflexive engine was not exercised")
	}
}
