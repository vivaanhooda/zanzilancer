package toy

import (
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// candidate is an object found by reverse expansion. A proven candidate was
// reached by a purely positive, unconditioned path and needs no Check.
type candidate struct {
	id     string
	proven bool
}

// reverseExpand walks from the subject towards objects and returns every
// object of the type that could have the relation, sorted by id. It finds a
// superset of the answer.
func (q *request) reverseExpand(target relKey) []candidate {
	type state struct{ seen, proven bool }
	states := map[node]state{}
	var queue []node
	reach := func(n node, proven bool) {
		st := states[n]
		if st.seen && (st.proven || !proven) {
			return // nothing new
		}
		states[n] = state{true, proven}
		queue = append(queue, n)
	}
	// hop reaches ep.target on object id, coming over tuple t (nil = none).
	hop := func(ep entrypoint, id string, t *ir.Tuple, proven bool) {
		proven = proven && !ep.verify
		if t != nil {
			v, err := q.nu(*t)
			if err == nil && v == deny {
				return
			}
			proven = proven && err == nil && v == allow
		}
		reach(node{ep.target.typ, id, ep.target.rel}, proven)
	}
	direct := func(ts []ir.Tuple, proven bool) {
		for _, t := range ts {
			for _, ep := range q.m.thisEP[relKey{t.Object.Type, t.Relation}] {
				hop(ep, t.Object.ID, &t, proven)
			}
		}
	}

	direct(q.reverseExact(q.subject), true)
	if !q.subject.Wildcard && q.subject.Relation == "" {
		direct(q.reverseExact(ir.Subject{Type: q.subject.Type, Wildcard: true}), true)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		proven := states[n].proven
		// Tuples whose subject is the userset n.
		direct(q.reverseExact(ir.Subject{Type: n.typ, ID: n.id, Relation: n.rel}), proven)
		followed := map[relKey]bool{}
		for _, ep := range q.m.computedEP[n.key()] {
			followed[ep.target] = true
			hop(ep, n.id, nil, proven)
		}
		arrows := q.m.arrowEP[n.rel]
		if len(arrows) == 0 {
			continue
		}
		tuples := q.reverseTarget(ir.ObjectRef{Type: n.typ, ID: n.id})
		for _, ep := range arrows {
			if q.fault.on(FaultLOFirstEntrypoint) && followed[ep.target] {
				// One entry point per target relation is kept; another
				// branch of the same union that reaches it is dropped.
				continue
			}
			for _, t := range tuples {
				if t.Object.Type == ep.target.typ && t.Relation == ep.tupleset {
					followed[ep.target] = true
					hop(ep, t.Object.ID, &t, proven)
				}
			}
		}
	}

	var out []candidate
	for n, st := range states {
		if n.key() == target {
			out = append(out, candidate{n.id, st.proven})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// verify settles a candidate by a Check.
func (q *request) verify(c candidate, target relKey) (verdict, error) {
	if c.proven {
		return allow, nil
	}
	return q.decide(node{target.typ, c.id, target.rel})
}

// verifyStaged is verify for the streaming pipeline: a root-level exclusion
// runs as two stages whose results are combined per item.
func (q *request) verifyStaged(c candidate, target relKey) (verdict, error) {
	if c.proven || q.m.rels[target].body.op != ir.OpExclude {
		return q.verify(c, target)
	}
	base, err := q.decide(node{target.typ, c.id, baseStage(target.rel)})
	if err != nil {
		return q.verify(c, target) // fails too, with the error a plain Check gives
	}
	sub, err := q.decide(node{target.typ, c.id, subtractStage(target.rel)})
	if err != nil {
		if !q.fault.on(FaultLOStreamFailOpen) {
			return q.verify(c, target)
		}
		// The subtract stage failed after the base value was forwarded:
		// fail open.
		sub = deny
	}
	return min(base, sub.not()), nil
}

// enumeration accumulates verified items up to a limit. One item beyond the
// limit is looked for, so that "limited" means there really is more.
type enumeration struct {
	items    []ir.Subject
	verdicts []string
	excluded []ir.Subject // list_subjects: subjects the wildcard item does not cover
	limit    int          // 0 = none
	limited  bool
	pages    int
}

// add appends an item and reports whether the enumeration is over.
func (en *enumeration) add(s ir.Subject, v verdict) bool {
	if en.limit > 0 && len(en.items) == en.limit {
		en.limited = true
		return true
	}
	en.items = append(en.items, s)
	en.verdicts = append(en.verdicts, v.String())
	return false
}

// listObjects enumerates the objects of target.typ that have target.rel.
// Candidates are verified in id order on both paths, so a limit selects the
// same items whatever the page size.
func (q *request) listObjects(target relKey, limit, pageSize int, streaming bool) (*enumeration, error) {
	cands := q.reverseExpand(target)
	if q.fault.on(FaultLOIntersection) && q.m.rels[target].body.op == ir.OpIntersect {
		// The entry point's "needs a Check" mark is lost for intersections.
		for i := range cands {
			cands[i].proven = true
		}
	}
	en := &enumeration{limit: limit}
	if streaming {
		en.pages = 1
		for _, c := range cands {
			v, err := q.verifyStaged(c, target)
			if err != nil {
				return en, err
			}
			if v != deny && en.add(ir.Subject{Type: target.typ, ID: c.id}, v) {
				break
			}
		}
		return en, nil
	}
	for cursor := 0; ; {
		en.pages++
		found, next := 0, cursor
		for next < len(cands) && found < pageSize {
			c := cands[next]
			next++
			v, err := q.verify(c, target)
			if err != nil {
				return &enumeration{}, err
			}
			if v == deny {
				continue
			}
			found++
			if en.add(ir.Subject{Type: target.typ, ID: c.id}, v) {
				return en, nil
			}
		}
		if next >= len(cands) {
			return en, nil
		}
		cursor = next
		if q.fault.on(FaultLOPageBoundary) {
			// The continuation token names the first unread candidate,
			// and the next page starts after it.
			cursor++
		}
	}
}
