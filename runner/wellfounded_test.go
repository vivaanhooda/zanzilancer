package runner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/runner/store"
)

// capture is a family that keeps the Input it is given.
type capture struct {
	fake
	in *oracles.Input
}

func (c capture) Evaluate(in oracles.Input) (oracles.Result, error) {
	*c.in = in
	return oracles.Result{}, nil
}

// TestReferencePerUnit: a stratified unit gets only the plain reference, any
// other unit only the well-founded one.
func TestReferencePerUnit(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenStore(ctx, filepath.Join(t.TempDir(), "zl.db"))
	if err != nil {
		t.Fatal(err)
	}
	stratified := exampleUnit(t)
	if !stratified.AdmittedStratified {
		t.Fatal("the example unit must be stratified")
	}
	// viewer = [user] but not restricted, restricted = [document#viewer]
	this := ir.Expr{Op: ir.OpThis}
	cyclic := stratified
	cyclic.AdmittedStratified = false
	cyclic.Module = ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}},
		{Name: "document", Relations: []ir.RelDef{
			{Name: "viewer", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpExclude, Base: &this, Subtract: &ir.Expr{Op: ir.OpComputed, Relation: "restricted"}}},
			{Name: "restricted", Allowed: []ir.SubjRef{{Type: "document", Relation: "viewer"}}, Expr: this}}}}}
	cyclic.Tuples = []ir.Tuple{}
	cyclic = seal(t, cyclic)
	if _, err := ir.Stratify(cyclic.Module); err == nil {
		t.Fatal("the second unit must not be stratified")
	}
	for _, u := range []ir.Unit{stratified, cyclic} {
		var in oracles.Input
		c := &Campaign{fams: []oracles.Family{capture{in: &in}}, meas: map[[2]string]int{}}
		c.opts.Store = st
		if err := c.evaluate(ctx, &engine{}, Plan{Unit: u}, nil); err != nil {
			t.Fatal(err)
		}
		if (in.Ref != nil) != u.AdmittedStratified || (in.RefWF != nil) == u.AdmittedStratified {
			t.Errorf("stratified %v: Ref set %v, RefWF set %v", u.AdmittedStratified, in.Ref != nil, in.RefWF != nil)
		}
	}
}
