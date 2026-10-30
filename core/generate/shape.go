package generate

import (
	"fmt"
	"slices"
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// ShapeVector computes the shape features of u (unit.schema.json ShapeVector)
// from its module, tuples, ops and queries. Provenance is not consulted.
//
// Definitions where the schema leaves room:
//   - max_depth: the deepest expression AST in the module; a leaf has depth 1.
//   - arrow_over_*: some arrow target's own body contains the operator.
//   - recursion: hierarchy_cycle_N if a dependency SCC of N relations contains
//     an internal arrow edge (largest N wins); else self_userset if an SCC
//     contains an internal userset edge; else none. Cycles of computed edges
//     alone never traverse data, so they count as none.
//   - condition: multi_caveated_branches if two operands of one n-ary node
//     reach conditioned relations and those sets are disjoint; else
//     on_arrowed (a conditioned tupleset), on_wildcard, on_direct in that
//     order of precedence.
//   - fanout: the largest number of distinct tuples on one (object, relation)
//     that are ever written (initial graph, write and touch ops).
func ShapeVector(u ir.Unit) ir.ShapeVector {
	m := &u.Module
	ix := ir.NewIndex(m)
	sv := ir.ShapeVector{Operators: map[string]int{}, Recursion: "none", Wildcard: "none", Condition: "none"}

	tuplesets := map[ir.RelKey]bool{}
	overEx, overIn := false, false
	for _, t := range m.Types {
		for i := range t.Relations {
			r := &t.Relations[i]
			sv.MaxDepth = max(sv.MaxDepth, exprDepth(&r.Expr))
			walkExpr(&r.Expr, func(e *ir.Expr) {
				sv.Operators[string(e.Op)]++
				if e.Op != ir.OpArrow {
					return
				}
				tk := ir.RelKey{Type: t.Name, Relation: e.Tupleset}
				tuplesets[tk] = true
				if ix.Rels[tk] == nil {
					return
				}
				for _, a := range ix.Rels[tk].Allowed {
					if d := ix.Rels[ir.RelKey{Type: a.Type, Relation: e.Relation}]; d != nil {
						overEx = overEx || hasOp(&d.Expr, ir.OpExclude)
						overIn = overIn || hasOp(&d.Expr, ir.OpIntersect)
					}
				}
			})
		}
	}
	sv.ArrowOverExclude, sv.ArrowOverIntersect = &overEx, &overIn
	sv.Recursion = recursionClass(*m)

	plain, condWild, condArrowed, condDirect := false, false, false, false
	for _, t := range m.Types {
		for _, r := range t.Relations {
			for _, a := range r.Allowed {
				switch {
				case isWild(a) && a.Condition == "":
					plain = true
				case isWild(a):
					condWild = true
				case a.Condition != "" && tuplesets[ir.RelKey{Type: t.Name, Relation: r.Name}]:
					condArrowed = true
				case a.Condition != "":
					condDirect = true
				}
			}
		}
	}
	switch {
	case plain && condWild:
		sv.Wildcard = "mixed"
	case plain:
		sv.Wildcard = "plain"
	case condWild:
		sv.Wildcard = "conditioned"
	}
	switch {
	case multiCaveated(m, ix):
		sv.Condition = "multi_caveated_branches"
	case condArrowed:
		sv.Condition = "on_arrowed"
	case condWild:
		sv.Condition = "on_wildcard"
	case condDirect:
		sv.Condition = "on_direct"
	}

	sv.Fanout = fanoutClass(maxFanout(everWritten(u)))

	classes, modes := map[string]bool{}, map[string]bool{}
	for _, q := range allQueries(u) {
		switch q.Kind {
		case "check":
			classes["point"] = true
		case "batch_check":
			classes["batch"] = true
		case "list_objects", "list_subjects":
			classes["enumerate"] = true
		case "expand":
			classes["expand"] = true
		}
		if q.Consistency != nil {
			modes[q.Consistency.Mode] = true
		}
	}
	sv.QueryClass = sortedKeys(classes)
	if len(modes) > 0 {
		sv.ConsistencyModes = sortedKeys(modes)
	}
	return sv
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func exprDepth(e *ir.Expr) int {
	d := 0
	for i := range e.Args {
		d = max(d, exprDepth(&e.Args[i]))
	}
	if e.Base != nil {
		d = max(d, exprDepth(e.Base))
	}
	if e.Subtract != nil {
		d = max(d, exprDepth(e.Subtract))
	}
	return d + 1
}

func hasOp(e *ir.Expr, op ir.ExprOp) bool {
	found := false
	walkExpr(e, func(x *ir.Expr) { found = found || x.Op == op })
	return found
}

// sccs returns the dependency SCC id of every relation and the SCC sizes.
// ir.Stratify returns the SCCs even for a module it rejects.
func sccs(m ir.Module) (of map[ir.RelKey]int, size []int) {
	st, _ := ir.Stratify(m)
	size = make([]int, len(st.Strata))
	for i, s := range st.Strata {
		size[i] = len(s)
	}
	return st.Of, size
}

func recursionClass(m ir.Module) string {
	of, size := sccs(m)
	hier, userset := 0, false
	for _, e := range ir.DepEdges(m) {
		if of[e.From] != of[e.To] {
			continue
		}
		switch e.Via {
		case "arrow":
			hier = max(hier, size[of[e.From]])
		case "userset":
			userset = true
		}
	}
	switch {
	case hier > 0:
		return fmt.Sprintf("hierarchy_cycle_%d", hier)
	case userset:
		return "self_userset"
	}
	return "none"
}

// multiCaveated: see ShapeVector.
func multiCaveated(m *ir.Module, ix *ir.Index) bool {
	if len(m.Conditions) == 0 {
		return false
	}
	var reach func(k ir.RelKey, seen map[ir.RelKey]bool, out map[ir.RelKey]bool)
	var reachExpr func(k ir.RelKey, e *ir.Expr, seen map[ir.RelKey]bool, out map[ir.RelKey]bool)
	reach = func(k ir.RelKey, seen map[ir.RelKey]bool, out map[ir.RelKey]bool) {
		d := ix.Rels[k]
		if d == nil || seen[k] {
			return
		}
		seen[k] = true
		reachExpr(k, &d.Expr, seen, out)
	}
	reachExpr = func(k ir.RelKey, root *ir.Expr, seen map[ir.RelKey]bool, out map[ir.RelKey]bool) {
		walkExpr(root, func(e *ir.Expr) {
			switch e.Op {
			case ir.OpThis:
				for _, a := range ix.Rels[k].Allowed {
					if a.Condition != "" {
						out[k] = true
					}
					if a.Relation != "" {
						reach(ir.RelKey{Type: a.Type, Relation: a.Relation}, seen, out)
					}
				}
			case ir.OpComputed:
				reach(ir.RelKey{Type: k.Type, Relation: e.Relation}, seen, out)
			case ir.OpArrow:
				tk := ir.RelKey{Type: k.Type, Relation: e.Tupleset}
				if ix.Rels[tk] == nil {
					return
				}
				for _, a := range ix.Rels[tk].Allowed {
					if a.Condition != "" {
						out[tk] = true
					}
					reach(ir.RelKey{Type: a.Type, Relation: e.Relation}, seen, out)
				}
			}
		})
	}
	multi := false
	for _, t := range m.Types {
		for i := range t.Relations {
			k := ir.RelKey{Type: t.Name, Relation: t.Relations[i].Name}
			walkExpr(&t.Relations[i].Expr, func(e *ir.Expr) {
				var operands []*ir.Expr
				for j := range e.Args {
					operands = append(operands, &e.Args[j])
				}
				if e.Op == ir.OpExclude {
					operands = []*ir.Expr{e.Base, e.Subtract}
				}
				var sets []map[ir.RelKey]bool
				for _, o := range operands {
					s := map[ir.RelKey]bool{}
					reachExpr(k, o, map[ir.RelKey]bool{}, s)
					if len(s) == 0 {
						continue
					}
					for _, other := range sets {
						multi = multi || disjoint(s, other)
					}
					sets = append(sets, s)
				}
			})
		}
	}
	return multi
}

func disjoint(a, b map[ir.RelKey]bool) bool {
	for k := range a {
		if b[k] {
			return false
		}
	}
	return true
}

// everWritten returns the tuples that occur in the initial graph or
// in a write or touch op, in document order, repeats included.
func everWritten(u ir.Unit) []ir.Tuple {
	out := slices.Clone(u.Tuples)
	for _, op := range u.Opseq {
		if op.Op == "write" || op.Op == "touch" {
			out = append(out, op.Tuples...)
		}
	}
	return out
}

func maxFanout(ts []ir.Tuple) int {
	seen := map[string]bool{}
	n := map[string]int{}
	best := 0
	for _, t := range ts {
		if k := ir.TupleString(t); !seen[k] {
			seen[k] = true
			or := t.Object.Type + ":" + t.Object.ID + "#" + t.Relation
			n[or]++
			best = max(best, n[or])
		}
	}
	return best
}

func fanoutClass(n int) string {
	switch {
	case n >= 17:
		return "f17_plus"
	case n >= 5:
		return "f5_16"
	case n >= 2:
		return "f2_4"
	}
	return "f1"
}
