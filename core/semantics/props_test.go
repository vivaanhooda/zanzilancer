package semantics_test

// Metamorphic self-checks on the reference , as rapid
// properties over the tiny generator.
//
// Preserving (equality on every query of the original instance):
//   extract-relation, inline-relation, duplicate-branch, commute/reassociate,
//   α-rename (types, relations, ids), add a dead definition, canonicalise.
// Directional (on point verdicts, lattice order DENY ⊏ COND ⊏ ALLOW):
//   add a union branch ⇒ rise; drop an intersect branch ⇒ rise;
//   add a tuple feeding a subtract branch ⇒ fall;
//   add a tuple in an exclusion-free module ⇒ rise;
//   widen the limit ⇒ the item set only grows.
//
// Directions under nested negation follow the parity of subtract edges on the
// dependency paths from the query's relation to the changed relation: only
// even ⇒ the change's own direction, only odd ⇒ the opposite, mixed ⇒ no claim.

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
	"pgregory.net/rapid"
)

func drawInstance(t *rapid.T, o genOpts) instance {
	o.keepNonStrat = 0
	return genInstance(rapidSrc{t}, o)
}

// answers evaluates qs and returns their projections (JSON). A
// non-stratified module yields ok=false.
func answers(t *rapid.T, m ir.Module, g []ir.Tuple, qs []ir.Query) ([]string, bool) {
	ev, err := semantics.NewEvaluator(m, g, semantics.Options{NoWitness: true})
	if err != nil {
		t.Fatalf("evaluator: %v\nmodule %s", err, mustJSON(m))
	}
	out := make([]string, len(qs))
	for i, q := range qs {
		d, _, err := ev.Evaluate(q)
		if errors.Is(err, semantics.ErrNotStratified) {
			return nil, false
		}
		if err != nil {
			t.Fatal(err)
		}
		out[i] = mustJSON(project(d))
	}
	return out, true
}

// assertSame compares every query of inst before and after a change. expand
// is structural (one level of the rewrite as written), so rewrites of the
// expression legitimately change it; it is compared only when withExpand.
func assertSame(t *rapid.T, what string, inst instance, m2 ir.Module, g2 []ir.Tuple, withExpand bool) {
	var qs []ir.Query
	for _, q := range queries(inst) {
		if withExpand || q.Kind != "expand" {
			qs = append(qs, q)
		}
	}
	a, ok := answers(t, inst.m, inst.g, qs)
	if !ok {
		t.Skip("non-stratified")
	}
	b, ok := answers(t, m2, g2, qs)
	if !ok {
		t.Fatalf("%s made the module non-stratified", what)
	}
	for i := range qs {
		if a[i] != b[i] {
			t.Fatalf("%s changed %s:\n before %s\n after  %s\n module %s\n new    %s", what, mustJSON(qs[i]), a[i], b[i], mustJSON(inst.m), mustJSON(m2))
		}
	}
}

// site is one expression node of a relation body.
type site struct {
	rel ir.RelKey
	e   *ir.Expr
	neg bool // under an odd number of subtracts
}

func sites(m *ir.Module) []site {
	var out []site
	for ti := range m.Types {
		for ri := range m.Types[ti].Relations {
			k := ir.RelKey{Type: m.Types[ti].Name, Relation: m.Types[ti].Relations[ri].Name}
			var walk func(e *ir.Expr, neg bool)
			walk = func(e *ir.Expr, neg bool) {
				out = append(out, site{k, e, neg})
				for i := range e.Args {
					walk(&e.Args[i], neg)
				}
				if e.Op == ir.OpExclude {
					walk(e.Base, neg)
					walk(e.Subtract, !neg)
				}
			}
			walk(&m.Types[ti].Relations[ri].Expr, false)
		}
	}
	return out
}

// ---- preserving ----------------------------------------------------------------

func TestPropExtractRelation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		m := cloneModule(inst.m)
		ss := sites(&m)
		var cands []int
		for i, x := range ss {
			if !ir.ContainsThis(x.e) {
				cands = append(cands, i)
			}
		}
		if len(cands) == 0 {
			t.Skip("nothing to extract")
		}
		i := cands[rapid.IntRange(0, len(cands)-1).Draw(t, "site")]
		host, body := ss[i].rel.Type, cloneExpr(*ss[i].e)
		for ti := range m.Types {
			if m.Types[ti].Name == host {
				m.Types[ti].Relations = append(m.Types[ti].Relations, ir.RelDef{Name: "zl_extracted", Allowed: []ir.SubjRef{}, Expr: body})
			}
		}
		// The new relation comes after every site of its host type, so site i
		// is the same node after the append (which may have moved the slice).
		*sites(&m)[i].e = ir.Expr{Op: ir.OpComputed, Relation: "zl_extracted"}
		assertSame(t, "extract-relation", inst, m, inst.g, false)
	})
}

