package toy

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// edge is a dependency of one subproblem on another. negative: the dependency
// goes through the subtract operand of an exclusion.
type edge struct {
	to       node
	negative bool
}

// resolution is the reachable subproblem graph of one query. It is computed
// before evaluation and raises every error the query can raise, so errors do
// not depend on the strategy, the cache or short-circuits.
type resolution struct {
	root  node
	order []node // breadth-first
	edges map[node][]edge
	// cut holds subproblems the resolver gave up on; they evaluate to DENY.
	// It is always empty in the correct engine.
	cut map[node]bool
}

// resolve builds the resolution of root.
func (q *request) resolve(root node) (*resolution, error) {
	tooDeep := q.beyondLimit(root)
	res := &resolution{root: root, edges: map[node][]edge{}, cut: map[node]bool{}}
	seen := map[node]bool{root: true}
	underSubtract := map[node]bool{}
	var condErr error
	res.order = append(res.order, root)
	for i := 0; i < len(res.order); i++ {
		n := res.order[i]
		es, err := q.dependencies(n)
		if err != nil && condErr == nil {
			condErr = err
		}
		res.edges[n] = es
		for _, e := range es {
			if seen[e.to] {
				continue
			}
			sub := e.negative || underSubtract[n]
			if tooDeep[e.to] {
				if sub && q.fault.on(FaultSubtractDepthEmpty) {
					// The exclusion reducer drops a depth error of its
					// subtract operand ("not a member").
					res.cut[e.to] = true
					continue
				}
				return nil, &engineError{codeDepth, "resolution is too deep"}
			}
			seen[e.to] = true
			underSubtract[e.to] = sub
			res.order = append(res.order, e.to)
		}
	}
	if res.negationCycle() {
		return nil, &engineError{codeNegationCycle, "cycle through an exclusion"}
	}
	if condErr != nil {
		return nil, condErr
	}
	return res, nil
}

// beyondLimit returns the subproblems at breadth-first distance
// resolve_limit+1 from root. Distances for a pipeline stage are measured from
// its parent relation, so that a staged evaluation and a plain Check of the
// same object hit the limit at the same subproblems.
func (q *request) beyondLimit(root node) map[node]bool {
	if r := q.m.rels[root.key()]; r.hidden {
		root.rel = tupleRelation(r)
	}
	seen := map[node]bool{root: true}
	frontier := []node{root}
	for depth := 0; len(frontier) > 0; depth++ {
		next := []node{}
		for _, n := range frontier {
			es, _ := q.dependencies(n) // condition errors are resolve's business
			for _, e := range es {
				if !seen[e.to] {
					seen[e.to] = true
					next = append(next, e.to)
				}
			}
		}
		frontier = next
		if depth == q.eng.cfg.resolveLimit {
			break
		}
	}
	out := make(map[node]bool, len(frontier))
	for _, n := range frontier {
		out[n] = true
	}
	return out
}

// dependencies lists the subproblems n's body refers to. It evaluates the
// condition of every tuple the query subject could match, and reports the
// first error along with the complete list.
func (q *request) dependencies(n node) ([]edge, error) {
	r := q.m.rels[n.key()]
	var out []edge
	var firstErr error
	evaluate := func(t ir.Tuple) {
		if _, err := q.nu(t); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	var walk func(w *rewrite, negative bool)
	walk = func(w *rewrite, negative bool) {
		switch w.op {
		case ir.OpThis:
			for _, t := range append(q.readExact(r, n.id), q.readWildcard(r, n.id)...) {
				evaluate(t)
			}
			for _, t := range q.readUsersets(r, n.id) {
				evaluate(t)
				out = append(out, edge{usersetNode(t.Subject), negative})
			}
		case ir.OpComputed:
			out = append(out, edge{node{n.typ, n.id, w.rel}, negative})
		case ir.OpArrow:
			for _, tgt := range q.readTargets(n.typ, n.id, w) {
				evaluate(tgt.tuple)
				out = append(out, edge{tgt.to, negative})
			}
		case ir.OpExclude:
			walk(w.args[0], negative)
			walk(w.args[1], true)
		default:
			for _, a := range w.args {
				walk(a, negative)
			}
		}
	}
	walk(r.body, false)
	return out, firstErr
}

// components returns the strongly connected components in dependency order
// (a component comes after everything it depends on). Tarjan's algorithm.
func (res *resolution) components() [][]node {
	var (
		out     [][]node
		stack   []node
		index   = map[node]int{}
		low     = map[node]int{}
		onStack = map[node]bool{}
	)
	var visit func(n node)
	visit = func(n node) {
		index[n] = len(index)
		low[n] = index[n]
		stack = append(stack, n)
		onStack[n] = true
		for _, e := range res.edges[n] {
			if res.cut[e.to] {
				continue
			}
			if _, seen := index[e.to]; !seen {
				visit(e.to)
				low[n] = min(low[n], low[e.to])
			} else if onStack[e.to] {
				low[n] = min(low[n], index[e.to])
			}
		}
		if low[n] != index[n] {
			return
		}
		var comp []node
		for {
			m := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[m] = false
			comp = append(comp, m)
			if m == n {
				break
			}
		}
		out = append(out, comp)
	}
	visit(res.root)
	return out
}

// negationCycle reports a negative edge inside a component.
func (res *resolution) negationCycle() bool {
	comp := map[node]int{}
	for i, c := range res.components() {
		for _, n := range c {
			comp[n] = i
		}
	}
	for n, es := range res.edges {
		for _, e := range es {
			if e.negative && !res.cut[e.to] && comp[n] == comp[e.to] {
				return true
			}
		}
	}
	return false
}
