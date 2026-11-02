package generate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/coverage"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

func loadProfile(t testing.TB, engine string) ir.Profile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "profiles", engine+".profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p ir.Profile
	if err := ir.UnmarshalStrict(b, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func p0(t testing.TB) (openfga, spicedb, merged Constraints) {
	openfga, spicedb = FromProfile(loadProfile(t, "openfga")), FromProfile(loadProfile(t, "spicedb"))
	return openfga, spicedb, Merge(openfga, spicedb)
}

func armPolicy(t testing.TB, arm string) Policy {
	_, _, c := p0(t)
	p, err := ArmPolicy(arm, c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func take(t testing.TB, p Policy, seed uint64, n int) []ir.Unit {
	t.Helper()
	g, rng := New(), rand.New(rand.NewPCG(seed, 1))
	out := make([]ir.Unit, n)
	for i := range out {
		var err error
		if out[i], err = g.Next(rng, p); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// unitsPerArm is small because `make check` runs under -race. The committed
// evidence (testdata/evidence) is the 10,000-per-arm run; ZL_GEN_N scales this.
func unitsPerArm() int {
	if n, err := strconv.Atoi(os.Getenv("ZL_GEN_N")); err == nil {
		return n
	}
	return 150
}

func hasRule(u ir.Unit, prefix string) bool {
	return slices.ContainsFunc(u.Provenance.GeneratorRules, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

func evalFinal(t testing.TB, u ir.Unit, q ir.Query) string {
	t.Helper()
	d, _, err := semantics.Evaluate(u.Module, FinalState(u), q)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := d.VerdictOf()
	return v.String()
}

// TestEveryArm checks the acceptance properties on every emitted unit.
func TestEveryArm(t *testing.T) {
	openfga, spicedb, _ := p0(t)
	for _, arm := range ArmNames() {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			p := armPolicy(t, arm)
			byID := map[string]ir.Unit{}
			pairs := coverage.NewPairTracker()
			for _, u := range take(t, p, 7, unitsPerArm()) {
				byID[u.UnitID] = u
				if vs := ir.TypecheckUnit(u); len(vs) > 0 {
					t.Fatalf("%s: %v", u.UnitID, vs)
				}
				if id, _ := ir.UnitID(u); id != u.UnitID {
					t.Fatalf("unit id %s, recomputed %s", u.UnitID, id)
				}
				if !reflect.DeepEqual(u.Provenance.ShapeVector, ShapeVector(u)) {
					t.Fatalf("%s: stale shape vector", u.UnitID)
				}
				if u.Provenance.DerivedFromBug || len(u.Provenance.GeneratorRules) == 0 {
					t.Fatalf("%s: provenance %+v", u.UnitID, u.Provenance)
				}
				if HasDataCycle(u.Module, everWritten(u)) {
					t.Fatalf("%s: cyclic data with the knob off", u.UnitID)
				}
				if !p.HistoryKnobs && slices.ContainsFunc(u.Provenance.GeneratorRules, IsHistoryRule) {
					t.Fatalf("%s: history rule with the group off: %v", u.UnitID, u.Provenance.GeneratorRules)
				}
				if !OpsValid(u) {
					t.Fatalf("%s: invalid ops", u.UnitID)
				}
				if len(u.Tuples) > p.Bounds.MaxTuples || len(u.Queries) > p.Bounds.MaxQueries || len(u.Opseq) > p.Bounds.MaxOps {
					t.Fatalf("%s: out of bounds", u.UnitID)
				}
				if arm != "naive" {
					for _, c := range []Constraints{openfga, spicedb} {
						if len(c.Routed(u)) > 0 {
							continue
						}
						if rs := c.CheckUnit(u); len(rs) > 0 {
							t.Fatalf("%s: %s rejects: %v", u.UnitID, c.Engine, rs)
						}
					}
				}
				pairs.Add(coverage.Realise(u.Provenance.ShapeVector))

				wt := u.Provenance.WitnessTarget
				if (wt != nil) != p.Arms.Witness {
					t.Fatalf("%s: witness_target %v in arm %s", u.UnitID, wt, arm)
				}
				if wt == nil {
					continue
				}
				if !u.AdmittedStratified {
					t.Fatalf("%s: witness unit is not admitted", u.UnitID)
				}
				if got := evalFinal(t, u, u.Queries[wt.QueryIndex]); got != wt.Verdict {
					t.Fatalf("%s: reference %s, target %s", u.UnitID, got, wt.Verdict)
				}
				if u.Provenance.NearMissOf == "" {
					continue
				}
				base, ok := byID[u.Provenance.NearMissOf]
				if !ok {
					t.Fatalf("%s: near_miss_of an unknown unit", u.UnitID)
				}
				if d := TupleDistance(base, u); d != 1 {
					t.Fatalf("%s: near-miss differs by %d tuples", u.UnitID, d)
				}
				if !reflect.DeepEqual(base.Module, u.Module) || !reflect.DeepEqual(base.Opseq, u.Opseq) || !reflect.DeepEqual(base.Queries, u.Queries) {
					t.Fatalf("%s: near-miss differs beyond tuples", u.UnitID)
				}
			}
			if len(pairs.Infeasible) > 0 {
				t.Errorf("a universal rule is wrong: %s was realised", pairs.Infeasible[0])
			}
			if p.Arms.ShapeCovering {
				if c, n := pairs.Covered(); c != n {
					t.Errorf("t=2 coverage %d/%d, missing %v", c, n, pairs.Uncovered()[0])
				}
			}
		})
	}
}

func TestDeterministicBySeed(t *testing.T) {
	for _, arm := range ArmNames() {
		p := armPolicy(t, arm)
		encode := func(seed uint64) []byte {
			b, err := json.Marshal(take(t, p, seed, 60))
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		a := encode(3)
		if !bytes.Equal(a, encode(3)) {
			t.Errorf("%s: same seed, different bytes", arm)
		}
		if bytes.Equal(a, encode(4)) {
			t.Errorf("%s: different seeds, same bytes", arm)
		}
	}
}

func TestSchemaValid(t *testing.T) {
	dir := t.TempDir()
	args := []string{"-I", filepath.Join("testdata", "validate_units.py"), filepath.Join("..", "..", "contracts", "v3")}
	for _, arm := range ArmNames() {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		for _, u := range take(t, armPolicy(t, arm), 11, 60) {
			if err := enc.Encode(u); err != nil {
				t.Fatal(err)
			}
		}
		f := filepath.Join(dir, arm+".jsonl")
		if err := os.WriteFile(f, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, f)
	}
	out, err := exec.Command("python3", args...).CombinedOutput()
	var ee *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.As(err, &ee) && ee.ExitCode() == 2:
		t.Skipf("no JSON schema validator: %s", out)
	case err != nil:
		t.Fatalf("%v\n%s", err, out)
	}
}

// TestCleanRoom: the packages import nothing that could read bench/.
func TestCleanRoom(t *testing.T) {
	forbidden := []string{"os", "io/fs", "embed", "os/exec", "path/filepath", "net", "net/http", "syscall"}
	for _, dir := range []string{".", filepath.Join("..", "coverage")} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatal(dir, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, im := range af.Imports {
				if path := strings.Trim(im.Path.Value, `"`); slices.Contains(forbidden, path) {
					t.Errorf("%s imports %s", f, path)
				}
			}
		}
	}
}

func TestTargetMix(t *testing.T) {
	p := armPolicy(t, "shape_witness")
	if p.Target.Allow <= p.Target.Deny || p.Target.Allow <= p.Target.Cond {
		t.Error("the default mix must be ALLOW-biased")
	}
	p.NearMissShare = 0
	count := func(m TargetMix) map[string]int {
		p.Target = m
		out := map[string]int{}
		for _, u := range take(t, p, 5, 120) {
			out[u.Provenance.WitnessTarget.Verdict]++
		}
		return out
	}
	if got := count(TargetMix{Allow: 1}); got["ALLOW"] != 120 {
		t.Errorf("all-ALLOW mix: %v", got)
	}
	if got := count(TargetMix{Deny: 1}); got["DENY"] != 120 {
		t.Errorf("all-DENY mix: %v", got)
	}
	if got := count(TargetMix{Cond: 1}); got["COND"] < 40 { // modules without conditions fall back to ALLOW
		t.Errorf("all-COND mix: %v", got)
	}
}

// TestAblationSwitches: each switch adds its content and nothing else does.
func TestAblationSwitches(t *testing.T) {
	for _, arm := range ArmNames() {
		p := armPolicy(t, arm)
		ops, covering, witness, near := 0, 0, 0, 0
		generators := map[string]bool{}
		for _, u := range take(t, p, 13, 120) {
			generators[u.Provenance.Generator] = true
			if len(u.Opseq) > 0 {
				ops++
			}
			if hasRule(u, "rows:t3_covering") {
				covering++
			}
			if u.Provenance.WitnessTarget != nil {
				witness++
			}
			if u.Provenance.NearMissOf != "" {
				near++
			}
		}
		want := "naive_random"
		if p.Arms.ShapeCovering {
			want = "shape_covering"
		}
		if p.Arms.Witness {
			want = "witness"
		}
		if len(generators) != 1 || !generators[want] {
			t.Errorf("%s: generators %v, want %s", arm, generators, want)
		}
		if (ops > 0) != p.Arms.StateSeq || (covering > 0) != p.Arms.ShapeCovering ||
			(witness > 0) != p.Arms.Witness || (near > 0) != p.Arms.Witness {
			t.Errorf("%s: ops=%d covering=%d witness=%d near=%d", arm, ops, covering, witness, near)
		}
	}
}

func TestNearMissKindsAndKeep(t *testing.T) {
	p := armPolicy(t, "shape_witness")
	p.NearMissShare, p.NearMissKeepShare, p.NearMissPerBase = 1, 0.3, 3
	byID, kinds, flips, keeps := map[string]ir.Unit{}, map[string]int{}, 0, 0
	for _, u := range take(t, p, 17, 400) {
		byID[u.UnitID] = u
		pv := u.Provenance
		if pv.NearMissOf == "" {
			continue
		}
		kinds[pv.NearMissKind]++
		base := byID[pv.NearMissOf]
		from, to := rankOf(base.Provenance.WitnessTarget.Verdict), rankOf(pv.WitnessTarget.Verdict)
		added := len(u.Tuples) > len(base.Tuples)
		switch pv.NearMissKind {
		case kindExclusionActive:
			if !added || to >= from {
				t.Errorf("%s: exclusion_active must add a tuple and lower the verdict", u.UnitID)
			}
		case kindStructural, kindSemantic:
			if added || to >= from {
				t.Errorf("%s: %s must remove a tuple and lower the verdict", u.UnitID, pv.NearMissKind)
			}
		case kindBoundaryAdd:
			if !added || to < from {
				t.Errorf("%s: boundary_add must add and not lower", u.UnitID)
			}
		case kindBoundaryRemove:
			if added || to < from {
				t.Errorf("%s: boundary_remove must remove and not lower", u.UnitID)
			}
		}
		if from == to {
			keeps++
		} else {
			flips++
		}
	}
	for _, k := range []string{kindStructural, kindSemantic, kindExclusionActive, kindBoundaryAdd, kindBoundaryRemove} {
		if kinds[k] == 0 {
			t.Errorf("no near-miss of kind %s (%v)", k, kinds)
		}
	}
	if flips == 0 || keeps == 0 {
		t.Errorf("flips=%d keeps=%d", flips, keeps)
	}
}

// longestChain is the longest path of tuples subject -> object.
func longestChain(g []ir.Tuple) int {
	next := map[ir.ObjectRef][]ir.ObjectRef{}
	for _, t := range g {
		if !t.Subject.Wildcard {
			next[t.Object] = append(next[t.Object], ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID})
		}
	}
	memo := map[ir.ObjectRef]int{}
	var depth func(o ir.ObjectRef) int
	depth = func(o ir.ObjectRef) int {
		if d, ok := memo[o]; ok {
			return d
		}
		memo[o] = 0
		best := 0
		for _, n := range next[o] {
			best = max(best, 1+depth(n))
		}
		memo[o] = best
		return best
	}
	best := 0
	for o := range next {
		best = max(best, depth(o))
	}
	return best
}

func TestKnobDeepChain(t *testing.T) {
	p := armPolicy(t, "full")
	p.DeepChainShare = 1
	limits := p.Constraints.ResolveDepths
	if !slices.Equal(limits, []int{25, 50}) {
		t.Fatalf("resolve limits %v", limits)
	}
	sides, beyond := map[string]int{}, map[int]int{}
	for _, u := range take(t, p, 23, 200) {
		for _, r := range u.Provenance.GeneratorRules {
			rest, ok := strings.CutPrefix(r, "knob:deep_chain:")
			if !ok || u.Provenance.NearMissOf != "" { // a near-miss may cut the chain
				continue
			}
			n, side, _ := strings.Cut(rest, ":")
			want, err := strconv.Atoi(n)
			if err != nil {
				t.Fatal(err)
			}
			if got := longestChain(everWritten(u)); got < want {
				t.Fatalf("%s: chain of %d tuples, rule says %d", u.UnitID, got, want)
			}
			if extra := len(everWritten(u)) - want; extra > maxChainExtra+2*4+2 { // plus re-written and padding tuples and a context pair
				t.Errorf("%s: %d tuples besides the chain of %d", u.UnitID, extra, want)
			}
			sides[side]++
			for _, l := range limits {
				if want > l {
					beyond[l]++
				}
			}
		}
	}
	if sides["base"] == 0 || sides["subtract"] == 0 || beyond[25] == 0 || beyond[50] == 0 {
		t.Errorf("sides %v, beyond limits %v", sides, beyond)
	}
}

func TestKnobSubtractSide(t *testing.T) {
	p := armPolicy(t, "shape_witness")
	p.SubtractShare = 1
	populated := 0
	for _, u := range take(t, p, 29, 150) {
		if !hasRule(u, "knob:subtract_side") || u.Provenance.NearMissOf != "" {
			continue
		}
		neg := subtractRelations(u.Module)
		ok := slices.ContainsFunc(u.Tuples, func(x ir.Tuple) bool {
			return neg[ir.RelKey{Type: x.Object.Type, Relation: x.Relation}] && strings.Contains(x.Subject.ID, "_sub") || isTupleset(u.Module, x)
		})
		if ok {
			populated++
		}
		asked := slices.ContainsFunc(u.Queries, func(q ir.Query) bool {
			return q.Kind == "check" && strings.Contains(q.Subject.ID, "_sub")
		})
		if !asked {
			t.Fatalf("%s: subtract decoy is never queried", u.UnitID)
		}
	}
	if populated < 10 {
		t.Errorf("only %d units populate a subtract side", populated)
	}
	p.SubtractShare, p.DeepChainShare = 0, 0
	for _, u := range take(t, p, 29, 100) {
		if hasRule(u, "knob:subtract_side") {
			t.Fatal("subtract side populated with the knob at 0")
		}
	}
}

func TestKnobDeepOnlySubject(t *testing.T) {
	p := armPolicy(t, "shape_witness")
	p.DeepOnlyShare = 1
	queried, allowed := 0, 0
	for _, u := range take(t, p, 31, 100) {
		hosts := 0
		for _, td := range u.Module.Types {
			for _, rd := range td.Relations {
				for _, a := range rd.Allowed {
					if a.Type == tRobot {
						hosts++
						if td.Name != tSquad {
							t.Fatalf("robot is admitted directly by %s#%s", td.Name, rd.Name)
						}
					}
				}
			}
		}
		if hosts != 1 {
			t.Fatalf("robot is admitted by %d relations", hosts)
		}
		if hasRule(u, "knob:deep_only_subject_queried") {
			queried++
			if u.Queries[0].Subject.Type != tRobot {
				t.Fatal("target subject is not a robot")
			}
			if u.Provenance.WitnessTarget.Verdict == "ALLOW" {
				allowed++
			}
		}
	}
	if queried == 0 || allowed == 0 {
		t.Errorf("queried=%d allowed=%d", queried, allowed)
	}
}

func TestKnobCyclicData(t *testing.T) {
	_, spicedb, _ := p0(t)
	p := armPolicy(t, "full")
	p.CyclicData, p.CyclicShare = true, 1
	cyclic := 0
	for _, u := range take(t, p, 37, 120) {
		if !hasRule(u, "knob:cyclic_data") || u.Provenance.NearMissOf != "" {
			continue
		}
		cyclic++
		if !HasDataCycle(u.Module, everWritten(u)) {
			t.Fatalf("%s: knob fired without a cycle", u.UnitID)
		}
		if !slices.Contains(spicedb.Routed(u), "cyclic_data") {
			t.Fatalf("%s: cyclic unit is not routed away from SpiceDB (P-3)", u.UnitID)
		}
	}
	if cyclic < 20 {
		t.Errorf("%d cyclic units", cyclic)
	}
}

func TestKnobExtendedShare(t *testing.T) {
	openfga, spicedb, _ := p0(t)
	p := armPolicy(t, "shape_witness")
	p.ExtendedShare = 1
	feats := map[ir.ExtendedFeature]int{}
	for _, u := range take(t, p, 41, 150) {
		for _, f := range u.Provenance.ExtendedFeatures {
			feats[f]++
		}
		if len(spicedb.Routed(u)) > 0 {
			t.Fatalf("%s: SpiceDB must run extended units", u.UnitID)
		}
		userset := slices.Contains(u.Provenance.ExtendedFeatures, ir.FeatArrowTuplesetUserset)
		if userset != (len(openfga.Routed(u)) > 0) {
			t.Fatalf("%s: OpenFGA routing disagrees with arrow_tupleset_userset", u.UnitID)
		}
	}
	if feats[ir.FeatArrowTuplesetUserset] == 0 || feats[ir.FeatArrowTargetPartial] == 0 {
		t.Errorf("features %v", feats)
	}
	p.ExtendedShare = 0
	for _, u := range take(t, p, 41, 100) {
		if u.IRTier != ir.TierPortable {
			t.Fatal("extended unit with share 0")
		}
	}
	p.ExtendedShare = 1
	p.Constraints = openfga // OpenFGA alone runs only arrow_target_partial
	for _, u := range take(t, p, 41, 60) {
		if len(openfga.Routed(u)) > 0 {
			t.Fatalf("%s: OpenFGA-only policy emitted a routed unit", u.UnitID)
		}
	}
}

// TestStateSequencePatterns checks every pattern's defining states with the
// reference at the op where it matters.
func TestStateSequencePatterns(t *testing.T) {
	p := armPolicy(t, "full")
	p.StateSeqShare, p.TokenShare, p.NearMissShare = 1, 1, 0
	seen := map[string]int{}
	modes := map[string]bool{}
	for _, u := range take(t, p, 43, 250) {
		pattern := ""
		for _, r := range u.Provenance.GeneratorRules {
			if s, ok := strings.CutPrefix(r, "seq:"); ok {
				pattern = s
			}
		}
		if pattern == "" {
			continue
		}
		seen[pattern]++
		if u.Queries[0].Consistency == nil || u.Queries[0].Consistency.Mode != "fully_consistent" {
			t.Fatalf("%s: final target query is not fully consistent", u.UnitID)
		}
		g := u.Tuples
		verdictAt := func() string {
			v, err := refVerdict(u.Module, g, u.Queries[0])
			if err != nil {
				t.Fatal(err)
			}
			return v.String()
		}
		states := []string{verdictAt()} // after each mutation that changes the state
		var muts []string
		fresh := 0
		for _, op := range u.Opseq {
			if op.Query != nil {
				modes[op.Query.Consistency.Mode] = true
				if op.Query.Consistency.TokenRef != "" {
					fresh++
				}
				continue
			}
			before := len(g)
			g = applyOp(g, op)
			if len(g) != before {
				muts = append(muts, op.Op)
				states = append(states, verdictAt())
			}
		}
		switch pattern {
		case seqReadYourWrites:
			if len(states) != 2 || states[0] == states[1] {
				t.Fatalf("%s: read-your-writes states %v", u.UnitID, states)
			}
		case seqRevocation:
			if muts[0] != "delete" || states[0] == states[1] {
				t.Fatalf("%s: revocation %v %v", u.UnitID, muts, states)
			}
		case seqSnapshotPair:
			if muts[0] != "delete" || states[0] == states[1] || states[2] != states[0] {
				t.Fatalf("%s: snapshot pair %v %v", u.UnitID, muts, states)
			}
		case seqNewEnemy:
			// Revoke, then add content: the subject must not gain the verdict
			// it would have had with both tuples.
			if muts[0] != "delete" || muts[1] != "write" {
				t.Fatalf("%s: new enemy ops %v", u.UnitID, muts)
			}
			if len(states) > 3 && states[2] == states[3] {
				t.Fatalf("%s: new enemy states %v", u.UnitID, states)
			}
		}
		if fresh == 0 {
			t.Fatalf("%s: %s without a token_ref", u.UnitID, pattern)
		}
	}
	for _, s := range []string{seqReadYourWrites, seqRevocation, seqSnapshotPair, seqNewEnemy} {
		if seen[s] == 0 {
			t.Errorf("pattern %s never fired: %v", s, seen)
		}
	}
	for _, m := range []string{"minimize_latency", "at_least_as_fresh", "at_exact_snapshot", "fully_consistent"} {
		if !modes[m] {
			t.Errorf("consistency mode %s never used", m)
		}
	}
}

func TestPolicyValidate(t *testing.T) {
	p := armPolicy(t, "full")
	for name, bad := range map[string]func(*Policy){
		"share":  func(p *Policy) { p.DeepChainShare = 1.5 },
		"t":      func(p *Policy) { p.T = 4 },
		"target": func(p *Policy) { p.Target = TargetMix{} },
		"bounds": func(p *Policy) { p.Bounds.MaxTuples = 3 },
	} {
		q := p
		bad(&q)
		if _, err := New().Next(rand.New(rand.NewPCG(1, 1)), q); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var back Policy
	if err := ir.UnmarshalStrict(b, &back); err != nil || !reflect.DeepEqual(p, back) {
		t.Errorf("policy does not round-trip: %v", err)
	}
	for _, bad := range []string{"nope", "naive_nohist"} {
		if _, err := ArmPolicy(bad, Constraints{}); err == nil {
			t.Errorf("unknown arm %s accepted", bad)
		}
	}
}

func BenchmarkNext(b *testing.B) {
	for _, arm := range ArmNames() {
		b.Run(arm, func(b *testing.B) {
			p := armPolicy(b, arm)
			g, rng := New(), rand.New(rand.NewPCG(1, 1))
			for b.Loop() {
				if _, err := g.Next(rng, p); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "units/s")
		})
	}
}

func ExampleArmNames() {
	fmt.Println(ArmNames())
	// Output: [naive naive_filtered shape witness state_seq shape_witness full shape_nohist witness_nohist state_seq_nohist shape_witness_nohist full_nohist]
}