func inlineSites(m *ir.Module) []site {
	var cands []site
	for _, s := range sites(m) {
		if s.e.Op != ir.OpComputed || s.e.Relation == s.rel.Relation {
			continue
		}
		if body := relDef(m, s.rel.Type, s.e.Relation); !ir.ContainsThis(&body.Expr) {
			cands = append(cands, s)
		}
	}
	return cands
}

func TestPropInlineRelation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Inlinable sites are rare, so redraw (bounded) instead of skipping.
		var inst instance
		var m ir.Module
		var cands []site
		for range 30 {
			inst = drawInstance(t, genOpts{})
			m = cloneModule(inst.m)
			if cands = inlineSites(&m); len(cands) > 0 {
				break
			}
		}
		if len(cands) == 0 {
			t.Skip("nothing to inline")
		}
		s := cands[rapid.IntRange(0, len(cands)-1).Draw(t, "site")]
		*s.e = cloneExpr(relDef(&m, s.rel.Type, s.e.Relation).Expr)
		assertSame(t, "inline-relation", inst, m, inst.g, false)
	})
}

func TestPropDuplicateBranch(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		m := cloneModule(inst.m)
		ss := sites(&m)
		s := ss[rapid.IntRange(0, len(ss)-1).Draw(t, "site")]
		op := rapid.SampledFrom([]ir.ExprOp{ir.OpUnion, ir.OpIntersect}).Draw(t, "op")
		*s.e = ir.Expr{Op: op, Args: []ir.Expr{cloneExpr(*s.e), cloneExpr(*s.e)}}
		assertSame(t, "duplicate-branch "+string(op), inst, m, inst.g, false)
	})
}

func TestPropCommuteReassociate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		m := cloneModule(inst.m)
		changed := false
		for _, s := range sites(&m) {
			if s.e.Op != ir.OpUnion && s.e.Op != ir.OpIntersect {
				continue
			}
			args := s.e.Args
			perm := rapid.Permutation(args).Draw(t, "perm")
			if len(perm) >= 3 && rapid.Bool().Draw(t, "nest") {
				inner := ir.Expr{Op: s.e.Op, Args: append([]ir.Expr(nil), perm[1:]...)}
				perm = []ir.Expr{perm[0], inner}
			}
			s.e.Args = perm
			changed = true
		}
		if !changed {
			t.Skip("no union/intersect")
		}
		assertSame(t, "commute/reassociate", inst, m, inst.g, false)
		c, err := ir.Canonicalize(inst.m)
		if err != nil {
			t.Fatal(err)
		}
		assertSame(t, "canonicalize", inst, c, inst.g, false)
		c2, _ := ir.Canonicalize(m)
		if mustJSON(c) != mustJSON(c2) {
			t.Fatalf("commuted module has a different canonical form")
		}
	})
}

func TestPropAddDeadDefinition(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		m := cloneModule(inst.m)
		host := m.Types[rapid.IntRange(1, len(m.Types)-1).Draw(t, "host")]
		dead := ir.RelDef{Name: "zl_dead", Allowed: []ir.SubjRef{{Type: "user"}},
			Expr: ir.Expr{Op: ir.OpUnion, Args: []ir.Expr{{Op: ir.OpThis}, {Op: ir.OpComputed, Relation: host.Relations[0].Name}}}}
		// A tuple on the dead relation must reuse a user that is already a
		// subject in G: a new subject would become a list_subjects candidate
		// (and be listed whenever a user wildcard applies).
		g := slices.Clone(inst.g)
		var users []string
		for _, tu := range inst.g {
			if tu.Subject.Type == "user" && !tu.Subject.Wildcard {
				users = append(users, tu.Subject.ID)
			}
		}
		withTuple := len(users) > 0
		var u string
		if withTuple {
			u = rapid.SampledFrom(users).Draw(t, "user")
		}
		if rapid.Bool().Draw(t, "as_type") {
			m.Types = append(m.Types, ir.TypeDef{Name: "zl_dead_type", Relations: []ir.RelDef{{Name: "zl_dead", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpThis}}}})
			if withTuple {
				g = append(g, tup("zl_dead_type", "x", "zl_dead", S("user", u)))
			}
		} else {
			if withTuple {
				g = append(g, tup(host.Name, "zl_dead_obj", "zl_dead", S("user", u)))
			}
			for ti := range m.Types {
				if m.Types[ti].Name == host.Name {
					m.Types[ti].Relations = append(m.Types[ti].Relations, dead)
				}
			}
		}
		assertSame(t, "add-dead-definition", inst, m, g, true)
	})
}

