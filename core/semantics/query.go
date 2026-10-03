package semantics

import (
	"fmt"
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Evaluate answers one query over module m and tuples g with a fresh
// Evaluator (witnesses on). See (*Evaluator).Evaluate.
func Evaluate(m ir.Module, g []ir.Tuple, q ir.Query) (Decision, Witness, error) {
	e, err := NewEvaluator(m, g, Options{})
	if err != nil {
		return Decision{}, Witness{}, err
	}
	return e.Evaluate(q)
}

// Evaluate answers q: check, batch_check, list_objects, list_subjects or
// expand. The error result is reserved for inputs the reference refuses as a
// whole: a non-stratified module (ErrNotStratified) or ill-formed contextual
// tuples (ErrIllFormed). Query-level problems (unknown kind, type or
// relation, or a missing field) are Decision data with class invalid_input.
//
// context and consistency are ignored (no conditions; the reference has one
// consistent state). contextual_tuples are added to G for this query only.
func (e *Evaluator) Evaluate(q ir.Query) (Decision, Witness, error) {
	if e.strErr != nil {
		return Decision{}, Witness{}, e.strErr
	}
	if len(q.ContextualTuples) > 0 {
		g := append(append([]ir.Tuple(nil), e.tuples...), q.ContextualTuples...)
		e2, err := NewEvaluator(e.mod, g, e.opts)
		if err != nil {
			return Decision{}, Witness{}, err
		}
		q.ContextualTuples = nil
		return e2.Evaluate(q)
	}
	switch q.Kind {
	case "check":
		d, w := e.check(q, "check")
		return d, w, nil
	case "batch_check":
		if len(q.Items) == 0 {
			return errorDecision("batch_check_item", ClassInvalidInput, "batch_check without items"), Witness{}, nil
		}
		out := newDecision("batch_check")
		var ws Witness
		for _, it := range q.Items {
			if len(it.ContextualTuples) > 0 {
				it.Kind = "check"
				d, w, err := e.Evaluate(it)
				if err != nil {
					return Decision{}, Witness{}, err
				}
				d.API = "batch_check_item"
				d.seal()
				out.Batch, ws.Batch = append(out.Batch, d), append(ws.Batch, w)
				continue
			}
			d, w := e.check(it, "batch_check_item")
			out.Batch, ws.Batch = append(out.Batch, d), append(ws.Batch, w)
		}
		return out, ws, nil
	case "list_objects":
		d, w := e.listObjects(q)
		return d, w, nil
	case "list_subjects":
		d, w := e.listSubjects(q)
		return d, w, nil
	case "expand":
		return e.expand(q), Witness{}, nil
	}
	return errorDecision("check", ClassInvalidInput, fmt.Sprintf("unknown query kind %q", q.Kind)), Witness{}, nil
}

// relOf resolves (type, relation) or returns an invalid_input reason.
func (e *Evaluator) relOf(typ, rel string) (int, string) {
	if e.ix.Types[typ] == nil {
		return 0, fmt.Sprintf("unknown type %q", typ)
	}
	r, ok := e.relIdx[ir.RelKey{Type: typ, Relation: rel}]
	if !ok {
		return 0, fmt.Sprintf("unknown relation %s#%s", typ, rel)
	}
	return r, ""
}

// subjectProblem validates a query subject.
func (e *Evaluator) subjectProblem(s *ir.Subject) string {
	if s == nil {
		return "missing subject"
	}
	if e.ix.Types[s.Type] == nil {
		return fmt.Sprintf("unknown subject type %q", s.Type)
	}
	if s.Wildcard {
		if s.ID != "" || s.Relation != "" {
			return "malformed wildcard subject"
		}
		return ""
	}
	if s.ID == "" {
		return "subject without id"
	}
	if s.Relation != "" && e.ix.Rels[ir.RelKey{Type: s.Type, Relation: s.Relation}] == nil {
		return fmt.Sprintf("unknown subject relation %s#%s", s.Type, s.Relation)
	}
	return ""
}

func (e *Evaluator) check(q ir.Query, api string) (Decision, Witness) {
	if p := e.subjectProblem(q.Subject); p != "" {
		return errorDecision(api, ClassInvalidInput, p), Witness{}
	}
	if q.Object == nil || q.Object.ID == "" {
		return errorDecision(api, ClassInvalidInput, "missing object"), Witness{}
	}
	r, p := e.relOf(q.Object.Type, q.Relation)
	if p != "" {
		return errorDecision(api, ClassInvalidInput, p), Witness{}
	}
	st := e.state(*q.Subject)
	v := e.final(st, r, q.Object.ID)
	d := newDecision(api)
	d.Verdict = verdictPtr(v)
	d.seal()
	if e.opts.NoWitness {
		return d, Witness{}
	}
	b := newBuilder(e)
	return d, b.finish(b.fact(st, r, q.Object.ID))
}

// enumResult assembles decision.enum. items must already be sorted by
// (type, id, relation). A limit smaller than the truth truncates the sorted
// items and reports partiality "limited" (items ⊆ truth); otherwise the
// result is "complete" (items = truth).
func enumResult(q ir.Query, items []ir.Subject, vs []Verdict) *Enum {
	en := &Enum{Items: items, Partiality: PartialityComplete, Pages: 1}
	if q.Limit != nil && *q.Limit >= 1 && len(items) > *q.Limit {
		en.Items, vs = items[:*q.Limit], vs[:*q.Limit]
		en.Partiality = PartialityLimited
	}
	if en.Items == nil {
		en.Items = []ir.Subject{}
	}
	for _, v := range vs {
		if v == Cond {
			en.ItemVerdicts = make([]string, len(vs))
			for i, v2 := range vs {
				en.ItemVerdicts[i] = v2.String()
			}
			break
		}
	}
	if q.PageSize != nil && *q.PageSize >= 1 && len(en.Items) > 0 {
		en.Pages = (len(en.Items) + *q.PageSize - 1) / *q.PageSize
	}
	return en
}

func subjectLess(a, b ir.Subject) bool {
	if a.Type != b.Type {
		return a.Type < b.Type
	}
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	return a.Relation < b.Relation
}

// listObjects: ListObjects(s, r, T) = { o ∈ Obj(T) | ⟦r⟧(o,s) ≠ DENY }, with
// Obj(T) = the ids of type T occurring anywhere in G (an object outside G has
// no tuples, so it is DENY for every relation).
func (e *Evaluator) listObjects(q ir.Query) (Decision, Witness) {
	const api = "list_objects"
	if p := e.subjectProblem(q.Subject); p != "" {
		return errorDecision(api, ClassInvalidInput, p), Witness{}
	}
	r, p := e.relOf(q.ObjectType, q.Relation)
	if p != "" {
		return errorDecision(api, ClassInvalidInput, p), Witness{}
	}
	st := e.state(*q.Subject)
	var b *wbuilder
	root := "query:list_objects"
	if !e.opts.NoWitness {
		b = newBuilder(e)
	}
	var items []ir.Subject
	var vs []Verdict
	join := Deny
	for _, id := range e.objIDs[q.ObjectType] {
		v := e.final(st, r, id)
		if b != nil {
			label := "non_item"
			if v > Deny {
				label = "item"
			}
			b.edge(root, b.fact(st, r, id), label)
		}
		if v > Deny {
			items = append(items, ir.Subject{Type: q.ObjectType, ID: id})
			vs = append(vs, v)
			join = Join(join, v)
		}
	}
	d := newDecision(api)
	d.Enum = enumResult(q, items, vs)
	d.seal()
	if b == nil {
		return d, Witness{}
	}
	b.nodes[root] = WitnessNode{ID: root, Kind: KindExpr, ExprOp: api, Verdict: join.String(),
		Label:   fmt.Sprintf("list_objects(%s, %s, %s)", ir.SubjectString(*q.Subject), q.Relation, q.ObjectType),
		Subject: ir.SubjectString(*q.Subject)}
	if len(e.objIDs[q.ObjectType]) == 0 {
		b.failed(root, "no object of type "+q.ObjectType+" in G", "", ir.SubjectString(*q.Subject))
	}
	return d, b.finish(root)
}

// FreshID returns the id used for the per-type fresh subject: "zl_fresh",
// extended with "_" until it occurs nowhere in G as an id of type typ.
func (e *Evaluator) FreshID(typ string) string {
	id := "zl_fresh"
	for {
		if _, used := e.objIdx[typ][id]; !used {
			return id
		}
		id += "_"
	}
}

// listSubjects: candidates are the subjects of type T occurring in G as tuple
// subjects (with relation = subject_relation, so plain subjects when it is
// empty; wildcard subjects excluded), plus, when subject_relation is empty,
// one fresh concrete subject of type T. A candidate c is an item iff
// ⟦r⟧(o,c) ≠ DENY. A non-DENY fresh subject can only be due to a wildcard and
// is reported as the distinct item {type:T, wildcard:true}. Concrete
// candidates that are allowed (also those allowed only through the wildcard)
// are listed as well, and the DENY ones are reported in enum.excluded for the
// wildcard item (v3).
func (e *Evaluator) listSubjects(q ir.Query) (Decision, Witness) {
	const api = "list_subjects"
	if q.Object == nil || q.Object.ID == "" {
		return errorDecision(api, ClassInvalidInput, "missing object"), Witness{}
	}
	r, p := e.relOf(q.Object.Type, q.Relation)
	if p != "" {
		return errorDecision(api, ClassInvalidInput, p), Witness{}
	}
	if e.ix.Types[q.SubjectType] == nil {
		return errorDecision(api, ClassInvalidInput, fmt.Sprintf("unknown subject type %q", q.SubjectType)), Witness{}
	}
	if q.SubjectRelation != "" && e.ix.Rels[ir.RelKey{Type: q.SubjectType, Relation: q.SubjectRelation}] == nil {
		return errorDecision(api, ClassInvalidInput, "unknown subject relation"), Witness{}
	}
	seen := map[string]bool{}
	var cands []ir.Subject
	for _, t := range e.tuples {
		s := t.Subject
		if s.Type != q.SubjectType || s.Wildcard || s.Relation != q.SubjectRelation {
			continue
		}
		if k := ir.SubjectString(s); !seen[k] {
			seen[k] = true
			cands = append(cands, s)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return subjectLess(cands[i], cands[j]) })

	var b *wbuilder
	root := "query:list_subjects"
	if !e.opts.NoWitness {
		b = newBuilder(e)
	}
	var items, denied []ir.Subject
	var vs []Verdict
	join := Deny
	if q.SubjectRelation == "" {
		fresh := ir.Subject{Type: q.SubjectType, ID: e.FreshID(q.SubjectType)}
		st := e.state(fresh)
		v := e.final(st, r, q.Object.ID)
		if b != nil {
			b.edge(root, b.fact(st, r, q.Object.ID), "wildcard_probe")
		}
		if v > Deny {
			items = append(items, ir.Subject{Type: q.SubjectType, Wildcard: true})
			vs = append(vs, v)
			join = Join(join, v)
		}
	}
	for _, c := range cands {
		st := e.state(c)
		v := e.final(st, r, q.Object.ID)
		if b != nil {
			label := "non_item"
			if v > Deny {
				label = "item"
			}
			b.edge(root, b.fact(st, r, q.Object.ID), label)
		}
		if v > Deny {
			items = append(items, c)
			vs = append(vs, v)
			join = Join(join, v)
		} else {
			denied = append(denied, c)
		}
	}
	d := newDecision(api)
	d.Enum = enumResult(q, items, vs)
	// enum.excluded (v3): the wildcard item, when present, is items[0] (its
	// empty id sorts first). The concrete candidates of the type whose verdict
	// is DENY are excluded from it. Omitted when nothing is excluded, or when
	// a limit cut the wildcard item away.
	if len(d.Enum.Items) > 0 && d.Enum.Items[0].Wildcard && len(denied) > 0 {
		d.Enum.Excluded = []EnumExcluded{{WildcardIndex: 0, Subjects: denied}}
	}
	d.seal()
	if b == nil {
		return d, Witness{}
	}
	obj := objString(q.Object.Type, q.Object.ID)
	b.nodes[root] = WitnessNode{ID: root, Kind: KindExpr, ExprOp: api, Verdict: join.String(), Object: obj,
		Label: fmt.Sprintf("list_subjects(%s#%s, %s%s)", obj, q.Relation, q.SubjectType, hashRel(q.SubjectRelation))}
	if len(cands) == 0 && q.SubjectRelation != "" {
		b.failed(root, "no candidate subject "+q.SubjectType+"#"+q.SubjectRelation+" in G", obj, "")
	}
	return d, b.finish(root)
}

func hashRel(r string) string {
	if r == "" {
		return ""
	}
	return "#" + r
}

// expand returns the one-level userset tree of r's rewrite at o:
//
//	this             leaf_subjects {object, relation, subjects of the stored tuples o#r, sorted, deduplicated}
//	computed(r')     leaf_computed {object o, relation r'}
//	arrow(ts, r')    leaf_tupleset {object o, relation ts, children: leaf_computed {o', r'} per
//	                 tupleset target o' = T:id (a userset subject's relation is dropped) whose
//	                 type has r' (targets without r' contribute DENY and are omitted)}
//	union/intersect  union/intersect {children}
//	exclude          exclude {children: [base, subtract]}
//	nil              union {children: []}
func (e *Evaluator) expand(q ir.Query) Decision {
	const api = "expand"
	if q.Object == nil || q.Object.ID == "" {
		return errorDecision(api, ClassInvalidInput, "missing object")
	}
	r, p := e.relOf(q.Object.Type, q.Relation)
	if p != "" {
		return errorDecision(api, ClassInvalidInput, p)
	}
	t := e.expandExpr(r, q.Object.ID, &e.rels[r].def.Expr)
	d := newDecision(api)
	d.ExpandTree = &t
	d.seal()
	return d
}

func (e *Evaluator) expandExpr(r int, id string, x *ir.Expr) UsersetTree {
	key := e.rels[r].key
	obj := &ir.ObjectRef{Type: key.Type, ID: id}
	switch x.Op {
	case ir.OpThis:
		seen := map[string]bool{}
		subs := []ir.Subject{}
		for _, ti := range e.byKey[tkey{key.Type, id, key.Relation}] {
			s := e.tuples[ti].Subject
			if k := ir.SubjectString(s); !seen[k] {
				seen[k] = true
				subs = append(subs, s)
			}
		}
		sort.Slice(subs, func(i, j int) bool { return subjectLess(subs[i], subs[j]) })
		return UsersetTree{Kind: "leaf_subjects", Object: obj, Relation: key.Relation, Subjects: subs}
	case ir.OpComputed:
		return UsersetTree{Kind: "leaf_computed", Object: obj, Relation: x.Relation}
	case ir.OpArrow:
		seen := map[string]bool{}
		kids := []UsersetTree{}
		for _, ti := range e.byKey[tkey{key.Type, id, x.Tupleset}] {
			s := e.tuples[ti].Subject
			if _, ok := e.relIdx[ir.RelKey{Type: s.Type, Relation: x.Relation}]; !ok {
				continue
			}
			// A userset subject T:id#rel targets T:id (relation dropped, v3).
			if k := s.Type + ":" + s.ID; !seen[k] {
				seen[k] = true
				kids = append(kids, UsersetTree{Kind: "leaf_computed", Object: &ir.ObjectRef{Type: s.Type, ID: s.ID}, Relation: x.Relation})
			}
		}
		sort.Slice(kids, func(i, j int) bool {
			if kids[i].Object.Type != kids[j].Object.Type {
				return kids[i].Object.Type < kids[j].Object.Type
			}
			return kids[i].Object.ID < kids[j].Object.ID
		})
		return UsersetTree{Kind: "leaf_tupleset", Object: obj, Relation: x.Tupleset, Children: kids}
	case ir.OpUnion, ir.OpIntersect:
		kids := make([]UsersetTree, len(x.Args))
		for i := range x.Args {
			kids[i] = e.expandExpr(r, id, &x.Args[i])
		}
		return UsersetTree{Kind: string(x.Op), Children: kids}
	case ir.OpExclude:
		return UsersetTree{Kind: "exclude", Children: []UsersetTree{e.expandExpr(r, id, x.Base), e.expandExpr(r, id, x.Subtract)}}
	}
	return UsersetTree{Kind: "union", Children: []UsersetTree{}}
}
