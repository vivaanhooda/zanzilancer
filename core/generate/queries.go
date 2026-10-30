package generate

import (
	"math/rand/v2"
	"slices"

	"github.com/VivaanHooda/zanzilancer/core/coverage"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

func checkQuery(s ir.Subject, rel string, o ir.ObjectRef) ir.Query {
	return ir.Query{Kind: "check", Subject: &s, Relation: rel, Object: &o}
}

// buildQueries returns the queries around a target check, which always is
// query 0: its cross-API neighbourhood (decoy subject, other relations and
// objects, enumeration, batch with a duplicate, expand), as far as the query
// classes allow.
func buildQueries(r *rand.Rand, m ir.Module, p Policy, row coverage.Row, target ir.Query, targets []string, g []ir.Tuple, decoys []ir.Subject) []ir.Query {
	want := [4]bool{coverage.QPoint: true}
	if c := row[coverage.FQueryClass]; c != coverage.Unset {
		want[c] = true
	}
	for c := range want {
		want[c] = want[c] || chance(r, p.ExtraQueryClassShare)
	}
	s, o := *target.Subject, *target.Object
	qs := []ir.Query{target, checkQuery(ir.Subject{Type: s.Type, ID: s.Type + "_other"}, target.Relation, o)}
	for _, d := range decoys {
		qs = append(qs, checkQuery(d, target.Relation, o))
	}
	for _, rel := range shuffled(r, targets)[:min(2, len(targets))] {
		if rel != target.Relation {
			qs = append(qs, checkQuery(s, rel, o))
		}
	}
	// Intermediate facts: the same subject on an object met along the way.
	var inner []ir.Tuple
	for _, t := range g {
		if t.Object != o {
			inner = append(inner, t)
		}
	}
	if len(inner) > 0 {
		t := pick(r, inner)
		qs = append(qs, checkQuery(s, t.Relation, t.Object))
	}
	checks := slices.Clone(qs)
	if want[coverage.QEnumerate] {
		qs = append(qs,
			ir.Query{Kind: "list_objects", Subject: &s, Relation: target.Relation, ObjectType: o.Type},
			ir.Query{Kind: "list_subjects", Object: &o, Relation: target.Relation, SubjectType: s.Type})
	}
	if want[coverage.QBatch] {
		items := append(slices.Clone(checks), target) // duplicate on purpose
		if n := p.Constraints.MaxBatchItems; n > 0 && len(items) > n {
			items = items[:n]
		}
		qs = append(qs, ir.Query{Kind: "batch_check", Items: items})
	}
	if want[coverage.QExpand] {
		qs = append(qs, ir.Query{Kind: "expand", Object: &o, Relation: target.Relation})
	}
	return qs
}
