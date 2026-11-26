// Package toy is the seeded-fault toy ReBAC engine and its adapter. The
// tester is validated on it before it is trusted on real engines.
//
// The engine is small, but it has the internals where the historical faults
// of real engines live: a revisioned tuple store with a reverse index
// (store.go), a read layer that merges stored and contextual tuples
// (reader.go), a decision cache (cache.go), an adaptive planner over two
// independent evaluation strategies (planner.go, topdown.go, fixpoint.go),
// batch de-duplication (batch.go) and enumeration by reverse and forward
// expansion (listobjects.go, listsubjects.go).
//
// Every fault in faults.go is off by default, is switched on by
// Config["fault.<id>"]=true, and is one `if` at one site. Look for
// `fault.on(` to find all sites.
//
// Independence: the evaluator was written from contracts/v3/README.md. It
// neither imports nor copies core/semantics (TestIndependence checks the
// imports). From core/ir it uses the record types, the strict JSON decoder,
// the canonical encoder and the static module typechecker. It does not use
// ir.Stratify.
//
// # Choices the contract leaves open
//
//   - Stratification is checked on the data of each request, not on the module:
//     a request whose reachable (object, relation) graph has a cycle through a
//     subtract edge answers the error NEGATION_CYCLE. A stratified module can
//     never produce it.
//   - resolve_limit bounds the breadth-first distance from the queried
//     (object, relation) in that same graph. It is computed before evaluation,
//     so it does not depend on the strategy, the cache or short-circuits.
//   - Condition errors (a context value of the wrong type) are found in the same
//     pass, for the same reason.
//   - A written tuple replaces a stored tuple with the same (object, relation,
//     subject): last write wins. Contextual tuples never replace anything; they
//     are added (contract rule 10 and the reference agree on this).
//   - Batch items inherit the batch's context (the item wins per key) and its
//     contextual tuples.
//   - ListObjects reports an item it can prove by a purely positive,
//     unconditioned path without a Check. Such an item can appear although
//     Check on the same object answers a depth error.
package toy
