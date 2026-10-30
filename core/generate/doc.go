// Package generate builds campaign units (zl-unit/3) for the executor.
//
// One Generator produces three kinds of content, each with its own ablation
// switch (Arms, RQ4):
//
//   - ShapeCovering picks module features so that every t-way combination of
//     shape-feature levels is realised (t=2, then t=3 on a subset). When off,
//     the levels are drawn at random from the same domain. (module.go)
//   - Witness chooses a target verdict and builds the tuples that realise it
//     along the rewrite (Algorithm 2), then emits one-tuple near-misses. When
//     off, tuples are random. (witness.go, nearmiss.go)
//   - StateSeq wraps the graph in a write/delete/touch/query sequence. (stateseq.go)
//
// With all three off the generator is the naive random baseline (naive.go).
//
// Independently of the arms, Policy.HistoryKnobs switches the knobs inspired by
// historical faults as one group (arm names with and without _nohist). Its
// context pairs (contexts.go) ask one fact under two request contexts that a
// careless cache key could confuse.
//
// Every emitted unit is Typecheck-clean in its tier and has been checked
// against core/semantics: a unit whose reference verdict differs from its
// witness_target is never emitted, it is retried.
//
// Engine limits enter only through Constraints, derived from an ir.Profile.
//
// Clean-room: nothing in this package or core/coverage reads a file, and
// derived_from_bug is always false (TestCleanRoom).
package generate
