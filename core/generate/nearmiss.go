package generate

import (
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Near-miss kinds (unit.schema.json near_miss_kind).
const (
	kindStructural      = "structural"       // a removed edge (or direct leaf) loses the verdict
	kindSemantic        = "semantic"         // the edge stays, its target object now denies
	kindExclusionActive = "exclusion_active" // an added tuple activates a subtract
	kindBoundaryAdd     = "boundary_add"
	kindBoundaryRemove  = "boundary_remove"
)

// maxEdits bounds how many candidate edits are evaluated per near-miss.
const maxEdits = 16

// edit is one single-tuple change of an initial graph.
type edit struct {
	remove bool
	t      ir.Tuple
	index  int // of the removed tuple
}

func (e edit) apply(g []ir.Tuple) []ir.Tuple {
	if e.remove {
		return slices.Delete(slices.Clone(g), e.index, e.index+1)
	}
	return append(slices.Clone(g), e.t)
}

// nearMiss derives a near-miss unit from a sealed witness unit: the same
// module, ops and queries, with exactly one tuple of the initial graph added
// or removed. The declared verdict (witness_target) is the reference verdict
// of the edited unit; keep asks for an edit that keeps the base verdict. It
// returns false if no suitable edit was found.
func nearMiss(r *rand.Rand, base ir.Unit, p Policy, keep bool) (ir.Unit, bool, error) {
	q := base.Queries[0]
	baseVerdict := base.Provenance.WitnessTarget.Verdict
	for _, e := range shuffledEdits(r, base) {
		u := base
		u.Tuples = e.apply(base.Tuples)
		if len(u.Tuples) > p.Bounds.MaxTuples || !p.CyclicData && HasDataCycle(u.Module, everWritten(u)) {
			continue
		}
		v, err := refVerdict(u.Module, FinalState(u), q)
		if err != nil {
			return ir.Unit{}, false, err
		}
		if (v.String() == baseVerdict) != keep {
			continue
		}
		lowered := v.String() != baseVerdict && rankOf(v.String()) < rankOf(baseVerdict)
		u.Provenance.GeneratorRules = append(slices.DeleteFunc(slices.Clone(base.Provenance.GeneratorRules),
			func(s string) bool { return strings.HasPrefix(s, "witness:") }), "near_miss")
		u.Provenance.NearMissOf = base.UnitID
		u.Provenance.NearMissKind = e.kind(base, lowered)
		u.Provenance.WitnessTarget = &ir.WitnessTarget{QueryIndex: 0, Verdict: v.String()}
		u, err = sealUnit(u)
		return u, err == nil, err
	}
	return ir.Unit{}, false, nil
}

func rankOf(verdict string) semantics.Verdict {
	switch verdict {
	case "ALLOW":
		return semantics.Allow
	case "COND":
		return semantics.Cond
	}
	return semantics.Deny
}

// kind classifies an edit. An added tuple can lower a verdict only through a
// subtract, so that case is always exclusion_active.
func (e edit) kind(base ir.Unit, lowered bool) string {
	switch {
	case !e.remove && lowered:
		return kindExclusionActive
	case !e.remove:
		return kindBoundaryAdd
	case !lowered:
		return kindBoundaryRemove
	}
	isEdge := e.t.Subject.Relation != "" || isTupleset(base.Module, e.t)
	if !isEdge {
		for _, t := range base.Tuples {
			if t.Subject.Type == e.t.Object.Type && t.Subject.ID == e.t.Object.ID {
				return kindSemantic // an edge to the object remains, the object now denies
			}
		}
	}
	return kindStructural
}

func isTupleset(m ir.Module, t ir.Tuple) bool {
	for _, td := range m.Types {
		if td.Name != t.Object.Type {
			continue
		}
		for i := range td.Relations {
			found := false
			walkExpr(&td.Relations[i].Expr, func(e *ir.Expr) { found = found || e.Op == ir.OpArrow && e.Tupleset == t.Relation })
			if found {
				return true
			}
		}
	}
	return false
}

// shuffledEdits lists candidate edits in random order, at most maxEdits:
// removals of initial tuples, and additions of tuples that name the query
// subject, an existing userset or an existing object, on objects of the
// graph. Those are the witness leaves, its edges, and the exclusion branches
// next to them. Tuples the ops touch are left alone, so that every write still
// creates and every delete still removes a tuple.
func shuffledEdits(r *rand.Rand, base ir.Unit) []edit {
	q := base.Queries[0]
	busy := map[string]bool{}
	for _, op := range base.Opseq {
		for _, t := range op.Tuples {
			busy[ir.TupleString(t)] = true
		}
	}
	var removals, additions []edit
	for i, t := range base.Tuples {
		if t.Origin == originWitness && !busy[ir.TupleString(t)] {
			removals = append(removals, edit{remove: true, t: t, index: i})
		}
	}
	ix := ir.NewIndex(&base.Module)
	objects := []ir.ObjectRef{*q.Object}
	see := func(o ir.ObjectRef) {
		if !slices.Contains(objects, o) && len(objects) < 12 {
			objects = append(objects, o)
		}
	}
	for _, t := range base.Tuples {
		see(t.Object)
		if !t.Subject.Wildcard && t.Subject.Type != q.Subject.Type {
			see(ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID})
		}
	}
	for _, o := range objects {
		td := ix.Types[o.Type]
		for _, rd := range td.Relations {
			for _, a := range rd.Allowed {
				if a.Condition == condCtx {
					continue
				}
				var ids []string
				switch {
				case isWild(a):
					ids = []string{""}
				case a.Type == q.Subject.Type && a.Relation == "":
					ids = []string{q.Subject.ID}
				default:
					for _, o2 := range objects {
						if o2.Type == a.Type && o2 != o {
							ids = append(ids, o2.ID)
						}
					}
				}
				for _, id := range ids {
					t := makeTuple(o, rd.Name, a, id, originNearMiss)
					if !busy[ir.TupleString(t)] && tupleIndex(base.Tuples, t) < 0 {
						additions = append(additions, edit{t: t})
					}
				}
			}
		}
	}
	removals, additions = shuffled(r, removals), shuffled(r, additions)
	// Alternate, so that both directions get a chance within maxEdits.
	var out []edit
	first, second := removals, additions
	if chance(r, 0.5) {
		first, second = additions, removals
	}
	if neg := subtractRelations(base.Module); len(neg) > 0 && chance(r, 0.6) {
		// Exclusion branches first: without this they drown among the
		// additions that change nothing.
		onSubtract := func(e edit) bool {
			return neg[ir.RelKey{Type: e.t.Object.Type, Relation: e.t.Relation}]
		}
		second = removals
		first = slices.DeleteFunc(slices.Clone(additions), func(e edit) bool { return !onSubtract(e) })
		first = append(first, slices.DeleteFunc(slices.Clone(additions), onSubtract)...)
	}
	for i := 0; len(out) < maxEdits && (i < len(first) || i < len(second)); i++ {
		if i < len(first) {
			out = append(out, first[i])
		}
		if i < len(second) {
			out = append(out, second[i])
		}
	}
	return out
}

// subtractRelations returns the relations that some exclude's subtract depends
// on, directly or transitively.
func subtractRelations(m ir.Module) map[ir.RelKey]bool {
	edges := ir.DepEdges(m)
	out := map[ir.RelKey]bool{}
	for changed := true; changed; {
		changed = false
		for _, e := range edges {
			if (e.Negative || out[e.From]) && !out[e.To] {
				out[e.To] = true
				changed = true
			}
		}
	}
	return out
}
