package o3

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// Bounds on the derived unit, so that a large base unit does not multiply.
const (
	maxExtra   = 160 // extra queries in all
	maxFan     = 8   // point checks per enumeration
	maxExpands = 24  // expand queries per list_subjects
)

// Derive returns one co-located unit: the base unit plus the cross-API
// partners of each of its final queries. The base queries stay in front
// (QueryMap is the identity there), so the derived unit also re-issues each
// possibly poisoning query in the same cache lifetime. Families read the pairs
// from the pool, so one derivation serves all O3 invariants.
func (Family) Derive(u ir.Unit, p ir.Profile) ([]base.Derivation, error) {
	b := &builder{p: p, u: u, st: base.StateAt(u, len(u.Opseq)), seen: map[string]bool{}}
	for _, q := range u.Queries {
		b.seen[string(base.CanonJSON(q))] = true
	}
	for _, q := range u.Queries {
		b.partners(q)
	}
	b.contextPairs()
	if len(b.extra) == 0 {
		return nil, nil
	}
	d := base.CloneUnit(u)
	d.Queries = append(d.Queries, b.extra...)
	d, err := base.Seal(d, "o3:cross_api")
	if err != nil {
		return nil, err
	}
	if why := base.Accepts(p, u, d); why != "" {
		return nil, nil
	}
	m := make([]int, len(d.Queries))
	for i := range m {
		m[i] = -1
		if i < len(u.Queries) {
			m[i] = i
		}
	}
	return []base.Derivation{{ID: "O3.cross_api#0", Unit: d, QueryMap: m, Expect: base.ExpectEqual, CoLocate: true}}, nil
}

type builder struct {
	p     ir.Profile
	u     ir.Unit
	st    *base.State
	seen  map[string]bool
	extra []ir.Query
}

// feature needed to issue a query kind.
var kindFeature = map[string]string{"batch_check": "batch_check", "list_objects": "list_objects", "list_subjects": "list_subjects", "expand": "expand"}

func (b *builder) add(q ir.Query) {
	if f := kindFeature[q.Kind]; f != "" && !base.Supports(b.p, f) {
		return
	}
	k := string(base.CanonJSON(q))
	if b.seen[k] || len(b.extra) >= maxExtra {
		return
	}
	b.seen[k] = true
	b.extra = append(b.extra, q)
}

func common(q ir.Query) ir.Query {
	return ir.Query{Context: q.Context, ContextualTuples: q.ContextualTuples, Consistency: q.Consistency}
}

func (b *builder) partners(q ir.Query) {
	switch q.Kind {
	case "check":
		b.checkPartners(q)
	case "batch_check":
		for i := range q.Items {
			if it, amb := base.BatchItem(q, i); !amb {
				b.add(it)
			}
		}
	case "list_objects":
		b.transports(q)
		n := 0
		for _, id := range b.objectIDs(q.ObjectType, q.ContextualTuples) {
			if n++; n > maxFan {
				break
			}
			c := common(q)
			c.Kind, c.Subject, c.Relation, c.Object = "check", q.Subject, q.Relation, &ir.ObjectRef{Type: q.ObjectType, ID: id}
			b.add(c)
		}
	case "list_subjects":
		b.transports(q)
		n := 0
		for _, s := range base.Candidates(b.st, q) {
			if n++; n > maxFan {
				break
			}
			c := common(q)
			c.Kind, c.Subject, c.Relation, c.Object = "check", &s, q.Relation, q.Object
			b.add(c)
		}
		b.expands(q)
	}
}

func (b *builder) checkPartners(q ir.Query) {
	if q.Subject == nil || q.Object == nil {
		return
	}
	lo := common(q)
	lo.Kind, lo.Subject, lo.Relation, lo.ObjectType = "list_objects", q.Subject, q.Relation, q.Object.Type
	b.add(lo)
	if !q.Subject.Wildcard {
		ls := common(q)
		ls.Kind, ls.Object, ls.Relation, ls.SubjectType, ls.SubjectRelation = "list_subjects", q.Object, q.Relation, q.Subject.Type, q.Subject.Relation
		b.add(ls)
	}
	// A duplicate inside the batch exercises deduplication. Consistency is a
	// per-request setting, so it moves to the batch.
	it := q
	it.Consistency = nil
	b.add(ir.Query{Kind: "batch_check", Items: []ir.Query{it, it}, Consistency: q.Consistency})
}

