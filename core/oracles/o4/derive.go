package o4

import (
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// maxSites bounds the variants per rewrite. Sites in relations the queries
// reach come first, so the bound drops the least relevant ones.
const maxSites = 2

// Derive implements base.Family. Every derivation is checked with
// base.Accepts; one the profile would reject is dropped.
func (Family) Derive(u ir.Unit, p ir.Profile) ([]base.Derivation, error) {
	d := &deriver{u: u, p: p, reach: reachable(u)}
	for _, op := range u.Opseq {
		d.modelOps = d.modelOps || op.Op == "update_model"
		d.mutates = d.mutates || base.IsMutation(op)
	}
	// A model rewrite of the initial module is void once the opseq replaces it.
	if !d.modelOps {
		d.extract()
		d.inline()
		d.duplicate()
		d.commute()
		d.reassociate()
		d.alpha()
		d.dead()
		d.splitRestriction()
		d.addUnionBranch()
		d.dropUnionBranch()
		d.dropIntersectBranch()
		if !d.mutates {
			d.addTuple()
		}
	}
	d.limits()
	return d.out, d.err
}

type deriver struct {
	u                 ir.Unit
	p                 ir.Profile
	reach             []ir.RelKey // relations the queries reach, nearest first
	out               []base.Derivation
	err               error
	modelOps, mutates bool
	count             map[string]int
}

// allQueries maps every query to itself, except expand queries, which show
// the model as written.
func (d *deriver) allQueries() []int {
	m := make([]int, len(d.u.Queries))
	for i, q := range d.u.Queries {
		m[i] = i
		if q.Kind == "expand" {
			m[i] = -1
		}
	}
	return m
}

// emit seals x and adds it as a derivation if the profile accepts it. It
// reports whether it did.
func (d *deriver) emit(name string, x ir.Unit, qmap []int, exp base.Expect) bool {
	used := false
	for _, b := range qmap {
		used = used || b >= 0
	}
	if !used || d.err != nil || d.count[name] >= maxSites {
		return false
	}
	// The site number is part of the unit's provenance, hence of its id. The
	// canonical form sorts and dedupes operands (contracts/v3), so without it
	// two commuted variants would share one unit_id.
	x, err := base.Seal(x, fmt.Sprintf("o4:%s#%d", name, d.count[name]))
	if err != nil {
		d.err = err
		return false
	}
	if x.AdmittedStratified != d.u.AdmittedStratified || base.Accepts(d.p, d.u, x) != "" {
		return false
	}
	if d.count == nil {
		d.count = map[string]int{}
	}
	d.out = append(d.out, base.Derivation{ID: fmt.Sprintf("O4.%s#%d", name, d.count[name]), Unit: x, QueryMap: qmap, Expect: exp})
	d.count[name]++
	return true
}

// emitDirectional splits the queries by the direction the change may move
// them and emits up to two derivations that share one unit.
func (d *deriver) emitDirectional(name string, x ir.Unit, parityModule ir.Module, effs []effect, raises bool) {
	up, down := make([]int, len(d.u.Queries)), make([]int, len(d.u.Queries))
	for i, q := range d.u.Queries {
		up[i], down[i] = -1, -1
		k, ok := queryRel(q)
		if !ok {
			continue
		}
		switch c := claimFor(parityModule, k, effs); {
		case c == claimRise && raises, c == claimFall && !raises:
			up[i] = i
		case c == claimFall && raises, c == claimRise && !raises:
			down[i] = i
		}
	}
	if d.count[name] >= maxSites {
		return
	}
	first := d.emit(name, x, up, base.ExpectUp)
	if first { // the pair shares one unit and one site number
		d.count[name]--
	}
	second := d.emit(name, x, down, base.ExpectDown)
	if second {
		d.out[len(d.out)-1].ID += "d"
	} else if first {
		d.count[name]++
	}
}

func queryRel(q ir.Query) (ir.RelKey, bool) {
	switch q.Kind {
	case "check", "list_subjects":
		if q.Object != nil {
			return ir.RelKey{Type: q.Object.Type, Relation: q.Relation}, true
		}
	case "list_objects":
		return ir.RelKey{Type: q.ObjectType, Relation: q.Relation}, true
	}
	return ir.RelKey{}, false
}

// reachable lists the relations the unit's queries depend on, breadth first.
func reachable(u ir.Unit) []ir.RelKey {
	succ := map[ir.RelKey][]ir.RelKey{}
	for _, e := range ir.DepEdges(u.Module) {
		succ[e.From] = append(succ[e.From], e.To)
	}
	seen := map[ir.RelKey]bool{}
	var out []ir.RelKey
	add := func(k ir.RelKey) {
		if !seen[k] && base.RelDefOf(&u.Module, k.Type, k.Relation) != nil {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, q := range u.Queries {
		if k, ok := queryRel(q); ok {
			add(k)
		}
		for _, it := range q.Items {
			if k, ok := queryRel(it); ok {
				add(k)
			}
		}
	}
	for i := 0; i < len(out); i++ {
		for _, n := range succ[out[i]] {
			add(n)
		}
	}
	return out
}

// site is one expression node of a relation body.
type site struct {
	rel ir.RelKey
	e   *ir.Expr
	neg bool // under an odd number of subtracts
}

func sitesOf(k ir.RelKey, body *ir.Expr) []site {
	var out []site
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
	walk(body, false)
	return out
}

func allSites(m *ir.Module) []site {
	var out []site
	for ti := range m.Types {
		for ri := range m.Types[ti].Relations {
			r := &m.Types[ti].Relations[ri]
			out = append(out, sitesOf(ir.RelKey{Type: m.Types[ti].Name, Relation: r.Name}, &r.Expr)...)
		}
	}
	return out
}

// each offers every site of the reachable relations to f on a fresh clone of
// the unit. f edits the clone and returns true to emit it as a preserving
// rewrite.
func (d *deriver) each(name string, f func(x *ir.Unit, s site) bool) {
	for _, k := range d.reach {
		n := len(sitesOf(k, &base.RelDefOf(&d.u.Module, k.Type, k.Relation).Expr))
		for i := 0; i < n; i++ {
			x := base.CloneUnit(d.u)
			s := sitesOf(k, &base.RelDefOf(&x.Module, k.Type, k.Relation).Expr)[i]
			if f(&x, s) {
				d.emit(name, x, d.allQueries(), base.ExpectEqual)
			}
		}
	}
}

// freshName returns a relation (or type) name no definition of m uses.
func freshName(m ir.Module, want string) string {
	used := map[string]bool{}
	for _, t := range m.Types {
		used[t.Name] = true
		for _, r := range t.Relations {
			used[r.Name] = true
		}
	}
	for used[want] {
		want += "x"
	}
	return want
}

func addRel(m *ir.Module, typ string, r ir.RelDef) {
	for i := range m.Types {
		if m.Types[i].Name == typ {
			m.Types[i].Relations = append(m.Types[i].Relations, r)
		}
	}
}

// extract names a sub-expression: e ⇒ computed(zlx) with zlx := e.
func (d *deriver) extract() {
	d.each("extract_relation", func(x *ir.Unit, s site) bool {
		if ir.ContainsThis(s.e) || s.e.Op == ir.OpComputed || s.e.Op == ir.OpNil {
			return false
		}
		n := freshName(x.Module, "zlxrel")
		body := base.CloneExpr(*s.e)
		*s.e = ir.Expr{Op: ir.OpComputed, Relation: n}
		addRel(&x.Module, s.rel.Type, ir.RelDef{Name: n, Allowed: []ir.SubjRef{}, Expr: body})
		return true
	})
}

// inline replaces computed(x) by x's body, repeatedly along a chain, so a
// deep chain becomes shallow (CVE reproduction cases d1/d2). It stops at a body with `this`,
// which belongs to x's own tuples.
func (d *deriver) inline() {
	d.each("inline_relation", func(x *ir.Unit, s site) bool {
		if s.e.Op != ir.OpComputed {
			return false
		}
		done := false
		for n := 0; n < 64 && s.e.Op == ir.OpComputed && s.e.Relation != s.rel.Relation; n++ {
			def := base.RelDefOf(&x.Module, s.rel.Type, s.e.Relation)
			if def == nil || ir.ContainsThis(&def.Expr) {
				break
			}
			*s.e = base.CloneExpr(def.Expr)
			done = true
		}
		return done
	})
}

// duplicate repeats an operand of a union or intersection.
func (d *deriver) duplicate() {
	d.each("duplicate_branch", func(_ *ir.Unit, s site) bool {
		if s.e.Op != ir.OpUnion && s.e.Op != ir.OpIntersect {
			return false
		}
		for i := range s.e.Args {
			if !ir.ContainsThis(&s.e.Args[i]) {
				s.e.Args = append(s.e.Args, base.CloneExpr(s.e.Args[i]))
				return true
			}
		}
		return false
	})
}

// commute reverses the operands; an operand with `this` stays first (P-4).
func (d *deriver) commute() {
	d.each("commute", func(_ *ir.Unit, s site) bool {
		if s.e.Op != ir.OpUnion && s.e.Op != ir.OpIntersect {
			return false
		}
		rest := s.e.Args
		if ir.ContainsThis(&rest[0]) {
			rest = rest[1:]
		}
		for i, j := 0, len(rest)-1; i < j; i, j = i+1, j-1 {
			rest[i], rest[j] = rest[j], rest[i]
		}
		return len(rest) > 1
	})
}

// reassociate nests the tail: op(a, b, c) ⇒ op(a, op(b, c)).
func (d *deriver) reassociate() {
	d.each("reassociate", func(_ *ir.Unit, s site) bool {
		if (s.e.Op != ir.OpUnion && s.e.Op != ir.OpIntersect) || len(s.e.Args) < 3 {
			return false
		}
		tail := ir.Expr{Op: s.e.Op, Args: append([]ir.Expr{}, s.e.Args[1:]...)}
		s.e.Args = []ir.Expr{s.e.Args[0], tail}
		return true
	})
}

// dead adds a type nothing refers to.
func (d *deriver) dead() {
	x := base.CloneUnit(d.u)
	if len(x.Module.Types) == 0 {
		return
	}
	// Fresh, unlisted: the relation's type must not be a listed candidate.
	x.Module.Types = append(x.Module.Types, ir.TypeDef{Name: freshName(x.Module, "zldead"), Relations: []ir.RelDef{{
		Name: freshName(x.Module, "zldeadrel"), Allowed: []ir.SubjRef{{Type: x.Module.Types[0].Name}}, Expr: ir.Expr{Op: ir.OpThis}}}})
	d.emit("dead_definition", x, d.identity(), base.ExpectEqual)
}

// identity maps every query to itself, expand included.
func (d *deriver) identity() []int {
	m := make([]int, len(d.u.Queries))
	for i := range m {
		m[i] = i
	}
	return m
}

// splitRestriction turns r: [A, B] := this into r := ra ∪ rb with one
// relation per restriction and the tuples moved. Profile-gated: it needs a
// direct relation to be equivalent to a union of direct relations, so it is
// skipped where `this`, userset restrictions or the split itself is declared
// unsupported.
func (d *deriver) splitRestriction() {
	for _, f := range []string{"this", "userset_restriction", "split_type_restriction"} {
		if !base.Supports(d.p, f) {
			return
		}
	}
	for _, op := range d.u.Opseq {
		if len(op.Tuples) > 0 {
			return // tuple ops would have to be rerouted one by one
		}
	}
	ts := base.Tuplesets(d.u.Module)
	for _, k := range d.reach {
		def := base.RelDefOf(&d.u.Module, k.Type, k.Relation)
		if def.Expr.Op != ir.OpThis || len(def.Allowed) < 2 || ts[k] || contextualWrites(d.u, k) {
			continue
		}
		x := base.CloneUnit(d.u)
		parts := make([]string, len(def.Allowed))
		args := make([]ir.Expr, len(def.Allowed))
		for i, a := range def.Allowed {
			parts[i] = freshName(x.Module, fmt.Sprintf("zls%drel", i))
			args[i] = ir.Expr{Op: ir.OpComputed, Relation: parts[i]}
			addRel(&x.Module, k.Type, ir.RelDef{Name: parts[i], Allowed: []ir.SubjRef{a}, Expr: ir.Expr{Op: ir.OpThis}})
		}
		rd := base.RelDefOf(&x.Module, k.Type, k.Relation)
		rd.Allowed, rd.Expr = []ir.SubjRef{}, ir.Expr{Op: ir.OpUnion, Args: args}
		for i := range x.Tuples {
			t := &x.Tuples[i]
			if t.Object.Type != k.Type || t.Relation != k.Relation {
				continue
			}
			cond := ""
			if t.Condition != nil {
				cond = t.Condition.Name
			}
			for j, a := range def.Allowed {
				if ir.SubjectMatchesAllowed(t.Subject, cond, a) {
					t.Relation = parts[j]
					break
				}
			}
		}
		d.emit("split_type_restriction", x, d.allQueries(), base.ExpectEqual)
	}
}

func contextualWrites(u ir.Unit, k ir.RelKey) bool {
	has := func(q ir.Query) bool {
		for _, t := range q.ContextualTuples {
			if t.Object.Type == k.Type && t.Relation == k.Relation {
				return true
			}
		}
		return false
	}
	for _, q := range u.Queries {
		if has(q) {
			return true
		}
		for _, it := range q.Items {
			if has(it) {
				return true
			}
		}
	}
	return false
}

// addUnionBranch widens a relation the queries ask about.
func (d *deriver) addUnionBranch() {
	ts := base.Tuplesets(d.u.Module)
	for _, k := range d.reach {
		if ts[k] {
			continue
		}
		for _, br := range d.branches(k) {
			x := base.CloneUnit(d.u)
			r := base.RelDefOf(&x.Module, k.Type, k.Relation)
			r.Expr = ir.Expr{Op: ir.OpUnion, Args: []ir.Expr{r.Expr, br}}
			// Paths are taken in the new module, a superset of the old edges.
			d.emitDirectional("add_union_branch", x, x.Module, []effect{{k, false}}, true)
		}
	}
}

// branches are candidate union branches for a relation of k's type: arrows
// first (the enumeration fault of GHSA-9m7r needs one), then computed usersets.
func (d *deriver) branches(k ir.RelKey) []ir.Expr {
	var out []ir.Expr
	for _, t := range d.u.Module.Types {
		if t.Name != k.Type {
			continue
		}
		for _, r := range t.Relations {
			if r.Expr.Op != ir.OpThis {
				continue
			}
			names := map[string]bool{}
			for _, a := range r.Allowed {
				for _, tt := range d.u.Module.Types {
					if tt.Name != a.Type {
						continue
					}
					for _, rr := range tt.Relations {
						if !names[rr.Name] {
							names[rr.Name] = true
							out = append(out, ir.Expr{Op: ir.OpArrow, Tupleset: r.Name, Relation: rr.Name})
						}
					}
				}
			}
		}
		for _, r := range t.Relations {
			if r.Name != k.Relation {
				out = append(out, ir.Expr{Op: ir.OpComputed, Relation: r.Name})
			}
		}
	}
	return out
}

// dropUnionBranch and dropIntersectBranch remove one operand: the first may
// only lower, the second only raise.
func (d *deriver) dropUnionBranch()     { d.dropBranch("drop_union_branch", ir.OpUnion, false) }
func (d *deriver) dropIntersectBranch() { d.dropBranch("drop_intersect_branch", ir.OpIntersect, true) }

func (d *deriver) dropBranch(name string, op ir.ExprOp, raises bool) {
	for _, k := range d.reach {
		ss := sitesOf(k, &base.RelDefOf(&d.u.Module, k.Type, k.Relation).Expr)
		for i, s := range ss {
			if s.e.Op != op {
				continue
			}
			// Last operand first: `this` comes first in generated unions, and
			// dropping it would leave an unusable restriction.
			for j := len(s.e.Args) - 1; j >= 0; j-- {
				x := base.CloneUnit(d.u)
				r := base.RelDefOf(&x.Module, k.Type, k.Relation)
				y := sitesOf(k, &r.Expr)[i]
				rest := append(append([]ir.Expr{}, y.e.Args[:j]...), y.e.Args[j+1:]...)
				if len(rest) == 1 {
					*y.e = rest[0]
				} else {
					y.e.Args = rest
				}
				// Paths are taken in the base module, the superset here.
				d.emitDirectional(name, x, d.u.Module, []effect{{k, s.neg}}, raises)
			}
		}
	}
}

// addTuple adds a tuple and claims a direction for every query whose
// dependency paths to the tuple have one parity: in an exclusion-free
// stratum that is "up", on a subtract side "down", under a nested subtract
// "up" again.
func (d *deriver) addTuple() {
	st := base.StateAt(d.u, 0)
	have := map[string]bool{}
	for _, t := range st.Tuples {
		have[ir.TupleString(t)] = true
	}
	subtract := map[ir.RelKey]bool{}
	for _, e := range ir.DepEdges(d.u.Module) {
		if e.Negative {
			subtract[e.To] = true
		}
	}
	add := func(name string, want func(ir.RelKey) bool) {
		for _, k := range d.reach {
			if !want(k) {
				continue
			}
			if t, ok := d.newTuple(k, have); ok {
				x := base.CloneUnit(d.u)
				x.Tuples = append(x.Tuples, t)
				d.emitDirectional(name, x, d.u.Module, tupleEffects(d.u.Module, k), true)
			}
		}
	}
	add("add_subtract_tuple", func(k ir.RelKey) bool { return subtract[k] })
	add("add_tuple", func(k ir.RelKey) bool { return !subtract[k] })
}

// newTuple builds an absent, unconditioned tuple on k for an object and a
// subject the queries mention, falling back to the first allowed entry.
func (d *deriver) newTuple(k ir.RelKey, have map[string]bool) (ir.Tuple, bool) {
	def := base.RelDefOf(&d.u.Module, k.Type, k.Relation)
	var objs []string
	var subs []ir.Subject
	note := func(r ir.ObjectRef) {
		if r.Type == k.Type && r.ID != "" {
			objs = append(objs, r.ID)
		}
	}
	for _, q := range d.u.Queries {
		if q.Object != nil {
			note(*q.Object)
		}
		if q.Subject != nil {
			subs = append(subs, *q.Subject)
		}
	}
	for _, t := range d.u.Tuples {
		note(t.Object)
		note(ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID})
		subs = append(subs, t.Subject)
	}
	for _, o := range objs {
		for _, s := range subs {
			for _, a := range def.Allowed {
				t := ir.Tuple{Object: ir.ObjectRef{Type: k.Type, ID: o}, Relation: k.Relation, Subject: s, Origin: "near_miss"}
				if ir.SubjectMatchesAllowed(s, "", a) && !have[ir.TupleString(t)] {
					return t, true
				}
			}
		}
	}
	return ir.Tuple{}, false
}

// limits re-asks each enumeration with a wider limit (superset) or, if it
// had none, with limit 1 (subset).
func (d *deriver) limits() {
	for _, c := range []struct {
		name   string
		had    bool
		exp    base.Expect
		newLim *int
	}{{"limit_widen", true, base.ExpectSuperset, nil}, {"limit_narrow", false, base.ExpectSubset, intp(1)}} {
		x := base.CloneUnit(d.u)
		qmap := make([]int, len(x.Queries))
		for i := range x.Queries {
			qmap[i] = -1
			q := &x.Queries[i]
			if (q.Kind == "list_objects" || q.Kind == "list_subjects") && (q.Limit != nil) == c.had {
				q.Limit, qmap[i] = c.newLim, i
			}
		}
		d.emit(c.name, x, qmap, c.exp)
	}
}

func intp(n int) *int { return &n }
