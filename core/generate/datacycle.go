package generate

import "github.com/VivaanHooda/zanzilancer/core/ir"

// HasDataCycle reports whether the relationship data of g is cyclic under m:
// whether evaluating some o#r can come back to o#r through at least one tuple
// (a userset subject or an arrow tupleset edge). Cycles of computed edges
// alone belong to the model and do not count.
//
// the reachability probe traced 19 of its 23 false positives to cyclic group data that arose
// by accident, so the generator checks this explicitly (Policy.CyclicData).
func HasDataCycle(m ir.Module, g []ir.Tuple) bool {
	ix := ir.NewIndex(&m)
	type edge struct {
		to    int
		tuple bool
	}
	ids := map[string]int{}
	var succ [][]edge
	node := func(o ir.ObjectRef, rel string) int {
		k := o.Type + ":" + o.ID + "#" + rel
		n, ok := ids[k]
		if !ok {
			n = len(succ)
			ids[k] = n
			succ = append(succ, nil)
		}
		return n
	}
	link := func(o ir.ObjectRef, rel string, o2 ir.ObjectRef, rel2 string, tuple bool) {
		from, to := node(o, rel), node(o2, rel2)
		succ[from] = append(succ[from], edge{to, tuple})
	}
	objects := map[ir.ObjectRef]bool{}
	addComputed := func(o ir.ObjectRef) {
		td := ix.Types[o.Type]
		if td == nil || objects[o] {
			return
		}
		objects[o] = true
		for i := range td.Relations {
			walkExpr(&td.Relations[i].Expr, func(e *ir.Expr) {
				if e.Op == ir.OpComputed {
					link(o, td.Relations[i].Name, o, e.Relation, false)
				}
			})
		}
	}
	for _, t := range g {
		if t.Subject.Wildcard || ix.Types[t.Object.Type] == nil {
			continue
		}
		so := ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID}
		addComputed(t.Object)
		addComputed(so)
		if t.Subject.Relation != "" {
			link(t.Object, t.Relation, so, t.Subject.Relation, true)
		}
		td := ix.Types[t.Object.Type]
		for i := range td.Relations {
			walkExpr(&td.Relations[i].Expr, func(e *ir.Expr) {
				if e.Op == ir.OpArrow && e.Tupleset == t.Relation && ix.Rels[ir.RelKey{Type: so.Type, Relation: e.Relation}] != nil {
					link(t.Object, td.Relations[i].Name, so, e.Relation, true)
				}
			})
		}
	}
	// Tarjan SCCs; a tuple edge inside an SCC is a data cycle.
	comp := make([]int, len(succ))
	index := make([]int, len(succ))
	low := make([]int, len(succ))
	var stack []int
	next, comps := 1, 0
	var visit func(v int)
	visit = func(v int) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		for _, e := range succ[v] {
			if index[e.to] == 0 {
				visit(e.to)
				low[v] = min(low[v], low[e.to])
			} else if comp[e.to] == 0 { // still on the stack
				low[v] = min(low[v], index[e.to])
			}
		}
		if low[v] == index[v] {
			comps++
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				comp[w] = comps
				if w == v {
					return
				}
			}
		}
	}
	for v := range succ {
		if index[v] == 0 {
			visit(v)
		}
	}
	for v := range succ {
		for _, e := range succ[v] {
			if e.tuple && comp[v] == comp[e.to] {
				return true
			}
		}
	}
	return false
}
