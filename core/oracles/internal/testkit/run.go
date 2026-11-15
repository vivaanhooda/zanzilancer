package testkit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Ref is core/semantics as a base.Reference.
type Ref struct{}

// Evaluate implements base.Reference.
func (Ref) Evaluate(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.Decision, semantics.Witness, error) {
	return semantics.Evaluate(m, g, q)
}

// Campaign is the campaign id of every test run.
const Campaign = "c_0000000000000007"

// Manifest is the manifest of a test run.
func Manifest(mode string) ir.Manifest {
	return ir.Manifest{ManifestVersion: ir.ManifestVersion, CampaignID: Campaign, RunMode: mode}
}

// Profile is the perfect engine's profile.
func Profile() ir.Profile {
	p := ir.Profile{ProfileVersion: ir.ProfileVersion, Engine: "toy", Features: map[string]ir.Support{}, Limits: map[string]any{}}
	for _, f := range []string{"this", "computed", "arrow", "union", "intersect", "exclude", "userset_restriction", "wildcard", "conditions",
		"conditioned_wildcard", "contextual_tuples", "cycles", "batch_check", "list_objects", "list_subjects", "expand", "streaming_list",
		"pagination", "revision_tokens"} {
		p.Features[f] = ir.Support{Level: "supported"}
	}
	ax := func(id, pres string, vals ...any) ir.ProfileAxis {
		a := ir.ProfileAxis{ID: id, Values: vals, Default: vals[0], EquivalenceClass: "toy.check", Preserving: pres, VerifiedBy: "test"}
		if pres == "conditional" {
			a.Condition = toyCondition
		}
		return a
	}
	p.Axes = []ir.ProfileAxis{
		ax("cache.enabled", "preserving", false, true),
		ax("plan", "preserving", "a", "b"),
		ax("resolve_limit", "preserving_modulo_errors", 25, 100),
		ax("request.consistency", "conditional", "minimize_latency", "fully_consistent"),
		ax("semantics.breaking", "not_preserving", false, true),
	}
	for m, pr := range map[string]string{"minimize_latency": "may_be_stale", "at_least_as_fresh": "read_your_writes_at_token",
		"at_exact_snapshot": "exact_snapshot", "fully_consistent": "linearizable_reads"} {
		p.ConsistencyModes = append(p.ConsistencyModes, ir.ConsistencyMode{Mode: m, Promise: pr})
	}
	return p
}

// RelaxedProfile declares every registered relaxation.
func RelaxedProfile() ir.Profile {
	p := Profile()
	for id, w := range base.RelaxationIDs() {
		p.Relaxations = append(p.Relaxations, ir.Relaxation{ID: id, API: "check", Weakening: w})
	}
	return p
}

// Configs are the perfect engine's configs: the default, one flip per axis
// and one pairwise combination.
func Configs() []contract.Config {
	d := func() contract.Config {
		return contract.Config{"cache.enabled": false, "plan": "a", "resolve_limit": 25}
	}
	a, b, c, e := d(), d(), d(), d()
	a["cache.enabled"] = true
	b["plan"] = "b"
	c["resolve_limit"] = 100
	e["cache.enabled"], e["plan"] = true, "b"
	return []contract.Config{d(), a, b, c, e}
}

// ConfigID hashes a config as contracts/v3 says.
func ConfigID(c contract.Config) string { return id("k_", c) }

func id(prefix string, v any) string {
	sum := sha256.Sum256(base.CanonJSON(v))
	return prefix + hex.EncodeToString(sum[:])[:16]
}

// The test engine's own condition, registered from test code only.
func init() {
	base.RegisterCondition("toy", "request.consistency", base.ConditionSHA(toyCondition), func(c base.CondInput) (bool, bool) {
		return c.FA.Exact && c.FB.Exact, false
	})
}

const toyCondition = "both sides must reflect one known state"

