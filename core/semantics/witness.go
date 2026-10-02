package semantics

import (
	"encoding/json"
	"sort"
	"strconv"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Witness is a derivation graph in the read-API WitnessGraph shape
// (contracts/v3/readapi.openapi.yaml #/components/schemas/WitnessGraph).
//
// Node kinds:
//   - expr: a relation fact ⟦T#r⟧(o,s) (expr_op "relation"), an expression
//     node of a relation body (expr_op = the IR op), or a query root
//     (expr_op = the query kind);
//   - tuple: a leaf naming one tuple of G; its verdict is ν(t);
//   - failed: a leaf naming a failed subgoal (no matching tuple, nil, missing
//     arrow target).
//
// ALLOW/COND facts are justified by the round of the fixpoint in which they
// first reached their value, so their sub-derivation never cycles back to
// them: the non-DENY part of the graph is acyclic. A DENY fact is explained
// by its failed subgoals at the fixpoint. Least-fixpoint DENY inside a cycle
// shows up as a cycle of DENY nodes (an unfounded set). Nodes are shared by
// id, ids are content-derived, and nodes and edges are emitted sorted, so
// witnesses are deterministic.
//
// Expand queries and error decisions have no witness (zero value).
type Witness struct {
	Root  string        `json:"root"`
	Nodes []WitnessNode `json:"nodes"`
	Edges []WitnessEdge `json:"edges"`

	Batch []Witness `json:"-"`
}

// WitnessNode is one node of a Witness.
type WitnessNode struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Verdict string `json:"verdict"`
	ExprOp  string `json:"expr_op,omitempty"`
	Object  string `json:"object,omitempty"`
	Subject string `json:"subject,omitempty"`
}

// WitnessEdge is one edge of a Witness.
type WitnessEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
}

// Node kinds.
const (
	KindExpr   = "expr"
	KindTuple  = "tuple"
	KindFailed = "failed"
)

// IsZero reports whether w is the empty witness.
func (w Witness) IsZero() bool { return w.Root == "" && len(w.Nodes) == 0 && len(w.Batch) == 0 }

// Export returns the WitnessGraph JSON of w.
func (w Witness) Export() ([]byte, error) { return json.Marshal(w) }

type wbuilder struct {
	e     *Evaluator
	nodes map[string]WitnessNode
	edges map[WitnessEdge]bool
}

func newBuilder(e *Evaluator) *wbuilder {
	return &wbuilder{e: e, nodes: map[string]WitnessNode{}, edges: map[WitnessEdge]bool{}}
}

func (b *wbuilder) edge(from, to, label string) { b.edges[WitnessEdge{from, to, label}] = true }

func (b *wbuilder) finish(root string) Witness {
	w := Witness{Root: root, Nodes: make([]WitnessNode, 0, len(b.nodes)), Edges: make([]WitnessEdge, 0, len(b.edges))}
	for _, n := range b.nodes {
		w.Nodes = append(w.Nodes, n)
	}
	sort.Slice(w.Nodes, func(i, j int) bool { return w.Nodes[i].ID < w.Nodes[j].ID })
	for ed := range b.edges {
		w.Edges = append(w.Edges, ed)
	}
	sort.Slice(w.Edges, func(i, j int) bool {
		a, c := w.Edges[i], w.Edges[j]
		if a.From != c.From {
			return a.From < c.From
		}
		if a.To != c.To {
			return a.To < c.To
		}
		return a.Label < c.Label
	})
	return w
}

func objString(typ, id string) string { return typ + ":" + id }

// fact returns the node id of ⟦r⟧(id, st.s), building its derivation once.
func (b *wbuilder) fact(st *subjState, r int, id string) string {
	e := b.e
	ri := e.rels[r]
	obj := objString(ri.key.Type, id)
	nid := "rel:" + obj + "#" + ri.key.Relation + "@" + st.key
	if _, ok := b.nodes[nid]; ok {
		return nid
	}
	v := e.final(st, r, id)
	b.nodes[nid] = WitnessNode{ID: nid, Kind: KindExpr, ExprOp: "relation", Label: obj + "#" + ri.key.Relation,
		Verdict: v.String(), Object: obj, Subject: st.key}

	look := lookFn(func(r2 int, id2 string) Verdict { return e.final(st, r2, id2) })
	if o, ok := e.objIdx[ri.key.Type][id]; ok && v > Deny {
		k := st.rankA[r][o]
		if v == Cond {
			k = st.rankC[r][o]
		}
		si, prev := ri.stratum, k-1
		look = func(r2 int, id2 string) Verdict {
			if e.rels[r2].stratum != si {
				return e.final(st, r2, id2)
			}
			o2, ok := e.objIdx[e.rels[r2].key.Type][id2]
			if !ok {
				return Deny
			}
			return valueAt(st, r2, o2, prev)
		}
	}
	child := b.expr(st, r, id, &ri.def.Expr, nid+"/e", look)
	b.edge(nid, child, "body")
	return nid
}

func exprLabel(x *ir.Expr, rel string) string {
	switch x.Op {
	case ir.OpThis:
		return "this " + rel
	case ir.OpComputed:
		return "computed " + x.Relation
	case ir.OpArrow:
		return "arrow " + x.Tupleset + "->" + x.Relation
	}
	return string(x.Op)
}

