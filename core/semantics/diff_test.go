package semantics_test

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
	"github.com/VivaanHooda/zanzilancer/core/semantics/bruteforce"
)

var writeRun = flag.Bool("zl.write-run", false, "write testdata/bruteforce_run.txt from the differential run")

func readSeeds(t testing.TB) []uint64 {
	f, err := os.Open("testdata/seeds.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var seeds []uint64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		v, err := strconv.ParseUint(line, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seeds = append(seeds, v)
	}
	return seeds
}

type diffStats struct {
	instances, nonStrat, extended, partial int
	usersetTS, withExcluded                int
	queries, disagreements                 int
	byKind                                 map[string]int
	verdicts                               map[string]int
	witnesses, shapeChecked                int
	firstDisagreements                     []string
}

// diffInstance compares the reference with the brute force on every query
// of one generated instance.
func diffInstance(t testing.TB, seed uint64, inst instance, st *diffStats) {
	ev, err := semantics.NewEvaluator(inst.m, inst.g, semantics.Options{})
	if err != nil {
		t.Fatalf("seed %d: reference rejected a generated instance: %v", seed, err)
	}
	bf, bErr := bruteforce.New(inst.m, inst.g)
	_, sErr := ir.Stratify(inst.m)
	refNonStrat := errors.Is(sErr, ir.ErrNotStratified)
	bfNonStrat := errors.Is(bErr, bruteforce.ErrNotStratified)
	if bErr != nil && !bfNonStrat {
		t.Fatalf("seed %d: brute force refused: %v", seed, bErr)
	}
	st.instances++
	if inst.extended && slices.Contains(inst.features, ir.FeatArrowTargetPartial) {
		st.partial++
	}
	if inst.extended {
		st.extended++
	}
	if slices.Contains(inst.features, ir.FeatArrowTuplesetUserset) {
		st.usersetTS++
	}
	qs := queries(inst)
	if refNonStrat || bfNonStrat {
		st.nonStrat++
		// Both must refuse, and the reference must refuse every query.
		st.queries++
		st.byKind["stratification"]++
		if refNonStrat != bfNonStrat {
			st.disagreements++
			st.firstDisagreements = append(st.firstDisagreements,
				fmt.Sprintf("seed %d: stratification: reference=%v brute=%v", seed, sErr, bErr))
			return
		}
		for _, q := range qs[:min(3, len(qs))] {
			if _, _, err := ev.Evaluate(q); !errors.Is(err, semantics.ErrNotStratified) {
				t.Fatalf("seed %d: non-stratified module answered: %v", seed, err)
			}
		}
		return
	}
	for _, q := range qs {
		d, w, err := ev.Evaluate(q)
		if err != nil {
			t.Fatalf("seed %d: reference error on %s: %v", seed, mustJSON(q), err)
		}
		a, err := bf.Answer(q)
		if err != nil {
			t.Fatalf("seed %d: brute force error on %s: %v", seed, mustJSON(q), err)
		}
		st.queries++
		st.byKind[q.Kind]++
		if v, ok := d.VerdictOf(); ok {
			st.verdicts[v.String()]++
		}
		if d.Enum != nil && len(d.Enum.Excluded) > 0 {
			st.withExcluded++
		}
		got, want := mustJSON(project(d)), mustJSON(a)
		if got != want {
			st.disagreements++
			if len(st.firstDisagreements) < 10 {
				st.firstDisagreements = append(st.firstDisagreements,
					fmt.Sprintf("seed %d\n  module %s\n  tuples %s\n  query  %s\n  ref    %s\n  brute  %s",
						seed, mustJSON(inst.m), mustJSON(inst.g), mustJSON(q), got, want))
			}
		}
		ws, ds := []semantics.Witness{w}, []semantics.Decision{d}
		if d.API == "batch_check" {
			ws, ds = w.Batch, d.Batch
		}
		for i, ww := range ws {
			if ww.IsZero() {
				continue
			}
			if err := validateStructure(ww, ds[i]); err != nil {
				t.Fatalf("seed %d: bad witness for %s: %v", seed, mustJSON(q), err)
			}
			if st.witnesses%16 == 0 {
				if err := validateShape(ww); err != nil {
					t.Fatalf("seed %d: witness shape for %s: %v", seed, mustJSON(q), err)
				}
				st.shapeChecked++
			}
			st.witnesses++
		}
	}
}

