# Internal interfaces (D17)

These are the Go interfaces between the main packages: adapters, runner, oracles and generator. They have been fixed since 2026-11-30. The cross-language records stay in `contracts/v3`, which is frozen. Every record type already exists in `core/ir`: `Module`, `Unit`, `Tuple`, `Query`, `Op`, `Decision`, `Observation`, `Discrepancy`, `Manifest` and `Profile` (`core/ir/records.go`, D17). The reference is `core/semantics.Evaluate`.

## Data flow

```
Generator ──Unit──► Planner ──Plan──► Executor ──Observations──► store ──► Oracle engine ──Discrepancies──► store
   ▲                  ▲  │ uses Profile + Family.Derive (O4 variants, O3 query expansion)          │
   │                  │  └── adapters (contract.Adapter) in child worker processes                   │
   └── (feedback: not built) ◄────────────────────────────────────────────────────────────────────────┘
```

## 1. Adapters (OpenFGA, SpiceDB, toy)

- Each adapter implements `adapters/profile/contract.Adapter` / `Instance`, copied verbatim from `contracts/v3/adapter.go`.
- The contract's map-typed aliases (`Module = map[string]any` etc.) are decoded with `ir.UnmarshalStrict` into the `core/ir` types inside the adapter.
- Each adapter package also exports these helpers for the executor and tests:

```go
// package adapters/<engine>
func New() contract.Adapter                         // registered under Name()
func ProfileTyped() (ir.Profile, error)             // docs/profiles/<engine>.profile.json, embedded, zl-profile/3
func TranslateTyped(m ir.Module) (native string, roundTrip ir.Module, equal bool, err error)
```

Rules:
- Decision normalisation follows `contracts/v3` decision rules exactly.
  - An engine error is a `Decision` with `Error` set, mapped through the profile's `error_map`. A Go `error` means a harness failure.
  - Enumeration exhausts continuations up to `Page.Limit` and sets `partiality` per the limit lattice.
- Revision tokens: `Write`/`Delete`/`Touch` return the engine token. `Consistency.token_ref "op:<i>"` is resolved by the executor, which passes the token as `tok`.
- Config: `Start(ctx, mode, cfg)` must accept every axis id/value from the profile and reject unknown ones with a Go error. In-process mode must mirror the engine binary's defaults (the engine settings study: embedded OpenFGA ≠ `openfga run`).
- `Reset` gives an empty store, cold caches and fresh planner state.

## 2. Planner and executor (`runner/...`)

```go
// package runner
type Plan struct {
    Unit     ir.Unit
    Derived  []oracles.Derivation  // from every enabled Family.Derive(unit, prof); CoLocate ones share the base unit's worker + cache lifetime
    Engine   string
    Mode     string                // "inproc" | "container"
    Configs  []contract.Config     // equivalence-class pairs + singleton flips (Alg. 3)
    K        int                   // repeats per query (>= manifest k_repeats)
}
type Planner interface { Plan(u ir.Unit, prof ir.Profile, fams []oracles.Family, k int) (Plan, error) }
type Executor interface {
    // Run executes the plan in child worker processes (memory and wall limits; the first probe showed they are needed),
    // appends observations to the store, and returns them.
    Run(ctx context.Context, m ir.Manifest, p Plan) ([]ir.Observation, error)
}
```