// Run derives, executes and returns the Input of one unit.
func Run(e *Engine, u ir.Unit, p ir.Profile, fams []base.Family, cfgs []contract.Config, k int) (base.Input, error) {
	in := base.Input{Ctx: base.Context{Manifest: Manifest("validation"), Profile: p}, Unit: u, Configs: map[string]contract.Config{}}
	if u.AdmittedStratified {
		in.Ref = Ref{}
	}
	for _, f := range fams {
		ds, err := f.Derive(u, p)
		if err != nil {
			return in, err
		}
		in.Derived = append(in.Derived, ds...)
	}
	for _, cfg := range cfgs {
		cid := ConfigID(cfg)
		in.Configs[cid] = cfg
		s := e.start(cfg)
		x := &exec{in: &in, cfg: cid, k: k, states: map[string]map[int]*base.State{}}
		x.unit(s, u, true)
		for _, d := range in.Derived {
			if d.CoLocate { // in the base unit's process, right after it
				x.unit(s, d.Unit, false)
			}
		}
		done := map[string]bool{u.UnitID: true}
		for _, d := range in.Derived {
			if !d.CoLocate && !done[d.Unit.UnitID] {
				done[d.Unit.UnitID] = true
				x.unit(e.start(cfg), d.Unit, true)
			}
		}
	}
	return in, nil
}

type exec struct {
	in  *base.Input
	cfg string
	k   int
	// states are shared, so that the engine can key on their identity; a
	// co-located unit is in the base unit's state.
	states   map[string]map[int]*base.State
	home     string                 // unit whose states are in use
	unloaded map[string]*base.State // before the initial load
}

func (x *exec) state(u ir.Unit, n int) *base.State {
	if x.states[x.home] == nil {
		x.states[x.home] = map[int]*base.State{}
	}
	if x.states[x.home][n] == nil {
		x.states[x.home][n] = base.StateAt(u, n)
	}
	return x.states[x.home][n]
}

// unit runs opseq queries in place (unless the unit is co-located: its ops
// already happened) and the final queries k times each.
func (x *exec) unit(s *session, u ir.Unit, ops bool) {
	if ops {
		x.home = u.UnitID
		for i, op := range u.Opseq {
			if op.Query != nil {
				x.query(s, u, *op.Query, "opseq", i, i)
			}
		}
	}
	for i, q := range u.Queries {
		x.query(s, u, q, "final", i, len(u.Opseq))
	}
}

func (x *exec) query(s *session, u ir.Unit, q ir.Query, source string, qi, cursor int) {
	f := base.FreshnessOf(x.in.Ctx.Profile, x.in.Configs[x.cfg], u, q, cursor)
	n := f.Cursor
	if s.e.Fault.SnapshotIgnored {
		n = cursor
	}
	st := x.state(u, n)
	for r := 1; r <= x.k; r++ {
		rst := st
		if s.e.Style.StaleWindow && s.calls%2 == 1 && quantized(x.in.Ctx.Profile, x.in.Configs[x.cfg], q) {
			if x.unloaded == nil {
				x.unloaded = map[string]*base.State{}
			}
			if x.unloaded[x.home] == nil {
				x.unloaded[x.home] = &base.State{Module: u.Module}
			}
			rst = x.unloaded[x.home]
		}
		ds := s.answer(request{st: rst, q: q, repeat: r})
		for i, d := range ds {
			o := ir.Observation{CampaignID: Campaign, UnitID: u.UnitID, EngineBuildID: "toy@test", ConfigID: x.cfg, QueryIndex: qi,
				QuerySource: source, RepeatIndex: r, OpCursor: cursor, Decision: d, LatencyUS: 1}
			if q.Kind == "batch_check" && len(ds) == len(q.Items) && d.API == "batch_check_item" {
				o.BatchItemIndex = &i
			}
			o.ObsID = id("o_", []any{u.UnitID, x.cfg, source, qi, i, r})
			x.in.Obs = append(x.in.Obs, o)
		}
	}
}

func quantized(p ir.Profile, cfg contract.Config, q ir.Query) bool {
	w, ok := cfg["datastore.revision_quantization"]
	return base.Mode(p, cfg, q) == "minimize_latency" && (!ok || w != "0s")
}

// Evaluate runs the families on in and returns their results by family id.
func Evaluate(in base.Input, fams []base.Family) (map[string]base.Result, error) {
	out := map[string]base.Result{}
	var errs []error
	for _, f := range fams {
		r, err := f.Evaluate(in)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f.ID(), err))
			continue
		}
		out[f.ID()] = r
	}
	return out, errors.Join(errs...)
}

// Invariants lists the distinct invariant ids of a result set.
func Invariants(rs map[string]base.Result) map[string]bool {
	out := map[string]bool{}
	for _, r := range rs {
		for _, d := range r.Discrepancies {
			out[d.InvariantID] = true
		}
	}
	return out
}

// Describe renders a discrepancy for test failures.
func Describe(d ir.Discrepancy) string {
	return strings.Join([]string{d.InvariantID, d.Direction, d.Signature.API, d.Signature.ConfigAxisPair, d.Signature.RulePath}, " ")
}
