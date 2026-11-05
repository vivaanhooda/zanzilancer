// Command genstat measures the generator (generator evidence): for each arm it
// generates N units, checks every property that needs no engine, and writes
// one summary. With -units it also writes the units as JSON lines for the
// schema validator (../testdata/validate_units.py).
//
//	go run ./core/generate/genstat -n 10000 -out summary.json [-units DIR]
//
// It reads docs/profiles and runs no engine. Rejections are predicted by the
// typed constraints.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/coverage"
	"github.com/VivaanHooda/zanzilancer/core/generate"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

type engineStats struct {
	// Over all units of the arm; routed units are not counted as rejected.
	Rejected             int            `json:"rejected"`
	RejectedPct          float64        `json:"rejected_pct"`
	ByRule               map[string]int `json:"by_rule"`
	Routed               map[string]int `json:"routed"`
	RoutedUnits          int            `json:"routed_units"`
	UnsupportedModeQuery int            `json:"unsupported_consistency_queries"`
	Queries              int            `json:"queries"`
}

type armStats struct {
	Units            int                `json:"units"`
	UnitsPerSecond   float64            `json:"units_per_second"` // generation only, one core
	TypecheckClean   int                `json:"typecheck_clean"`
	Admitted         int                `json:"admitted_stratified"`
	Extended         int                `json:"extended_tier"`
	DistinctShapes   int                `json:"distinct_shape_hashes"`
	WitnessUnits     int                `json:"witness_units"`
	WitnessAgree     int                `json:"witness_agree"`
	NearMisses       int                `json:"near_misses"`
	NearMissOneTuple int                `json:"near_miss_one_tuple"`
	NearMissDeclared int                `json:"near_miss_verdict_as_declared"`
	NearMissFlips    int                `json:"near_miss_flips"`
	NearMissKinds    map[string]int     `json:"near_miss_kinds"`
	TargetVerdicts   map[string]int     `json:"query0_reference_verdicts"`
	TargetPct        map[string]float64 `json:"query0_reference_pct"`
	CheckVerdicts    map[string]int     `json:"all_check_reference_verdicts"`
	CheckPct         map[string]float64 `json:"all_check_reference_pct"`
	Pairs            map[string]float64 `json:"t2_coverage_pct_after_units"`
	PairsCovered     int                `json:"t2_covered"`
	PairsTotal       int                `json:"t2_feasible"`
	PairsUncovered   []string           `json:"t2_uncovered"`
	TriplesCovered   int                `json:"t3_subset_covered"`
	TriplesTotal     int                `json:"t3_subset_feasible"`
	InfeasibleSeen   int                `json:"infeasible_combinations_realised"`
	RulePaths        int                `json:"distinct_rule_paths"`
	CyclicUnits      int                `json:"cyclic_data_units"`
	DerivedFromBug   int                `json:"derived_from_bug"`
	GeneratorRules   map[string]int     `json:"generator_rules"`
	HistoryKnobs     bool               `json:"history_knobs"`
	HistoryUnits     int                `json:"units_with_history_rules"`
	ContextShapes    map[string]int     `json:"context_shape_units"`  // near-misses included
	ContextStyles    int                `json:"context_styles_seen"`  // distinct styles of shape key_count
	ContextStylesAll int                `json:"context_styles_total"` // styles in the grammar
	styles           map[string]bool
	Engines          map[string]*engineStats `json:"engines"`
	Generator        generate.Stats          `json:"generator_internal"`
	MeanTuples       float64                 `json:"mean_tuples"`
	MeanQueries      float64                 `json:"mean_queries"`
	MaxRelationsSeen int                     `json:"max_relations"`
	OutOfBoundsUnits int                     `json:"out_of_bounds_units"`
	InvalidOps       int                     `json:"invalid_ops"` // write of a present or delete of an absent tuple
}

