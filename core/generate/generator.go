package generate

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/coverage"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Generator produces units (docs/design/interfaces.md §4).
type Generator interface {
	// Next returns the next unit: valid zl-unit/3 and Typecheck-clean in its
	// tier. A near-miss unit follows its base unit in later calls.
	Next(rng *rand.Rand, p Policy) (ir.Unit, error)
}

// Stats counts what happened inside a generator.
type Stats struct {
	Units           int            `json:"units"`
	NearMisses      int            `json:"near_misses"`
	NearMissFailed  int            `json:"near_miss_failed"`   // no suitable edit found
	ModuleAttempts  int            `json:"module_attempts"`    // modules drawn
	ModuleRejected  map[string]int `json:"module_rejected"`    // by constraint rule, before emission
	WitnessAttempts int            `json:"witness_attempts"`   // syntheses tried
	WitnessRetried  int            `json:"witness_retried"`    // syntheses whose reference verdict missed the target
	ModulesDropped  int            `json:"modules_dropped"`    // modules on which every synthesis failed
	SeqFellBack     int            `json:"state_seq_fellback"` // units that stayed static for lack of a pattern
}

// Gen is the Generator implementation. It is stateful: it remembers which
// feature combinations its units realised (the covering arm steers by that)
// and queues near-misses. Use one Gen per campaign, with one rng; the unit
// stream is a function of (rng seed, policies passed).
type Gen struct {
	pairs, triples *coverage.Tracker
	failed         map[string]int // steering target -> failed attempts
	pending        []ir.Unit
	stats          Stats
}

var _ Generator = (*Gen)(nil)

// New returns a generator with empty coverage.
func New() *Gen {
	return &Gen{pairs: coverage.NewPairTracker(), triples: coverage.NewTripleTracker(),
		failed: map[string]int{}, stats: Stats{ModuleRejected: map[string]int{}}}
}

// Stats returns a copy of the counters.
func (g *Gen) Stats() Stats { return g.stats }

// Pairs returns the t=2 coverage of the emitted units.
func (g *Gen) Pairs() *coverage.Tracker { return g.pairs }

// Triples returns the t=3 coverage of the emitted units.
func (g *Gen) Triples() *coverage.Tracker { return g.triples }

// maxModules bounds the modules tried per unit; maxSyntheses the syntheses per module.
const (
	maxModules   = 5000 // the filtered naive arm rejects most modules
	maxSyntheses = 8
	// maxChainExtra bounds the witness tuples of a deep-chain unit beyond the
	// chain itself.
	maxChainExtra = 12
)

var errRetry = errors.New("generate: attempt failed")

// Next implements Generator.
func (g *Gen) Next(rng *rand.Rand, p Policy) (ir.Unit, error) {
	if err := p.Validate(); err != nil {
		return ir.Unit{}, err
	}
	p = p.effective()
	if len(g.pending) == 0 {
		// 53 bits survive every JSON reader and SQLite's signed integers.
		seed := rng.Uint64() >> 11
		us, err := g.fresh(seed, p)
		if err != nil {
			return ir.Unit{}, err
		}
		g.pending = us
	}
	u := g.pending[0]
	g.pending = g.pending[1:]
	real := coverage.Realise(u.Provenance.ShapeVector)
	g.pairs.Add(real)
	g.triples.Add(real)
	g.stats.Units++
	return u, nil
}

// fresh generates a base unit and its near-misses.
func (g *Gen) fresh(seed uint64, p Policy) ([]ir.Unit, error) {
	r := rand.New(rand.NewPCG(seed, 0x7a616e7a696c))
	for range maxModules {
		var u ir.Unit
		var err error
		if p.Arms.Naive() {
			u, err = g.naive(r, seed, p)
		} else {
			u, err = g.shaped(r, seed, p)
		}
		if errors.Is(err, errRetry) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out := []ir.Unit{u}
		if u.Provenance.WitnessTarget == nil || !chance(r, p.NearMissShare) {
			return out, nil
		}
		seen := map[string]bool{}
		for range p.NearMissPerBase {
			n, ok, err := nearMiss(r, u, p, chance(r, p.NearMissKeepShare))
			if err != nil {
				return nil, err
			}
			if !ok || seen[n.UnitID] {
				g.stats.NearMissFailed++
				continue
			}
			seen[n.UnitID] = true
			g.stats.NearMisses++
			out = append(out, n)
		}
		return out, nil
	}
	return nil, fmt.Errorf("generate: no unit after %d modules (seed %d)", maxModules, seed)
}

