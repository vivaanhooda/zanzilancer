package generate

import (
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// FinalState applies the ops of u to its initial graph, in order, with tuple
// identity object#relation@subject: write keeps an existing tuple, touch
// replaces it in place, delete removes it. The generator never writes an
// existing tuple and never deletes a missing one, so no result depends on how
// an engine treats those cases.
func FinalState(u ir.Unit) []ir.Tuple {
	g := append([]ir.Tuple{}, u.Tuples...)
	for _, op := range u.Opseq {
		g = applyOp(g, op)
	}
	return g
}

func applyOp(g []ir.Tuple, op ir.Op) []ir.Tuple {
	for _, t := range op.Tuples {
		i := tupleIndex(g, t)
		switch {
		case op.Op == "delete" && i >= 0:
			g = append(append([]ir.Tuple{}, g[:i]...), g[i+1:]...)
		case op.Op == "write" && i < 0, op.Op == "touch" && i < 0:
			g = append(g[:len(g):len(g)], t)
		case op.Op == "touch":
			g = append([]ir.Tuple{}, g...)
			g[i] = t
		}
	}
	return g
}

func tupleIndex(g []ir.Tuple, t ir.Tuple) int {
	k := ir.TupleString(t)
	for i := range g {
		if ir.TupleString(g[i]) == k {
			return i
		}
	}
	return -1
}

// refVerdict returns the reference verdict of a check query.
func refVerdict(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.Verdict, error) {
	e, err := semantics.NewEvaluator(m, g, semantics.Options{NoWitness: true})
	if err != nil {
		return semantics.Deny, err
	}
	d, _, err := e.Evaluate(q)
	if err != nil {
		return semantics.Deny, err
	}
	v, ok := d.VerdictOf()
	if !ok {
		return semantics.Deny, fmt.Errorf("generate: check has no verdict: %+v", d.Error)
	}
	return v, nil
}

// sealUnit fills in every derived field of u (version, tier, stratification,
// shape vector, id) and verifies it.
func sealUnit(u ir.Unit) (ir.Unit, error) {
	u.UnitVersion = ir.UnitVersion
	if u.Tuples == nil {
		u.Tuples = []ir.Tuple{}
	}
	if u.Opseq == nil {
		u.Opseq = []ir.Op{}
	}
	if u.Queries == nil {
		u.Queries = []ir.Query{}
	}
	_, err := ir.Stratify(u.Module)
	u.AdmittedStratified = err == nil
	_, feats := ir.Typecheck(u.Module, ir.Extended)
	u.IRTier = ir.TierPortable
	u.Provenance.ExtendedFeatures = nil
	if len(feats) > 0 {
		u.IRTier = ir.TierExtended
		u.Provenance.ExtendedFeatures = feats
	}
	u.Provenance.DerivedFromBug = false
	u.Provenance.ShapeVector = ShapeVector(u)
	if vs := ir.TypecheckUnit(u); len(vs) > 0 {
		return u, fmt.Errorf("generate: unit is not Typecheck-clean: %v", vs[0])
	}
	u.UnitID, err = ir.UnitID(u)
	return u, err
}