func (b *wbuilder) tuple(t ir.Tuple) string {
	k := tupleSortKey(t)
	nid := "tuple:" + k
	label := ir.TupleString(t)
	if t.Condition != nil {
		label += " [condition " + t.Condition.Name + "]"
	}
	b.nodes[nid] = WitnessNode{ID: nid, Kind: KindTuple, Label: label, Verdict: nu(t).String(),
		Object: objString(t.Object.Type, t.Object.ID), Subject: ir.SubjectString(t.Subject)}
	return nid
}

// failedNode adds a failed leaf with id nid.
func (b *wbuilder) failedNode(nid, label, obj, subj string) string {
	b.nodes[nid] = WitnessNode{ID: nid, Kind: KindFailed, Label: label, Verdict: Deny.String(), Object: obj, Subject: subj}
	return nid
}

// failed adds the failed leaf of expression node parent.
func (b *wbuilder) failed(parent, label, obj, subj string) {
	b.edge(parent, b.failedNode(parent+"/failed", label, obj, subj), "failed")
}

// expr builds the node for expression x (part of relation r's body at object
// id) evaluated under look, and the children that justify its verdict:
//
//	union      ALLOW/COND: the args reaching the verdict; DENY: all args
//	intersect  ALLOW/COND: all args;                      DENY: the DENY args
//	exclude    base and subtract (whichever are relevant to the verdict)
//	this/arrow the contributing tuples (and their membership/target facts)
func (b *wbuilder) expr(st *subjState, r int, id string, x *ir.Expr, nid string, look lookFn) string {
	e := b.e
	ri := e.rels[r]
	obj := objString(ri.key.Type, id)
	v := e.eval(st, r, id, x, look)
	b.nodes[nid] = WitnessNode{ID: nid, Kind: KindExpr, ExprOp: string(x.Op), Label: exprLabel(x, ri.key.Relation),
		Verdict: v.String(), Object: obj, Subject: st.key}
	child := func(i int, y *ir.Expr, label string) {
		c := b.expr(st, r, id, y, nid+"."+strconv.Itoa(i), look)
		b.edge(nid, c, label)
	}
	switch x.Op {
	case ir.OpThis:
		for _, ti := range e.byKey[tkey{ri.key.Type, id, ri.key.Relation}] {
			t := e.tuples[ti]
			c := e.thisContrib(t, st.s, look)
			if (v > Deny && c != v) || (v == Deny && t.Subject.Relation == "") {
				continue
			}
			b.edge(nid, b.tuple(t), "tuple")
			if t.Subject.Relation != "" && !subjectsEqual(t.Subject, st.s) {
				m := e.relIdx[ir.RelKey{Type: t.Subject.Type, Relation: t.Subject.Relation}]
				b.edge(nid, b.fact(st, m, t.Subject.ID), "member")
			}
		}
		if v == Deny {
			b.failed(nid, "no tuple "+obj+"#"+ri.key.Relation+" matches "+st.key, obj, st.key)
		}
	case ir.OpComputed:
		b.edge(nid, b.fact(st, e.relIdx[ir.RelKey{Type: ri.key.Type, Relation: x.Relation}], id), "computed")
	case ir.OpArrow:
		tis := e.byKey[tkey{ri.key.Type, id, x.Tupleset}]
		if len(tis) == 0 {
			b.failed(nid, "no tupleset tuple "+obj+"#"+x.Tupleset, obj, st.key)
		}
		for _, ti := range tis {
			t := e.tuples[ti]
			c, hasTarget := e.arrowContrib(t, x.Relation, look)
			if v > Deny && c != v {
				continue
			}
			tn := b.tuple(t)
			b.edge(nid, tn, "tupleset")
			if !hasTarget {
				fid := nid + "/missing:" + objString(t.Subject.Type, t.Subject.ID)
				b.edge(nid, b.failedNode(fid, "type "+t.Subject.Type+" has no relation "+x.Relation+" (arrow_target_partial)",
					objString(t.Subject.Type, t.Subject.ID), st.key), "target")
				continue
			}
			m := e.relIdx[ir.RelKey{Type: t.Subject.Type, Relation: x.Relation}]
			b.edge(nid, b.fact(st, m, t.Subject.ID), "target")
		}
	case ir.OpUnion:
		for i := range x.Args {
			if v == Deny || e.eval(st, r, id, &x.Args[i], look) == v {
				child(i, &x.Args[i], "arg")
			}
		}
	case ir.OpIntersect:
		for i := range x.Args {
			if v > Deny || e.eval(st, r, id, &x.Args[i], look) == Deny {
				child(i, &x.Args[i], "arg")
			}
		}
	case ir.OpExclude:
		bv := e.eval(st, r, id, x.Base, look)
		if v > Deny || bv == Deny {
			child(0, x.Base, "base")
		}
		if v > Deny || bv > Deny {
			child(1, x.Subtract, "subtract")
		}
	case ir.OpNil:
		b.failed(nid, "nil", obj, st.key)
	}
	return nid
}
