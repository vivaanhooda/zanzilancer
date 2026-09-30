package semantics

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Verdict is the three-valued lattice DENY ⊏ COND ⊏ ALLOW.
type Verdict uint8

// Lattice elements, in order.
const (
	Deny Verdict = iota
	Cond
	Allow
)

func (v Verdict) String() string {
	switch v {
	case Allow:
		return "ALLOW"
	case Cond:
		return "COND"
	default:
		return "DENY"
	}
}

// Join is ⊔ (union).
func Join(a, b Verdict) Verdict { return max(a, b) }

// Meet is ⊓ (intersection).
func Meet(a, b Verdict) Verdict { return min(a, b) }

// Not is ¬: ¬ALLOW = DENY, ¬DENY = ALLOW, ¬COND = COND.
func Not(a Verdict) Verdict { return Allow - a }

// Error class used by the reference (decision.schema.json error.class).
const ClassInvalidInput = "invalid_input"

// Partiality values (decision.schema.json enum.partiality).
const (
	PartialityComplete = "complete"
	PartialityLimited  = "limited"
)

// The decision payload types are the typed contract mirrors in core/ir.
type (
	DecisionError = ir.DecisionError
	Enum          = ir.Enum
	EnumExcluded  = ir.EnumExcluded
	UsersetTree   = ir.UsersetTree
)

// Decision is a zl-decision/3 document (ir.Decision) plus, for batch_check
// only, the per-item documents.
//
// A batch_check query yields a container Decision with API "batch_check"
// whose Batch field holds one document per item (api "batch_check_item"),
// mirroring the adapter contract (one Decision per item). The container
// itself is not a zl-decision/3 document; use Documents.
type Decision struct {
	ir.Decision
	Batch []Decision
}

// MarshalJSON emits the zl-decision/3 document (Batch is not part of it).
func (d Decision) MarshalJSON() ([]byte, error) { return d.Decision.MarshalJSON() }

func newDecision(api string) Decision { return Decision{Decision: ir.Decision{API: api}} }

// Documents returns the zl-decision/3 documents d stands for: the batch
// items for a batch_check container, otherwise d itself.
func (d Decision) Documents() []Decision {
	if d.API == "batch_check" {
		return d.Batch
	}
	return []Decision{d}
}

// VerdictOf returns the point verdict, or ok=false if there is none.
func (d Decision) VerdictOf() (Verdict, bool) {
	if d.Verdict == nil {
		return Deny, false
	}
	switch *d.Verdict {
	case "ALLOW":
		return Allow, true
	case "COND":
		return Cond, true
	}
	return Deny, true
}

// seal fills RawSHA256: the reference's "raw response" is the decision's own
// JSON with raw_sha256 = "".
func (d *Decision) seal() {
	d.RawSHA256 = ""
	b, err := json.Marshal(d.Decision)
	if err != nil {
		// Decision only holds JSON-safe values; Subject marshalling fails only
		// for malformed wildcard subjects, which the evaluator never builds.
		panic(err)
	}
	sum := sha256.Sum256(b)
	d.RawSHA256 = hex.EncodeToString(sum[:])
}

func verdictPtr(v Verdict) *string {
	s := v.String()
	return &s
}

func errorDecision(api, class, code string) Decision {
	d := newDecision(api)
	d.Error = &DecisionError{Class: class, EngineCode: code}
	if code != "" {
		sum := sha256.Sum256([]byte(code))
		d.Error.MessageSHA256 = hex.EncodeToString(sum[:])
	}
	d.seal()
	return d
}