func main() {
	n := flag.Int("n", 10000, "units per arm")
	seed := flag.Uint64("seed", 20261201, "campaign seed")
	out := flag.String("out", "summary.json", "summary file")
	units := flag.String("units", "", "directory for units as JSON lines")
	profiles := flag.String("profiles", "docs/profiles", "profile directory")
	flag.Parse()
	log.SetFlags(0)

	engines := map[string]generate.Constraints{}
	var all []generate.Constraints
	for _, e := range []string{"openfga", "spicedb"} {
		b, err := os.ReadFile(filepath.Join(*profiles, e+".profile.json"))
		if err != nil {
			log.Fatal(err)
		}
		var p ir.Profile
		if err := ir.UnmarshalStrict(b, &p); err != nil {
			log.Fatal(err)
		}
		engines[e] = generate.FromProfile(p)
		all = append(all, engines[e])
	}
	merged := generate.Merge(all...)

	summary := struct {
		Commit      string               `json:"tool_commit"` // "+dirty": the tree had other uncommitted files
		Seed        uint64               `json:"seed"`
		N           int                  `json:"n_per_arm"`
		Go          string               `json:"go"`
		Platform    string               `json:"platform"`
		Constraints generate.Constraints `json:"constraints"`
		Order       []string             `json:"arm_order"`
		Arms        map[string]*armStats `json:"arms"`
	}{toolCommit(), *seed, *n, runtime.Version(), runtime.GOOS + "/" + runtime.GOARCH, merged, nil, map[string]*armStats{}}
	for _, name := range generate.ArmNames() {
		p, err := generate.ArmPolicy(name, merged)
		if err != nil {
			log.Fatal(err)
		}
		st, err := measure(name, p, *n, *seed, engines, *units)
		if err != nil {
			log.Fatalf("%s: %v", name, err)
		}
		summary.Order = append(summary.Order, name)
		summary.Arms[name] = st
		log.Printf("%-22s %7.0f units/s  t2 %d/%d  t3 %d/%d  witness %d/%d", name, st.UnitsPerSecond, st.PairsCovered, st.PairsTotal,
			st.TriplesCovered, st.TriplesTotal, st.WitnessAgree, st.WitnessUnits)
	}
	b, err := json.MarshalIndent(summary, "", " ")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		log.Fatal(err)
	}
}

// toolCommit is the commit stamped by `go build` (empty under `go run`).
func toolCommit() string {
	bi, _ := debug.ReadBuildInfo()
	rev, dirty := "", ""
	if bi != nil {
		for _, s := range bi.Settings {
			switch {
			case s.Key == "vcs.revision":
				rev = s.Value
			case s.Key == "vcs.modified" && s.Value == "true":
				dirty = "+dirty"
			}
		}
	}
	return rev + dirty
}

func measure(name string, p generate.Policy, n int, seed uint64, engines map[string]generate.Constraints, dir string) (*armStats, error) {
	gen := generate.New()
	rng := rand.New(rand.NewPCG(seed, 1))
	us := make([]ir.Unit, n)
	start := time.Now()
	for i := range us {
		var err error
		if us[i], err = gen.Next(rng, p); err != nil {
			return nil, err
		}
	}
	st := &armStats{Units: n, UnitsPerSecond: float64(n) / time.Since(start).Seconds(), Generator: gen.Stats(),
		NearMissKinds: map[string]int{}, TargetVerdicts: map[string]int{}, CheckVerdicts: map[string]int{},
		Pairs: map[string]float64{}, GeneratorRules: map[string]int{}, ContextShapes: map[string]int{},
		HistoryKnobs: p.HistoryKnobs, ContextStylesAll: generate.ContextStyles(), styles: map[string]bool{}, Engines: map[string]*engineStats{}, PairsUncovered: []string{}}
	for e := range engines {
		st.Engines[e] = &engineStats{ByRule: map[string]int{}, Routed: map[string]int{}}
	}
	if dir != "" {
		if err := writeUnits(filepath.Join(dir, name+".jsonl"), us); err != nil {
			return nil, err
		}
	}
	byID := map[string]ir.Unit{}
	pairs, triples, paths := coverage.NewPairTracker(), coverage.NewTripleTracker(), coverage.NewPathSet()
	shapes := map[string]bool{}
	tuples, queries := 0, 0
	for i, u := range us {
		byID[u.UnitID] = u
		if len(ir.TypecheckUnit(u)) == 0 {
			st.TypecheckClean++
		}
		h, err := ir.ShapeHash(u)
		if err != nil {
			return nil, err
		}
		shapes[h] = true
		real := coverage.Realise(generate.ShapeVector(u))
		pairs.Add(real)
		triples.Add(real)
		switch i + 1 {
		case 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000:
			c, t := pairs.Covered()
			st.Pairs[fmt.Sprint(i+1)] = pct(c, t)
		}
		st.count(u, p, engines)
		tuples += len(u.Tuples)
		queries += len(u.Queries)
		if u.AdmittedStratified {
			if err := st.reference(u, paths); err != nil {
				return nil, err
			}
		}
		if u.Provenance.NearMissOf != "" {
			st.nearMiss(byID[u.Provenance.NearMissOf], u)
		}
	}
	st.PairsCovered, st.PairsTotal = pairs.Covered()
	st.TriplesCovered, st.TriplesTotal = triples.Covered()
	st.InfeasibleSeen = len(pairs.Infeasible) + len(triples.Infeasible)
	for _, c := range pairs.Uncovered() {
		st.PairsUncovered = append(st.PairsUncovered, c.String())
	}
	st.ContextStyles = len(st.styles)
	st.RulePaths, st.DistinctShapes = paths.Len(), len(shapes)
	st.MeanTuples, st.MeanQueries = float64(tuples)/float64(n), float64(queries)/float64(n)
	st.TargetPct, st.CheckPct = shares(st.TargetVerdicts), shares(st.CheckVerdicts)
	for _, e := range st.Engines {
		e.RejectedPct = pct(e.Rejected, n)
	}
	return st, nil
}