- Conditional axes (D19). One registry, owned and exported by `core/oracles`, used by both O2 and the planner:
  - It is keyed by (engine, axis id, sha256 of the profile's condition text). An unknown or edited condition fails closed: the axis stays at its default, and the omission is counted.
  - `oracles.AxisPlannable(p ir.Profile, axisID string, u ir.Unit) (ok, known bool)` is true if at least one query of `u` can meet the condition. The planner varies the axis only then. O2 still decides per query and is the authority.
  - A test fails if a conditional axis in a committed engine profile is neither registered nor on an explicit "not planned, because ..." list. Failing closed must be loud: silently losing the cache axes would make the CVE-2026-33729 class unreachable.
- `not_preserving` axes are never paired.
- `preserving_modulo_errors` axes are paired, and the oracles handle them.
- The executor enforces the clean-room startup check (contracts/v3 README) and writes the manifest first.
- Issue order (D19). For one worker and config: opseq in order, then q0 x k, q1 x k, ... qn x k. Then each `CoLocate` derivation in derivation order, its queries x k each, with no model reload, tuple write, opseq replay or `Reset` in between. O3's derived unit repeats the base queries in front, so every possible poisoner is re-issued in that cache lifetime. Derivations without `CoLocate` get a fresh worker.
- Engine refusals (D27). A refused model or write (adapter error satisfying `worker.Refusal`) stops that unit x config, stores no observations, and is counted in `summary_json.refused`; it is never a harness error or an oracle input.
- Planner baseline (D27). `generator_policy.planner = {engine: {baseline, axes, singletons_only}}` records fixed baseline settings (e.g. SpiceDB `request.consistency=fully_consistent`, D20) and the varied axes. One engine per campaign; cross-engine comparison uses separate stores. Real engines run with `clock_mode: wall`.
- Worker limits (D19). `manifest.generator_policy.executor = {"wall_ms": int, "rss_mib": int}`, required in every run mode. There are no implicit defaults; `zl` may write 30000 / 1024 into a new manifest. The generator ignores this key. Every arm of one experiment uses the same limits, checked before analysis. It moves to its own field in the next contract version.
  - A limit hit is a harness error: never an engine decision, never an oracle input.
  - Limit-hit counts may relate to a reported finding. They stay in the local store and are never committed or printed per engine in tracked files.

## 3. Oracles (`core/oracles/...`), amended by D18 on 2026-11-30

```go
// package oracles
type Expect string // "equal" | "up" | "down" | "subset" | "superset"
type Derivation struct {
    ID       string   // e.g. "O4.extract_relation#2", "O3.list_objects_vs_check#0"
    Unit     ir.Unit  // the rewritten/mutated unit (or same unit with extra queries for O3)
    QueryMap []int    // derived query i corresponds to base query QueryMap[i] (-1 = none)
    Expect   Expect
    CoLocate bool     // must run in the SAME worker process and cache lifetime as the base unit,
                      // after ALL its queries (O3 poisoning pairs, the CVE reproductions); issue order in §2 (D19).
}
type Context struct {           // per-campaign facts, fixed for the whole campaign
    Manifest ir.Manifest         // run_mode, campaign_id, oracle_set, k_repeats
    Profile  ir.Profile          // validated by ValidateProfile at startup
}
type Input struct {
    Ctx      Context
    Unit     ir.Unit
    Derived  []Derivation
    Obs      []ir.Observation              // all configs, repeats, base + derived units
    Configs  map[string]contract.Config    // config_id -> axes
    Ref      Reference                     // nil if unit not admitted (non-stratified / unsupported)
    RefWF    WFReference                   // set by the runner iff the unit is not stratified; only O1 reads it (D23)
}
type WFReference interface {
    EvaluateWF(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.WFDecision, error)
}
type Reference interface {
    Evaluate(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.Decision, semantics.Witness, error)
}
type Measurement struct {       // things that are recorded but are NOT violations
    Family string               // "O1".."O6"
    Kind   string               // e.g. "skipped_condition", "skipped_unsupported", "error_vs_answer",
                                //      "stale_under_minimize_latency", "comparisons"
    Count  int
    Detail string               // aggregate text only; never trigger shapes (public repo)
}
type Result struct {
    Discrepancies []ir.Discrepancy  // schema-valid as returned: disc_id, campaign_id, run_mode,
                                    // signature, signature_sha all set
    Measurements  []Measurement
}
type Family interface {
    ID() string                                          // "O1".."O6"
    // Derive returns only derived units that Typecheck in their tier AND are accepted by p's
    // feature constraints (profile-gated rewrites such as split-type-restriction are skipped, not errored).
    Derive(u ir.Unit, p ir.Profile) ([]Derivation, error)
    // Evaluate returns a Go error only for harness/config faults (e.g. inconsistent Input),
    // never for an engine misbehaving: that is a Discrepancy.
    Evaluate(in Input) (Result, error)
}
func Registry() []Family                // enabled by manifest.oracle_set
// ValidateProfile rejects unknown relaxation / weakening ids and ill-formed axes. The executor calls it
// at campaign startup and refuses to run on error; Evaluate may assume a validated profile.
func ValidateProfile(p ir.Profile) error
```

- Measurements storage (no contract change): the executor sums each campaign's `Measurement`s by (Family, Kind) and writes them into `campaign_end.summary_json` under `"measurements"`. `zl store summarize` prints them. Per-unit detail never goes to the store.

- Error lattice (from the first probe, normative for the oracles):
  - A decision vs a limit error or a cycle/depth error on a `preserving_modulo_errors` axis, or one the profile relaxes, is not a violation; it is recorded as a measurement.
  - ALLOW ↔ DENY is always a violation. A per-item batch error equals a whole-request error.
- Every discrepancy carries `signature` and `signature_sha` (contracts/v3), plus `direction` and `resolved_by` (O1 if available, else majority across configs, else none).

## 4. Generator (`core/generate`)

```go
// package generate
type Policy struct { /* feature weights, size bounds, t, arms: ShapeCovering, Witness, StateSeq; knobs below */ }
type Generator interface { Next(rng *rand.Rand, p Policy) (ir.Unit, error) }  // valid zl-unit/3, Typecheck-clean
func ShapeVector(u ir.Unit) ir.ShapeVector
```

Required knobs, from the evidence of the CVE reproductions and the settings study:
- ALLOW-biased targets
- near-miss pairs
- context pairs in both orders, with delimiter injection
- chain depth above the engine limit
- subtract-side structure
- explicit `CyclicData` (off by default)
- deep-only subject types
- `derived_from_bug` is always false; never read `bench/`.
- `Policy.HistoryKnobs` switches the group inspired by those reproductions; each non-naive arm has a `_nohist` twin. Replay headlines name a `_nohist` arm (D22).

## 5. Packages

| Package | Contents |
|---|---|
| `adapters/openfga` + `docs/profiles/openfga.profile.json` | OpenFGA adapter |
| `adapters/spicedb` + `docs/profiles/spicedb.profile.json` | SpiceDB adapter |
| `adapters/toy` + `bench/seeded_faults/` | seeded-fault toy engine |
| `core/generate`, `core/coverage` (shape) | generator |
| `core/oracles` | oracle engine |
| `runner/*`, `cmd/zl` | runner and CLI |
| `core/ir`, `core/semantics`, `contracts/`, `docs/design/` | shared core |

`tests/integration/` runs the toy adapter, the generator, the planner and executor, and O1–O3 against the store, end to end.
