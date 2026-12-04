package spicedb

// O1 agreement: seeded random units against the reference evaluator.
//
// The generator is test code for this package only (the generator package owns the real one).
// Data is acyclic by construction: a tuple whose subject is a non-user object
// always points to an object of higher rank, so cyclic data (cycle_is_error)
// never arises. Units run in child processes with a wall-clock and a memory
// limit; a child that exceeds one costs its unit, not the run.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

var (
	genTypes = []string{"team", "folder", "doc"} // subjects of data edges rank above objects
	genRels  = []string{"member", "parent", "viewer", "editor"}
	genIDs   = []string{"1", "2", "3"}
	genUsers = []string{"ann", "bob", "cat"}
)

type gen struct {
	r        *rand.Rand
	extended bool
	m        ir.Module
}

func (g *gen) pct(p int) bool { return g.r.IntN(100) < p }

func pick[T any](g *gen, xs []T) T { return xs[g.r.IntN(len(xs))] }

// expr builds a rewrite for relation ri of type ti. computed refers to earlier
// relations of the type only (no permission cycles).
func (g *gen) expr(ti, ri int, direct bool, depth int) ir.Expr {
	rels := g.m.Types[ti].Relations
	if depth < 2 && g.pct(45) {
		a, b := g.expr(ti, ri, direct, depth+1), g.expr(ti, ri, direct, depth+1)
		switch g.r.IntN(5) {
		case 0, 1:
			return union(a, b)
		case 2:
			return ir.Expr{Op: ir.OpIntersect, Args: []ir.Expr{a, b}}
		default:
			return exclude(a, b)
		}
	}
	k := g.r.IntN(100)
	switch {
	case k < 35 && direct:
		return this()
	case k < 65:
		if a, ok := g.arrow(ti, ri); ok {
			return a
		}
	case k < 68:
		return ir.Expr{Op: ir.OpNil}
	}
	if ri > 0 {
		return computed(rels[g.r.IntN(ri)].Name)
	}
	if direct {
		return this()
	}
	return ir.Expr{Op: ir.OpNil}
}

// arrow picks a tupleset among the earlier relations. Portable: plain object
// types that all have the target. Extended: usersets and partial targets too.
func (g *gen) arrow(ti, ri int) (ir.Expr, bool) {
	var cands []ir.Expr
	for _, ts := range g.m.Types[ti].Relations[:ri] {
		if len(ts.Allowed) == 0 || slices.ContainsFunc(ts.Allowed, func(a ir.SubjRef) bool { return a.Wildcard != nil || (!g.extended && a.Relation != "") }) {
			continue
		}
		for _, target := range genRels {
			n := 0
			for _, a := range ts.Allowed {
				if g.hasRel(a.Type, target) {
					n++
				}
			}
			if n == len(ts.Allowed) || (g.extended && n > 0) {
				cands = append(cands, arrow(ts.Name, target))
			}
		}
	}
	if len(cands) == 0 {
		return ir.Expr{}, false
	}
	return pick(g, cands), true
}

func (g *gen) hasRel(typ, rel string) bool {
	return slices.ContainsFunc(g.m.Types, func(t ir.TypeDef) bool {
		return t.Name == typ && slices.ContainsFunc(t.Relations, func(r ir.RelDef) bool { return r.Name == rel })
	})
}

func (g *gen) module() {
	g.m = ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}}}}
	for _, t := range genTypes {
		td := ir.TypeDef{Name: t}
		for _, r := range genRels[:2+g.r.IntN(3)] {
			td.Relations = append(td.Relations, ir.RelDef{Name: r, Allowed: []ir.SubjRef{}})
		}
		g.m.Types = append(g.m.Types, td)
	}
	for ti := 1; ti < len(g.m.Types); ti++ {
		rels := g.m.Types[ti].Relations
		for ri := range rels {
			r := &rels[ri]
			if r.Name == "parent" || g.pct(75) {
				for range 1 + g.r.IntN(2) {
					t := g.m.Types[1+g.r.IntN(len(genTypes))]
					a := ir.SubjRef{Type: "user"}
					switch k := g.r.IntN(100); {
					case r.Name == "parent":
						a = ir.SubjRef{Type: t.Name}
						if g.extended && k < 40 {
							a.Relation = pick(g, t.Relations).Name
						}
					case k < 30:
						a = ir.SubjRef{Type: t.Name, Relation: pick(g, t.Relations).Name}
					case k < 40:
						a.Wildcard = yes()
					}
					if !slices.ContainsFunc(r.Allowed, func(b ir.SubjRef) bool {
						return a.Type == b.Type && a.Relation == b.Relation && (a.Wildcard == nil) == (b.Wildcard == nil)
					}) {
						r.Allowed = append(r.Allowed, a)
					}
				}
			}
			direct := len(r.Allowed) > 0
			r.Expr = this()
			if !direct || (r.Name != "parent" && g.pct(70)) {
				r.Expr = g.expr(ti, ri, direct, 0)
				if direct && !ir.ContainsThis(&r.Expr) {
					r.Expr = union(this(), r.Expr)
				}
			}
		}
	}
}