type renamer struct{ t, r, id func(string) string }

func renameSubject(rn renamer, s ir.Subject) ir.Subject {
	out := ir.Subject{Type: rn.t(s.Type), Wildcard: s.Wildcard}
	if s.ID != "" {
		out.ID = rn.id(s.ID)
	}
	if s.Relation != "" {
		out.Relation = rn.r(s.Relation)
	}
	return out
}

func renameExpr(rn renamer, e ir.Expr) ir.Expr {
	out := cloneExpr(e)
	var walk func(*ir.Expr)
	walk = func(x *ir.Expr) {
		if x.Relation != "" {
			x.Relation = rn.r(x.Relation)
		}
		if x.Tupleset != "" {
			x.Tupleset = rn.r(x.Tupleset)
		}
		for i := range x.Args {
			walk(&x.Args[i])
		}
		if x.Base != nil {
			walk(x.Base)
			walk(x.Subtract)
		}
	}
	walk(&out)
	return out
}

func renameQuery(rn renamer, q ir.Query) ir.Query {
	out := q
	if q.Subject != nil {
		s := renameSubject(rn, *q.Subject)
		out.Subject = &s
	}
	if q.Object != nil {
		out.Object = &ir.ObjectRef{Type: rn.t(q.Object.Type), ID: rn.id(q.Object.ID)}
	}
	if q.Relation != "" {
		out.Relation = rn.r(q.Relation)
	}
	if q.ObjectType != "" {
		out.ObjectType = rn.t(q.ObjectType)
	}
	if q.SubjectType != "" {
		out.SubjectType = rn.t(q.SubjectType)
	}
	if q.SubjectRelation != "" {
		out.SubjectRelation = rn.r(q.SubjectRelation)
	}
	out.Items = nil
	for _, it := range q.Items {
		out.Items = append(out.Items, renameQuery(rn, it))
	}
	return out
}

func TestPropAlphaRename(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		// Prefixing preserves the byte order of names, so sorted outputs stay
		// sorted and can be compared after renaming back.
		pre := rapid.SampledFrom([]string{"a", "q", "z"}).Draw(t, "prefix")
		fwd := renamer{t: func(s string) string { return pre + "t_" + s }, r: func(s string) string { return pre + "r_" + s }, id: func(s string) string { return pre + "i_" + s }}
		m := ir.Module{IRVersion: inst.m.IRVersion}
		for _, td := range inst.m.Types {
			nt := ir.TypeDef{Name: fwd.t(td.Name), Relations: []ir.RelDef{}}
			for _, r := range td.Relations {
				nr := ir.RelDef{Name: fwd.r(r.Name), Allowed: []ir.SubjRef{}, Expr: renameExpr(fwd, r.Expr)}
				for _, a := range r.Allowed {
					na := a
					na.Type = fwd.t(a.Type)
					if a.Relation != "" {
						na.Relation = fwd.r(a.Relation)
					}
					nr.Allowed = append(nr.Allowed, na)
				}
				nt.Relations = append(nt.Relations, nr)
			}
			m.Types = append(m.Types, nt)
		}
		var g []ir.Tuple
		for _, tu := range inst.g {
			g = append(g, ir.Tuple{Object: ir.ObjectRef{Type: fwd.t(tu.Object.Type), ID: fwd.id(tu.Object.ID)}, Relation: fwd.r(tu.Relation), Subject: renameSubject(fwd, tu.Subject)})
		}
		qs := queries(inst)
		a, ok := answers(t, inst.m, inst.g, qs)
		if !ok {
			t.Skip()
		}
		rq := make([]ir.Query, len(qs))
		for i, q := range qs {
			rq[i] = renameQuery(fwd, q)
		}
		b, ok := answers(t, m, g, rq)
		if !ok {
			t.Fatal("renaming changed stratification")
		}
		for i := range qs {
			// Rename the original answer forward textually: names only occur
			// as JSON string values "type"/"relation"/"id", so compare after
			// applying the same renaming to the original projection.
			id := renamer{t: func(s string) string { return s }, r: func(s string) string { return s }, id: func(s string) string { return s }}
			if want, got := renameAnswerJSON(a[i], fwd), renameAnswerJSON(b[i], id); want != got {
				t.Fatalf("α-rename changed %s:\n before %s\n after  %s", mustJSON(qs[i]), want, got)
			}
		}
	})
}

