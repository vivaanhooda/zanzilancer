// Package contract is the frozen v2 adapter interface for ZanziLancer (zl-adapter/2).
//
// This file is the contract, not an implementation. A byte-identical copy
// lives in adapters/profile/contract, and core/ir mirrors the JSON-schema
// types. Any change needs a new contract version (v3).
//
// Error discipline:
//   - An engine answering with an error is DATA: return a Decision whose Error
//     is set and a nil Go error.
//   - A non-nil Go error means the HARNESS failed (adapter bug, container died,
//     translation impossible). The executor records it as error class "harness"
//     and never feeds it to an oracle.
package contract

import (
	"context"
	"time"
)

// --- Types mirrored from contracts/v2/*.schema.json (abbreviated here; the
// --- JSON schemas are normative, Go types must round-trip them losslessly).

type Module = map[string]any      // ir.schema.json #/$defs/Module (core/ir provides the typed form)
type Tuple = map[string]any       // ir.schema.json #/$defs/Tuple
type Query = map[string]any       // unit.schema.json #/$defs/Query
type Decision = map[string]any    // decision.schema.json
type Profile = map[string]any     // profile.schema.json
type Consistency = map[string]any // unit.schema.json #/$defs/Consistency

// Preservation mirrors profile.schema.json axes[].preserving (D8).
type Preservation string

// Allowed Preservation values.
const (
	Preserving             Preservation = "preserving"
	NotPreserving          Preservation = "not_preserving"
	Conditional            Preservation = "conditional"
	PreservingModuloErrors Preservation = "preserving_modulo_errors"
)

// Axis is one configuration axis declared by the adapter (mirrors profile.axes[]).
type Axis struct {
	ID               string
	Values           []any
	Default          any
	EquivalenceClass string
	Preserving       Preservation
	Condition        string // required when Preserving == Conditional
	InprocSettable   bool
}

// Config is a concrete assignment axis-id -> value. ConfigID = "k_" + sha256(canonical JSON)[:16].
type Config map[string]any

// Token is an opaque engine revision token (ZedToken, zookie, ...). Empty if unsupported.
type Token string

// Page controls enumeration paging/streaming. The adapter MUST exhaust
// continuations up to Limit and report partiality in the Decision.
type Page struct {
	Limit     int  // 0 = engine default
	PageSize  int  // 0 = engine default / unary
	Streaming bool // use the streaming variant when the engine has one
}

// Translation is the result of translating an IR module into the engine's native
// schema language and parsing it back with the ENGINE'S OWN PARSER.
type Translation struct {
	Native    string // engine DSL / JSON exactly as loaded
	RoundTrip Module // engine-parsed form translated back to IR
	Equal     bool   // canonical(RoundTrip) == canonical(input)
	Diff      string // readable canonical diff when !Equal
}

// ClockControl is available only in in-process mode with an injected clock.
type ClockControl interface {
	Now() time.Time
	Advance(d time.Duration)
}

// CoverageSample is engine code coverage collected in in-process mode.
type CoverageSample struct {
	Kind    string // "engine"
	Covered int
	Total   int
	Detail  map[string]any // e.g. per-package counts, planner strategies hit, cache hit/miss counters
}

// Adapter is implemented once per engine (adapters/<engine>).
type Adapter interface {
	Name() string       // "openfga" | "spicedb" | "permify" | "keto" | "topaz" | "toy"
	Version() string    // engine version this adapter build targets
	Profile() Profile   // validated against profile.schema.json at startup
	ConfigAxes() []Axis // must equal Profile()["axes"]
	Modes() []string    // subset of {"inproc","container"}
	Start(ctx context.Context, mode string, cfg Config) (Instance, error)
}

// Instance is one running engine under one configuration.
// Implementations must be deterministic in inproc mode given (unit, cfg, seed).
type Instance interface {
	// Translate is pure (no engine state change) and MUST use the engine's own parser.
	Translate(m Module) (Translation, error)
	// LoadModel installs a model; returns the engine's model/schema identifier.
	LoadModel(ctx context.Context, m Module) (modelID string, err error)

	Write(ctx context.Context, tuples []Tuple) (Token, error)
	Delete(ctx context.Context, tuples []Tuple) (Token, error)
	Touch(ctx context.Context, tuples []Tuple) (Token, error)

	Check(ctx context.Context, q Query, c Consistency, tok Token) (Decision, error)
	BatchCheck(ctx context.Context, q Query, c Consistency, tok Token) ([]Decision, error) // one per item, in item order
	ListObjects(ctx context.Context, q Query, p Page, c Consistency, tok Token) (Decision, error)
	ListSubjects(ctx context.Context, q Query, p Page, c Consistency, tok Token) (Decision, error)
	Expand(ctx context.Context, q Query, c Consistency, tok Token) (Decision, error)

	// Reset returns the instance to an empty store with cold caches and fresh planner state.
	Reset(ctx context.Context) error
	Close() error

	Clock() (ClockControl, bool)
	Coverage() (CoverageSample, bool)
}
