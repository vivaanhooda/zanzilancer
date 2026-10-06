package bruteforce

import (
	"errors"
	"fmt"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

func m(types ...ir.TypeDef) ir.Module { return ir.Module{IRVersion: ir.IRVersion, Types: types} }

func viewerDoc() ir.TypeDef {
	return ir.TypeDef{Name: "doc", Relations: []ir.RelDef{{Name: "viewer", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpThis}}}}
}

func TestRefusesLargeInputs(t *testing.T) {
	many := []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}}}
	for i := range 4 {
		many = append(many, ir.TypeDef{Name: fmt.Sprintf("t%d", i), Relations: []ir.RelDef{}})
	}
	if _, err := New(m(many...), nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("5 types: %v", err)
	}
	rels := ir.TypeDef{Name: "doc"}
	for i := range 7 {
		rels.Relations = append(rels.Relations, ir.RelDef{Name: fmt.Sprintf("r%d", i), Allowed: []ir.SubjRef{}, Expr: ir.Expr{Op: ir.OpNil}})
	}
	if _, err := New(m(rels), nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("7 relations: %v", err)
	}
	var g []ir.Tuple
	for i := range 11 {
		g = append(g, ir.Tuple{Object: ir.ObjectRef{Type: "doc", ID: "d"}, Relation: "viewer", Subject: ir.Subject{Type: "user", ID: fmt.Sprint(i)}})
	}
	s, err := New(m(ir.TypeDef{Name: "user", Relations: []ir.RelDef{}}, viewerDoc()), g)
	if err != nil {
		t.Fatal(err)
	}
	q := ir.Query{Kind: "check", Subject: &ir.Subject{Type: "user", ID: "0"}, Relation: "viewer", Object: &ir.ObjectRef{Type: "doc", ID: "d"}}
	if _, err := s.Answer(q); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("12 objects: %v", err)
	}
	for _, k := range []string{"list_objects", "list_subjects", "batch_check"} {
		q2 := ir.Query{Kind: k, Subject: q.Subject, Relation: "viewer", ObjectType: "doc", Object: q.Object, SubjectType: "user", Items: []ir.Query{q}}
		if _, err := s.Answer(q2); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("%s on 12 objects: %v", k, err)
		}
	}
	if _, err := s.Answer(ir.Query{Kind: "nope"}); err == nil {
		t.Fatal("unknown kind accepted")
	}
	if _, err := s.Answer(ir.Query{Kind: "expand", Relation: "nope", Object: q.Object}); err == nil {
		t.Fatal("expand on unknown relation accepted")
	}
}

func TestStratificationAndBasics(t *testing.T) {
	user := ir.TypeDef{Name: "user", Relations: []ir.RelDef{}}
	b, s := ir.Expr{Op: ir.OpThis}, ir.Expr{Op: ir.OpComputed, Relation: "viewer"}
	self := ir.TypeDef{Name: "doc", Relations: []ir.RelDef{{Name: "viewer", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpExclude, Base: &b, Subtract: &s}}}}
	if _, err := New(m(user, self), nil); !errors.Is(err, ErrNotStratified) {
		t.Fatalf("self subtract: %v", err)
	}
	if PartialTargetVerdict() != "DENY" || verdictName(cond) != "COND" {
		t.Fatal("verdict names")
	}
	// Contextual tuples, per batch item.
	sv, err := New(m(user, viewerDoc()), nil)
	if err != nil {
		t.Fatal(err)
	}
	ct := []ir.Tuple{{Object: ir.ObjectRef{Type: "doc", ID: "d"}, Relation: "viewer", Subject: ir.Subject{Type: "user", ID: "a"}}}
	q := ir.Query{Kind: "check", Subject: &ir.Subject{Type: "user", ID: "a"}, Relation: "viewer", Object: &ir.ObjectRef{Type: "doc", ID: "d"}}
	qc := q
	qc.ContextualTuples = ct
	a, _ := sv.Answer(qc)
	plain, _ := sv.Answer(q)
	bat, _ := sv.Answer(ir.Query{Kind: "batch_check", Items: []ir.Query{qc, q}})
	if a.Verdict != "ALLOW" || plain.Verdict != "DENY" || bat.Batch[0].Verdict != "ALLOW" || bat.Batch[1].Verdict != "DENY" {
		t.Fatalf("contextual tuples: %v %v %v", a, plain, bat)
	}
	// Errors from inside goals propagate.
	c := &ctx{s: sv, subj: ir.Subject{Type: "user", ID: "a"}, d: 0}
	if _, err := c.goal("doc", "viewer", "d", nil); !errors.Is(err, ErrDepth) {
		t.Fatalf("depth: %v", err)
	}
	c.d = 5
	if _, err := c.goal("doc", "nope", "d", nil); err == nil {
		t.Fatal("unknown relation")
	}
	if _, err := c.expr(&ir.Expr{Op: "bogus"}, "doc", "viewer", "d", nil); err == nil {
		t.Fatal("unknown op")
	}
}