// TestDifferentialBruteForce is the reference acceptance check: on every committed seed the
// reference and the independent brute force agree on every query.
func TestDifferentialBruteForce(t *testing.T) {
	seeds := readSeeds(t)
	if len(seeds) < 1000 {
		t.Fatalf("need >=1000 seeds, have %d", len(seeds))
	}
	st := &diffStats{byKind: map[string]int{}, verdicts: map[string]int{}}
	start := time.Now()
	for _, seed := range seeds {
		inst := genInstance(newPCG(seed), genOpts{keepNonStrat: 5})
		diffInstance(t, seed, inst, st)
	}
	// Family B: the next 300 seeds with a wildcard-exclusion bias, so that
	// enum.excluded (v3) is exercised. Same comparison, separate counts.
	stB := &diffStats{byKind: map[string]int{}, verdicts: map[string]int{}}
	for i := range 300 {
		seed := seeds[i] ^ 0xB0B
		inst := genInstance(newPCG(seed), genOpts{keepNonStrat: 5, wildcardExclusion: true})
		diffInstance(t, seed, inst, stB)
	}
	st.firstDisagreements = append(st.firstDisagreements, stB.firstDisagreements...)
	if stB.withExcluded < 100 {
		t.Errorf("family B exercised enum.excluded only %d times", stB.withExcluded)
	}
	elapsed := time.Since(start)
	for _, d := range st.firstDisagreements {
		t.Error("DISAGREEMENT " + d)
	}
	if st.partial*10 < st.instances {
		t.Errorf("arrow_target_partial instances %d < 10%% of %d", st.partial, st.instances)
	}
	if st.usersetTS*10 < st.instances {
		t.Errorf("arrow_tupleset_userset instances %d < 10%% of %d", st.usersetTS, st.instances)
	}
	t.Logf("instances=%d queries=%d disagreements=%d | familyB instances=%d queries=%d excluded=%d disagreements=%d | elapsed=%s",
		st.instances, st.queries, st.disagreements, stB.instances, stB.queries, stB.withExcluded, stB.disagreements, elapsed)
	if *writeRun {
		var b strings.Builder
		fmt.Fprintf(&b, "# Reference evaluator differential run (contracts v3): core/semantics (stratified fixpoint) vs core/semantics/bruteforce (bounded unfolding)\n")
		fmt.Fprintf(&b, "# regenerate: go test ./core/semantics -run 'TestDifferentialBruteForce|TestMutantsAreDetected' -zl.write-run -count=1\n")
		fmt.Fprintf(&b, "seed_file: core/semantics/testdata/seeds.txt\n")
		fmt.Fprintf(&b, "seeds: %d (first %d, last %d)\n", len(seeds), seeds[0], seeds[len(seeds)-1])
		fmt.Fprintf(&b, "instances: %d\n", st.instances)
		fmt.Fprintf(&b, "instances_non_stratified (both refuse): %d\n", st.nonStrat)
		fmt.Fprintf(&b, "instances_extended_mode: %d\n", st.extended)
		fmt.Fprintf(&b, "instances_with_arrow_target_partial: %d (%.1f%%)\n", st.partial, 100*float64(st.partial)/float64(st.instances))
		fmt.Fprintf(&b, "instances_with_arrow_tupleset_userset: %d (%.1f%%)\n", st.usersetTS, 100*float64(st.usersetTS)/float64(st.instances))
		fmt.Fprintf(&b, "queries_compared: %d\n", st.queries)
		for _, k := range []string{"check", "batch_check", "list_objects", "list_subjects", "expand", "stratification"} {
			fmt.Fprintf(&b, "  %s: %d\n", k, st.byKind[k])
		}
		fmt.Fprintf(&b, "list_subjects_with_enum_excluded: %d\n", st.withExcluded)
		fmt.Fprintf(&b, "point_verdicts: ALLOW=%d COND=%d DENY=%d\n", st.verdicts["ALLOW"], st.verdicts["COND"], st.verdicts["DENY"])
		fmt.Fprintf(&b, "witness_graphs_structurally_validated: %d (every point/enum witness)\n", st.witnesses)
		fmt.Fprintf(&b, "witness_graphs_json_shape_validated: %d (every 16th, strict decode against the WitnessGraph mirror)\n", st.shapeChecked)
		fmt.Fprintf(&b, "disagreements: %d\n", st.disagreements)
		fmt.Fprintf(&b, "# family B: seeds[0:300] xor 0xB0B, generator biased to wildcard + exclusion (enum.excluded)\n")
		fmt.Fprintf(&b, "familyB_instances: %d (non-stratified, both refuse: %d)\n", stB.instances, stB.nonStrat)
		fmt.Fprintf(&b, "familyB_queries_compared: %d\n", stB.queries)
		fmt.Fprintf(&b, "familyB_list_subjects_with_enum_excluded: %d\n", stB.withExcluded)
		fmt.Fprintf(&b, "familyB_disagreements: %d\n", stB.disagreements)
		fmt.Fprintf(&b, "runtime (both families): %s\n", elapsed.Round(time.Millisecond))
		fmt.Fprintf(&b, "go_version: %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
		fmt.Fprintf(&b, "race_detector: %v\n", raceEnabled)
		if err := os.WriteFile("testdata/bruteforce_run.txt", []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestMutantsAreDetected shows the differential test has teeth: each seeded
// mutant of the reference must disagree with the brute force on some seed.
func TestMutantsAreDetected(t *testing.T) {
	seeds := readSeeds(t)
	var report strings.Builder
	for m := 1; m < semantics.NumMutants; m++ {
		restore := semantics.SetMutant(m)
		killed, tried := false, 0
		for _, seed := range seeds {
			inst := genInstance(newPCG(seed), genOpts{keepNonStrat: 5})
			st := &diffStats{byKind: map[string]int{}, verdicts: map[string]int{}}
			diffInstance(t, seed, inst, st)
			tried++
			if st.disagreements > 0 {
				killed = true
				break
			}
		}
		restore()
		if !killed {
			t.Errorf("mutant %d (%s) survived all %d seeds", m, semantics.MutantNames[m], tried)
		}
		fmt.Fprintf(&report, "mutant %d %-45s killed_after_instances=%d\n", m, semantics.MutantNames[m], tried)
	}
	t.Log("\n" + report.String())
	if *writeRun {
		f, err := os.OpenFile("testdata/bruteforce_run.txt", os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := fmt.Fprintf(f, "# seeded mutants of the reference, each must be killed by the same differential test\n%s", report.String()); err != nil {
			t.Fatal(err)
		}
	}
}
