package toy

import (
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// expand returns the one-level userset tree of a rewrite on n.
func (q *request) expand(n node, w *rewrite) ir.UsersetTree {
	obj := &ir.ObjectRef{Type: n.typ, ID: n.id}
	switch w.op {
	case ir.OpThis:
		set := map[ir.Subject]bool{}
		for _, t := range q.readTuples(q.m.rels[n.key()], n.id) {
			set[t.Subject] = true
		}
		subjects := make([]ir.Subject, 0, len(set))
		for s := range set {
			subjects = append(subjects, s)
		}
		sortSubjects(subjects)
		return ir.UsersetTree{Kind: "leaf_subjects", Object: obj, Relation: n.rel, Subjects: subjects}
	case ir.OpComputed:
		return ir.UsersetTree{Kind: "leaf_computed", Object: obj, Relation: w.rel}
	case ir.OpArrow:
		seen := map[node]bool{}
		var targets []node
		for _, tgt := range q.readTargets(n.typ, n.id, w) {
			if !seen[tgt.to] {
				seen[tgt.to] = true
				targets = append(targets, tgt.to)
			}
		}
		sort.Slice(targets, func(i, j int) bool {
			if targets[i].typ != targets[j].typ {
				return targets[i].typ < targets[j].typ
			}
			return targets[i].id < targets[j].id
		})
		tree := ir.UsersetTree{Kind: "leaf_tupleset", Object: obj, Relation: w.tupleset, Children: []ir.UsersetTree{}}
		for _, t := range targets {
			tree.Children = append(tree.Children, ir.UsersetTree{
				Kind: "leaf_computed", Object: &ir.ObjectRef{Type: t.typ, ID: t.id}, Relation: t.rel,
			})
		}
		return tree
	}
	kind := string(w.op)
	if w.op == ir.OpNil {
		kind = string(ir.OpUnion) // an empty union
	}
	tree := ir.UsersetTree{Kind: kind, Children: []ir.UsersetTree{}}
	for _, a := range w.args {
		tree.Children = append(tree.Children, q.expand(n, a))
	}
	return tree
}

// sortSubjects orders by (type, id, relation); a wildcard has an empty id.
func sortSubjects(ss []ir.Subject) {
	sort.Slice(ss, func(i, j int) bool {
		a, b := ss[i], ss[j]
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Relation < b.Relation
	})
}
