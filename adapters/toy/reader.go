package toy

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// request is the read view and context of one query (or one batch item). It
// merges the snapshot with the contextual tuples and applies the model's type
// restrictions, so tuples left over from an older model are ignored.
type request struct {
	eng      *engine
	m        *model
	snap     snapshot
	fault    faultSet
	ctx      ir.Context
	extra    []ir.Tuple // contextual tuples
	subject  ir.Subject // checks only
	bulk     bool       // batch and enumeration requests hash their context differently
	ctxKey   *string    // memoised parts of the decision-cache key
	extraKey *string
}

// conditionName returns the tuple's condition, "" if unconditioned.
func conditionName(t ir.Tuple) string {
	if t.Condition == nil {
		return ""
	}
	return t.Condition.Name
}

// nu is ν(t): what the tuple contributes under its condition (rule 9).
func (q *request) nu(t ir.Tuple) (verdict, error) {
	if t.Condition == nil {
		return allow, nil
	}
	def := q.m.conds[t.Condition.Name]
	if def == nil {
		// A tuple of an older model; the type restrictions drop it anyway.
		return deny, nil
	}
	v, err := evalCondition(def, t.Condition.Context, q.ctx)
	if err != nil {
		return deny, &engineError{codeCondEval, err.Error()}
	}
	return v, nil
}

// must is nu for callers that run after resolve, which has already evaluated
// every tuple that matters and reported its error.
func (q *request) must(t ir.Tuple) verdict {
	v, err := q.nu(t)
	if err != nil {
		return deny
	}
	return v
}

// admitted filters ts by the relation's type restrictions.
func (q *request) admitted(r *relation, ts []ir.Tuple) []ir.Tuple {
	out := ts[:0:0]
	for _, t := range ts {
		if r.admits(t.Subject, conditionName(t)) {
			out = append(out, t)
		}
	}
	return out
}

// onObject returns the contextual tuples on (n.typ:n.id)#rel.
func (q *request) onObject(typ, id, rel string) []ir.Tuple {
	var out []ir.Tuple
	for _, t := range q.extra {
		if t.Object.Type == typ && t.Object.ID == id && t.Relation == rel {
			out = append(out, t)
		}
	}
	return out
}

// tupleRelation is the relation whose tuples n's `this` reads: a hidden
// pipeline stage reads its parent relation's tuples.
func tupleRelation(r *relation) string {
	if !r.hidden {
		return r.key.rel
	}
	for i := range r.key.rel {
		if r.key.rel[i] == '!' {
			return r.key.rel[:i]
		}
	}
	return r.key.rel
}

// readTuples returns every admitted tuple of r on object id, stored first.
func (q *request) readTuples(r *relation, id string) []ir.Tuple {
	rel := tupleRelation(r)
	ts := append(q.snap.tuplesOf(r.key.typ, id, rel), q.onObject(r.key.typ, id, rel)...)
	return q.admitted(r, ts)
}

// readExact returns the tuples whose subject is exactly the query subject.
func (q *request) readExact(r *relation, id string) []ir.Tuple {
	rel := tupleRelation(r)
	ts := q.snap.tuplesFor(r.key.typ, id, rel, q.subject)
	for _, t := range q.onObject(r.key.typ, id, rel) {
		if t.Subject == q.subject {
			ts = append(ts, t)
		}
	}
	return q.admitted(r, ts)
}

// readWildcard returns the typ:* tuples that match the query subject: any
// concrete, non-userset subject of the type (rule 7).
func (q *request) readWildcard(r *relation, id string) []ir.Tuple {
	if q.subject.Wildcard || !r.admitsWildcard(q.subject.Type) {
		return nil
	}
	if q.subject.Relation != "" && !q.fault.on(FaultWildcardUsersetQuery) {
		return nil
	}
	rel := tupleRelation(r)
	star := ir.Subject{Type: q.subject.Type, Wildcard: true}
	stored := q.snap.tuplesFor(r.key.typ, id, rel, star)
	var contextual []ir.Tuple
	for _, t := range q.onObject(r.key.typ, id, rel) {
		// The contextual reader must apply the same subject filter as the
		// stored one; callers do not look at the subject again.
		if t.Subject == star || q.fault.on(FaultCtxTupleRestriction) {
			contextual = append(contextual, t)
		}
	}
	if q.fault.on(FaultUncondWildcard) {
		// Only the subject is compared with the type restrictions, not
		// the condition.
		return append(stored, contextual...)
	}
	return q.admitted(r, append(stored, contextual...))
}

// readUsersets returns the tuples with a userset subject.
func (q *request) readUsersets(r *relation, id string) []ir.Tuple {
	var out []ir.Tuple
	for _, t := range q.readTuples(r, id) {
		if t.Subject.Relation != "" {
			out = append(out, t)
		}
	}
	return out
}

// readTargets returns the tupleset tuples of an arrow whose target type has
// the relation, together with the target node. A userset subject's relation
// is dropped; a target without the relation contributes DENY (rule 8).
func (q *request) readTargets(typ, id string, w *rewrite) []arrowTarget {
	ts := q.m.rels[relKey{typ, w.tupleset}]
	var out []arrowTarget
	for _, t := range q.readTuples(ts, id) {
		if t.Subject.Wildcard || q.m.rels[relKey{t.Subject.Type, w.rel}] == nil {
			continue
		}
		out = append(out, arrowTarget{t, node{t.Subject.Type, t.Subject.ID, w.rel}})
	}
	return out
}

type arrowTarget struct {
	tuple ir.Tuple
	to    node
}

// usersetNode is the subproblem of a userset subject T:id#rel.
func usersetNode(s ir.Subject) node { return node{s.Type, s.ID, s.Relation} }

// direct is the part of `this` that needs no recursion: exact and wildcard
// matches.
func (q *request) direct(r *relation, id string) verdict {
	v := deny
	for _, t := range q.readExact(r, id) {
		v = max(v, q.must(t))
	}
	for _, t := range q.readWildcard(r, id) {
		v = max(v, q.must(t))
	}
	return v
}

// The reverse reads below feed ListObjects. They return admitted tuples only.

func (q *request) admittedAnywhere(ts []ir.Tuple) []ir.Tuple {
	var out []ir.Tuple
	for _, t := range ts {
		if r := q.m.rels[relKey{t.Object.Type, t.Relation}]; r != nil && r.admits(t.Subject, conditionName(t)) {
			out = append(out, t)
		}
	}
	return out
}

func (q *request) reverseExact(s ir.Subject) []ir.Tuple {
	ts := q.snap.bySubject(s)
	for _, t := range q.extra {
		if t.Subject == s {
			ts = append(ts, t)
		}
	}
	return q.admittedAnywhere(ts)
}

func (q *request) reverseTarget(o ir.ObjectRef) []ir.Tuple {
	ts := q.snap.byTarget(o)
	for _, t := range q.extra {
		if !t.Subject.Wildcard && t.Subject.Type == o.Type && t.Subject.ID == o.ID {
			ts = append(ts, t)
		}
	}
	return q.admittedAnywhere(ts)
}
