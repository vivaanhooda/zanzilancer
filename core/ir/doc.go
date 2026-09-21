// Package ir is the typed Go mirror of the frozen IR contracts:
// contracts/v3/ir.schema.json (zl-ir/3), contracts/v3/unit.schema.json (zl-unit/3)
// and contracts/v3/decision.schema.json (zl-decision/3, decision.go).
//
// Besides the types, the package holds the static tools:
// Canonicalize / CanonicalUnitJSON / UnitID / ShapeHash (canon.go),
// Typecheck / CheckTuples / TypecheckUnit (typecheck.go) and DepEdges /
// Stratify (stratify.go). The evaluator is core/semantics. The JSON schemas
// are normative; these types must round-trip them losslessly, and
// conformance_test.go checks that against contracts/v3/examples.
//
// Field conventions (they keep "absent" and "present but zero" apart, so the
// round trip is lossless):
//   - Optional booleans and integers are pointers.
//   - Optional arrays and maps use `omitzero`. An explicit [] or {} survives a
//     round trip, and an absent key stays absent.
//   - Free-form JSON values (condition literals, contexts) are kept as
//     json.RawMessage.
//   - Expr and Subject are unions with custom (un)marshalling. They accept and
//     emit exactly the keys their variant allows.
//
// Use UnmarshalStrict to decode. It rejects unknown keys, so a schema field
// that has not been mirrored here fails loudly instead of being dropped.
package ir
