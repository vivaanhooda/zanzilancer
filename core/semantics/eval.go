package semantics

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// PartialArrowTargetVerdict is what one tupleset tuple contributes to
// arrow(ts, r') when its target's type has no relation r'
// (arrow_target_partial). Normative since contracts v3 (README rule 8,
// D15): both P0 engines do this.
const PartialArrowTargetVerdict = Deny

// ErrIllFormed wraps the well-formedness violations of a module or tuple set.
var ErrIllFormed = errors.New("semantics: ill-formed input")

// ErrNotStratified is ir.ErrNotStratified: Evaluate returns it (wrapped in
// *ir.NotStratifiedError) for every query on a non-admitted module.
var ErrNotStratified = ir.ErrNotStratified

// IllFormedError lists the violations that made NewEvaluator reject its input.
type IllFormedError struct{ Violations []ir.Violation }

func (e *IllFormedError) Error() string {
	var b strings.Builder
	b.WriteString(ErrIllFormed.Error())
	for i, v := range e.Violations {
		if i == 5 {
			fmt.Fprintf(&b, "; ... (%d more)", len(e.Violations)-5)
			break
		}
		b.WriteString("; ")
		b.WriteString(v.String())
	}
	return b.String()
}

// Is makes errors.Is(err, ErrIllFormed) true.
func (e *IllFormedError) Is(t error) bool { return t == ErrIllFormed }

// Options tune an Evaluator.
type Options struct {
	// NoWitness skips witness construction (Evaluate returns a zero Witness).
	NoWitness bool
}

type relInfo struct {
	key     ir.RelKey
	def     *ir.RelDef
	stratum int
	// recursive: the relation's stratum has a cycle (size > 1 or a self edge).
	recursive bool
}

type tkey struct{ typ, id, rel string }

// mutant selects a deliberately wrong semantics. It is always 0 outside the
// mutation test (export_test.go), which uses it to show that the
// differential test against the brute force detects each mutant.
var mutant int

// Seeded mutants (see TestMutantsAreDetected).
const (
	mutNone                  = iota
	mutExcludeIgnoresSub     // exclude(a,b) = a
	mutIntersectIsUnion      // intersect = union
	mutNoUsersetExpand       // a userset tuple matches only that exact userset
	mutWildcardUserset       // T:* also matches usersets of type T
	mutPartialTargetNu       // arrow_target_partial contributes ν(t) instead of DENY
	mutOneRound              // fixpoint stops after one round (no recursion)
	mutSubtractCycleNone     // CVE-2024-31452 shape: subtract inside a recursive stratum read as DENY in round 1
	mutUsersetTuplesetExpand // arrow over a userset tupleset expands the userset instead of dropping the relation
	numMutants
)

// Evaluator answers queries over one module and one tuple set. It memoises
// per-subject fixpoint tables across queries and is not safe for concurrent
// use.
type Evaluator struct {
	mod      ir.Module
	tuples   []ir.Tuple // sorted by TupleString, then condition
	ix       *ir.Index
	opts     Options
	features []ir.ExtendedFeature

	rels   []relInfo
	relIdx map[ir.RelKey]int
	strata [][]int // relation indices per stratum, topological order
	strErr error

	objIDs map[string][]string       // type -> sorted ids occurring in G (any position)
	objIdx map[string]map[string]int // type -> id -> index into objIDs[type]
	byKey  map[tkey][]int            // (object type, object id, relation) -> tuple indices

	memo map[string]*subjState
}

// subjState holds the fixpoint table for one query subject. The subject is
// fixed through the whole evaluation: ⟦r⟧(o,s) only ever consults ⟦r'⟧(o',s)
// for the same s.
type subjState struct {
	s     ir.Subject
	key   string
	done  []bool
	val   [][]Verdict // [rel][obj]
	rankC [][]int32   // first iteration with value >= COND (0 = never)
	rankA [][]int32   // first iteration with value  = ALLOW (0 = never)
}