// accept checks a drawn module against the constraints and tallies rejections.
func (g *Gen) accept(m ir.Module, c Constraints) bool {
	g.stats.ModuleAttempts++
	rej := c.Check(m)
	rules := map[string]bool{}
	for _, x := range rej {
		if !rules[x.Rule] {
			rules[x.Rule] = true
			g.stats.ModuleRejected[x.Rule]++
		}
	}
	return len(rej) == 0
}

func (g *Gen) naive(r *rand.Rand, seed uint64, p Policy) (ir.Unit, error) {
	const perType = 3
	m := naiveModule(r, chance(r, p.ExtendedShare))
	if vs, _ := ir.Typecheck(m, ir.Extended); len(vs) > 0 {
		return ir.Unit{}, errRetry
	}
	if _, err := ir.Stratify(m); err != nil && !chance(r, p.NonStratifiedShare) {
		return ir.Unit{}, errRetry
	}
	rules := []string{"naive_random"}
	if p.NaiveFilter {
		if !g.accept(m, p.Constraints) {
			return ir.Unit{}, errRetry
		}
		rules = append(rules, "constraint_filter")
	}
	u := ir.Unit{Seed: seed, Module: m, Tuples: randomTuples(r, m, r.IntN(13), perType, p.CyclicData),
		Queries: naiveQueries(r, m, perType)}
	u.Provenance = ir.Provenance{Generator: "naive_random", GeneratorRules: rules}
	return sealUnit(u)
}

// shaped generates a unit of a non-naive arm.
func (g *Gen) shaped(r *rand.Rand, seed uint64, p Policy) (ir.Unit, error) {
	row, goal := randomRow(r), (*coverage.Combo)(nil)
	rules := []string{"rows:random"}
	if p.Arms.ShapeCovering {
		row, goal = g.steer(r, p)
		rules = []string{fmt.Sprintf("rows:t%d_covering", p.T)}
	}
	if p.Constraints.NoConditions {
		row = withoutConditions(row)
	}
	retry := func() (ir.Unit, error) {
		if goal != nil {
			g.failed[goal.String()]++
		}
		return ir.Unit{}, errRetry
	}
	extended := len(p.Constraints.Extended) > 0 && row[coverage.FArrow] == coverage.Yes && chance(r, p.ExtendedShare)
	bp := buildModule(r, row, p, extended)
	if vs, _ := ir.Typecheck(bp.m, ir.Extended); len(vs) > 0 {
		return ir.Unit{}, fmt.Errorf("generate: built an ill-formed module: %v", vs[0])
	}
	if !g.accept(bp.m, p.Constraints) {
		return retry()
	}
	u := ir.Unit{Seed: seed, Module: bp.m}
	u.Provenance.Generator = "naive_random" // only the state-seq arm is on
	if p.Arms.ShapeCovering {
		u.Provenance.Generator = "shape_covering"
	}
	if p.Arms.Witness {
		u.Provenance.Generator = "witness"
	}
	u.Provenance.GeneratorRules = append(rules, bp.rules...)

	var err error
	if p.Arms.Witness {
		err = g.witnessed(r, &u, bp, p)
	} else {
		g.unwitnessed(r, &u, bp, p)
	}
	if err != nil {
		if errors.Is(err, errRetry) {
			g.stats.ModulesDropped++
			return retry()
		}
		return ir.Unit{}, err
	}
	if bp.ctx != nil {
		ts, qs := contextPair(*bp.ctx)
		u.Tuples, u.Queries = append(u.Tuples, ts...), append(u.Queries, qs...)
		u.Provenance.GeneratorRules = append(u.Provenance.GeneratorRules, bp.ctx.rules...)
	}
	if len(u.Queries) > p.Bounds.MaxQueries || len(u.Tuples) > p.Bounds.MaxTuples || len(u.Opseq) > p.Bounds.MaxOps {
		return retry()
	}
	if !p.CyclicData && HasDataCycle(u.Module, everWritten(u)) {
		return retry()
	}
	u, err = sealUnit(u)
	if err != nil {
		return ir.Unit{}, err
	}
	if goal != nil && !coverage.Realise(u.Provenance.ShapeVector).Has(*goal) {
		g.failed[goal.String()]++
	}
	return u, nil
}