// renameAnswerJSON applies fwd to the type/relation/id string values of a
// projected answer.
func renameAnswerJSON(s string, fwd renamer) string {
	var v any
	if err := jsonUnmarshal(s, &v); err != nil {
		panic(err)
	}
	var walk func(x any) any
	walk = func(x any) any {
		switch y := x.(type) {
		case map[string]any:
			for k, val := range y {
				str, isStr := val.(string)
				switch {
				case isStr && k == "type":
					y[k] = fwd.t(str)
				case isStr && k == "relation":
					y[k] = fwd.r(str)
				case isStr && k == "id":
					y[k] = fwd.id(str)
				default:
					y[k] = walk(val)
				}
			}
		case []any:
			for i := range y {
				y[i] = walk(y[i])
			}
		}
		return x
	}
	return mustJSON(walk(v))
}

// ---- directional ---------------------------------------------------------------

// parities returns, for each relation reachable from q in the dependency
// graph, the set of parities of subtract nesting along paths from q
// (bit 1 = even, bit 2 = odd). q itself is reachable with even parity.
func parities(m ir.Module, q ir.RelKey) map[ir.RelKey]uint8 {
	type edge struct {
		to  ir.RelKey
		neg bool
	}
	// Edges with true parity: ir.DepEdges marks an edge negative under ANY
	// subtract (right for stratification), but for direction a subtract inside
	// a subtract is positive again, so the parity is taken per site.
	adj := map[ir.RelKey][]edge{}
	cm := cloneModule(m)
	for _, st := range sites(&cm) {
		switch st.e.Op {
		case ir.OpComputed:
			adj[st.rel] = append(adj[st.rel], edge{ir.RelKey{Type: st.rel.Type, Relation: st.e.Relation}, st.neg})
		case ir.OpArrow:
			if ts := relDef(&cm, st.rel.Type, st.e.Tupleset); ts != nil {
				for _, a := range ts.Allowed {
					if relDef(&cm, a.Type, st.e.Relation) != nil {
						adj[st.rel] = append(adj[st.rel], edge{ir.RelKey{Type: a.Type, Relation: st.e.Relation}, st.neg})
					}
				}
			}
		case ir.OpThis:
			for _, a := range relDef(&cm, st.rel.Type, st.rel.Relation).Allowed {
				if a.Relation != "" {
					adj[st.rel] = append(adj[st.rel], edge{ir.RelKey{Type: a.Type, Relation: a.Relation}, st.neg})
				}
			}
		}
	}
	got := map[ir.RelKey]uint8{q: 1}
	type item struct {
		k   ir.RelKey
		odd bool
	}
	work := []item{{q, false}}
	for len(work) > 0 {
		it := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range adj[it.k] {
			odd := it.odd != e.neg
			bit := uint8(1)
			if odd {
				bit = 2
			}
			if got[e.to]&bit == 0 {
				got[e.to] |= bit
				work = append(work, item{e.to, odd})
			}
		}
	}
	return got
}

// effect is one place where a change acts: inside the body of relation rel,
// at a position under an odd number of subtracts iff neg. The change itself
// only raises the value at that position.
type effect struct {
	rel ir.RelKey
	neg bool
}

// Claims about a query after a change.
const (
	claimNone = iota // mixed parities: no claim
	claimRise        // may only rise
	claimFall        // may only fall
	claimSame        // no effect site is reachable: must be unchanged
)

func claimFor(m ir.Module, q ir.RelKey, effs []effect) int {
	par := parities(m, q)
	claim := claimSame
	for _, e := range effs {
		p := par[e.rel]
		if p == 0 {
			continue
		}
		var c int
		switch {
		case p == 1 && !e.neg, p == 2 && e.neg:
			c = claimRise
		case p == 2 && !e.neg, p == 1 && e.neg:
			c = claimFall
		default:
			return claimNone
		}
		if claim != claimSame && claim != c {
			return claimNone
		}
		claim = c
	}
	return claim
}

