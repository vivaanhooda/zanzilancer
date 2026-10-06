// Package bruteforce is an independent checker for the ReBAC-Core reference
// evaluator (core/semantics). It shares no code with it: there is no fixpoint,
// no tuple index, no memoisation and no use of core/ir's Stratify, Typecheck
// or dependency graph. Only the core/ir data types are shared.
//
// Method: bounded unfolding of the rewrite rules for a fixed subject s.
// A goal is (type#relation, object id). Each derivation path keeps the set of
// goals on it, and a goal that recurs on its own path contributes DENY. For
// the least fixpoint of a monotone stratum this is exact: a minimal
// derivation never repeats a goal along a path. exclude.subtract is evaluated
// as a fresh top-level computation with an empty path (lower strata are
// evaluated fully before the exclusion is applied). The path length is
// capped at D = #relations × #objects + 1; exceeding it is reported as an
// error, which would mean the visited-set argument is broken.
//
// Only tiny inputs are accepted: ≤4 types, ≤6 relations, ≤10 objects.
package bruteforce

import (
	"errors"
	"fmt"
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Size limits for "tiny" instances.
const (
	MaxTypes     = 4
	MaxRelations = 6
	MaxObjects   = 10
)

// Errors.
var (
	ErrTooLarge      = errors.New("bruteforce: instance is not tiny")
	ErrNotStratified = errors.New("bruteforce: module is not stratified")
	ErrDepth         = errors.New("bruteforce: derivation path exceeded D")
)

// The lattice, defined again here on purpose.
const (
	deny  = 0
	cond  = 1
	allow = 2
)

// partialTarget is the contribution of a tupleset tuple whose target type has
// no relation r' (arrow_target_partial, normative in contracts v3): DENY.
const partialTarget = deny

// PartialTargetVerdict exposes partialTarget for the cross-check test.
func PartialTargetVerdict() string { return verdictName(partialTarget) }

func verdictName(v int) string {
	switch v {
	case allow:
		return "ALLOW"
	case cond:
		return "COND"
	}
	return "DENY"
}

// Answer is the brute-force result for one query, in a form the differential
// test can compare with a core/semantics Decision.
type Answer struct {
	API          string       `json:"api"`
	Verdict      string       `json:"verdict,omitempty"`
	ErrorClass   string       `json:"error_class,omitempty"`
	Items        []ir.Subject `json:"items,omitempty"`
	ItemVerdicts []string     `json:"item_verdicts,omitempty"`
	Partiality   string       `json:"partiality,omitempty"`
	Pages        int          `json:"pages,omitempty"`
	Expand       *Tree        `json:"expand_tree,omitempty"`
	Excluded     []Excluded   `json:"excluded,omitempty"`
	Batch        []Answer     `json:"batch,omitempty"`
}

// Excluded mirrors decision.enum.excluded (v3).
type Excluded struct {
	WildcardIndex int          `json:"wildcard_index"`
	Subjects      []ir.Subject `json:"subjects"`
}

// Tree is the expand result (same JSON shape as decision.schema.json
// UsersetTree).
type Tree struct {
	Kind     string        `json:"kind"`
	Object   *ir.ObjectRef `json:"object,omitempty"`
	Relation string        `json:"relation,omitempty"`
	Subjects []ir.Subject  `json:"subjects,omitzero"`
	Children []Tree        `json:"children,omitzero"`
}

// Solver answers queries by brute force.
type Solver struct {
	m       ir.Module
	g       []ir.Tuple
	nRels   int
	reaches map[string]map[string]bool
}

func rk(typ, rel string) string { return typ + "#" + rel }

func (s *Solver) def(typ, rel string) *ir.RelDef {
	for i := range s.m.Types {
		if s.m.Types[i].Name != typ {
			continue
		}
		for j := range s.m.Types[i].Relations {
			if s.m.Types[i].Relations[j].Name == rel {
				return &s.m.Types[i].Relations[j]
			}
		}
	}
	return nil
}

// New builds a solver. It refuses non-tiny modules (ErrTooLarge) and
// non-stratified ones (ErrNotStratified). The tuple and object limits are
// checked per query, since queries can name extra objects.
func New(m ir.Module, g []ir.Tuple) (*Solver, error) {
	s := &Solver{m: m, g: g}
	for _, t := range m.Types {
		s.nRels += len(t.Relations)
	}
	if len(m.Types) > MaxTypes || s.nRels > MaxRelations {
		return nil, fmt.Errorf("%w: %d types, %d relations", ErrTooLarge, len(m.Types), s.nRels)
	}
	// Positive/negative references, collected by walking the bodies directly.
	type ref struct {
		to  string
		neg bool
	}
	refs := map[string][]ref{}
	var nodes []string
	for _, t := range m.Types {
		for _, r := range t.Relations {
			from := rk(t.Name, r.Name)
			nodes = append(nodes, from)
			var walk func(x *ir.Expr, neg bool)
			walk = func(x *ir.Expr, neg bool) {
				switch x.Op {
				case ir.OpComputed:
					refs[from] = append(refs[from], ref{rk(t.Name, x.Relation), neg})
				case ir.OpArrow:
					if ts := s.def(t.Name, x.Tupleset); ts != nil {
						for _, a := range ts.Allowed {
							if s.def(a.Type, x.Relation) != nil {
								refs[from] = append(refs[from], ref{rk(a.Type, x.Relation), neg})
							}
						}
					}
				case ir.OpThis:
					for _, a := range r.Allowed {
						if a.Relation != "" {
							refs[from] = append(refs[from], ref{rk(a.Type, a.Relation), neg})
						}
					}
				case ir.OpUnion, ir.OpIntersect:
					for i := range x.Args {
						walk(&x.Args[i], neg)
					}
				case ir.OpExclude:
					walk(x.Base, neg)
					walk(x.Subtract, true)
				}
			}
			walk(&r.Expr, false)
		}
	}
	// Reflexive-transitive closure by naive relaxation (Warshall).
	s.reaches = map[string]map[string]bool{}
	for _, n := range nodes {
		s.reaches[n] = map[string]bool{n: true}
		for _, r := range refs[n] {
			s.reaches[n][r.to] = true
		}
	}
	for _, k := range nodes {
		for _, i := range nodes {
			if !s.reaches[i][k] {
				continue
			}
			for j := range s.reaches[k] {
				s.reaches[i][j] = true
			}
		}
	}
	// Stratified iff no negative reference u -> v with v ->* u.
	for _, u := range nodes {
		for _, r := range refs[u] {
			if r.neg && s.reaches[r.to][u] {
				return nil, fmt.Errorf("%w: %s -(subtract)-> %s lies on a cycle", ErrNotStratified, u, r.to)
			}
		}
	}
	return s, nil
}

// ctx is one brute-force evaluation for a fixed subject.
type ctx struct {
	s    *Solver
	subj ir.Subject
	d    int
	g    []ir.Tuple
}

func sameSubject(a, b ir.Subject) bool {
	return a.Type == b.Type && a.ID == b.ID && a.Relation == b.Relation && a.Wildcard == b.Wildcard
}

func value(t ir.Tuple) int {
	if t.Condition != nil {
		return cond
	}
	return allow
}

func (c *ctx) goal(typ, rel, id string, path []string) (int, error) {
	key := rk(typ, rel) + ":" + id
	for _, p := range path {
		if p == key {
			return deny, nil // cycle on this path
		}
	}
	if len(path) >= c.d {
		return deny, fmt.Errorf("%w (D=%d)", ErrDepth, c.d)
	}
	d := c.s.def(typ, rel)
	if d == nil {
		return deny, fmt.Errorf("bruteforce: no relation %s#%s", typ, rel)
	}
	next := make([]string, len(path)+1)
	copy(next, path)
	next[len(path)] = key
	return c.expr(&d.Expr, typ, rel, id, next)
}

func (c *ctx) expr(x *ir.Expr, typ, rel, id string, path []string) (int, error) {
	switch x.Op {
	case ir.OpNil:
		return deny, nil
	case ir.OpThis:
		best := deny
		for _, t := range c.g {
			if t.Object.Type != typ || t.Object.ID != id || t.Relation != rel {
				continue
			}
			v := deny
			ts := t.Subject
			if sameSubject(ts, c.subj) {
				v = value(t)
			} else if ts.Wildcard {
				if ts.Type == c.subj.Type && !c.subj.Wildcard && c.subj.Relation == "" {
					v = value(t)
				}
			} else if ts.Relation != "" {
				m, err := c.goal(ts.Type, ts.Relation, ts.ID, path)
				if err != nil {
					return deny, err
				}
				v = min(value(t), m)
			}
			best = max(best, v)
		}
		return best, nil
	case ir.OpComputed:
		return c.goal(typ, x.Relation, id, path)
	case ir.OpArrow:
		best := deny
		for _, t := range c.g {
			if t.Object.Type != typ || t.Object.ID != id || t.Relation != x.Tupleset {
				continue
			}
			if t.Subject.Wildcard {
				return deny, errors.New("bruteforce: arrow over a wildcard tupleset tuple (ill-formed in v3)")
			}
			// T:id#rel targets T:id: the subject's relation is ignored (v3,
			// arrow_tupleset_userset).
			v := partialTarget
			if c.s.def(t.Subject.Type, x.Relation) != nil {
				m, err := c.goal(t.Subject.Type, x.Relation, t.Subject.ID, path)
				if err != nil {
					return deny, err
				}
				v = min(value(t), m)
			}
			best = max(best, v)
		}
		return best, nil
	case ir.OpUnion:
		best := deny
		for i := range x.Args {
			v, err := c.expr(&x.Args[i], typ, rel, id, path)
			if err != nil {
				return deny, err
			}
			best = max(best, v)
		}
		return best, nil
	case ir.OpIntersect:
		worst := allow
		for i := range x.Args {
			v, err := c.expr(&x.Args[i], typ, rel, id, path)
			if err != nil {
				return deny, err
			}
			worst = min(worst, v)
		}
		return worst, nil
	case ir.OpExclude:
		b, err := c.expr(x.Base, typ, rel, id, path)
		if err != nil {
			return deny, err
		}
		// The subtract side belongs to strictly lower strata: evaluate it to
		// completion on its own, then negate.
		sub, err := c.expr(x.Subtract, typ, rel, id, nil)
		if err != nil {
			return deny, err
		}
		return min(b, allow-sub), nil
	}
	return deny, fmt.Errorf("bruteforce: unknown op %q", x.Op)
}

// objects counts the distinct (type,id) pairs in g plus extra.
func objects(g []ir.Tuple, extra ...ir.Subject) int {
	set := map[string]bool{}
	for _, t := range g {
		set[t.Object.Type+":"+t.Object.ID] = true
		if !t.Subject.Wildcard {
			set[t.Subject.Type+":"+t.Subject.ID] = true
		}
	}
	for _, e := range extra {
		if !e.Wildcard && e.ID != "" {
			set[e.Type+":"+e.ID] = true
		}
	}
	return len(set)
}

func (s *Solver) ctxFor(subj ir.Subject, g []ir.Tuple, extra ...ir.Subject) (*ctx, error) {
	n := objects(g, append(extra, subj)...)
	if n > MaxObjects {
		return nil, fmt.Errorf("%w: %d objects", ErrTooLarge, n)
	}
	return &ctx{s: s, subj: subj, d: s.nRels*n + 1, g: g}, nil
}

// Answer evaluates q.
func (s *Solver) Answer(q ir.Query) (Answer, error) {
	g := s.g
	if len(q.ContextualTuples) > 0 {
		g = append(append([]ir.Tuple(nil), s.g...), q.ContextualTuples...)
	}
	switch q.Kind {
	case "check":
		return s.check(q, g, "check")
	case "batch_check":
		out := Answer{API: "batch_check"}
		for _, it := range q.Items {
			ig := g
			if len(it.ContextualTuples) > 0 {
				ig = append(append([]ir.Tuple(nil), g...), it.ContextualTuples...)
			}
			a, err := s.check(it, ig, "batch_check_item")
			if err != nil {
				return Answer{}, err
			}
			out.Batch = append(out.Batch, a)
		}
		return out, nil
	case "list_objects":
		return s.listObjects(q, g)
	case "list_subjects":
		return s.listSubjects(q, g)
	case "expand":
		return s.expand(q, g)
	}
	return Answer{}, fmt.Errorf("bruteforce: unsupported query kind %q", q.Kind)
}

func (s *Solver) check(q ir.Query, g []ir.Tuple, api string) (Answer, error) {
	c, err := s.ctxFor(*q.Subject, g, ir.Subject{Type: q.Object.Type, ID: q.Object.ID})
	if err != nil {
		return Answer{}, err
	}
	v, err := c.goal(q.Object.Type, q.Relation, q.Object.ID, nil)
	if err != nil {
		return Answer{}, err
	}
	return Answer{API: api, Verdict: verdictName(v)}, nil
}

func lessSubj(a, b ir.Subject) bool {
	if a.Type != b.Type {
		return a.Type < b.Type
	}
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	return a.Relation < b.Relation
}

// finishEnum applies limit and pages. items must be sorted, vs parallel.
func finishEnum(a *Answer, q ir.Query, items []ir.Subject, vs []int) {
	a.Partiality = "complete"
	if q.Limit != nil && len(items) > *q.Limit {
		items, vs = items[:*q.Limit], vs[:*q.Limit]
		a.Partiality = "limited"
	}
	a.Items = items
	hasCond := false
	for _, v := range vs {
		hasCond = hasCond || v == cond
	}
	if hasCond {
		for _, v := range vs {
			a.ItemVerdicts = append(a.ItemVerdicts, verdictName(v))
		}
	}
	a.Pages = 1
	if q.PageSize != nil && len(items) > 0 {
		a.Pages = (len(items) + *q.PageSize - 1) / *q.PageSize
	}
}

func (s *Solver) listObjects(q ir.Query, g []ir.Tuple) (Answer, error) {
	a := Answer{API: "list_objects"}
	// Obj(T): every id of type T anywhere in G.
	seen := map[string]bool{}
	var ids []string
	add := func(t, id string) {
		if t == q.ObjectType && id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, t := range g {
		add(t.Object.Type, t.Object.ID)
		if !t.Subject.Wildcard {
			add(t.Subject.Type, t.Subject.ID)
		}
	}
	sort.Strings(ids)
	var items []ir.Subject
	var vs []int
	for _, id := range ids {
		c, err := s.ctxFor(*q.Subject, g)
		if err != nil {
			return Answer{}, err
		}
		v, err := c.goal(q.ObjectType, q.Relation, id, nil)
		if err != nil {
			return Answer{}, err
		}
		if v != deny {
			items = append(items, ir.Subject{Type: q.ObjectType, ID: id})
			vs = append(vs, v)
		}
	}
	finishEnum(&a, q, items, vs)
	return a, nil
}

func (s *Solver) listSubjects(q ir.Query, g []ir.Tuple) (Answer, error) {
	a := Answer{API: "list_subjects"}
	type cand struct {
		s     ir.Subject
		probe bool
	}
	var cands []cand
	seen := map[string]bool{}
	for _, t := range g {
		sb := t.Subject
		if sb.Type == q.SubjectType && !sb.Wildcard && sb.Relation == q.SubjectRelation {
			k := sb.ID + "#" + sb.Relation
			if !seen[k] {
				seen[k] = true
				cands = append(cands, cand{s: sb})
			}
		}
	}
	if q.SubjectRelation == "" {
		// A fresh subject of the type: unused as an id of that type in G.
		used := map[string]bool{}
		for _, t := range g {
			if t.Object.Type == q.SubjectType {
				used[t.Object.ID] = true
			}
			if t.Subject.Type == q.SubjectType {
				used[t.Subject.ID] = true
			}
		}
		fresh := "bf_fresh"
		for used[fresh] {
			fresh += "x"
		}
		cands = append(cands, cand{s: ir.Subject{Type: q.SubjectType, ID: fresh}, probe: true})
	}
	type hit struct {
		s ir.Subject
		v int
	}
	var hits []hit
	var denied []ir.Subject
	for _, cd := range cands {
		c, err := s.ctxFor(cd.s, g, ir.Subject{Type: q.Object.Type, ID: q.Object.ID})
		if err != nil {
			return Answer{}, err
		}
		v, err := c.goal(q.Object.Type, q.Relation, q.Object.ID, nil)
		if err != nil {
			return Answer{}, err
		}
		if v == deny {
			if !cd.probe {
				denied = append(denied, cd.s)
			}
			continue
		}
		if cd.probe {
			hits = append(hits, hit{ir.Subject{Type: q.SubjectType, Wildcard: true}, v})
		} else {
			hits = append(hits, hit{cd.s, v})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return lessSubj(hits[i].s, hits[j].s) })
	var items []ir.Subject
	var vs []int
	for _, h := range hits {
		items = append(items, h.s)
		vs = append(vs, h.v)
	}
	finishEnum(&a, q, items, vs)
	// The wildcard item, if it survived the limit, carries the DENY concrete
	// candidates (v3 enum.excluded).
	for i, it := range a.Items {
		if it.Wildcard && len(denied) > 0 {
			sort.SliceStable(denied, func(x, y int) bool { return lessSubj(denied[x], denied[y]) })
			a.Excluded = []Excluded{{WildcardIndex: i, Subjects: denied}}
		}
	}
	return a, nil
}

func (s *Solver) expand(q ir.Query, g []ir.Tuple) (Answer, error) {
	a := Answer{API: "expand"}
	d := s.def(q.Object.Type, q.Relation)
	if d == nil {
		return Answer{}, fmt.Errorf("bruteforce: no relation %s#%s", q.Object.Type, q.Relation)
	}
	t := s.tree(&d.Expr, q.Object.Type, q.Relation, q.Object.ID, g)
	a.Expand = &t
	return a, nil
}

func (s *Solver) tree(x *ir.Expr, typ, rel, id string, g []ir.Tuple) Tree {
	obj := &ir.ObjectRef{Type: typ, ID: id}
	switch x.Op {
	case ir.OpThis:
		subs := []ir.Subject{}
		for _, t := range g {
			if t.Object.Type != typ || t.Object.ID != id || t.Relation != rel {
				continue
			}
			dup := false
			for _, e := range subs {
				dup = dup || sameSubject(e, t.Subject)
			}
			if !dup {
				subs = append(subs, t.Subject)
			}
		}
		sort.SliceStable(subs, func(i, j int) bool { return lessSubj(subs[i], subs[j]) })
		return Tree{Kind: "leaf_subjects", Object: obj, Relation: rel, Subjects: subs}
	case ir.OpComputed:
		return Tree{Kind: "leaf_computed", Object: obj, Relation: x.Relation}
	case ir.OpArrow:
		kids := []Tree{}
		for _, t := range g {
			if t.Object.Type != typ || t.Object.ID != id || t.Relation != x.Tupleset || s.def(t.Subject.Type, x.Relation) == nil {
				continue
			}
			dup := false
			for _, k := range kids {
				dup = dup || (k.Object.Type == t.Subject.Type && k.Object.ID == t.Subject.ID)
			}
			if !dup {
				kids = append(kids, Tree{Kind: "leaf_computed", Object: &ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID}, Relation: x.Relation})
			}
		}
		sort.SliceStable(kids, func(i, j int) bool {
			if kids[i].Object.Type != kids[j].Object.Type {
				return kids[i].Object.Type < kids[j].Object.Type
			}
			return kids[i].Object.ID < kids[j].Object.ID
		})
		return Tree{Kind: "leaf_tupleset", Object: obj, Relation: x.Tupleset, Children: kids}
	case ir.OpUnion, ir.OpIntersect:
		kids := []Tree{}
		for i := range x.Args {
			kids = append(kids, s.tree(&x.Args[i], typ, rel, id, g))
		}
		return Tree{Kind: string(x.Op), Children: kids}
	case ir.OpExclude:
		return Tree{Kind: "exclude", Children: []Tree{s.tree(x.Base, typ, rel, id, g), s.tree(x.Subtract, typ, rel, id, g)}}
	}
	return Tree{Kind: "union", Children: []Tree{}}
}