// NewEvaluator checks m and g (Typecheck in Extended mode, CheckTuples) and
// stratifies m. An ill-formed input is an error. A non-stratified module is
// accepted, but every Evaluate call then returns ErrNotStratified.
func NewEvaluator(m ir.Module, g []ir.Tuple, opts Options) (*Evaluator, error) {
	vs, feats := ir.Typecheck(m, ir.Extended)
	vs = append(vs, ir.CheckTuples(m, g)...)
	if len(vs) > 0 {
		return nil, &IllFormedError{Violations: vs}
	}
	e := &Evaluator{mod: m, opts: opts, features: feats, relIdx: map[ir.RelKey]int{}, memo: map[string]*subjState{}}
	e.ix = ir.NewIndex(&e.mod)

	keys := make([]ir.RelKey, 0, len(e.ix.Rels))
	for k := range e.ix.Rels {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Type != keys[j].Type {
			return keys[i].Type < keys[j].Type
		}
		return keys[i].Relation < keys[j].Relation
	})
	for i, k := range keys {
		e.relIdx[k] = i
		e.rels = append(e.rels, relInfo{key: k, def: e.ix.Rels[k]})
	}

	st, err := ir.Stratify(m)
	e.strErr = err
	e.strata = make([][]int, len(st.Strata))
	for si, comp := range st.Strata {
		for _, k := range comp {
			r := e.relIdx[k]
			e.rels[r].stratum = si
			e.strata[si] = append(e.strata[si], r)
		}
	}
	e.markRecursive()

	e.tuples = append([]ir.Tuple(nil), g...)
	sort.SliceStable(e.tuples, func(i, j int) bool { return tupleSortKey(e.tuples[i]) < tupleSortKey(e.tuples[j]) })
	e.byKey = map[tkey][]int{}
	ids := map[string]map[string]bool{}
	note := func(t, id string) {
		if id == "" {
			return
		}
		if ids[t] == nil {
			ids[t] = map[string]bool{}
		}
		ids[t][id] = true
	}
	for i, t := range e.tuples {
		k := tkey{t.Object.Type, t.Object.ID, t.Relation}
		e.byKey[k] = append(e.byKey[k], i)
		note(t.Object.Type, t.Object.ID)
		note(t.Subject.Type, t.Subject.ID)
	}
	e.objIDs = map[string][]string{}
	e.objIdx = map[string]map[string]int{}
	for t, set := range ids {
		list := make([]string, 0, len(set))
		for id := range set {
			list = append(list, id)
		}
		sort.Strings(list)
		e.objIDs[t] = list
		e.objIdx[t] = map[string]int{}
		for i, id := range list {
			e.objIdx[t][id] = i
		}
	}
	return e, nil
}

func tupleSortKey(t ir.Tuple) string {
	k := ir.TupleString(t)
	if t.Condition != nil {
		k += "\x00" + t.Condition.Name
	}
	return k
}

// Features returns the extended features the module uses.
func (e *Evaluator) Features() []ir.ExtendedFeature { return e.features }

// markRecursive flags relations whose stratum has a cycle (used only by
// mutSubtractCycleNone).
func (e *Evaluator) markRecursive() {
	for _, d := range ir.DepEdges(e.mod) {
		if d.From == d.To {
			e.rels[e.relIdx[d.From]].recursive = true
		}
	}
	for _, comp := range e.strata {
		if len(comp) > 1 {
			for _, r := range comp {
				e.rels[r].recursive = true
			}
		}
	}
}

func forEachExpr(x *ir.Expr, f func(*ir.Expr)) {
	if x == nil {
		return
	}
	f(x)
	for i := range x.Args {
		forEachExpr(&x.Args[i], f)
	}
	forEachExpr(x.Base, f)
	forEachExpr(x.Subtract, f)
}

// state returns (creating if needed) the fixpoint table for subject s.
func (e *Evaluator) state(s ir.Subject) *subjState {
	k := ir.SubjectString(s)
	if st, ok := e.memo[k]; ok {
		return st
	}
	st := &subjState{s: s, key: k, done: make([]bool, len(e.strata))}
	st.val = make([][]Verdict, len(e.rels))
	st.rankC = make([][]int32, len(e.rels))
	st.rankA = make([][]int32, len(e.rels))
	for i, r := range e.rels {
		n := len(e.objIDs[r.key.Type])
		st.val[i] = make([]Verdict, n)
		st.rankC[i] = make([]int32, n)
		st.rankA[i] = make([]int32, n)
	}
	e.memo[k] = st
	return st
}

// lookFn reads ⟦r⟧(id, s) during evaluation of an expression.
type lookFn func(r int, id string) Verdict

// final returns the least-fixpoint value of (r, id) for st, solving the
// strata it depends on first.
func (e *Evaluator) final(st *subjState, r int, id string) Verdict {
	e.solve(st, e.rels[r].stratum)
	o, ok := e.objIdx[e.rels[r].key.Type][id]
	if !ok {
		return Deny // no tuple mentions the object: every rewrite is empty
	}
	return st.val[r][o]
}