// transports adds the streaming and paginated variants of an enumeration.
func (b *builder) transports(q ir.Query) {
	if q.Streaming == nil && base.Supports(b.p, "streaming_list") {
		s, yes := q, true
		s.Streaming = &yes
		b.add(s)
	}
	if q.PageSize == nil && base.Supports(b.p, "pagination") {
		s, one := q, 1
		s.PageSize = &one
		b.add(s)
	}
}

func (b *builder) objectIDs(typ string, ctx []ir.Tuple) []string {
	seen := map[string]bool{}
	var out []string
	for _, ts := range [][]ir.Tuple{b.st.Tuples, ctx} {
		for _, t := range ts {
			for _, r := range []ir.ObjectRef{t.Object, {Type: t.Subject.Type, ID: t.Subject.ID}} {
				if r.Type == typ && r.ID != "" && !seen[r.ID] {
					seen[r.ID] = true
					out = append(out, r.ID)
				}
			}
		}
	}
	return out
}

// expands adds the expand queries whose trees the closure of q's object and
// relation can need: every ground userset reachable from it.
func (b *builder) expands(q ir.Query) {
	if len(q.ContextualTuples) > 0 {
		return
	}
	m := b.st.Module
	start := nodeKey{*q.Object, q.Relation}
	seen, work := map[nodeKey]bool{start: true}, []nodeKey{start}
	push := func(k nodeKey) {
		if !seen[k] && base.RelDefOf(&m, k.obj.Type, k.rel) != nil {
			seen[k] = true
			work = append(work, k)
		}
	}
	for n := 0; n < len(work); n++ {
		if n >= maxExpands {
			return // the closure would be undecided anyway
		}
		k := work[n]
		r := base.RelDefOf(&m, k.obj.Type, k.rel)
		if r == nil {
			continue
		}
		base.WalkExpr(&r.Expr, func(e *ir.Expr) {
			switch e.Op {
			case ir.OpComputed:
				push(nodeKey{k.obj, e.Relation})
			case ir.OpThis, ir.OpArrow:
				rel := k.rel
				if e.Op == ir.OpArrow {
					rel = e.Tupleset
				}
				for _, t := range b.st.Tuples {
					if t.Object != k.obj || t.Relation != rel || t.Subject.Wildcard {
						continue
					}
					o := ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID}
					if e.Op == ir.OpArrow {
						push(nodeKey{o, e.Relation})
					} else if t.Subject.Relation != "" {
						push(nodeKey{o, t.Subject.Relation})
					}
				}
			}
		})
	}
	for _, k := range work {
		b.add(ir.Query{Kind: "expand", Object: &k.obj, Relation: k.rel, Consistency: q.Consistency})
	}
}

// contextPairs adds, for every two checks of one fact under different
// contexts, batches holding both in either order plus a duplicate: the shapes
// a batch path that drops or mixes up contexts gets wrong (the CVE reproductions).
func (b *builder) contextPairs() {
	for i, x := range b.u.Queries {
		for _, y := range b.u.Queries[i+1:] {
			if x.Kind != "check" || y.Kind != "check" || x.Subject == nil || y.Subject == nil || x.Object == nil || y.Object == nil ||
				*x.Subject != *y.Subject || *x.Object != *y.Object || x.Relation != y.Relation {
				continue
			}
			if base.ContextKey(x) == base.ContextKey(y) || string(base.CanonJSON(x.Consistency)) != string(base.CanonJSON(y.Consistency)) {
				continue
			}
			a, c := x, y
			a.Consistency, c.Consistency = nil, nil
			for _, items := range [][]ir.Query{{a, c, a}, {c, a, c}} {
				b.add(ir.Query{Kind: "batch_check", Items: items, Consistency: x.Consistency})
			}
		}
	}
}
