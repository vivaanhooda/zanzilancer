package toy

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Strategy B is bottom-up: it reads all the data first, turns every reachable
// subproblem into an equation over the others, and solves the equations one
// strongly connected component at a time by Kleene iteration. It shares the
// read layer with strategy A, and no evaluation code.

// termKind is the operator of a term.
type termKind uint8

const (
	termConst   termKind = iota // value
	termRef                     // value of node
	termMax                     // join of kids
	termMin                     // meet of kids
	termExclude                 // kids[0] ⊓ ¬kids[1]
)

// term is the right-hand side of an equation.
type term struct {
	kind  termKind
	value verdict
	node  node
	kids  []term
}

func constant(v verdict) term { return term{kind: termConst, value: v} }

func evalFixpoint(q *request, res *resolution) (verdict, int) {
	values := map[node]verdict{} // missing = DENY
	if v, ok := q.cacheGet(res.root, res); ok {
		return v, 1
	}
	work := 0
	for _, comp := range res.components() {
		eqs := make([]term, len(comp))
		for i, n := range comp {
			r := q.m.rels[n.key()]
			eqs[i] = q.equation(n, r, r.body, true)
		}
		for {
			grew := false
			for i, n := range comp {
				work++
				if v := eqs[i].solve(values); v != values[n] {
					values[n] = v
					grew = true
				}
			}
			if !grew || len(comp) == 1 && !res.selfLoop(comp[0]) {
				break
			}
			if q.fault.on(FaultFixpointSinglePass) {
				// One pass in dependency order, instead of convergence.
				break
			}
		}
	}
	v := values[res.root]
	q.cachePut(res.root, res, v)
	return v, work
}

func (res *resolution) selfLoop(n node) bool {
	for _, e := range res.edges[n] {
		if e.to == n {
			return true
		}
	}
	return false
}

// equation builds the term of rewrite w on n. r supplies the tuples of `this`.
// inline says whether arrow targets may be inlined (one level only, so that
// recursive data cannot unfold forever).
func (q *request) equation(n node, r *relation, w *rewrite, inline bool) term {
	switch w.op {
	case ir.OpThis:
		t := term{kind: termMax, kids: []term{constant(q.direct(r, n.id))}}
		for _, u := range q.readUsersets(r, n.id) {
			t.kids = append(t.kids, guarded(q.must(u), term{kind: termRef, node: usersetNode(u.Subject)}))
		}
		return t
	case ir.OpComputed:
		return term{kind: termRef, node: node{n.typ, n.id, w.rel}}
	case ir.OpArrow:
		t := term{kind: termMax}
		for _, tgt := range q.readTargets(n.typ, n.id, w) {
			value := term{kind: termRef, node: tgt.to}
			target := q.m.rels[tgt.to.key()]
			if inline && target.body.op == ir.OpExclude && q.fault.on(FaultInlineExclusion) {
				// The target's rewrite is inlined to save a subproblem,
				// but only its base operand is carried over.
				value = q.equation(tgt.to, target, target.body.args[0], false)
			}
			t.kids = append(t.kids, guarded(q.must(tgt.tuple), value))
		}
		return t
	case ir.OpUnion, ir.OpIntersect:
		t := term{kind: termMax}
		if w.op == ir.OpIntersect {
			t.kind = termMin
		}
		for _, a := range w.args {
			t.kids = append(t.kids, q.equation(n, r, a, inline))
		}
		return t
	case ir.OpExclude:
		return term{kind: termExclude, kids: []term{q.equation(n, r, w.args[0], inline), q.equation(n, r, w.args[1], inline)}}
	default: // nil
		return constant(deny)
	}
}

// guarded is guard ⊓ t.
func guarded(guard verdict, t term) term {
	return term{kind: termMin, kids: []term{constant(guard), t}}
}

func (t *term) solve(values map[node]verdict) verdict {
	switch t.kind {
	case termConst:
		return t.value
	case termRef:
		return values[t.node]
	case termExclude:
		return min(t.kids[0].solve(values), t.kids[1].solve(values).not())
	}
	// termMax starts at DENY, termMin at ALLOW.
	v := deny
	if t.kind == termMin {
		v = allow
	}
	for i := range t.kids {
		x := t.kids[i].solve(values)
		if t.kind == termMin {
			v = min(v, x)
		} else {
			v = max(v, x)
		}
	}
	return v
}