// solve computes the least fixpoint of stratum si for st (Algorithm 1). The
// iteration is Jacobi-style: round k reads only the values of round k-1, so
// rankC/rankA record a well-founded derivation order for the witnesses.
// Lower strata are solved on demand when a lookup first reaches them.
func (e *Evaluator) solve(st *subjState, si int) {
	if st.done[si] {
		return
	}
	st.done[si] = true // lookups into si during the iteration read st.val
	look := func(r int, id string) Verdict {
		if e.rels[r].stratum != si {
			return e.final(st, r, id)
		}
		o, ok := e.objIdx[e.rels[r].key.Type][id]
		if !ok {
			return Deny
		}
		return st.val[r][o]
	}
	type upd struct {
		r, o int
		v    Verdict
	}
	for iter := int32(1); ; iter++ {
		var ups []upd
		for _, r := range e.strata[si] {
			typ := e.rels[r].key.Type
			for o, id := range e.objIDs[typ] {
				v := e.eval(st, r, id, &e.rels[r].def.Expr, look)
				if v > st.val[r][o] {
					ups = append(ups, upd{r, o, v})
				}
			}
		}
		if len(ups) == 0 {
			return
		}
		if mutant == mutOneRound && iter > 1 {
			return
		}
		for _, u := range ups {
			st.val[u.r][u.o] = u.v
			if u.v >= Cond && st.rankC[u.r][u.o] == 0 {
				st.rankC[u.r][u.o] = iter
			}
			if u.v == Allow && st.rankA[u.r][u.o] == 0 {
				st.rankA[u.r][u.o] = iter
			}
		}
	}
}

// valueAt is the value of (r, o) after round j of its stratum's iteration.
func valueAt(st *subjState, r, o int, j int32) Verdict {
	if a := st.rankA[r][o]; a > 0 && a <= j {
		return Allow
	}
	if c := st.rankC[r][o]; c > 0 && c <= j {
		return Cond
	}
	return Deny
}

// nu is ν(t): ALLOW for an unconditioned tuple, COND for a conditioned one
// (condition evaluation is not built yet).
func nu(t ir.Tuple) Verdict {
	if t.Condition != nil {
		return Cond
	}
	return Allow
}

func subjectsEqual(a, b ir.Subject) bool {
	return a.Type == b.Type && a.ID == b.ID && a.Relation == b.Relation && a.Wildcard == b.Wildcard
}

// thisContrib is what tuple t (stored under o#r) contributes to ⟦this⟧(o,s):
//   - its subject equals s exactly (this also covers a userset or wildcard
//     queried directly): ν(t);
//   - its subject is T:* and s is a concrete (non-userset) subject of type T:
//     ν(t);
//   - its subject is a userset T:oid#r': ν(t) ⊓ ⟦r'⟧(oid, s).
//
// The meet keeps a COND membership COND (normative since v3, README rule 7).
func (e *Evaluator) thisContrib(t ir.Tuple, s ir.Subject, look lookFn) Verdict {
	ts := t.Subject
	switch {
	case subjectsEqual(ts, s):
		return nu(t)
	case ts.Wildcard:
		if mutant == mutWildcardUserset && !s.Wildcard && s.Type == ts.Type {
			return nu(t)
		}
		if !s.Wildcard && s.Relation == "" && s.Type == ts.Type {
			return nu(t)
		}
		return Deny
	case ts.Relation != "":
		if mutant == mutNoUsersetExpand {
			return Deny
		}
		return Meet(nu(t), look(e.relIdx[ir.RelKey{Type: ts.Type, Relation: ts.Relation}], ts.ID))
	}
	return Deny
}

// arrowContrib is what tupleset tuple t contributes to arrow(ts, r')
// (README rule 8): ν(t) ⊓ ⟦r'⟧(o', s), where o' is the subject's object
// T:id. For a userset subject T:id#rel (arrow_tupleset_userset, extended
// tier) the relation is dropped (SpiceDB semantics, D15). If T lacks r', the
// branch contributes PartialArrowTargetVerdict and the second result is false.
// Wildcard subjects cannot occur: Typecheck rejects wildcard tuplesets.
func (e *Evaluator) arrowContrib(t ir.Tuple, target string, look lookFn) (Verdict, bool) {
	if mutant == mutUsersetTuplesetExpand && t.Subject.Relation != "" {
		return e.mutantExpandUserset(t, target, look), true
	}
	r, ok := e.relIdx[ir.RelKey{Type: t.Subject.Type, Relation: target}]
	if !ok {
		if mutant == mutPartialTargetNu {
			return nu(t), false
		}
		return PartialArrowTargetVerdict, false
	}
	return Meet(nu(t), look(r, t.Subject.ID)), true
}

