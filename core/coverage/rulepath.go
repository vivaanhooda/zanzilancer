package coverage

import (
	"sort"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Bounds on rule-path extraction. A witness is a DAG (or, for DENY, a graph
// with cycles), so its number of root-to-leaf paths can be exponential.
const (
	maxPathLen  = 14
	maxPathsPer = 64
)

// RulePaths abstracts a reference witness into the rule paths it exercises: for
// each root-to-leaf walk, the sequence of edge labels and expression operators,
// with object, subject and relation names removed, ending in the leaf's kind
// and verdict. Example:
//
//	relation/body:exclude/base:arrow/target:relation/body:this/tuple:ALLOW
//
// Walks are cut at maxPathLen steps (marked "..."), never revisit a node, and
// at most maxPathsPer are taken per witness in the witness's own sorted edge
// order, so the result is deterministic.
func RulePaths(w semantics.Witness) []string {
	if w.Root == "" {
		return nil
	}
	nodes := make(map[string]semantics.WitnessNode, len(w.Nodes))
	for _, n := range w.Nodes {
		nodes[n.ID] = n
	}
	succ := map[string][]semantics.WitnessEdge{}
	for _, e := range w.Edges {
		succ[e.From] = append(succ[e.From], e)
	}
	seen := map[string]bool{}
	walks := 0
	onPath := map[string]bool{}
	var walk func(id string, parts []string)
	emit := func(parts []string) {
		walks++
		seen[strings.Join(parts, "/")] = true
	}
	walk = func(id string, parts []string) {
		if walks >= maxPathsPer {
			return
		}
		if len(parts) >= maxPathLen {
			emit(append(parts[:len(parts):len(parts)], "..."))
			return
		}
		onPath[id] = true
		defer delete(onPath, id)
		extended := false
		for _, e := range succ[id] {
			n := nodes[e.To]
			if onPath[e.To] {
				continue
			}
			extended = true
			step := e.Label + ":"
			if n.Kind == semantics.KindExpr {
				walk(e.To, append(parts[:len(parts):len(parts)], step+n.ExprOp))
				continue
			}
			emit(append(parts[:len(parts):len(parts)], step+n.Verdict))
			if walks >= maxPathsPer {
				return
			}
		}
		if !extended {
			emit(append(parts[:len(parts):len(parts)], "end:"+nodes[id].Verdict))
		}
	}
	walk(w.Root, []string{nodes[w.Root].ExprOp})
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// PathSet accumulates rule paths over many witnesses.
type PathSet struct{ counts map[string]int }

// NewPathSet returns an empty set.
func NewPathSet() *PathSet { return &PathSet{counts: map[string]int{}} }

// Add records the rule paths of w and returns how many were new.
func (p *PathSet) Add(w semantics.Witness) int {
	fresh := 0
	for _, s := range RulePaths(w) {
		if p.counts[s] == 0 {
			fresh++
		}
		p.counts[s]++
	}
	return fresh
}

// Len returns the number of distinct rule paths.
func (p *PathSet) Len() int { return len(p.counts) }

// Paths returns the distinct paths, sorted.
func (p *PathSet) Paths() []string {
	out := make([]string, 0, len(p.counts))
	for s := range p.counts {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// Has reports whether path s was recorded.
func (p *PathSet) Has(s string) bool { return p.counts[s] > 0 }