// tupleEffects: a tuple stored under k acts at every `this` of k's body and
// at every arrow on k's type that reads k as its tupleset.
func tupleEffects(m ir.Module, k ir.RelKey) []effect {
	cm := cloneModule(m)
	var out []effect
	for _, s := range sites(&cm) {
		if (s.rel == k && s.e.Op == ir.OpThis) || (s.rel.Type == k.Type && s.e.Op == ir.OpArrow && s.e.Tupleset == k.Relation) {
			out = append(out, effect{s.rel, s.neg})
		}
	}
	return out
}

func checkQueries(inst instance) []ir.Query {
	var out []ir.Query
	for _, q := range queries(inst) {
		if q.Kind == "check" {
			out = append(out, q)
		}
	}
	return out
}

func verdicts(t *rapid.T, m ir.Module, g []ir.Tuple, qs []ir.Query) ([]semantics.Verdict, bool) {
	ev, err := semantics.NewEvaluator(m, g, semantics.Options{NoWitness: true})
	if err != nil {
		t.Fatalf("evaluator: %v", err)
	}
	out := make([]semantics.Verdict, len(qs))
	for i, q := range qs {
		d, _, err := ev.Evaluate(q)
		if errors.Is(err, semantics.ErrNotStratified) {
			return nil, false
		}
		if err != nil {
			t.Fatal(err)
		}
		v, ok := d.VerdictOf()
		if !ok {
			t.Fatalf("no verdict: %s", mustJSON(d))
		}
		out[i] = v
	}
	return out, true
}

// assertDirection compares point verdicts before/after a change whose
// effect sites are effs; parities are taken in parityModule.
func assertDirection(t *rapid.T, what string, inst instance, m2 ir.Module, g2 []ir.Tuple, effs []effect, parityModule ir.Module) (claims [4]int) {
	qs := checkQueries(inst)
	a, ok := verdicts(t, inst.m, inst.g, qs)
	if !ok {
		t.Skip("non-stratified")
	}
	b, ok := verdicts(t, m2, g2, qs)
	if !ok {
		t.Skip("change made the module non-stratified")
	}
	for i, q := range qs {
		qk := ir.RelKey{Type: q.Object.Type, Relation: q.Relation}
		c := claimFor(parityModule, qk, effs)
		claims[c]++
		bad := (c == claimRise && b[i] < a[i]) || (c == claimFall && b[i] > a[i]) || (c == claimSame && b[i] != a[i])
		if bad {
			t.Fatalf("%s: claim %d violated for %s: %s -> %s\n module %s\n new    %s\n tuples %s\n new    %s",
				what, c, mustJSON(q), a[i], b[i], mustJSON(inst.m), mustJSON(m2), mustJSON(inst.g), mustJSON(g2))
		}
	}
	return claims
}

func TestPropAddUnionBranchRises(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		m := cloneModule(inst.m)
		ss := sites(&m)
		s := ss[rapid.IntRange(0, len(ss)-1).Draw(t, "site")]
		names := relNames(&m, s.rel.Type)
		branch := ir.Expr{Op: ir.OpComputed, Relation: rapid.SampledFrom(names).Draw(t, "rel")}
		if a, ok := genArrow(rapidSrc{t}, &m, s.rel.Type, inst.extended); ok && rapid.Bool().Draw(t, "arrow") {
			branch = a
		}
		*s.e = ir.Expr{Op: ir.OpUnion, Args: []ir.Expr{cloneExpr(*s.e), branch}}
		// Paths are taken in the new module (a superset of the old edges).
		assertDirection(t, "add-union-branch", inst, m, inst.g, []effect{{s.rel, s.neg}}, m)
	})
}

