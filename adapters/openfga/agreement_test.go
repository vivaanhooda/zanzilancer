package openfga

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

const (
	agreementSeed     = 20261201
	agreementAccepted = 1200 // units with a model OpenFGA accepts
	agreementAttempts = 6000
)

type agreementReport struct {
	Seed             uint64         `json:"seed"`
	Generated        int            `json:"generated"`
	NotStratified    int            `json:"skipped_not_stratified"`
	Rejected         map[string]int `json:"rejected_by_engine_code"`
	Accepted         int            `json:"accepted_units"`
	NestedThis       int            `json:"accepted_units_with_nested_or_repeated_this"`
	Comparisons      map[string]int `json:"comparisons_by_api"`
	TotalComparisons int            `json:"total_comparisons"`
	Verdicts         map[string]int `json:"reference_verdicts"`
	Relaxed          map[string]int `json:"relaxed_by_profile"`
	Disagreements    int            `json:"disagreements"`
}

// TestReferenceAgreement is O1 on the default configuration: every decision
// equals core/semantics, up to the relaxations the profile documents.
//
// A disagreement may be a bug in a current release, so its unit goes to
// ~/zl-quarantine/openfga and the test output has only the count.
func TestReferenceAgreement(t *testing.T) {
	rep := agreementReport{Seed: agreementSeed, Rejected: map[string]int{}, Comparisons: map[string]int{}, Verdicts: map[string]int{}, Relaxed: map[string]int{}}
	want := agreementAccepted
	if testing.Short() {
		want = 100
	}
	in := startInprocT(t, nil)
	g := newGen(agreementSeed)
	for rep.Accepted < want && rep.Generated < agreementAttempts {
		m, tuples, queries := g.unit()
		rep.Generated++
		if _, err := ir.Stratify(m); err != nil {
			rep.NotStratified++
			continue
		}
		if vs, _ := ir.Typecheck(m, ir.Strict); len(vs) > 0 {
			t.Fatalf("generator made a module that is not portable: %v", vs[0])
		}
		if err := in.Reset(context.Background()); err != nil {
			t.Fatal(err)
		}
		_, _, equal, terr := TranslateTyped(m)
		_, err := in.LoadModel(context.Background(), mapOf(t, m))
		var rej, trej *Rejection
		if errors.As(err, &rej) {
			if !errors.As(terr, &trej) || trej.EngineCode != rej.EngineCode {
				t.Fatalf("Translate says %v, the server %v", terr, err)
			}
			rep.Rejected[rej.EngineCode]++
			continue
		}
		if err != nil || terr != nil || !equal {
			t.Fatalf("load %v, translate %v, equal %v", err, terr, equal)
		}
		if bad := load(t, in, m, tuples); len(bad) > 0 {
			t.Fatalf("tuple rejected: %v", bad[0])
		}
		rep.Accepted++
		if nestedThis(m) {
			rep.NestedThis++
		}
		ev, err := semantics.NewEvaluator(m, tuples, semantics.Options{NoWitness: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range queries {
			compareToReference(t, in, ev, m, tuples, q, &rep)
		}
	}
	for _, n := range rep.Comparisons {
		rep.TotalComparisons += n
	}
	b, err := json.MarshalIndent(rep, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", b)
	if rep.Accepted < want || rep.Disagreements > 0 {
		t.Errorf("%d accepted units (want %d), %d disagreements", rep.Accepted, want, rep.Disagreements)
	}
	if !testing.Short() {
		writeEvidence(t, "o1_agreement.json", append(b, '\n'))
	}
}

func nestedThis(m ir.Module) bool {
	for _, td := range m.Types {
		for i := range td.Relations {
			e := &td.Relations[i].Expr
			if e.Op != ir.OpThis && ir.ContainsThis(e) {
				return true
			}
		}
	}
	return false
}

func compareToReference(t *testing.T, in contract.Instance, ev *semantics.Evaluator, m ir.Module, tuples []ir.Tuple, q ir.Query, rep *agreementReport) {
	t.Helper()
	ref, _, err := ev.Evaluate(q)
	if err != nil {
		t.Fatal(err)
	}
	got := ask(t, in, q, "")
	for i, want := range ref.Documents() {
		item := q
		if q.Kind == "batch_check" {
			item = q.Items[i]
		}
		d := got[i]
		rep.Comparisons[d.API]++
		relaxed, ok := agrees(d, want.Decision, item)
		if want.Verdict != nil {
			rep.Verdicts[*want.Verdict]++
		}
		if relaxed != "" {
			rep.Relaxed[relaxed]++
		}
		if !ok {
			rep.Disagreements++
			quarantine(t, rep.Disagreements, map[string]any{"module": m, "tuples": tuples, "query": item, "engine": d, "reference": want.Decision})
		}
	}
}

// agrees compares one decision with the reference. relaxed names the profile
// entry that explains an accepted difference.
func agrees(got, want ir.Decision, q ir.Query) (relaxed string, ok bool) {
	if got.Error != nil {
		// Error lattice (interfaces §3): a limit error in place of an answer.
		if got.Error.Class == "resource_exhausted" {
			return "limits.max_resolution_depth", true
		}
		return "", false
	}
	if want.Verdict != nil {
		if got.Verdict != nil && *got.Verdict == *want.Verdict {
			return "", true
		}
		// README rule 7: the engine may hold a userset to include itself. The
		// reference is right to say DENY there only for the literal reflexive
		// question, so nothing wider is excused.
		self := q.Subject.Relation == q.Relation && q.Subject.Type == q.Object.Type && q.Subject.ID == q.Object.ID
		return "reflexive_userset", self && verdict(got) == "ALLOW"
	}
	if got.Enum == nil || got.Enum.Partiality != partialityComplete {
		return "", false
	}
	w, g := subjectSet(want.Enum.Items), subjectSet(got.Enum.Items)
	if len(want.Enum.Excluded) > 0 {
		relaxed = "excluded_not_listed"
	}
	if maps.Equal(w, g) {
		return relaxed, true
	}
	// OpenFGA reports T:* for everyone it covers; the reference also lists the
	// concrete subjects. Only those may be missing, and nothing may be extra.
	for s, x := range w {
		if _, listed := g[s]; listed {
			continue
		}
		if _, all := g[x.Type+":*"]; !all || x.Wildcard || x.Relation != "" {
			return "", false
		}
	}
	for s := range g {
		if _, ok := w[s]; !ok {
			return "", false
		}
	}
	return "features.wildcard_subsumes_subjects", true
}

func subjectSet(xs []ir.Subject) map[string]ir.Subject {
	out := map[string]ir.Subject{}
	for _, x := range xs {
		out[ir.SubjectString(x)] = x
	}
	return out
}

func quarantine(t *testing.T, n int, v any) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "zl-quarantine", "openfga")
	b, err := json.MarshalIndent(v, "", " ")
	if err == nil {
		err = errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, fmt.Sprintf("o1-%03d.json", n)), b, 0o600))
	}
	if err != nil {
		t.Fatal(err)
	}
}
