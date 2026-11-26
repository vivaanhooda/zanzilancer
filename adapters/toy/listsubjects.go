package toy

import (
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// forwardExpand walks from n towards subjects along positive operands. It
// returns the subjects of (typ, rel) it finds and whether it met typ:*. Every
// subject with a non-DENY verdict is among them or is covered by the wildcard.
func (q *request) forwardExpand(n node, typ, rel string) (map[ir.Subject]bool, bool) {
	found := map[ir.Subject]bool{}
	wildcard := false
	visited := map[node]bool{}
	var visit func(n node)
	var walk func(n node, r *relation, w *rewrite)
	visit = func(n node) {
		seen := n
		if q.fault.on(FaultLSVisitedKey) {
			seen.id = "" // each relation is expanded for one object only
		}
		if visited[seen] {
			return
		}
		visited[seen] = true
		r := q.m.rels[n.key()]
		walk(n, r, r.body)
	}
	walk = func(n node, r *relation, w *rewrite) {
		switch w.op {
		case ir.OpThis:
			for _, t := range q.readTuples(r, n.id) {
				switch s := t.Subject; {
				case s.Wildcard:
					wildcard = wildcard || s.Type == typ
				case s.Relation == "":
					if s.Type == typ && rel == "" {
						found[s] = true
					}
				default:
					if s.Type == typ && s.Relation == rel {
						found[s] = true
					}
					visit(usersetNode(s))
				}
			}
		case ir.OpComputed:
			visit(node{n.typ, n.id, w.rel})
		case ir.OpArrow:
			for _, tgt := range q.readTargets(n.typ, n.id, w) {
				visit(tgt.to)
			}
		case ir.OpUnion:
			for _, a := range w.args {
				walk(n, r, a)
			}
		case ir.OpIntersect, ir.OpExclude:
			walk(n, r, w.args[0])
		}
	}
	visit(n)
	// A wildcard covers plain subjects only, never usersets (rule 7).
	return found, wildcard && rel == ""
}

// checkSubject is a Check of s on n under q's view.
func (q *request) checkSubject(n node, s ir.Subject) (verdict, error) {
	sub := *q
	sub.subject = s
	return sub.decide(n)
}

// freshSubject is a subject of typ that occurs nowhere in the data: only a
// wildcard can give it a verdict.
func (q *request) freshSubject(typ string, known map[ir.Subject]bool) ir.Subject {
	s := ir.Subject{Type: typ, ID: "toy_fresh"}
	for known[s] {
		s.ID += "_"
	}
	return s
}

// listSubjects enumerates the subjects typ (or typ#rel) that have n. A
// contributing wildcard is an item of its own; concrete subjects it does not
// cover are reported as excluded.
func (q *request) listSubjects(n node, typ, rel string, limit int) (*enumeration, error) {
	found, wildcard := q.forwardExpand(n, typ, rel)
	en := &enumeration{limit: limit, pages: 1}
	starVerdict := deny
	if wildcard {
		// The wildcard may cover, or an exclusion may carve out, any
		// subject of the type.
		for _, s := range q.snap.subjectsOfType(typ) {
			if !s.Wildcard && s.Relation == "" {
				found[s] = true
			}
		}
		for _, t := range q.extra {
			if s := t.Subject; s.Type == typ && !s.Wildcard && s.Relation == "" {
				found[s] = true
			}
		}
		var err error
		if starVerdict, err = q.checkSubject(n, q.freshSubject(typ, found)); err != nil {
			return en, err
		}
	}
	subjects := make([]ir.Subject, 0, len(found))
	for s := range found {
		subjects = append(subjects, s)
	}
	sort.Slice(subjects, func(i, j int) bool { return subjects[i].ID < subjects[j].ID })

	if starVerdict != deny && en.add(ir.Subject{Type: typ, Wildcard: true}, starVerdict) {
		return en, nil
	}
	for _, s := range subjects {
		var v verdict
		if starVerdict != deny && q.fault.on(FaultLSExclusionLost) {
			// Subjects "covered" by the wildcard are not checked again.
			v = starVerdict
		} else {
			var err error
			if v, err = q.checkSubject(n, s); err != nil {
				return &enumeration{}, err
			}
		}
		if v != deny {
			en.add(s, v)
		} else if starVerdict != deny {
			en.excluded = append(en.excluded, s)
		}
	}
	return en, nil
}
