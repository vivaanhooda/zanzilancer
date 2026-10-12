package semantics_test

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
	"github.com/VivaanHooda/zanzilancer/core/semantics/bruteforce"
)

// mediumInstance: nested groups, a folder hierarchy with cycles, recursive
// viewer and blocked relations, docs with exclusion under an arrow.
// 4 types, 7 relations, 200 users, 30 groups, 60 folders, 300 docs.
func mediumInstance() (ir.Module, []ir.Tuple) {
	m := mod(typ("user"),
		typ("group", rel("member", this(), plain("user"), us("group", "member"))),
		typ("folder",
			rel("parent", this(), plain("folder")),
			rel("viewer", union(this(), arr("parent", "viewer")), plain("user"), us("group", "member")),
			rel("blocked", union(this(), arr("parent", "blocked")), plain("user"))),
		typ("doc",
			rel("parent", this(), plain("folder")),
			rel("viewer", excl(union(this(), arr("parent", "viewer")), arr("parent", "blocked")), plain("user"), wildRef("user"))))
	r := rand.New(rand.NewPCG(42, 43))
	var g []ir.Tuple
	id := func(p string, n int) string { return fmt.Sprintf("%s%d", p, n) }
	for i := range 30 {
		for range 6 {
			g = append(g, tup("group", id("g", i), "member", S("user", id("u", r.IntN(200)))))
		}
		if i > 0 {
			g = append(g, tup("group", id("g", i), "member", U("group", id("g", r.IntN(i)), "member")))
		}
	}
	for i := range 60 {
		if i > 0 {
			g = append(g, tup("folder", id("f", i), "parent", S("folder", id("f", r.IntN(i)))))
		}
		if i%15 == 7 { // a few cycles in the hierarchy
			g = append(g, tup("folder", id("f", r.IntN(i)), "parent", S("folder", id("f", i))))
		}
		g = append(g, tup("folder", id("f", i), "viewer", U("group", id("g", r.IntN(30)), "member")))
		g = append(g, tup("folder", id("f", i), "viewer", S("user", id("u", r.IntN(200)))))
		if i%5 == 0 {
			g = append(g, tup("folder", id("f", i), "blocked", S("user", id("u", r.IntN(200)))))
		}
	}
	for i := range 300 {
		g = append(g, tup("doc", id("d", i), "parent", S("folder", id("f", r.IntN(60)))))
		g = append(g, tup("doc", id("d", i), "viewer", S("user", id("u", r.IntN(200)))))
		if i%50 == 0 {
			g = append(g, tup("doc", id("d", i), "viewer", W("user")))
		}
	}
	return m, g
}

func mediumChecks(n int) []ir.Query {
	r := rand.New(rand.NewPCG(7, 8))
	qs := make([]ir.Query, n)
	for i := range qs {
		qs[i] = check(subj("user", fmt.Sprintf("u%d", r.IntN(200))), "viewer", obj("doc", fmt.Sprintf("d%d", r.IntN(300))))
	}
	return qs
}

func tinyChecks() (instance, []ir.Query) {
	inst := genInstance(newPCG(12345), genOpts{forbidExtended: true})
	for s := uint64(1); len(checkQueriesOf(inst)) < 50; s++ {
		inst = genInstance(newPCG(12345+s), genOpts{forbidExtended: true})
	}
	return inst, checkQueriesOf(inst)
}

func checkQueriesOf(inst instance) []ir.Query {
	if _, err := ir.Stratify(inst.m); err != nil {
		return nil
	}
	return checkQueries(inst)
}

func reportRate(b *testing.B, decisions int, start time.Time) {
	b.ReportMetric(float64(decisions)/time.Since(start).Seconds(), "decisions/s")
}

// BenchmarkTinyWarm: one evaluator, every check of a tiny instance.
func BenchmarkTinyWarm(b *testing.B) {
	for _, wit := range []bool{false, true} {
		b.Run(fmt.Sprintf("witness=%v", wit), func(b *testing.B) {
			inst, qs := tinyChecks()
			start, n := time.Now(), 0
			for b.Loop() {
				ev, _ := semantics.NewEvaluator(inst.m, inst.g, semantics.Options{NoWitness: !wit})
				for _, q := range qs {
					if _, _, err := ev.Evaluate(q); err != nil {
						b.Fatal(err)
					}
				}
				n += len(qs)
			}
			reportRate(b, n, start)
		})
	}
}

// BenchmarkTinyCold: a fresh evaluator per decision (no memo reuse).
func BenchmarkTinyCold(b *testing.B) {
	inst, qs := tinyChecks()
	start, n := time.Now(), 0
	for b.Loop() {
		for _, q := range qs {
			if _, _, err := semantics.Evaluate(inst.m, inst.g, q); err != nil {
				b.Fatal(err)
			}
		}
		n += len(qs)
	}
	reportRate(b, n, start)
}

// BenchmarkTinyBruteForce: the independent checker on the same decisions.
func BenchmarkTinyBruteForce(b *testing.B) {
	inst, qs := tinyChecks()
	bf, err := bruteforce.New(inst.m, inst.g)
	if err != nil {
		b.Fatal(err)
	}
	start, n := time.Now(), 0
	for b.Loop() {
		for _, q := range qs {
			if _, err := bf.Answer(q); err != nil {
				b.Fatal(err)
			}
		}
		n += len(qs)
	}
	reportRate(b, n, start)
}

// BenchmarkMedium: 1,000 random (user, viewer, doc) checks on one evaluator.
// Each new subject solves the strata it needs once, and later checks with
// the same subject hit the memo.
func BenchmarkMedium(b *testing.B) {
	m, g := mediumInstance()
	qs := mediumChecks(1000)
	for _, wit := range []bool{false, true} {
		b.Run(fmt.Sprintf("witness=%v", wit), func(b *testing.B) {
			start, n := time.Now(), 0
			for b.Loop() {
				ev, err := semantics.NewEvaluator(m, g, semantics.Options{NoWitness: !wit})
				if err != nil {
					b.Fatal(err)
				}
				for _, q := range qs {
					if _, _, err := ev.Evaluate(q); err != nil {
						b.Fatal(err)
					}
				}
				n += len(qs)
			}
			reportRate(b, n, start)
		})
	}
}

// BenchmarkMediumListObjects: list_objects(user, viewer, doc), 20 subjects.
func BenchmarkMediumListObjects(b *testing.B) {
	m, g := mediumInstance()
	start, n := time.Now(), 0
	for b.Loop() {
		ev, _ := semantics.NewEvaluator(m, g, semantics.Options{NoWitness: true})
		for i := range 20 {
			q := ir.Query{Kind: "list_objects", Subject: subj("user", fmt.Sprintf("u%d", i)), Relation: "viewer", ObjectType: "doc"}
			if _, _, err := ev.Evaluate(q); err != nil {
				b.Fatal(err)
			}
		}
		n += 20
	}
	reportRate(b, n, start)
}

func TestMediumInstanceIsWellFormed(t *testing.T) {
	m, g := mediumInstance()
	ev, err := semantics.NewEvaluator(m, g, semantics.Options{})
	if err != nil {
		t.Fatal(err)
	}
	allow := 0
	for _, q := range mediumChecks(200) {
		d, w, err := ev.Evaluate(q)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateWitness(w, d); err != nil {
			t.Fatal(err)
		}
		if *d.Verdict == "ALLOW" {
			allow++
		}
	}
	if allow == 0 || allow == 200 {
		t.Fatalf("medium instance is degenerate: %d/200 ALLOW", allow)
	}
	t.Logf("medium: %d tuples, %d/200 sampled checks ALLOW", len(g), allow)
}
