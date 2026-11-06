// Package base holds what the oracle families share: the interface types of
// docs/design/interfaces.md §3 (D18), profile relaxations, the state
// and freshness model, the decision lattice, and discrepancy reporting.
//
// The public names live in core/oracles as type aliases. They are defined here
// because Registry() imports the family packages and those need the types.
package base

import (
	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Expect is the relation a derived unit's answers must have to the base
// unit's answers, for every query the QueryMap maps.
type Expect string

// Expectations.
const (
	ExpectEqual    Expect = "equal"
	ExpectUp       Expect = "up"       // derived ⊒ base (DENY ⊏ COND ⊏ ALLOW, or set inclusion)
	ExpectDown     Expect = "down"     // derived ⊑ base
	ExpectSubset   Expect = "subset"   // derived items ⊆ base items (tighter limit)
	ExpectSuperset Expect = "superset" // derived items ⊇ base items (wider limit)
)

// Derivation is one extra execution a family needs.
type Derivation struct {
	ID       string // "<family>.<rewrite>#<n>"
	Unit     ir.Unit
	QueryMap []int // derived query i corresponds to base query QueryMap[i] (-1 = none)
	Expect   Expect
	// CoLocate: run in the same worker process and cache lifetime as the base
	// unit, after its queries (the CVE reproductions: the query that exposes a poisoned cache
	// entry must run where the poisoning query ran). The unit has the base
	// unit's module, tuples and opseq, so the executor must not load or replay
	// them a second time.
	CoLocate bool
}

// Context holds the per-campaign facts.
type Context struct {
	Manifest ir.Manifest
	Profile  ir.Profile // validated by ValidateProfile
}

// Input is everything one Evaluate call sees.
type Input struct {
	Ctx     Context
	Unit    ir.Unit
	Derived []Derivation
	Obs     []ir.Observation
	Configs map[string]contract.Config
	Ref     Reference // nil if the unit is not admitted
	// RefWF is the well-founded reference, set when the unit is not stratified
	// (D23). Only O1 reads it, and only if Ref is nil.
	RefWF WFReference
}

// Reference answers queries with the ReBAC-Core semantics.
type Reference interface {
	Evaluate(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.Decision, semantics.Witness, error)
}

// WFReference answers queries with the well-founded semantics.
type WFReference interface {
	EvaluateWF(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.WFDecision, error)
}

// Measurement is something recorded that is not a violation. Detail is
// aggregate text only, never a trigger shape.
type Measurement struct {
	Family string
	Kind   string
	Count  int
	Detail string
}

// Result is what one family found.
type Result struct {
	Discrepancies []ir.Discrepancy
	Measurements  []Measurement
}

// Family is one oracle family.
type Family interface {
	ID() string
	Derive(u ir.Unit, p ir.Profile) ([]Derivation, error)
	Evaluate(in Input) (Result, error)
}
