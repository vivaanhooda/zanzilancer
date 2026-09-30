// Package semantics is the ReBAC-Core reference evaluator.
//
// It implements the three-valued judgement ⟦e⟧(o,s) ∈ {DENY ⊏ COND ⊏ ALLOW}
// of contracts/v3/README.md §IR for the monotone fragment plus stratified
// exclusion. Each stratum (an SCC of the relation-dependency graph) is solved
// as a least fixpoint, in topological order (Algorithm 1 of the reference evaluator). Every
// point decision comes with a deterministic witness graph that can be exported
// in the read-API WitnessGraph shape.
//
// Semantic choices that the contract leaves open are documented next to the
// code that makes them:
//   - eval.go, thisContrib: how tuple subjects match the query subject.
//   - PartialArrowTargetVerdict: the arrow_target_partial rule (normative, v3).
//   - query.go: candidate subjects, wildcard reporting, limits and pages.
//
// Conditions are out of scope (condition support is not built yet). A conditioned tuple contributes COND.
//
// The evaluator never shares code with the brute-force checker in
// core/semantics/bruteforce. The differential test compares the two.
package semantics