// TestErrorPropagation drives every composite op into a failing goal.
func TestErrorPropagation(t *testing.T) {
	user := ir.TypeDef{Name: "user", Relations: []ir.RelDef{}}
	bad := ir.Expr{Op: ir.OpComputed, Relation: "missing"}
	ok := ir.Expr{Op: ir.OpThis}
	exprs := []ir.Expr{
		{Op: ir.OpUnion, Args: []ir.Expr{bad, ok}},
		{Op: ir.OpIntersect, Args: []ir.Expr{bad, ok}},
		{Op: ir.OpExclude, Base: &bad, Subtract: &ok},
		{Op: ir.OpExclude, Base: &ok, Subtract: &bad},
	}
	g := []ir.Tuple{
		{Object: ir.ObjectRef{Type: "doc", ID: "d"}, Relation: "viewer", Subject: ir.Subject{Type: "user", ID: "a"}},
		{Object: ir.ObjectRef{Type: "doc", ID: "d"}, Relation: "viewer", Subject: ir.Subject{Type: "doc", ID: "e", Relation: "broken"}},
		{Object: ir.ObjectRef{Type: "doc", ID: "d"}, Relation: "parent", Subject: ir.Subject{Type: "doc", ID: "e"}},
		{Object: ir.ObjectRef{Type: "doc", ID: "d"}, Relation: "parent", Subject: ir.Subject{Type: "doc", ID: "e", Relation: "x"}},
	}
	for i, e := range exprs {
		doc := ir.TypeDef{Name: "doc", Relations: []ir.RelDef{{Name: "viewer", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: e}}}
		s, err := New(m(user, doc), g[:1])
		if err != nil {
			t.Fatal(err)
		}
		q := ir.Query{Kind: "check", Subject: &ir.Subject{Type: "user", ID: "a"}, Relation: "viewer", Object: &ir.ObjectRef{Type: "doc", ID: "d"}}
		if _, err := s.Answer(q); err == nil {
			t.Fatalf("expr %d: error swallowed", i)
		}
		for _, k := range []string{"list_objects", "list_subjects"} {
			if _, err := s.Answer(ir.Query{Kind: k, Subject: q.Subject, Relation: "viewer", ObjectType: "doc", Object: q.Object, SubjectType: "user"}); err == nil {
				t.Fatalf("expr %d %s: error swallowed", i, k)
			}
		}
		if _, err := s.Answer(ir.Query{Kind: "batch_check", Items: []ir.Query{q}}); err == nil {
			t.Fatalf("expr %d batch: error swallowed", i)
		}
	}
	// A userset tuple to a broken relation, and an arrow through a userset
	// tupleset tuple (ill-formed input that the reference would reject).
	doc := ir.TypeDef{Name: "doc", Relations: []ir.RelDef{
		{Name: "viewer", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpThis}},
		{Name: "parent", Allowed: []ir.SubjRef{{Type: "doc"}}, Expr: ir.Expr{Op: ir.OpThis}},
		{Name: "via", Allowed: []ir.SubjRef{}, Expr: ir.Expr{Op: ir.OpArrow, Tupleset: "parent", Relation: "broken"}},
		{Name: "via2", Allowed: []ir.SubjRef{}, Expr: ir.Expr{Op: ir.OpArrow, Tupleset: "parent", Relation: "viewer"}},
	}}
	s, _ := New(m(user, doc), g)
	q0 := ir.Query{Kind: "check", Subject: &ir.Subject{Type: "user", ID: "z"}, Relation: "viewer", Object: &ir.ObjectRef{Type: "doc", ID: "d"}}
	if _, err := s.Answer(q0); err == nil {
		t.Fatal("viewer: error swallowed")
	}
	// v3: a userset tupleset subject doc:e#x targets doc:e (relation dropped).
	gu := []ir.Tuple{g[3], {Object: ir.ObjectRef{Type: "doc", ID: "e"}, Relation: "viewer", Subject: ir.Subject{Type: "user", ID: "z"}}}
	su, _ := New(m(user, doc), gu)
	q2 := q0
	q2.Relation = "via2"
	if a, err := su.Answer(q2); err != nil || a.Verdict != "ALLOW" {
		t.Fatalf("userset tupleset: %v %v", a, err)
	}
	// A wildcard tupleset tuple is ill-formed in v3 and is an error here.
	gw := []ir.Tuple{{Object: ir.ObjectRef{Type: "doc", ID: "d"}, Relation: "parent", Subject: ir.Subject{Type: "doc", Wildcard: true}}}
	sw, _ := New(m(user, doc), gw)
	if _, err := sw.Answer(q2); err == nil {
		t.Fatal("wildcard tupleset tuple: error swallowed")
	}
	// via: target type lacks r' => partial DENY, no error.
	q := ir.Query{Kind: "check", Subject: &ir.Subject{Type: "user", ID: "z"}, Relation: "via", Object: &ir.ObjectRef{Type: "doc", ID: "d"}}
	s2, _ := New(m(user, doc), g[2:3])
	if a, err := s2.Answer(q); err != nil || a.Verdict != "DENY" {
		t.Fatalf("partial target: %v %v", a, err)
	}
}
