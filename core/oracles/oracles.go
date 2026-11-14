// Package oracles is the oracle engine: six families of invariants over the
// observations of a unit (docs/design/interfaces.md §3, D18).
//
//	O1 reference differential     O4 metamorphic relations
//	O2 configuration differential O5 state and revision
//	O3 API redundancy             O6 robustness (reported, never claimed)
//
// The types are aliases of internal/base, where they live because Registry
// imports the family packages. Every family trusts a profile that passed
// ValidateProfile.
package oracles

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/oracles/o1"
	"github.com/VivaanHooda/zanzilancer/core/oracles/o2"
	"github.com/VivaanHooda/zanzilancer/core/oracles/o3"
	"github.com/VivaanHooda/zanzilancer/core/oracles/o4"
	"github.com/VivaanHooda/zanzilancer/core/oracles/o5"
	"github.com/VivaanHooda/zanzilancer/core/oracles/o6"
)

// The interface types (interfaces.md §3).
type (
	Expect      = base.Expect
	Derivation  = base.Derivation
	Context     = base.Context
	Input       = base.Input
	Reference   = base.Reference
	WFReference = base.WFReference
	Measurement = base.Measurement
	Result      = base.Result
	Family      = base.Family
)

// Expectations of a Derivation.
const (
	ExpectEqual    = base.ExpectEqual
	ExpectUp       = base.ExpectUp
	ExpectDown     = base.ExpectDown
	ExpectSubset   = base.ExpectSubset
	ExpectSuperset = base.ExpectSuperset
)

// Registry returns every family in order. The executor runs those named in
// manifest.oracle_set.
func Registry() []Family {
	return []Family{o1.New(), o2.New(), o3.New(), o4.New(), o5.New(), o6.New()}
}

// ValidateProfile rejects unknown relaxation and weakening ids and ill-formed
// axes. The executor calls it at campaign startup.
func ValidateProfile(p ir.Profile) error { return base.ValidateProfile(p) }

// RelaxationIDs lists the registered relaxation ids with their weakening ids,
// for profile authors.
func RelaxationIDs() map[string]string { return base.RelaxationIDs() }

// AxisPlannable reports whether varying axisID can yield an O2 comparison on
// u. It reads the registry O2 itself uses (D19). known is false for an
// undeclared axis and for a conditional axis whose condition text is not
// registered: the planner leaves it at its default and counts the omission.
func AxisPlannable(p ir.Profile, axisID string, u ir.Unit) (ok, known bool) {
	return base.AxisPlannable(p, axisID, u)
}
