package o4

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// maxName keeps renamed identifiers inside the tightest engine limit
// (OpenFGA relation names: 50).
const maxName = 50

// alpha renames every type, relation and object id of the unit.
func (d *deriver) alpha() {
	for _, t := range d.u.Module.Types {
		if len(t.Name)+len(renamePrefix) > maxName {
			return
		}
		for _, r := range t.Relations {
			if len(r.Name)+len(renamePrefix) > maxName {
				return
			}
		}
	}
	x := base.CloneUnit(d.u)
	m := &x.Module
	for ti := range m.Types {
		t := &m.Types[ti]
		t.Name = rn(t.Name)
		for ri := range t.Relations {
			r := &t.Relations[ri]
			r.Name = rn(r.Name)
			for ai := range r.Allowed {
				r.Allowed[ai].Type = rn(r.Allowed[ai].Type)
				r.Allowed[ai].Relation = rn(r.Allowed[ai].Relation)
			}
			base.WalkExpr(&r.Expr, func(e *ir.Expr) {
				e.Relation, e.Tupleset = rn(e.Relation), rn(e.Tupleset)
			})
		}
	}
	x.Tuples = rnTuples(x.Tuples)
	for i := range x.Opseq {
		op := &x.Opseq[i]
		op.Tuples = rnTuples(op.Tuples)
		if op.Query != nil {
			q := rnQuery(*op.Query)
			op.Query = &q
		}
	}
	for i := range x.Queries {
		x.Queries[i] = rnQuery(x.Queries[i])
	}
	d.emit("alpha_rename", x, d.allQueries(), base.ExpectEqual)
}

// rn prefixes a name; the empty name (an absent field) stays empty.
func rn(s string) string {
	if s == "" {
		return ""
	}
	return renamePrefix + s
}

func rnSubject(s ir.Subject) ir.Subject {
	return ir.Subject{Type: rn(s.Type), ID: rn(s.ID), Relation: rn(s.Relation), Wildcard: s.Wildcard}
}

func rnTuples(ts []ir.Tuple) []ir.Tuple {
	if ts == nil {
		return nil
	}
	out := make([]ir.Tuple, len(ts))
	for i, t := range ts {
		t.Object = ir.ObjectRef{Type: rn(t.Object.Type), ID: rn(t.Object.ID)}
		t.Relation, t.Subject = rn(t.Relation), rnSubject(t.Subject)
		out[i] = t
	}
	return out
}

func rnQuery(q ir.Query) ir.Query {
	if q.Subject != nil {
		s := rnSubject(*q.Subject)
		q.Subject = &s
	}
	if q.Object != nil {
		q.Object = &ir.ObjectRef{Type: rn(q.Object.Type), ID: rn(q.Object.ID)}
	}
	q.Relation, q.ObjectType = rn(q.Relation), rn(q.ObjectType)
	q.SubjectType, q.SubjectRelation = rn(q.SubjectType), rn(q.SubjectRelation)
	q.ContextualTuples = rnTuples(q.ContextualTuples)
	if q.Items != nil {
		items := make([]ir.Query, len(q.Items))
		for i := range q.Items {
			items[i] = rnQuery(q.Items[i])
		}
		q.Items = items
	}
	return q
}
