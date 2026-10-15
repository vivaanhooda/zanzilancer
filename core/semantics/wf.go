package semantics

import (
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// This file is the well-founded reference for modules that Evaluate refuses,
// because a dependency cycle crosses the subtract side of an exclusion.
// Evaluate itself is untouched and stays the reference for stratified modules.
//
// The ground instance of a query has one fact ⟦r⟧(o, s) per relation and
// object, for the query's fixed subject s. Its well-founded model is computed
// by an alternating fixpoint. A subtract side is read as a separate negated
// predicate, also when it is nested: in a - (b - c), b - c is a predicate of
// its own, so c is below two negations and not at a positive position. This is
// contract rule 5 (every edge under exclude.subtract is negative), and it
// makes the answer independent of whether the subtract side is written inline
// or extracted into a relation.
//
// On a stratified module the well-founded model is total and equals the
// perfect model that Evaluate computes.

// WFVerdict is a well-founded truth value.
type WFVerdict string

// Well-founded verdicts.
const (
	WFAllow     WFVerdict = "ALLOW"
	WFDeny      WFVerdict = "DENY"
	WFUndefined WFVerdict = "UNDEFINED"
)

// WFClass says how much an answer owes to negation through a cycle.
//
// The facts an answer depends on are those reachable from it in the ground
// dependency graph: every fact its rewrite refers to through the actual
// tuples, whether or not a short-circuiting engine would look at it. So the
// class errs towards WFDefinite, never towards WFCycleFree.
type WFClass string

// Answer classes.
const (
	WFCycleFree WFClass = "cycle_free" // no negative cycle among the facts it depends on
	WFDefinite  WFClass = "definite"   // such a cycle exists, the answer is ALLOW or DENY anyway
	WFUnknown   WFClass = "undefined"  // the verdict is UNDEFINED
)

// ClassUnsupported marks what EvaluateWF does not answer: conditioned tuples
// that matter for the query, list_subjects and expand.
const ClassUnsupported = "unsupported_feature"

// WFFact is the answer to one point question.
type WFFact struct {
	Verdict WFVerdict
	Class   WFClass
}

// WFItem is the answer for one object of a list_objects query.
type WFItem struct {
	Object ir.ObjectRef
	WFFact
}

// WFDecision is the well-founded answer to a query. Exactly one of Error,
// Fact, Items and Batch applies; Items may be empty.
type WFDecision struct {
	API   string
	Error *DecisionError // class invalid_input or unsupported_feature
	Fact  *WFFact        // check and batch items
	// Items has one entry per object of the queried type occurring in G,
	// sorted by id, whatever its verdict (list_objects). The query's limit and
	// page size are ignored. An object outside G is DENY.
	Items []WFItem
	Batch []WFDecision // batch_check, one per item
}

// EvaluateWF answers a check, batch_check or list_objects query under the
// well-founded semantics, for stratified and other modules alike. The error
// result is reserved for an ill-formed module or tuple set (ErrIllFormed);
// problems of the query, and unsupported ones, are in WFDecision.Error.
func EvaluateWF(m ir.Module, g []ir.Tuple, q ir.Query) (WFDecision, error) {
	e, err := NewEvaluator(m, g, Options{NoWitness: true})
	if err != nil {
		return WFDecision{}, err
	}
	return e.EvaluateWF(q)
}

// EvaluateWF is the package function of the same name on e's module and
// tuples. contextual_tuples are added to G for this query only; context and
// consistency are ignored, as in Evaluate.
func (e *Evaluator) EvaluateWF(q ir.Query) (WFDecision, error) {
	if len(q.ContextualTuples) > 0 {
		g := append(append([]ir.Tuple(nil), e.tuples...), q.ContextualTuples...)
		e2, err := NewEvaluator(e.mod, g, e.opts)
		if err != nil {
			return WFDecision{}, err
		}
		q.ContextualTuples = nil
		return e2.EvaluateWF(q)
	}
	switch q.Kind {
	case "check":
		return e.wfCheck(q, "check"), nil
	case "batch_check":
		if len(q.Items) == 0 {
			return wfError("batch_check_item", ClassInvalidInput, "batch_check without items"), nil
		}
		out := WFDecision{API: "batch_check"}
		for _, it := range q.Items {
			it.Kind = "check"
			d, err := e.EvaluateWF(it)
			if err != nil {
				return WFDecision{}, err
			}
			d.API = "batch_check_item"
			out.Batch = append(out.Batch, d)
		}
		return out, nil
	case "list_objects":
		return e.wfListObjects(q), nil
	case "list_subjects", "expand":
		return wfError(q.Kind, ClassUnsupported, q.Kind+" has no well-founded reference"), nil
	}
	return wfError("check", ClassInvalidInput, fmt.Sprintf("unknown query kind %q", q.Kind)), nil
}

func wfError(api, class, code string) WFDecision {
	return WFDecision{API: api, Error: errorDecision(api, class, code).Error}
}

const wfConditioned = "a conditioned tuple is relevant"

func (e *Evaluator) wfCheck(q ir.Query, api string) WFDecision {
	if p := e.subjectProblem(q.Subject); p != "" {
		return wfError(api, ClassInvalidInput, p)
	}
	if q.Object == nil || q.Object.ID == "" {
		return wfError(api, ClassInvalidInput, "missing object")
	}
	r, p := e.relOf(q.Object.Type, q.Relation)
	if p != "" {
		return wfError(api, ClassInvalidInput, p)
	}
	f, ok := e.wfFact(*q.Subject, r, q.Object.ID)
	if !ok {
		return wfError(api, ClassUnsupported, wfConditioned)
	}
	return WFDecision{API: api, Fact: &f}
}

func (e *Evaluator) wfListObjects(q ir.Query) WFDecision {
	const api = "list_objects"
	if p := e.subjectProblem(q.Subject); p != "" {
		return wfError(api, ClassInvalidInput, p)
	}
	r, p := e.relOf(q.ObjectType, q.Relation)
	if p != "" {
		return wfError(api, ClassInvalidInput, p)
	}
	d := WFDecision{API: api, Items: []WFItem{}}
	for _, id := range e.objIDs[q.ObjectType] {
		f, ok := e.wfFact(*q.Subject, r, id)
		if !ok {
			return wfError(api, ClassUnsupported, wfConditioned)
		}
		d.Items = append(d.Items, WFItem{Object: ir.ObjectRef{Type: q.ObjectType, ID: id}, WFFact: f})
	}
	return d
}

// wfFact solves the ground instance of one fact. ok is false if a conditioned
// tuple is relevant to it.
func (e *Evaluator) wfFact(s ir.Subject, r int, id string) (f WFFact, ok bool) {
	p, ok := e.ground(s, r, id)
	if !ok {
		return WFFact{}, false
	}
	under, over := p.alternate()
	f.Verdict = WFDeny
	switch {
	case under[0]:
		f.Verdict = WFAllow
	case over[0] && wfMutant == wfMutUndefinedIsAllow:
		f.Verdict = WFAllow
	case over[0] && wfMutant != wfMutUndefinedIsDeny:
		f.Verdict = WFUndefined
	}
	f.Class = WFCycleFree
	switch {
	case f.Verdict == WFUndefined:
		f.Class = WFUnknown
	case p.negativeCycle():
		f.Class = WFDefinite
	}
	return f, true
}

// wfMutant selects a deliberately wrong well-founded semantics. It is always 0
// outside TestWFMutantsAreDetected.
var wfMutant int

// Seeded mutants of EvaluateWF.
const (
	wfMutNone               = iota
	wfMutUndefinedIsDeny    // UNDEFINED is reported as DENY
	wfMutUndefinedIsAllow   // UNDEFINED is reported as ALLOW
	wfMutOneRound           // the alternation stops after its first round
	wfMutSubtractReadsUnder // subtract sides read the bound of the same side
	wfMutNestedIsPositive   // a subtract side inside a subtract side is read as positive
	wfMutBasePolarity       // the base of an exclusion counts as a negative edge
	wfMutNoUsersetEdge      // userset tuples add no edge to the dependency graph
	wfMutSelfLoopsOnly      // only a fact that subtracts itself counts as a negative cycle
	wfMutUsersetTupleset    // arrows skip userset tupleset subjects
	wfMutPartialTarget      // a tupleset target without the relation contributes ALLOW
	numWFMutants
)

// gexpr is a ground rewrite: the body of one fact with its tuples filled in.
type gexpr struct {
	op   gop
	args []gexpr // gAnd, gOr; gMinus: base, subtract
	fact int     // gFact
	// userset marks a reference through a userset tuple (wfMutNoUsersetEdge).
	userset bool
}

type gop uint8

const (
	gOr    gop = iota // of no arguments: false
	gAnd              // of no arguments: true
	gMinus            // args[0] and not args[1]
	gFact
)

// gprog is the ground instance reachable from fact 0, the question.
type gprog struct{ body []gexpr }

type wfKey struct {
	rel int
	id  string
}

// grounder builds the part of the ground instance that is reachable from the
// root fact.
type grounder struct {
	e           *Evaluator
	s           ir.Subject
	facts       map[wfKey]int
	order       []wfKey
	conditioned bool
}

func (e *Evaluator) ground(s ir.Subject, r int, id string) (gprog, bool) {
	g := &grounder{e: e, s: s, facts: map[wfKey]int{}}
	g.ref(r, id)
	p := gprog{}
	for i := 0; i < len(g.order); i++ { // ref appends while bodies are built
		k := g.order[i]
		p.body = append(p.body, g.expr(k, &e.rels[k.rel].def.Expr))
	}
	return p, !g.conditioned
}

func (g *grounder) ref(r int, id string) gexpr {
	k := wfKey{r, id}
	i, ok := g.facts[k]
	if !ok {
		i = len(g.order)
		g.facts[k] = i
		g.order = append(g.order, k)
	}
	return gexpr{op: gFact, fact: i}
}

// use records that tuple t can contribute to the answer.
func (g *grounder) use(t ir.Tuple) { g.conditioned = g.conditioned || t.Condition != nil }

// expr grounds x, (part of) the body of fact k. The cases are those of
// Evaluator.eval, thisContrib and arrowContrib (contract rules 7 and 8).
func (g *grounder) expr(k wfKey, x *ir.Expr) gexpr {
	e := g.e
	typ := e.rels[k.rel].key.Type
	out := gexpr{op: gOr}
	switch x.Op {
	case ir.OpThis:
		for _, ti := range e.byKey[tkey{typ, k.id, e.rels[k.rel].key.Relation}] {
			t := e.tuples[ti]
			ts := t.Subject
			switch {
			case subjectsEqual(ts, g.s),
				ts.Wildcard && !g.s.Wildcard && g.s.Relation == "" && g.s.Type == ts.Type:
				g.use(t)
				out.args = append(out.args, gexpr{op: gAnd})
			case ts.Relation != "":
				g.use(t)
				f := g.ref(e.relIdx[ir.RelKey{Type: ts.Type, Relation: ts.Relation}], ts.ID)
				f.userset = true
				out.args = append(out.args, f)
			}
		}
	case ir.OpComputed:
		return g.ref(e.relIdx[ir.RelKey{Type: typ, Relation: x.Relation}], k.id)
	case ir.OpArrow:
		for _, ti := range e.byKey[tkey{typ, k.id, x.Tupleset}] {
			t := e.tuples[ti]
			if wfMutant == wfMutUsersetTupleset && t.Subject.Relation != "" {
				continue
			}
			// The target is the subject's object; a userset subject's relation
			// is dropped, and a target type without r' contributes DENY.
			if r, ok := e.relIdx[ir.RelKey{Type: t.Subject.Type, Relation: x.Relation}]; ok {
				g.use(t)
				out.args = append(out.args, g.ref(r, t.Subject.ID))
			} else if wfMutant == wfMutPartialTarget {
				out.args = append(out.args, gexpr{op: gAnd})
			}
		}
	case ir.OpUnion, ir.OpIntersect:
		if x.Op == ir.OpIntersect {
			out.op = gAnd
		}
		for i := range x.Args {
			out.args = append(out.args, g.expr(k, &x.Args[i]))
		}
	case ir.OpExclude:
		return gexpr{op: gMinus, args: []gexpr{g.expr(k, x.Base), g.expr(k, x.Subtract)}}
	}
	return out // nil: the empty union
}

// alternate computes the well-founded model: under holds the true facts, over
// those that are not false. The facts in between are undefined.
//
// under starts empty and over full. Each step recomputes one bound as a least
// fixpoint whose subtract sides are read from the other bound: subtracting
// what may hold gives a lower bound, subtracting only what surely holds an
// upper one. under grows and over shrinks, and a round that changes neither is
// the last, so there are at most 2n+1 rounds (a mutant need not converge).
func (p gprog) alternate() (under, over []bool) {
	n := len(p.body)
	under, over = make([]bool, n), make([]bool, n)
	for i := range over {
		over[i] = true
	}
	for range 2*n + 1 {
		u := p.least(over, under)
		o := p.least(u, over)
		done := equalBools(u, under) && equalBools(o, over)
		under, over = u, o
		if done || wfMutant == wfMutOneRound {
			break
		}
	}
	return under, over
}

func equalBools(a, b []bool) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// least is the least fixpoint of the bodies, with subtract sides read from
// odd and subtract sides inside those from even. Both are constant, so the
// iteration is monotone.
func (p gprog) least(odd, even []bool) []bool {
	if wfMutant == wfMutSubtractReadsUnder {
		odd, even = even, odd
	}
	val := make([]bool, len(p.body))
	for changed := true; changed; {
		changed = false
		for i := range p.body {
			if !val[i] && p.body[i].holds(val, odd, even) {
				val[i], changed = true, true
			}
		}
	}
	return val
}

func (x *gexpr) holds(pos, odd, even []bool) bool {
	switch x.op {
	case gFact:
		return pos[x.fact]
	case gOr:
		for i := range x.args {
			if x.args[i].holds(pos, odd, even) {
				return true
			}
		}
		return false
	case gAnd:
		for i := range x.args {
			if !x.args[i].holds(pos, odd, even) {
				return false
			}
		}
		return true
	}
	if !x.args[0].holds(pos, odd, even) {
		return false
	}
	if wfMutant == wfMutNestedIsPositive {
		return !x.args[1].holds(odd, pos, odd)
	}
	return !x.args[1].holds(odd, even, odd)
}

type gedge struct {
	to  int
	neg bool
}

// edges lists the facts a body refers to, negative under any subtract side.
func (x *gexpr) edges(neg bool, out []gedge) []gedge {
	switch {
	case x.op == gFact && x.userset && wfMutant == wfMutNoUsersetEdge:
	case x.op == gFact:
		out = append(out, gedge{x.fact, neg})
	case x.op == gMinus:
		out = x.args[0].edges(neg || wfMutant == wfMutBasePolarity, out)
		out = x.args[1].edges(true, out)
	default:
		for i := range x.args {
			out = x.args[i].edges(neg, out)
		}
	}
	return out
}

// negativeCycle reports whether the reachable ground instance has a dependency
// cycle with a negative edge, i.e. a strongly connected component (Tarjan)
// with one inside.
func (p gprog) negativeCycle() bool {
	n := len(p.body)
	succ := make([][]gedge, n)
	for i := range p.body {
		succ[i] = p.body[i].edges(false, nil)
	}
	index, low, comp := make([]int, n), make([]int, n), make([]int, n)
	var stack []int
	next, ncomp := 1, 0 // index 0 = not visited, comp 0 = none yet
	var visit func(v int)
	visit = func(v int) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		for _, e := range succ[v] {
			if index[e.to] == 0 {
				visit(e.to)
				low[v] = min(low[v], low[e.to])
			} else if comp[e.to] == 0 {
				low[v] = min(low[v], index[e.to])
			}
		}
		if low[v] != index[v] {
			return
		}
		ncomp++
		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			comp[w] = ncomp
			if w == v {
				return
			}
		}
	}
	for v := range n {
		if index[v] == 0 {
			visit(v)
		}
	}
	for v := range n {
		for _, e := range succ[v] {
			if e.neg && comp[v] == comp[e.to] && (wfMutant != wfMutSelfLoopsOnly || v == e.to) {
				return true
			}
		}
	}
	return false
}