// eval computes ⟦x⟧(id, st.s), where x is (part of) the body of relation r.
func (e *Evaluator) eval(st *subjState, r int, id string, x *ir.Expr, look lookFn) Verdict {
	typ := e.rels[r].key.Type
	switch x.Op {
	case ir.OpThis:
		v := Deny
		for _, ti := range e.byKey[tkey{typ, id, e.rels[r].key.Relation}] {
			v = Join(v, e.thisContrib(e.tuples[ti], st.s, look))
			if v == Allow {
				break
			}
		}
		return v
	case ir.OpComputed:
		return look(e.relIdx[ir.RelKey{Type: typ, Relation: x.Relation}], id)
	case ir.OpArrow:
		v := Deny
		for _, ti := range e.byKey[tkey{typ, id, x.Tupleset}] {
			c, _ := e.arrowContrib(e.tuples[ti], x.Relation, look)
			v = Join(v, c)
			if v == Allow {
				break
			}
		}
		return v
	case ir.OpUnion:
		v := Deny
		for i := range x.Args {
			v = Join(v, e.eval(st, r, id, &x.Args[i], look))
			if v == Allow {
				break
			}
		}
		return v
	case ir.OpIntersect:
		if mutant == mutIntersectIsUnion {
			return e.eval(st, r, id, &ir.Expr{Op: ir.OpUnion, Args: x.Args}, look)
		}
		v := Allow
		for i := range x.Args {
			v = Meet(v, e.eval(st, r, id, &x.Args[i], look))
			if v == Deny {
				break
			}
		}
		return v
	case ir.OpExclude:
		b := e.eval(st, r, id, x.Base, look)
		if b == Deny || mutant == mutExcludeIgnoresSub {
			return b
		}
		if mutant == mutSubtractCycleNone && e.reachesRecursive(typ, x.Subtract) {
			return b
		}
		return Meet(b, Not(e.eval(st, r, id, x.Subtract, look)))
	}
	return Deny // nil
}

// mutantExpandUserset is the WRONG reading of an arrow over a userset
// tupleset tuple T:id#rel: expand the userset one level (its direct concrete
// members x) and evaluate r' on each x, instead of on T:id.
func (e *Evaluator) mutantExpandUserset(t ir.Tuple, target string, look lookFn) Verdict {
	v := Deny
	for _, ti := range e.byKey[tkey{t.Subject.Type, t.Subject.ID, t.Subject.Relation}] {
		m := e.tuples[ti]
		if m.Subject.Relation != "" || m.Subject.Wildcard {
			continue
		}
		if r, ok := e.relIdx[ir.RelKey{Type: m.Subject.Type, Relation: target}]; ok {
			v = Join(v, Meet(Meet(nu(t), nu(m)), look(r, m.Subject.ID)))
		}
	}
	return v
}

// reachesRecursive reports whether x refers directly to a relation in a
// recursive stratum (used only by mutSubtractCycleNone).
func (e *Evaluator) reachesRecursive(typ string, x *ir.Expr) bool {
	found := false
	forEachExpr(x, func(y *ir.Expr) {
		switch y.Op {
		case ir.OpComputed:
			found = found || e.rels[e.relIdx[ir.RelKey{Type: typ, Relation: y.Relation}]].recursive
		case ir.OpArrow:
			for _, a := range e.ix.Rels[ir.RelKey{Type: typ, Relation: y.Tupleset}].Allowed {
				if r, ok := e.relIdx[ir.RelKey{Type: a.Type, Relation: y.Relation}]; ok {
					found = found || e.rels[r].recursive
				}
			}
		}
	})
	return found
}

// Check returns ⟦rel⟧(id, s) without building a witness or a Decision. It
// does not validate the subject; use Evaluate for that.
func (e *Evaluator) Check(s ir.Subject, rel ir.RelKey, id string) (Verdict, error) {
	if e.strErr != nil {
		return Deny, e.strErr
	}
	r, ok := e.relIdx[rel]
	if !ok {
		return Deny, fmt.Errorf("semantics: unknown relation %s", rel)
	}
	return e.final(e.state(s), r, id), nil
}