// rank orders objects; data edges only go up (acyclic data).
func rank(id string, ti int) int { return int(id[0]-'0')*10 + ti }

func (g *gen) tuples() []ir.Tuple {
	var out []ir.Tuple
	seen := map[string]bool{}
	for range 16 + g.r.IntN(24) {
		ti := 1 + g.r.IntN(len(genTypes))
		t := g.m.Types[ti]
		r := pick(g, t.Relations)
		if len(r.Allowed) == 0 {
			continue
		}
		o, a := obj(t.Name, pick(g, genIDs)), pick(g, r.Allowed)
		s := ir.Subject{Type: a.Type, Relation: a.Relation}
		switch {
		case a.Wildcard != nil:
			s.Wildcard = true
		case a.Type == "user":
			s.ID = pick(g, genUsers)
		default:
			s.ID = pick(g, genIDs)
			si := slices.IndexFunc(g.m.Types, func(x ir.TypeDef) bool { return x.Name == a.Type })
			if rank(s.ID, si) <= rank(o.ID, ti) {
				continue
			}
		}
		x := tup(o, r.Name, s)
		if k := ir.TupleString(x); !seen[k] {
			seen[k] = true
			out = append(out, x)
		}
	}
	return out
}

// queries are biased towards ALLOW: most objects and subjects come from tuples.
func (g *gen) queries(ts []ir.Tuple) []ir.Query {
	var qs []ir.Query
	anyObject := func() (*ir.ObjectRef, ir.TypeDef) {
		t := g.m.Types[1+g.r.IntN(len(genTypes))]
		if len(ts) == 0 || g.pct(30) {
			return obj(t.Name, pick(g, genIDs)), t
		}
		o := pick(g, ts).Object
		return &o, g.m.Types[slices.IndexFunc(g.m.Types, func(x ir.TypeDef) bool { return x.Name == o.Type })]
	}
	anySubject := func() *ir.Subject {
		if g.pct(60) {
			return subj("user", pick(g, genUsers))
		}
		if len(ts) > 0 && g.pct(60) {
			if s := pick(g, ts).Subject; !s.Wildcard {
				return &s
			}
		}
		t := g.m.Types[1+g.r.IntN(len(genTypes))]
		s := subj(t.Name, pick(g, genIDs))
		if g.pct(70) {
			s.Relation = pick(g, t.Relations).Name
		}
		return s
	}
	var batch []ir.Query
	for range 12 {
		o, t := anyObject()
		q := ir.Query{Kind: "check", Subject: anySubject(), Relation: pick(g, t.Relations).Name, Object: o}
		qs = append(qs, q)
		batch = append(batch, q)
	}
	qs = append(qs, ir.Query{Kind: "batch_check", Items: append(batch[:6:6], batch[0])})
	for range 4 {
		t := g.m.Types[1+g.r.IntN(len(genTypes))]
		qs = append(qs, ir.Query{Kind: "list_objects", Subject: anySubject(), Relation: pick(g, t.Relations).Name, ObjectType: t.Name})
		o, t := anyObject()
		q := ir.Query{Kind: "list_subjects", Object: o, Relation: pick(g, t.Relations).Name, SubjectType: "user"}
		if g.pct(25) {
			st := g.m.Types[1+g.r.IntN(len(genTypes))]
			q.SubjectType, q.SubjectRelation = st.Name, pick(g, st.Relations).Name
		}
		qs = append(qs, q)
	}
	return qs
}

type genUnit struct {
	m  ir.Module
	g  []ir.Tuple
	qs []ir.Query
}

// generate returns the unit of a seed, or false when the module is not usable
// as requested: not stratified, or an extended seed that used no extended
// feature.
func generate(seed uint64, extended bool) (genUnit, bool) {
	g := &gen{r: rand.New(rand.NewPCG(seed, 0x5d1ce)), extended: extended}
	g.module()
	vs, feats := ir.Typecheck(g.m, ir.Extended)
	_, serr := ir.Stratify(g.m)
	if len(vs) > 0 || serr != nil || (len(feats) > 0) != extended {
		return genUnit{}, false
	}
	u := genUnit{m: g.m, g: g.tuples()}
	u.qs = g.queries(u.g)
	return u, true
}