func (st *armStats) count(u ir.Unit, p generate.Policy, engines map[string]generate.Constraints) {
	if u.AdmittedStratified {
		st.Admitted++
	}
	if u.IRTier == ir.TierExtended {
		st.Extended++
	}
	if u.Provenance.DerivedFromBug {
		st.DerivedFromBug++
	}
	if generate.HasDataCycle(u.Module, u.Tuples) {
		st.CyclicUnits++
	}
	if slices.ContainsFunc(u.Provenance.GeneratorRules, generate.IsHistoryRule) {
		st.HistoryUnits++
	}
	for _, r := range u.Provenance.GeneratorRules {
		if s, ok := strings.CutPrefix(r, "knob:context_style:"); ok { // thousands of styles: count, don't list
			st.styles[s] = true
			r = "knob:context_style"
		}
		if s, ok := strings.CutPrefix(r, "knob:context_shape:"); ok {
			st.ContextShapes[s]++
		}
		if rest, ok := strings.CutPrefix(r, "knob:deep_chain:"); ok { // drop the length
			_, side, _ := strings.Cut(rest, ":")
			r = "knob:deep_chain:" + side
		}
		st.GeneratorRules[r]++
	}
	rels := 0
	for _, t := range u.Module.Types {
		rels += len(t.Relations)
	}
	st.MaxRelationsSeen = max(st.MaxRelationsSeen, rels)
	b := p.Bounds
	if len(u.Module.Types) > b.MaxTypes || rels > b.MaxRelations || u.Provenance.ShapeVector.MaxDepth > b.MaxExprDepth ||
		len(u.Tuples) > b.MaxTuples || len(u.Opseq) > b.MaxOps || len(u.Queries) > b.MaxQueries {
		st.OutOfBoundsUnits++
	}
	if !generate.OpsValid(u) {
		st.InvalidOps++
	}
	for name, c := range engines {
		e := st.Engines[name]
		bad, total := c.UnsupportedModes(u)
		e.UnsupportedModeQuery += bad
		e.Queries += total
		if routed := c.Routed(u); len(routed) > 0 {
			e.RoutedUnits++
			for _, f := range routed {
				e.Routed[f]++
			}
			continue
		}
		rules := map[string]bool{}
		for _, r := range c.CheckUnit(u) {
			rules[r.Rule] = true
		}
		for r := range rules {
			e.ByRule[r]++
		}
		if len(rules) > 0 {
			e.Rejected++
		}
	}
}

// reference evaluates every check (batch items included) of an admitted unit
// on its final state.
func (st *armStats) reference(u ir.Unit, paths *coverage.PathSet) error {
	ev, err := semantics.NewEvaluator(u.Module, generate.FinalState(u), semantics.Options{})
	if err != nil {
		return err
	}
	verdict := func(q ir.Query) (string, error) {
		d, w, err := ev.Evaluate(q)
		if err != nil {
			return "", err
		}
		paths.Add(w)
		v, _ := d.VerdictOf()
		st.CheckVerdicts[v.String()]++
		return v.String(), nil
	}
	for i, q := range u.Queries {
		items := q.Items
		if q.Kind == "check" {
			items = []ir.Query{q}
		}
		for _, it := range items {
			if it.Context != nil {
				continue // the reference ignores request context until conditions are added to the reference
			}
			v, err := verdict(it)
			if err != nil {
				return err
			}
			if i == 0 && q.Kind == "check" {
				st.TargetVerdicts[v]++
				if wt := u.Provenance.WitnessTarget; wt != nil {
					st.WitnessUnits++
					if wt.QueryIndex == 0 && wt.Verdict == v {
						st.WitnessAgree++
					}
				}
			}
		}
	}
	return nil
}

// nearMiss checks the one-tuple edit and the declared verdict. The declared
// verdict is compared with the reference here, not with the generator's word.
func (st *armStats) nearMiss(base, u ir.Unit) {
	st.NearMisses++
	st.NearMissKinds[u.Provenance.NearMissKind]++
	if generate.TupleDistance(base, u) == 1 {
		st.NearMissOneTuple++
	}
	d, _, err := semantics.Evaluate(u.Module, generate.FinalState(u), u.Queries[0])
	if err != nil {
		return
	}
	v, _ := d.VerdictOf()
	if v.String() == u.Provenance.WitnessTarget.Verdict {
		st.NearMissDeclared++
	}
	if u.Provenance.WitnessTarget.Verdict != base.Provenance.WitnessTarget.Verdict {
		st.NearMissFlips++
	}
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(int(float64(a)/float64(b)*10000+0.5)) / 100
}

func shares(m map[string]int) map[string]float64 {
	total := 0
	for _, n := range m {
		total += n
	}
	out := map[string]float64{}
	for k, n := range m {
		out[k] = pct(n, total)
	}
	return out
}

func writeUnits(path string, us []ir.Unit) (err error) {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, u := range us {
		if err := enc.Encode(u); err != nil {
			return err
		}
	}
	return w.Flush()
}