// unwitnessed fills in random tuples and, for the state-seq arm, a sequence
// around an arbitrary tuple. No verdict is claimed.
func (g *Gen) unwitnessed(r *rand.Rand, u *ir.Unit, bp blueprint, p Policy) {
	const perType = 3
	n := []int{4 + r.IntN(8), 8 + r.IntN(10), 16 + r.IntN(20), 30 + r.IntN(10)}[max(0, bp.row[coverage.FFanout])]
	u.Tuples = randomTuples(r, bp.m, n, perType, p.CyclicData)
	if want := fanoutTarget(r, bp.row); want > 1 && len(u.Tuples) > 0 {
		z := newSynth(r, &u.Module, p, ir.Subject{Type: tUser})
		for _, t := range u.Tuples {
			z.add(t)
		}
		z.padFanout(u.Tuples[0].Object, want)
		u.Tuples = z.tuples
	}
	q := randomCheck(r, bp.m, perType)
	q.Object = &ir.ObjectRef{Type: tDoc, ID: "document1"}
	q.Relation = pick(r, bp.targets)
	u.Queries = buildQueries(r, bp.m, p, bp.row, q, bp.targets, u.Tuples, nil)
	if p.Arms.StateSeq && chance(r, p.StateSeqShare) {
		if s, ok := buildSequence(r, p, u.Tuples, q, shuffled(r, u.Tuples)[:min(2, len(u.Tuples))], chance(r, 0.3)); ok {
			u.Tuples, u.Opseq = s.initial, s.ops
			u.Provenance.GeneratorRules = append(u.Provenance.GeneratorRules, s.rules...)
		} else {
			g.stats.SeqFellBack++
		}
	}
}

// witnessed synthesises tuples for a target verdict (with a state sequence
// when that arm is on) and verifies the verdict with the reference.
func (g *Gen) witnessed(r *rand.Rand, u *ir.Unit, bp blueprint, p Policy) error {
	for range maxSyntheses {
		g.stats.WitnessAttempts++
		ok, err := g.synthesise(r, u, bp, p)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		g.stats.WitnessRetried++
	}
	return errRetry
}

