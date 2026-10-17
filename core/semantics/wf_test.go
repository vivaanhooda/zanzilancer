package semantics_test

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
	"github.com/VivaanHooda/zanzilancer/core/semantics/unfounded"
)

const (
	wfStratified = 1200 // instances of EvaluateWF = Evaluate (acceptance: 1,000)
	wfCyclic     = 2400 // instances with a ground negative cycle (acceptance: 2,000)
)

func wfAsk(t testing.TB, m ir.Module, g []ir.Tuple, q ir.Query) semantics.WFDecision {
	t.Helper()
	d, err := semantics.EvaluateWF(m, g, q)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// wfPoint asks one check and returns "VERDICT class".
func wfPoint(t testing.TB, m ir.Module, g []ir.Tuple, s *ir.Subject, rel string, o *ir.ObjectRef) string {
	t.Helper()
	d := wfAsk(t, m, g, check(s, rel, o))
	if d.Error != nil || d.Fact == nil {
		t.Fatalf("no fact: %+v", d)
	}
	return string(d.Fact.Verdict) + " " + string(d.Fact.Class)
}

// The example of D23, which is CVE-2024-31452's published trigger: viewer =
// [user] but not restricted, restricted may hold viewers.
func wfExample() ir.Module {
	return mod(typ("user"), typ("document",
		rel("viewer", excl(this(), cmp("restricted")), plain("user")),
		rel("restricted", this(), plain("user"), us("document", "viewer"))))
}

// Hand-derived answers. The comments are the derivations.
func TestWFHandDerived(t *testing.T) {
	jon, d1, d2 := subj("user", "jon"), obj("document", "1"), obj("document", "2")
	viewer := tup("document", "1", "viewer", S("user", "jon"))
	loop := tup("document", "1", "restricted", U("document", "1", "viewer"))
	ex := wfExample()

	// Two relations that subtract each other, and one that subtracts itself.
	even := mod(typ("user"), typ("doc",
		rel("base", this(), plain("user")),
		rel("p", excl(cmp("base"), cmp("q"))),
		rel("q", excl(cmp("base"), cmp("p"))),
		rel("either", union(cmp("p"), cmp("q"))),
		rel("free", cmp("base")),
		rel("nested", excl(cmp("base"), excl(cmp("base"), cmp("nested"))))))
	evenG := []ir.Tuple{tup("doc", "d", "base", S("user", "jon"))}
	dd := obj("doc", "d")

	for _, c := range []struct {
		name string
		m    ir.Module
		g    []ir.Tuple
		rel  string
		o    *ir.ObjectRef
		want string
	}{
		// viewer ← not restricted; restricted ← viewer. Neither value is consistent.
		{"self-referential tuple", ex, []ir.Tuple{viewer, loop}, "viewer", d1, "UNDEFINED undefined"},
		{"self-referential tuple, subtract side", ex, []ir.Tuple{viewer, loop}, "restricted", d1, "UNDEFINED undefined"},
		// restricted has no tuple, so it is false and nothing cycles.
		{"no self-referential tuple", ex, []ir.Tuple{viewer}, "viewer", d1, "ALLOW cycle_free"},
		{"no self-referential tuple, denied", ex, []ir.Tuple{viewer, tup("document", "1", "restricted", S("user", "jon"))}, "viewer", d1, "DENY cycle_free"},
		// Another object's cycle is not among the facts document:2 depends on.
		{"cycle elsewhere", ex, []ir.Tuple{viewer, loop, tup("document", "2", "viewer", S("user", "jon"))}, "viewer", d2, "ALLOW cycle_free"},
		// restricted is true by the direct tuple whatever viewer is.
		{"cycle broken on the subtract side", ex, []ir.Tuple{viewer, loop, tup("document", "1", "restricted", S("user", "jon"))}, "viewer", d1, "DENY definite"},
		{"cycle broken, subtract side itself", ex, []ir.Tuple{viewer, loop, tup("document", "1", "restricted", S("user", "jon"))}, "restricted", d1, "ALLOW definite"},
		// jon is not on [user], so viewer is false, and with it restricted.
		{"cycle broken by an empty base", ex, []ir.Tuple{loop}, "viewer", d1, "DENY definite"},
		// The two documents restrict each other's viewers: two stable readings.
		{"even cycle over two objects", ex, []ir.Tuple{viewer, tup("document", "2", "viewer", S("user", "jon")),
			tup("document", "1", "restricted", U("document", "2", "viewer")), tup("document", "2", "restricted", U("document", "1", "viewer"))}, "viewer", d1, "UNDEFINED undefined"},
		// The same, but document:2 does not list jon: its viewer is false.
		{"even cycle broken by a missing tuple", ex, []ir.Tuple{viewer,
			tup("document", "1", "restricted", U("document", "2", "viewer")), tup("document", "2", "restricted", U("document", "1", "viewer"))}, "viewer", d1, "ALLOW definite"},
		{"even cycle", even, evenG, "p", dd, "UNDEFINED undefined"},
		// p or q holds in both stable readings; well-founded semantics does not
		// reason by cases.
		{"even cycle, union of both", even, evenG, "either", dd, "UNDEFINED undefined"},
		{"even cycle without the base tuple", even, nil, "p", dd, "DENY definite"},
		{"outside the cycle", even, evenG, "free", dd, "ALLOW cycle_free"},
		// nested ← not x; x ← not nested: the inner exclusion is a predicate of
		// its own, so this is an even negative cycle and not nested ← nested.
		{"self under two exclusions", even, evenG, "nested", dd, "UNDEFINED undefined"},
	} {
		if got := wfPoint(t, c.m, c.g, jon, c.rel, c.o); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	// list_objects and batch_check give the same facts.
	g := []ir.Tuple{viewer, loop, tup("document", "2", "viewer", S("user", "jon")), tup("document", "3", "viewer", S("user", "ann"))}
	var got []string
	for _, it := range wfAsk(t, ex, g, ir.Query{Kind: "list_objects", Subject: jon, Relation: "viewer", ObjectType: "document"}).Items {
		got = append(got, fmt.Sprintf("%s %s %s", it.Object.ID, it.Verdict, it.Class))
	}
	if want := []string{"1 UNDEFINED undefined", "2 ALLOW cycle_free", "3 DENY cycle_free"}; !slices.Equal(got, want) {
		t.Errorf("list_objects %v, want %v", got, want)
	}
	b := wfAsk(t, ex, g, ir.Query{Kind: "batch_check", Items: []ir.Query{check(jon, "viewer", d1), check(jon, "viewer", d2), check(jon, "nope", d2)}})
	if len(b.Batch) != 3 || b.Batch[0].Fact.Verdict != semantics.WFUndefined || b.Batch[1].Fact.Verdict != semantics.WFAllow ||
		b.Batch[2].Error == nil || b.Batch[2].Error.Class != semantics.ClassInvalidInput || b.Batch[0].API != "batch_check_item" {
		t.Errorf("batch %+v", b.Batch)
	}
	// The self-referential tuple as a contextual tuple.
	q := check(jon, "viewer", d1)
	q.ContextualTuples = []ir.Tuple{loop}
	if d := wfAsk(t, ex, []ir.Tuple{viewer}, q); d.Fact == nil || d.Fact.Verdict != semantics.WFUndefined {
		t.Errorf("contextual tuple: %+v", d)
	}
	if wfPoint(t, ex, []ir.Tuple{viewer}, jon, "viewer", d1) != "ALLOW cycle_free" {
		t.Error("a contextual tuple outlived its query")
	}
}

// TestWFRefuses: conditions that matter, other query kinds and bad queries.
func TestWFRefuses(t *testing.T) {
	m := wfExample()
	m.Conditions = []ir.CondDef{{Name: "c", Params: []ir.CondParam{{Name: "x", Type: "bool"}}, Body: ir.BoolExpr{Param: "x"}}}
	m.Types[1].Relations[0].Allowed = append(m.Types[1].Relations[0].Allowed, ir.SubjRef{Type: "user", Condition: "c"})
	jon, d1 := subj("user", "jon"), obj("document", "1")
	cond := tup("document", "1", "viewer", S("user", "jon"))
	cond.Condition = &ir.TupleCondition{Name: "c"}
	other := tup("document", "1", "viewer", S("user", "ann"))
	other.Condition = &ir.TupleCondition{Name: "c"}
	class := func(g []ir.Tuple, q ir.Query) string {
		if d := wfAsk(t, m, g, q); d.Error != nil {
			return d.Error.Class
		}
		return ""
	}
	lo := ir.Query{Kind: "list_objects", Subject: jon, Relation: "viewer", ObjectType: "document"}
	ls := ir.Query{Kind: "list_subjects", Object: d1, Relation: "viewer", SubjectType: "user"}
	for _, c := range []struct {
		name string
		g    []ir.Tuple
		q    ir.Query
		want string
	}{
		{"relevant condition", []ir.Tuple{cond}, check(jon, "viewer", d1), "unsupported_feature"},
		{"relevant condition, list", []ir.Tuple{cond}, lo, "unsupported_feature"},
		{"condition on another subject", []ir.Tuple{other}, check(jon, "viewer", d1), ""},
		{"list_subjects", nil, ls, "unsupported_feature"},
		{"expand", nil, ir.Query{Kind: "expand", Object: d1, Relation: "viewer"}, "unsupported_feature"},
		{"unknown kind", nil, ir.Query{Kind: "nope"}, "invalid_input"},
		{"unknown relation", nil, check(jon, "nope", d1), "invalid_input"},
		{"no subject", nil, ir.Query{Kind: "check", Relation: "viewer", Object: d1}, "invalid_input"},
		{"no object", nil, ir.Query{Kind: "check", Relation: "viewer", Subject: jon}, "invalid_input"},
		{"empty batch", nil, ir.Query{Kind: "batch_check"}, "invalid_input"},
		{"list without subject", nil, ir.Query{Kind: "list_objects", Relation: "viewer", ObjectType: "document"}, "invalid_input"},
		{"list of an unknown type", nil, ir.Query{Kind: "list_objects", Subject: jon, Relation: "viewer", ObjectType: "nope"}, "invalid_input"},
	} {
		if got := class(c.g, c.q); got != c.want {
			t.Errorf("%s: error class %q, want %q", c.name, got, c.want)
		}
	}
	if _, err := semantics.EvaluateWF(m, []ir.Tuple{tup("document", "1", "viewer", S("document", "1"))}, lo); !errors.Is(err, semantics.ErrIllFormed) {
		t.Errorf("ill-formed tuples: %v", err)
	}
}

// wfNumbers counts one comparison run.
type wfNumbers struct {
	instances, facts, disagreements int
	extended, partial, usersetTS    int
	class                           map[string]int // facts per class
	worst                           map[string]int // instances by their hardest fact
	with                            map[string]int // instances with at least one such fact
	first                           []string
}

func newWFNumbers() *wfNumbers {
	return &wfNumbers{class: map[string]int{}, worst: map[string]int{}, with: map[string]int{}}
}

func (n *wfNumbers) bad(format string, a ...any) {
	n.disagreements++
	if len(n.first) < 5 {
		n.first = append(n.first, fmt.Sprintf(format, a...))
	}
}

func (n *wfNumbers) features(inst instance) {
	n.instances++
	if inst.extended {
		n.extended++
	}
	if slices.Contains(inst.features, ir.FeatArrowTargetPartial) {
		n.partial++
	}
	if slices.Contains(inst.features, ir.FeatArrowTuplesetUserset) {
		n.usersetTS++
	}
}

// wfVsEvaluate compares EvaluateWF with Evaluate on every check, batch_check
// and list_objects query of a stratified instance.
func wfVsEvaluate(t testing.TB, seed uint64, inst instance, n *wfNumbers) {
	n.features(inst)
	ev, err := semantics.NewEvaluator(inst.m, inst.g, semantics.Options{NoWitness: true})
	if err != nil {
		t.Fatal(err)
	}
	point := func(q ir.Query, d semantics.Decision, w semantics.WFDecision) {
		n.facts++
		if d.Verdict == nil || w.Fact == nil || *d.Verdict != string(w.Fact.Verdict) || w.Fact.Class != semantics.WFCycleFree {
			n.bad("seed %d: %s: Evaluate %s, EvaluateWF %+v", seed, mustJSON(q), mustJSON(d), w.Fact)
		}
	}
	for _, q := range queries(inst) {
		if q.Kind == "expand" || q.Kind == "list_subjects" || q.Limit != nil {
			continue
		}
		d, _, err := ev.Evaluate(q)
		if err != nil {
			t.Fatal(err)
		}
		w, err := ev.EvaluateWF(q)
		if err != nil {
			t.Fatal(err)
		}
		switch q.Kind {
		case "check":
			point(q, d, w)
		case "batch_check":
			for i := range d.Batch {
				point(q, d.Batch[i], w.Batch[i])
			}
		case "list_objects":
			items := []ir.Subject{}
			for _, it := range w.Items {
				n.facts++
				if it.Verdict == semantics.WFAllow {
					items = append(items, ir.Subject{Type: it.Object.Type, ID: it.Object.ID})
				}
			}
			if mustJSON(items) != mustJSON(d.Enum.Items) {
				n.bad("seed %d: %s: Evaluate %s, EvaluateWF %s", seed, mustJSON(q), mustJSON(d.Enum.Items), mustJSON(w.Items))
			}
		}
	}
}

// wfVsUnfounded compares EvaluateWF with the greatest-unfounded-set checker on
// every fact of an instance and returns the hardest class seen.
func wfVsUnfounded(t testing.TB, seed uint64, inst instance, n *wfNumbers) string {
	ev, err := semantics.NewEvaluator(inst.m, inst.g, semantics.Options{NoWitness: true})
	if err != nil {
		t.Fatal(err)
	}
	var extra []ir.ObjectRef
	for _, ty := range inst.m.Types {
		extra = append(extra, ir.ObjectRef{Type: ty.Name, ID: "fresh"})
	}
	models := map[string]*unfounded.Model{}
	ask := func(q ir.Query, o ir.ObjectRef) unfounded.Answer {
		k := ir.SubjectString(*q.Subject)
		if models[k] == nil {
			if models[k], err = unfounded.Solve(inst.m, inst.g, *q.Subject, extra...); err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
		}
		a, err := models[k].Ask(o, q.Relation)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		return a
	}
	seen := map[string]bool{}
	fact := func(q ir.Query, o ir.ObjectRef, got semantics.WFFact) {
		want := ask(q, o)
		n.facts++
		n.class[want.Class]++
		seen[want.Class] = true
		if string(got.Verdict) != want.Verdict || string(got.Class) != want.Class {
			n.bad("seed %d\n  module %s\n  tuples %s\n  query %s object %v\n  EvaluateWF %v, unfounded %v", seed, mustJSON(inst.m), mustJSON(inst.g), mustJSON(q), o, got, want)
		}
	}
	for _, q := range queries(inst) {
		if q.Kind == "expand" || q.Kind == "list_subjects" || q.Limit != nil {
			continue
		}
		w, err := ev.EvaluateWF(q)
		if err != nil || w.Error != nil {
			t.Fatalf("seed %d: %v %+v", seed, err, w.Error)
		}
		switch q.Kind {
		case "check":
			fact(q, *q.Object, *w.Fact)
		case "batch_check":
			for i, it := range q.Items {
				fact(it, *it.Object, *w.Batch[i].Fact)
			}
		case "list_objects":
			for _, it := range w.Items {
				fact(q, it.Object, it.WFFact)
			}
		}
	}
	worst := "cycle_free"
	for _, c := range []string{"definite", "undefined"} {
		if seen[c] {
			worst = c
		}
	}
	for c := range seen {
		n.with[c]++
	}
	n.worst[worst]++
	n.features(inst)
	return worst
}

// nextNonStratified draws the next non-stratified instance.
func nextNonStratified(seed *uint64) (uint64, instance) {
	for {
		*seed++
		inst := genInstance(newPCG(*seed), genOpts{keepNonStrat: 100, maxTuples: 14})
		if _, err := ir.Stratify(inst.m); err != nil && len(inst.g) > 0 {
			return *seed, inst
		}
	}
}

const wfSeed = 0x3d

// wfCorpus calls f on non-stratified instances until it returns false.
func wfCorpus(f func(seed uint64, inst instance) bool) {
	seed := uint64(wfSeed)
	for {
		s, inst := nextNonStratified(&seed)
		if !f(s, inst) {
			return
		}
	}
}

func TestWFEqualsEvaluateOnStratified(t *testing.T) {
	want := wfStratified
	if testing.Short() || raceEnabled {
		want = 150
	}
	n := newWFNumbers()
	for _, seed := range readSeeds(t) {
		if n.instances >= want {
			break
		}
		inst := genInstance(newPCG(seed), genOpts{})
		if _, err := ir.Stratify(inst.m); err != nil {
			t.Fatalf("seed %d: not stratified", seed)
		}
		wfVsEvaluate(t, seed, inst, n)
	}
	for _, d := range n.first {
		t.Error(d)
	}
	if n.instances < want || n.disagreements > 0 {
		t.Errorf("%d instances, %d disagreements", n.instances, n.disagreements)
	}
	wfEvidence(t, "stratified", want == wfStratified, fmt.Sprintf(
		"EvaluateWF vs Evaluate, stratified instances (seeds.txt; check, batch_check, list_objects)\n"+
			"instances: %d (extended mode %d, arrow_target_partial %d, arrow_tupleset_userset %d)\nfacts compared: %d\ndisagreements: %d\n",
		n.instances, n.extended, n.partial, n.usersetTS, n.facts, n.disagreements))
}

func TestWFEqualsUnfoundedSets(t *testing.T) {
	want := wfCyclic
	if testing.Short() || raceEnabled {
		want = 120
	}
	n := newWFNumbers()
	cyclic := 0 // instances with a negative cycle in the ground facts
	wfCorpus(func(seed uint64, inst instance) bool {
		if wfVsUnfounded(t, seed, inst, n) != "cycle_free" {
			cyclic++
		}
		return cyclic < want
	})
	for _, d := range n.first {
		t.Error(d)
	}
	if n.disagreements > 0 {
		t.Errorf("%d disagreements", n.disagreements)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "EvaluateWF vs greatest unfounded sets (core/semantics/unfounded), non-stratified modules\n")
	fmt.Fprintf(&b, "instances: %d (extended mode %d, arrow_target_partial %d, arrow_tupleset_userset %d)\n", n.instances, n.extended, n.partial, n.usersetTS)
	fmt.Fprintf(&b, "  with a negative cycle in the ground facts: %d\n", cyclic)
	fmt.Fprintf(&b, "facts compared: %d\ndisagreements: %d\n", n.facts, n.disagreements)
	for _, c := range []string{"cycle_free", "definite", "undefined"} {
		fmt.Fprintf(&b, "%-10s facts %d (%.1f%%); hardest class of %d instances (%.1f%%); occurs in %d instances\n", c,
			n.class[c], 100*float64(n.class[c])/float64(n.facts), n.worst[c], 100*float64(n.worst[c])/float64(n.instances), n.with[c])
		if want == wfCyclic && n.worst[c] < 100 {
			t.Errorf("class %s: only %d instances", c, n.worst[c])
		}
	}
	wfEvidence(t, "unfounded", want == wfCyclic, b.String())
}

// TestWFMutantsAreDetected: each seeded mutant of EvaluateWF disagrees with
// the unfounded-set checker on some instance.
func TestWFMutantsAreDetected(t *testing.T) {
	var b strings.Builder
	b.WriteString("seeded mutants of EvaluateWF, against the unfounded-set checker\n")
	for m := 1; m < semantics.NumWFMutants; m++ {
		restore := semantics.SetWFMutant(m)
		n := newWFNumbers()
		wfCorpus(func(seed uint64, inst instance) bool {
			wfVsUnfounded(t, seed, inst, n)
			return n.disagreements == 0 && n.instances < 3000
		})
		restore()
		if n.disagreements == 0 {
			t.Errorf("mutant %s survived %d instances", semantics.WFMutantNames[m], n.instances)
		}
		fmt.Fprintf(&b, "mutant %2d %-34s caught after %d instances\n", m, semantics.WFMutantNames[m], n.instances)
	}
	wfEvidence(t, "mutants", true, b.String())
}

// wfEvidence compares a section with the committed file, or rewrites it when
// ZL_WRITE_EVIDENCE is set. Reduced runs (race, -short) are only logged.
func wfEvidence(t *testing.T, name string, full bool, got string) {
	t.Helper()
	t.Log("\n" + got)
	if !full {
		return
	}
	path := "testdata/evidence/wf_" + name + ".txt"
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
		t.Errorf("%s is stale (%s); regenerate with ZL_WRITE_EVIDENCE=1 go test ./core/semantics -run WF", path, runtime.Version())
	}
}