// reflexiveRef evaluates with the documented reflexive_userset relaxation for
// one userset subject s = T:o#r, and only for it: T gets a stored relation
// zl_self holding exactly T:o#zl_self@T:o#r, and r becomes r + zl_self.
func reflexiveRef(m ir.Module, ts []ir.Tuple, s ir.Subject) (*semantics.Evaluator, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var c ir.Module
	if err := ir.UnmarshalStrict(b, &c); err != nil {
		return nil, err
	}
	if s.Relation != "" {
		for i := range c.Types {
			if c.Types[i].Name != s.Type {
				continue
			}
			for j := range c.Types[i].Relations {
				if r := &c.Types[i].Relations[j]; r.Name == s.Relation {
					r.Expr = union(r.Expr, computed("zl_self"))
				}
			}
			c.Types[i].Relations = append(c.Types[i].Relations,
				ir.RelDef{Name: "zl_self", Allowed: []ir.SubjRef{{Type: s.Type, Relation: s.Relation}}, Expr: this()})
		}
		ts = append(slices.Clone(ts), tup(obj(s.Type, s.ID), "zl_self", s))
	}
	return semantics.NewEvaluator(c, ts, semantics.Options{NoWitness: true})
}

// o1Stats is what a child reports per unit and the parent sums.
type o1Stats struct {
	Seed      uint64         `json:"seed"`
	Outcome   string         `json:"outcome"` // "ok" | "rejected" | "skipped" | "limit"
	Reject    string         `json:"reject,omitempty"`
	Compared  map[string]int `json:"compared,omitempty"`
	Verdicts  map[string]int `json:"verdicts,omitempty"`
	Reflexive int            `json:"reflexive,omitempty"` // agree only under reflexive_userset
	Errors    map[string]int `json:"errors,omitempty"`    // engine errors by class (relaxed, not compared)
	Disagree  []string       `json:"disagree,omitempty"`
}

func refCheck(e *semantics.Evaluator, o ir.ObjectRef, rel string, s ir.Subject) (string, error) {
	d, _, err := e.Evaluate(ir.Query{Kind: "check", Subject: &s, Relation: rel, Object: &o})
	if err != nil {
		return "", err
	}
	if d.Verdict == nil {
		return "", fmt.Errorf("reference: %+v", d.Error)
	}
	return *d.Verdict, nil
}

// unitRun compares one loaded unit with the reference.
type unitRun struct {
	u     genUnit
	plain *semantics.Evaluator
	refl  map[ir.Subject]*semantics.Evaluator
	st    *o1Stats
}

// fact compares one engine verdict on (o, rel, s).
func (x *unitRun) fact(api string, o ir.ObjectRef, rel string, s ir.Subject, engine string) error {
	want, err := refCheck(x.plain, o, rel, s)
	if err != nil {
		return err
	}
	x.st.Compared[api]++
	x.st.Verdicts[want]++
	if engine == want {
		return nil
	}
	if s.Relation != "" {
		if x.refl[s] == nil {
			if x.refl[s], err = reflexiveRef(x.u.m, x.u.g, s); err != nil {
				return err
			}
		}
		if want, err = refCheck(x.refl[s], o, rel, s); err != nil {
			return err
		}
		if engine == want {
			x.st.Reflexive++
			return nil
		}
	}
	x.st.Disagree = append(x.st.Disagree, fmt.Sprintf("%s %s:%s#%s@%s: engine %s, reference %s", api, o.Type, o.ID, rel, ir.SubjectString(s), engine, want))
	return nil
}