func (g *Gen) synthesise(r *rand.Rand, u *ir.Unit, bp blueprint, p Policy) (bool, error) {
	subj := ir.Subject{Type: tUser, ID: "user_q"}
	if slices.Contains(bp.rules, "knob:deep_only_subject") && chance(r, 0.6) {
		subj = ir.Subject{Type: tRobot, ID: "robot_q"}
	}
	z := newSynth(r, &u.Module, p, subj)
	rowFan := bp.row[coverage.FFanout]
	z.compact = rowFan == coverage.Fan1

	target := drawTarget(r, p.Target)
	// A state unit that must end at DENY starts from an ALLOW witness and
	// loses it through its ops.
	seq := p.Arms.StateSeq && chance(r, p.StateSeqShare)
	static := target
	if seq && target == semantics.Deny {
		static = semantics.Allow
	}
	rel, v := z.drawRelation(bp.targets, static)
	if v != static { // module cannot produce the verdict; v is what it can
		static = v
		if !seq || target != semantics.Deny {
			target = v
		}
	}
	if static == semantics.Deny {
		seq = false
	}
	obj := ir.ObjectRef{Type: tDoc, ID: "document1"}
	z.next[tDoc] = 1

	rootKey := ir.RelKey{Type: tDoc, Relation: rel}
	chain := 0
	if len(p.Constraints.ResolveDepths) > 0 && z.reaches[rootKey] && chance(r, p.DeepChainShare) {
		chain = pick(r, p.Constraints.ResolveDepths) + p.ChainMargin
		z.chain, z.chainSide = chain, "base"
		if z.subtractLeadsToChain(rootKey) && chance(r, 0.6) {
			z.chain, z.subtractChain, z.chainSide = 0, chain, "subtract"
		}
	}
	if !z.realise(obj, rel, static, 0) {
		return false, nil
	}
	chained := chain > 0 && z.chain == 0 && z.subtractChain == 0
	switch {
	case !chained:
		z.chainSide = ""
	case len(z.tuples) > chain+maxChainExtra:
		return false, nil // several branches grew; a chain unit must stay tiny
	default:
		z.rules[fmt.Sprintf("knob:deep_chain:%d:%s", chain, z.chainSide)] = true
	}

	// Chain units stay tiny: nothing but the chain and its decoys.
	if !chained {
		limit := 0
		if rowFan == coverage.Fan1 {
			limit = 1
		}
		z.addNoise(u.Module, r.IntN(5), limit)
	}
	if want := fanoutTarget(r, bp.row); want > 1 && (!chained || want <= 4) {
		z.padFanout(obj, want)
	}
	tuples := z.tuples
	if p.CyclicData && bp.row[coverage.FRecursion] != coverage.RecNone && chance(r, p.CyclicShare) {
		if cyc, ok := closeCycle(r, u.Module, tuples); ok {
			tuples = cyc
			z.rules["knob:cyclic_data"] = true
		}
	}
	q := checkQuery(subj, rel, obj)
	got, err := refVerdict(u.Module, tuples, q)
	if err != nil || got != static {
		return false, err
	}

	s := sequence{initial: tuples}
	if seq {
		cands, err := flips(r, u.Module, tuples, q, static, 2)
		if err != nil {
			return false, err
		}
		var ok bool
		if s, ok = buildSequence(r, p, tuples, q, cands, target == semantics.Deny); !ok {
			g.stats.SeqFellBack++
			if target == semantics.Deny {
				return false, nil
			}
			s = sequence{initial: tuples}
		}
	}
	base := *u
	u.Tuples, u.Opseq = s.initial, s.ops
	got, err = refVerdict(u.Module, FinalState(*u), q)
	if err != nil || got != target {
		*u = base
		return false, err
	}
	u.Queries = buildQueries(r, u.Module, p, bp.row, q, bp.targets, tuples, z.decoys)
	if len(s.ops) > 0 {
		u.Queries[0].Consistency = &ir.Consistency{Mode: "fully_consistent"}
	}
	u.Provenance.WitnessTarget = &ir.WitnessTarget{QueryIndex: 0, Verdict: target.String()}
	u.Provenance.GeneratorRules = append(u.Provenance.GeneratorRules, "witness:"+target.String())
	extra := make([]string, 0, len(z.rules))
	for k := range z.rules {
		extra = append(extra, k)
	}
	sort.Strings(extra)
	u.Provenance.GeneratorRules = append(append(u.Provenance.GeneratorRules, extra...), s.rules...)
	if subj.Type == tRobot {
		u.Provenance.GeneratorRules = append(u.Provenance.GeneratorRules, "knob:deep_only_subject_queried")
	}
	return true, nil
}

// drawTarget draws a verdict by weight.
func drawTarget(r *rand.Rand, t TargetMix) semantics.Verdict {
	x := r.Float64() * (t.Allow + t.Cond + t.Deny)
	switch {
	case x < t.Allow:
		return semantics.Allow
	case x < t.Allow+t.Cond:
		return semantics.Cond
	}
	return semantics.Deny
}

// drawRelation picks a target relation that can produce v, preferring the main
// target (the last one). If none can, it falls back to ALLOW, then to DENY.
func (z *synth) drawRelation(targets []string, v semantics.Verdict) (string, semantics.Verdict) {
	for _, want := range []semantics.Verdict{v, semantics.Allow} {
		if want == semantics.Deny {
			break
		}
		var able []string
		for _, t := range targets {
			if z.ok(ir.RelKey{Type: tDoc, Relation: t}, want, 0) {
				able = append(able, t)
			}
		}
		if len(able) == 0 {
			continue
		}
		if last := targets[len(targets)-1]; slices.Contains(able, last) && chance(z.r, 0.6) {
			return last, want
		}
		return pick(z.r, able), want
	}
	if chance(z.r, 0.7) {
		return targets[len(targets)-1], semantics.Deny
	}
	return pick(z.r, targets), semantics.Deny
}