func TestPropDropIntersectBranchRises(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		m := cloneModule(inst.m)
		var cands []site
		for _, s := range sites(&m) {
			if s.e.Op == ir.OpIntersect {
				cands = append(cands, s)
			}
		}
		if len(cands) == 0 {
			t.Skip("no intersect")
		}
		s := cands[rapid.IntRange(0, len(cands)-1).Draw(t, "site")]
		drop := rapid.IntRange(0, len(s.e.Args)-1).Draw(t, "drop")
		rest := slices.Delete(slices.Clone(s.e.Args), drop, drop+1)
		if len(rest) == 1 {
			*s.e = rest[0]
		} else {
			s.e.Args = rest
		}
		if d := relDef(&m, s.rel.Type, s.rel.Relation); len(d.Allowed) > 0 && !ir.ContainsThis(&d.Expr) {
			t.Skip("dropped the only `this`")
		}
		// Old module: its edges are a superset of the new ones.
		assertDirection(t, "drop-intersect-branch", inst, m, inst.g, []effect{{s.rel, s.neg}}, inst.m)
	})
}

// drawTuple draws a well-typed tuple for one of the module's direct relations.
func drawTuple(t *rapid.T, m *ir.Module, pred func(ir.RelKey) bool) (ir.Tuple, ir.RelKey, bool) {
	type dr struct {
		k ir.RelKey
		r ir.RelDef
	}
	var ds []dr
	for _, td := range m.Types {
		for _, r := range td.Relations {
			k := ir.RelKey{Type: td.Name, Relation: r.Name}
			if len(r.Allowed) > 0 && pred(k) {
				ds = append(ds, dr{k, r})
			}
		}
	}
	if len(ds) == 0 {
		return ir.Tuple{}, ir.RelKey{}, false
	}
	d := ds[rapid.IntRange(0, len(ds)-1).Draw(t, "rel")]
	a := d.r.Allowed[rapid.IntRange(0, len(d.r.Allowed)-1).Draw(t, "allowed")]
	tu := ir.Tuple{Object: ir.ObjectRef{Type: d.k.Type, ID: rapid.SampledFrom(objPools[d.k.Type]).Draw(t, "obj")}, Relation: d.k.Relation}
	if a.Wildcard != nil {
		tu.Subject = ir.Subject{Type: a.Type, Wildcard: true}
	} else {
		tu.Subject = ir.Subject{Type: a.Type, ID: rapid.SampledFrom(objPools[a.Type]).Draw(t, "sid"), Relation: a.Relation}
	}
	return tu, d.k, true
}

func TestPropAddTupleExclusionFreeRises(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{noExclude: true})
		tu, _, ok := drawTuple(t, &inst.m, func(ir.RelKey) bool { return true })
		if !ok {
			t.Skip()
		}
		g := append(slices.Clone(inst.g), tu)
		qs := checkQueries(inst)
		a, _ := verdicts(t, inst.m, inst.g, qs)
		b, _ := verdicts(t, inst.m, g, qs)
		for i := range qs {
			if b[i] < a[i] {
				t.Fatalf("adding %s lowered %s: %s -> %s", ir.TupleString(tu), mustJSON(qs[i]), a[i], b[i])
			}
		}
	})
}

// subtractFed lists relations referenced (directly, or as a tupleset) from a
// subtract branch.
func subtractFed(m ir.Module) map[ir.RelKey]bool {
	cm := cloneModule(m)
	out := map[ir.RelKey]bool{}
	for _, s := range sites(&cm) {
		if !s.neg {
			continue
		}
		switch s.e.Op {
		case ir.OpComputed:
			out[ir.RelKey{Type: s.rel.Type, Relation: s.e.Relation}] = true
		case ir.OpArrow:
			out[ir.RelKey{Type: s.rel.Type, Relation: s.e.Tupleset}] = true
		case ir.OpThis:
			out[s.rel] = true
		}
	}
	return out
}

func TestPropAddTupleToSubtractFalls(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Pick a tuple relation k that feeds a subtract branch and that some
		// query relation reaches only with odd parity (so it must fall there).
		var inst instance
		var falls map[ir.RelKey]bool
		for range 30 {
			inst = drawInstance(t, genOpts{})
			fed := subtractFed(inst.m)
			falls = map[ir.RelKey]bool{}
			for _, td := range inst.m.Types {
				for _, r := range td.Relations {
					k := ir.RelKey{Type: td.Name, Relation: r.Name}
					if !fed[k] || len(r.Allowed) == 0 {
						continue
					}
					for _, qt := range inst.m.Types {
						for _, qr := range qt.Relations {
							if claimFor(inst.m, ir.RelKey{Type: qt.Name, Relation: qr.Name}, tupleEffects(inst.m, k)) == claimFall {
								falls[k] = true
							}
						}
					}
				}
			}
			if len(falls) > 0 {
				break
			}
		}
		tu, k, ok := drawTuple(t, &inst.m, func(k ir.RelKey) bool { return falls[k] })
		if !ok {
			t.Skip("no subtract-fed relation with a pure fall")
		}
		g := append(slices.Clone(inst.g), tu)
		claims := assertDirection(t, "add-tuple-to-subtract", inst, inst.m, g, tupleEffects(inst.m, k), inst.m)
		if claims[claimFall] == 0 {
			t.Fatalf("no query was claimed to fall for a subtract-fed tuple on %s (claims %v)", k, claims)
		}
	})
}

