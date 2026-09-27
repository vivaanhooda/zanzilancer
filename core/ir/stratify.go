package ir

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// RelKey names a relation: (type, relation).
type RelKey struct {
	Type     string
	Relation string
}

func (k RelKey) String() string { return k.Type + "#" + k.Relation }

func (k RelKey) less(o RelKey) bool {
	if k.Type != o.Type {
		return k.Type < o.Type
	}
	return k.Relation < o.Relation
}

// DepEdge is an edge of the relation-dependency graph (README §IR rule 5):
// From's rewrite refers to To. Negative means the reference is reached
// through exclude.subtract.
type DepEdge struct {
	From, To RelKey
	Negative bool
	Via      string // "computed", "arrow" or "userset"
}

// DepEdges returns the relation-dependency graph of m, sorted and
// deduplicated. Edges come from computed(r'), from arrow(ts,r') to r' on every
// type in ts.allowed that has r' (usersets and wildcards in ts.allowed count
// by their type), and from userset entries T#r in the allowed list of a
// relation whose expr contains `this`. A `this` under exclude.subtract makes
// its userset edges negative. References to undefined relations are skipped.
func DepEdges(m Module) []DepEdge {
	ix := NewIndex(&m)
	set := map[DepEdge]bool{}
	for _, t := range m.Types {
		for _, r := range t.Relations {
			from := RelKey{t.Name, r.Name}
			walkPolarity(&r.Expr, false, func(e *Expr, neg bool) {
				switch e.Op {
				case OpComputed:
					to := RelKey{t.Name, e.Relation}
					if ix.Rels[to] != nil {
						set[DepEdge{from, to, neg, "computed"}] = true
					}
				case OpArrow:
					ts := ix.Rels[RelKey{t.Name, e.Tupleset}]
					if ts == nil {
						return
					}
					for _, a := range ts.Allowed {
						to := RelKey{a.Type, e.Relation}
						if ix.Rels[to] != nil {
							set[DepEdge{from, to, neg, "arrow"}] = true
						}
					}
				case OpThis:
					for _, a := range r.Allowed {
						if a.Relation == "" {
							continue
						}
						to := RelKey{a.Type, a.Relation}
						if ix.Rels[to] != nil {
							set[DepEdge{from, to, neg, "userset"}] = true
						}
					}
				}
			})
		}
	}
	out := make([]DepEdge, 0, len(set))
	for e := range set {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return edgeLess(out[i], out[j]) })
	return out
}

func edgeLess(a, b DepEdge) bool {
	if a.From != b.From {
		return a.From.less(b.From)
	}
	if a.To != b.To {
		return a.To.less(b.To)
	}
	if a.Negative != b.Negative {
		return !a.Negative
	}
	return a.Via < b.Via
}

// walkPolarity visits every node of e with its polarity (true = under some
// exclude.subtract).
func walkPolarity(e *Expr, neg bool, f func(*Expr, bool)) {
	if e == nil {
		return
	}
	f(e, neg)
	switch e.Op {
	case OpUnion, OpIntersect:
		for i := range e.Args {
			walkPolarity(&e.Args[i], neg, f)
		}
	case OpExclude:
		walkPolarity(e.Base, neg, f)
		walkPolarity(e.Subtract, true, f)
	}
}

// Strata is a stratification: SCCs of the dependency graph in topological
// order, dependencies first. Members of a stratum are sorted.
type Strata struct {
	Strata [][]RelKey
	Of     map[RelKey]int
}

// ErrNotStratified is returned (wrapped in *NotStratifiedError) when some SCC
// of the dependency graph contains a negative edge.
var ErrNotStratified = errors.New("ir: module is not stratified")

// NotStratifiedError names the offending SCC and one negative edge inside it.
type NotStratifiedError struct {
	SCC  []RelKey
	Edge DepEdge
}

func (e *NotStratifiedError) Error() string {
	names := make([]string, len(e.SCC))
	for i, k := range e.SCC {
		names[i] = k.String()
	}
	return fmt.Sprintf("%v: negative edge %s -(subtract,%s)-> %s inside SCC {%s}",
		ErrNotStratified, e.Edge.From, e.Edge.Via, e.Edge.To, strings.Join(names, ", "))
}

// Is makes errors.Is(err, ErrNotStratified) true.
func (e *NotStratifiedError) Is(target error) bool { return target == ErrNotStratified }

// Stratify computes the SCCs of the relation-dependency graph (Tarjan, with
// nodes and successors visited in sorted order, so the result is
// deterministic) and rejects the module if an SCC contains a negative edge.
// Every relation of m appears in exactly one stratum.
func Stratify(m Module) (Strata, error) {
	var nodes []RelKey
	seen := map[RelKey]bool{}
	for _, t := range m.Types {
		for _, r := range t.Relations {
			k := RelKey{t.Name, r.Name}
			if !seen[k] {
				seen[k] = true
				nodes = append(nodes, k)
			}
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].less(nodes[j]) })
	edges := DepEdges(m)
	succ := map[RelKey][]RelKey{}
	for _, e := range edges {
		s := succ[e.From]
		if len(s) == 0 || s[len(s)-1] != e.To {
			succ[e.From] = append(s, e.To)
		}
	}

	index := map[RelKey]int{}
	low := map[RelKey]int{}
	onStack := map[RelKey]bool{}
	var stack []RelKey
	var sccs [][]RelKey
	next := 0
	var strong func(v RelKey)
	strong = func(v RelKey) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range succ[v] {
			if _, ok := index[w]; !ok {
				strong(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			var comp []RelKey
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			sort.Slice(comp, func(i, j int) bool { return comp[i].less(comp[j]) })
			sccs = append(sccs, comp)
		}
	}
	for _, v := range nodes {
		if _, ok := index[v]; !ok {
			strong(v)
		}
	}
	st := Strata{Strata: sccs, Of: map[RelKey]int{}}
	for i, c := range sccs {
		for _, k := range c {
			st.Of[k] = i
		}
	}
	for _, e := range edges {
		if e.Negative && st.Of[e.From] == st.Of[e.To] {
			return st, &NotStratifiedError{SCC: sccs[st.Of[e.From]], Edge: e}
		}
	}
	return st, nil
}