func (x *unitRun) query(q ir.Query, ds []ir.Decision) error {
	for i, d := range ds {
		if d.Error != nil {
			x.st.Errors[d.API+":"+d.Error.Class]++
			continue
		}
		switch q.Kind {
		case "check", "batch_check":
			it := q
			if q.Kind == "batch_check" {
				it = q.Items[i]
			}
			if err := x.fact(q.Kind, *it.Object, it.Relation, *it.Subject, *d.Verdict); err != nil {
				return err
			}
		case "list_objects":
			got := map[string]bool{}
			for _, s := range d.Enum.Items {
				got[s.ID] = true
			}
			ids := slices.Clone(genIDs)
			for id := range got {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
			for _, id := range ids {
				v := map[bool]string{true: "ALLOW", false: "DENY"}[got[id]]
				if err := x.fact("list_objects", ir.ObjectRef{Type: q.ObjectType, ID: id}, q.Relation, *q.Subject, v); err != nil {
					return err
				}
			}
		case "list_subjects":
			if err := x.subjects(q, d); err != nil {
				return err
			}
		}
	}
	return nil
}

// subjects compares list_subjects extensionally, over every user id plus one
// fresh id (or every userset of the type), using the wildcard item and its
// exclusions.
func (x *unitRun) subjects(q ir.Query, d ir.Decision) error {
	in, out, wild := map[ir.Subject]bool{}, map[ir.Subject]bool{}, false
	for _, s := range d.Enum.Items {
		wild = wild || s.Wildcard
		in[s] = true
	}
	for _, e := range d.Enum.Excluded {
		for _, s := range e.Subjects {
			out[s] = true
		}
	}
	ids := genIDs
	if q.SubjectType == "user" {
		ids = append(slices.Clone(genUsers), "fresh")
	}
	for _, id := range ids {
		s := ir.Subject{Type: q.SubjectType, ID: id, Relation: q.SubjectRelation}
		v := "DENY"
		if in[s] || (wild && !out[s]) {
			v = "ALLOW"
		}
		if err := x.fact("list_subjects", *q.Object, q.Relation, s, v); err != nil {
			return err
		}
	}
	return nil
}

func o1Unit(ctx context.Context, inst contract.Instance, seed uint64, extended bool) (o1Stats, error) {
	st := o1Stats{Seed: seed, Outcome: "ok", Compared: map[string]int{}, Verdicts: map[string]int{}, Errors: map[string]int{}}
	u, ok := generate(seed, extended)
	if !ok {
		st.Outcome = "skipped"
		return st, nil
	}
	// The round trip is part of the agreement: a wrong translation of an
	// accepted module must not be able to cancel out.
	if native, _, eq, err := TranslateTyped(u.m); err != nil || !eq {
		st.Disagree = append(st.Disagree, fmt.Sprintf("round trip: equal=%v err=%v\n%s", eq, err, native))
		return st, nil
	}
	mm, err := toMap(u.m)
	if err != nil {
		return st, err
	}
	if _, err := inst.LoadModel(ctx, mm); err != nil {
		var ee *EngineError
		if !errors.As(err, &ee) {
			return st, err
		}
		st.Outcome, st.Reject = "rejected", ee.Class+" "+ee.EngineCode
		return st, nil
	}
	if len(u.g) > 0 {
		var ts []contract.Tuple
		for _, t := range u.g {
			tm, err := toMap(t)
			if err != nil {
				return st, err
			}
			ts = append(ts, tm)
		}
		if _, err := inst.Touch(ctx, ts); err != nil {
			return st, err
		}
	}
	x := &unitRun{u: u, refl: map[ir.Subject]*semantics.Evaluator{}, st: &st}
	if x.plain, err = semantics.NewEvaluator(u.m, u.g, semantics.Options{NoWitness: true}); err != nil {
		return st, err
	}
	for _, q := range u.qs {
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ds, err := run(qctx, inst, q, full)
		cancel()
		if err != nil {
			return st, err
		}
		if err := x.query(q, ds); err != nil {
			return st, err
		}
	}
	return st, nil
}

const (
	o1MemLimit   = 1 << 30
	o1ChildUnits = 40
)

// TestO1Child is the child process body; it does nothing without ZL_O1_CHILD.
func TestO1Child(t *testing.T) {
	spec := os.Getenv("ZL_O1_CHILD")
	if spec == "" {
		t.Skip("child process body")
	}
	var from, n uint64
	var extended bool
	if _, err := fmt.Sscanf(spec, "%d %d %t", &from, &n, &extended); err != nil {
		t.Fatal(err)
	}
	debug.SetGCPercent(50)
	go func() { // memory watchdog
		s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		for range time.Tick(20 * time.Millisecond) {
			if metrics.Read(s); s[0].Value.Uint64() > o1MemLimit {
				os.Exit(77)
			}
		}
	}()
	var cfg contract.Config
	if err := json.Unmarshal([]byte(os.Getenv("ZL_O1_CONFIG")), &cfg); err != nil {
		t.Fatal(err)
	}
	inst, err := New().Start(context.Background(), ModeInproc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for seed := from; seed < from+n; seed++ {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		watch := time.AfterFunc(90*time.Second, func() { os.Exit(78) })
		st, err := o1Unit(ctx, inst, seed, extended)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if st.Outcome != "skipped" {
			if err := inst.Reset(ctx); err != nil {
				t.Fatal(err)
			}
		}
		watch.Stop()
		cancel()
		b, _ := json.Marshal(st)
		fmt.Printf("O1 %s\n", b)
	}
	if err := inst.Close(); err != nil {
		t.Fatal(err)
	}
}

// o1Run collects accepted units from consecutive seeds until it has want.
func o1Run(t *testing.T, first uint64, extended bool, want int) map[string]any {
	sum := map[string]int{}
	compared, verdicts, errs, rejects := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	var disagree []string
	seed, reflexive := first, 0
	for sum["ok"] < want && seed < first+100000 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestO1Child$", "-test.v")
		cmd.Env = append(os.Environ(), fmt.Sprintf("ZL_O1_CHILD=%d %d %t", seed, o1ChildUnits, extended), "GOMAXPROCS=4", "ZL_O1_CONFIG="+o1Config())
		out, runErr := cmd.Output()
		next := seed
		sc := bufio.NewScanner(strings.NewReader(string(out)))
		sc.Buffer(nil, 1<<24)
		for sc.Scan() {
			line, ok := strings.CutPrefix(sc.Text(), "O1 ")
			if !ok {
				continue
			}
			var st o1Stats
			if err := json.Unmarshal([]byte(line), &st); err != nil {
				t.Fatal(err)
			}
			next = st.Seed + 1
			sum[st.Outcome]++
			reflexive += st.Reflexive
			if st.Reject != "" {
				rejects[st.Reject]++
			}
			for _, p := range []struct{ to, from map[string]int }{{compared, st.Compared}, {verdicts, st.Verdicts}, {errs, st.Errors}} {
				for k, v := range p.from {
					p.to[k] += v
				}
			}
			for _, d := range st.Disagree {
				disagree = append(disagree, fmt.Sprintf("seed %d: %s", st.Seed, d))
			}
		}
		if runErr != nil {
			var xe *exec.ExitError
			if !errors.As(runErr, &xe) || (xe.ExitCode() != 77 && xe.ExitCode() != 78) {
				t.Fatalf("child at seed %d: %v\n%s", next, runErr, out[max(0, len(out)-2000):])
			}
			sum["limit"]++ // the unit after the last reported one
			next++
		}
		seed = next
	}
	// Disagreements are reported by count only: details of one on the current
	// release do not belong in a public log. Set ZL_O1_DETAIL to a path outside
	// the repository to keep them.
	if p := os.Getenv("ZL_O1_DETAIL"); p != "" && len(disagree) > 0 {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(strings.Join(disagree, "\n") + "\n")
		_ = f.Close()
	}
	return map[string]any{"extended": extended, "seeds": fmt.Sprintf("%d..%d", first, seed-1), "units": sum, "comparisons": compared,
		"reference_verdicts": verdicts, "engine_errors_not_compared": errs, "rejected_by": rejects,
		"agree_only_under_reflexive_userset": reflexive, "disagreements": len(disagree)}
}

// o1Config is the configuration compared with the reference. The default
// switches the dispatch cache off: O1 here checks the evaluation and the
// translation, and whether cached answers equal uncached ones is O2's question
// on the dispatch_cache axis. ZL_O1_CONFIG overrides it (axis JSON).
func o1Config() string {
	if c := os.Getenv("ZL_O1_CONFIG"); c != "" {
		return c
	}
	return `{"dispatch_cache.enabled":false}`
}

// TestO1Agreement needs about a minute; it runs a small sample by default and
// the full run with ZL_O1_PORTABLE / ZL_O1_EXTENDED.
func TestO1Agreement(t *testing.T) {
	count := func(env string, def int) int {
		if n, err := strconv.Atoi(os.Getenv(env)); err == nil {
			return n
		}
		return def
	}
	res := []map[string]any{
		o1Run(t, 2_000_001, false, count("ZL_O1_PORTABLE", 60)),
		o1Run(t, 3_000_001, true, count("ZL_O1_EXTENDED", 20)),
	}
	b, err := json.MarshalIndent(map[string]any{"generated_by": "TestO1Agreement", "engine": EngineVersion, "commit": EngineCommit,
		"mode": ModeInproc, "config": o1Config() + ", fully_consistent requests", "runs": res}, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", b)
	for _, r := range res {
		if n := r["disagreements"].(int); n > 0 {
			t.Errorf("extended=%v: %d disagreements", r["extended"], n)
		}
	}
	evidence(t, "o1_summary.json", append(b, '\n'))
}