// TestPropAddTupleGeneral covers both tuple relations at once with the
// parity rule on arbitrary modules.
func TestPropAddTupleGeneral(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		tu, k, ok := drawTuple(t, &inst.m, func(ir.RelKey) bool { return true })
		if !ok {
			t.Skip()
		}
		assertDirection(t, "add-tuple", inst, inst.m, append(slices.Clone(inst.g), tu), tupleEffects(inst.m, k), inst.m)
	})
}

func TestPropWidenLimitGrows(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		ev, err := semantics.NewEvaluator(inst.m, inst.g, semantics.Options{NoWitness: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range queries(inst) {
			if q.Kind != "list_objects" && q.Kind != "list_subjects" {
				continue
			}
			q.Limit = nil
			full, _, err := ev.Evaluate(q)
			if errors.Is(err, semantics.ErrNotStratified) {
				t.Skip()
			}
			if full.Error != nil {
				continue
			}
			prev := map[string]bool{}
			for k := 1; k <= len(full.Enum.Items)+1; k++ {
				lim := k
				q.Limit = &lim
				d, _, _ := ev.Evaluate(q)
				cur := map[string]bool{}
				for _, it := range d.Enum.Items {
					cur[ir.SubjectString(it)] = true
				}
				for s := range prev {
					if !cur[s] {
						t.Fatalf("widening the limit to %d dropped %s in %s", k, s, mustJSON(q))
					}
				}
				if len(d.Enum.Items) > lim || (d.Enum.Partiality == "complete") != (len(full.Enum.Items) <= lim) {
					t.Fatalf("limit lattice violated at %d: %s", k, mustJSON(d))
				}
				prev = cur
			}
			if len(prev) != len(full.Enum.Items) {
				t.Fatal("a limit above the truth must return the truth")
			}
		}
	})
}

// TestPropEnumerationMatchesCheck: list_objects / list_subjects agree with
// check on every candidate (a consistency relation O3 relies on).
func TestPropEnumerationMatchesCheck(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		inst := drawInstance(t, genOpts{})
		ev, _ := semantics.NewEvaluator(inst.m, inst.g, semantics.Options{NoWitness: true})
		for _, q := range queries(inst) {
			if q.Kind != "list_objects" || q.Limit != nil {
				continue
			}
			d, _, err := ev.Evaluate(q)
			if err != nil {
				t.Skip()
			}
			var want []string
			for _, id := range append(objPools[q.ObjectType], "fresh") {
				c, _, _ := ev.Evaluate(check(q.Subject, q.Relation, obj(q.ObjectType, id)))
				if *c.Verdict != "DENY" && slices.ContainsFunc(inst.g, func(tu ir.Tuple) bool {
					return (tu.Object.Type == q.ObjectType && tu.Object.ID == id) || (tu.Subject.Type == q.ObjectType && tu.Subject.ID == id)
				}) {
					want = append(want, q.ObjectType+":"+id)
				}
			}
			slices.Sort(want)
			if got := items(d); got != strings.Join(want, ",") {
				t.Fatalf("list_objects %s = %s, checks say %v", mustJSON(q), got, want)
			}
		}
	})
}

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }

// Regression for the property's parity model: c is under two subtracts, so a
// tuple on c raises viewer (¬¬). DepEdges calls the edge negative.
func TestParityNestedSubtract(t *testing.T) {
	m := mod(typ("user"), typ("doc",
		rel("a", this(), plain("user")), rel("b", this(), plain("user")), rel("c", this(), plain("user")),
		rel("viewer", excl(cmp("a"), excl(cmp("b"), cmp("c"))))))
	if c := claimFor(m, ir.RelKey{Type: "doc", Relation: "viewer"}, tupleEffects(m, ir.RelKey{Type: "doc", Relation: "c"})); c != claimRise {
		t.Fatalf("claim %d, want rise", c)
	}
}
