package toy

import (
	"math"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// topDown is strategy A: recursive, tuple-at-a-time evaluation with
// short-circuits and per-subproblem caching.
//
// Cycles: a subproblem that is still on the stack answers with its current
// approximation (initially DENY). A result that used such an answer is
// provisional. The outermost subproblem of the cycle (the leader) repeats its
// evaluation until no approximation changes; only then are the results final
// and may be cached.
type topDown struct {
	q   *request
	res *resolution

	final       map[node]verdict
	approx      map[node]verdict
	onStack     map[node]int // stack position
	provisional map[node]provisionalResult
	provOrder   []node
	changed     bool // an approximation grew in the current round
	cycles      int  // number of on-stack hits so far
	visits      int  // cost signal for the planner
}

type provisionalResult struct {
	v verdict
	// low is the stack position of the outermost subproblem the result
	// depends on.
	low int
}

// independent is the low value of a result that depends on nothing on the stack.
const independent = math.MaxInt

func evalTopDown(q *request, res *resolution) (verdict, int) {
	a := &topDown{
		q: q, res: res,
		final: map[node]verdict{}, approx: map[node]verdict{},
		onStack: map[node]int{}, provisional: map[node]provisionalResult{},
	}
	v, _ := a.eval(res.root)
	return v, a.visits
}

func (a *topDown) eval(n node) (verdict, int) {
	if a.res.cut[n] {
		return deny, independent
	}
	if v, ok := a.final[n]; ok {
		return v, independent
	}
	if pos, ok := a.onStack[n]; ok {
		a.cycles++
		return a.approx[n], pos
	}
	if p, ok := a.provisional[n]; ok {
		return p.v, p.low
	}
	if v, ok := a.q.cacheGet(n, a.res); ok {
		a.final[n] = v
		return v, independent
	}
	pos := len(a.onStack)
	a.onStack[n] = pos
	defer delete(a.onStack, n)
	firstProvisional := len(a.provOrder)
	outerChanged := a.changed
	for {
		a.changed = false
		a.visits++
		v, low := a.expr(n, a.q.m.rels[n.key()].body)
		if v != a.approx[n] {
			a.approx[n] = v
			a.changed = true
		}
		if low < pos {
			// n belongs to a cycle led by a subproblem further out.
			for _, m := range a.provOrder[firstProvisional:] {
				p := a.provisional[m]
				p.low = min(p.low, low)
				a.provisional[m] = p
			}
			a.provisional[n] = provisionalResult{v, low}
			a.provOrder = append(a.provOrder, n)
			a.changed = a.changed || outerChanged
			if a.q.fault.on(FaultCachePartialCycle) {
				a.q.cachePut(n, a.res, v)
			}
			return v, low
		}
		if low == independent || !a.changed {
			for _, m := range a.provOrder[firstProvisional:] {
				a.settle(m, a.provisional[m].v)
				delete(a.provisional, m)
			}
			a.provOrder = a.provOrder[:firstProvisional]
			a.settle(n, v)
			a.changed = outerChanged
			return v, independent
		}
		for _, m := range a.provOrder[firstProvisional:] {
			delete(a.provisional, m)
		}
		a.provOrder = a.provOrder[:firstProvisional]
	}
}

// settle records a final result.
func (a *topDown) settle(n node, v verdict) {
	a.final[n] = v
	a.q.cachePut(n, a.res, v)
}

func (a *topDown) expr(n node, w *rewrite) (verdict, int) {
	switch w.op {
	case ir.OpThis:
		r := a.q.m.rels[n.key()]
		v, low := a.q.direct(r, n.id), independent
		for _, t := range a.q.readUsersets(r, n.id) {
			if v == allow {
				break
			}
			v, low = a.branch(v, low, t, usersetNode(t.Subject))
		}
		return v, low
	case ir.OpComputed:
		return a.eval(node{n.typ, n.id, w.rel})
	case ir.OpArrow:
		v, low := deny, independent
		for _, tgt := range a.q.readTargets(n.typ, n.id, w) {
			if v == allow {
				break
			}
			v, low = a.branch(v, low, tgt.tuple, tgt.to)
			if tgt.tuple.Condition != nil && a.q.fault.on(FaultCaveatedArrowBranch) {
				// The result of the first caveated branch replaces the
				// result set; the remaining branches are lost.
				break
			}
		}
		return v, low
	case ir.OpUnion:
		v, low := deny, independent
		for _, arg := range w.args {
			x, l := a.expr(n, arg)
			v, low = max(v, x), min(low, l)
			if v == allow {
				break
			}
		}
		return v, low
	case ir.OpIntersect:
		v, low := allow, independent
		for _, arg := range w.args {
			x, l := a.expr(n, arg)
			v, low = min(v, x), min(low, l)
			if v == deny {
				break
			}
		}
		return v, low
	case ir.OpExclude:
		base, low := a.expr(n, w.args[0])
		if base == deny {
			return deny, low
		}
		before := a.cycles
		sub, l := a.expr(n, w.args[1])
		if a.cycles > before && a.q.fault.on(FaultSubtractCycleEmpty) {
			// "Cycle detected" below the subtract operand is read as
			// "not a member".
			sub = deny
		}
		return min(base, sub.not()), min(low, l)
	default: // nil
		return deny, independent
	}
}

// branch joins ν(t) ⊓ ⟦to⟧ into v.
func (a *topDown) branch(v verdict, low int, t ir.Tuple, to node) (verdict, int) {
	guard := a.q.must(t)
	if guard == deny {
		return v, low
	}
	x, l := a.eval(to)
	return max(v, min(guard, x)), min(low, l)
}