// fanoutTarget draws the number of tuples the widest (object, relation) should hold.
func fanoutTarget(r *rand.Rand, row coverage.Row) int {
	switch row[coverage.FFanout] {
	case coverage.Fan2to4:
		return 2 + r.IntN(3)
	case coverage.Fan5to16:
		return 5 + r.IntN(6)
	case coverage.Fan17Plus:
		return 17 + r.IntN(8)
	}
	return 1
}

// randomRow draws a buildable row level by level (the arm without covering).
func randomRow(r *rand.Rand) coverage.Row {
	return completeRow(r, coverage.EmptyRow(), func([]int, coverage.Row, int) []int { return nil })
}

// completeRow assigns the free factors in random order. rank may return the
// preferred levels among the buildable ones; nil means any of them.
func completeRow(r *rand.Rand, row coverage.Row, rank func(levels []int, row coverage.Row, f int) []int) coverage.Row {
	for _, f := range shuffled(r, coverage.AllFactors()) {
		if row[f] != coverage.Unset {
			continue
		}
		var able []int
		for l := range coverage.Factors[f].Levels {
			row[f] = l
			if coverage.Buildable(row) {
				able = append(able, l)
			}
		}
		if best := rank(able, row, f); len(best) > 0 {
			able = best
		}
		row[f] = pick(r, able)
	}
	return row
}

// withoutConditions clears the condition levels for engines without conditions.
func withoutConditions(row coverage.Row) coverage.Row {
	row[coverage.FCondition] = coverage.CondNone
	if w := row[coverage.FWildcard]; w == coverage.WildConditioned || w == coverage.WildMixed {
		row[coverage.FWildcard] = coverage.WildPlain
	}
	return row
}

// maxFailures is how often a steering goal may fail before it is set aside.
const maxFailures = 12

// steer returns the row the covering arm asks for next and the combination it
// aims at: an uncovered pair, then (T=3) an uncovered triple, then the least
// covered of a few random pairs. The rest of the row greedily takes the level
// that completes the most uncovered pairs (AETG style).
func (g *Gen) steer(r *rand.Rand, p Policy) (coverage.Row, *coverage.Combo) {
	open := func(tr *coverage.Tracker) (coverage.Combo, bool) {
		var xs []coverage.Combo
		for _, c := range tr.Uncovered() {
			if g.failed[c.String()] < maxFailures {
				xs = append(xs, c)
			}
		}
		if len(xs) == 0 {
			return coverage.Combo{}, false
		}
		return pick(r, xs), true
	}
	goal, ok := open(g.pairs)
	covering := ok
	if !ok && p.T == 3 {
		goal, ok = open(g.triples)
	}
	if !ok {
		goal = pick(r, g.pairs.Domain)
		for range 8 {
			if c := pick(r, g.pairs.Domain); g.pairs.Count(c) < g.pairs.Count(goal) {
				goal = c
			}
		}
	}
	row := completeRow(r, goal.Row(), func(levels []int, row coverage.Row, f int) []int {
		if !covering {
			return nil
		}
		var best []int
		top := -1
		for _, l := range levels {
			n := 0
			for f2, l2 := range row {
				if f2 == f || l2 == coverage.Unset {
					continue
				}
				c := coverage.Combo{Factors: []int{f, f2}, Levels: []int{l, l2}}
				if f2 < f {
					c = coverage.Combo{Factors: []int{f2, f}, Levels: []int{l2, l}}
				}
				if g.pairs.Count(c) == 0 {
					n++
				}
			}
			if n > top {
				top, best = n, nil
			}
			if n == top {
				best = append(best, l)
			}
		}
		return best
	})
	return row, &goal
}
