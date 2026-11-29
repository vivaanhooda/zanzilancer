# ZanziLancer contracts v2

Status: frozen on 2026-11-29 (D8). It supersedes v1, which stays frozen for history. Any change needs a decision and a `v3/` directory.

## Changes from v1 (D8)
| # | Change | Found in |
|---|---|---|
| 1 | `store.sql`: added `ro_meta_d`, so a fixture store cannot lose its fixture label and pass as live (D4). `store_version` = `zl-store/2` | CI set-up |
| 2 | `adapter.go`: gofmt-clean. `Axis.Preserving` is now a typed `Preservation` string, plus an `Axis.Condition` field | CI set-up |
| 3 | `profile.schema.json`: `preserving` ∈ {`preserving`, `not_preserving`, `conditional`, `preserving_modulo_errors`}. The last one is for limit-type axes (e.g. resolution depth), which may turn a decision into an error but never into a different decision | CI set-up, the CVE reproductions |
| 4 | `decision.schema.json`: allows `_example` | CI set-up |
| 5 | `unit.schema.json`: required `ir_tier` ∈ {portable, extended} and `provenance.extended_features`. IR rule 2 is tiered (below) | the CVE reproductions (GHSA-9m7r trigger) |
| 6 | Version strings bumped to `/2`; `$id` uses `urn:zanzilancer:v2:` | — |

| File | Contract | Consumers |
|---|---|---|
| `ir.schema.json` | ReBAC-Core IR `zl-ir/1`: Module, TypeDef, RelDef, SubjRef, Expr, CondDef, BoolExpr, ObjectRef, Subject, Tuple, Context | everything |
| `unit.schema.json` | Campaign unit `zl-unit/1`: module + tuples + opseq + queries + provenance + ShapeVector | generator, executor, oracles, minimiser |
| `decision.schema.json` | Canonical decision `zl-decision/1`: ALLOW/COND/DENY, error taxonomy, enumeration partiality (limit lattice), expand tree | adapters, oracles |
| `observation.schema.json` | Observation `zl-obs/1` (one issuance, `repeat_index` 1..k) | executor, oracles, store |
| `discrepancy.schema.json` | Discrepancy `zl-disc/1` + registered invariant ids + dedup signature | oracles, minimiser, triage, UI |
| `manifest.schema.json` | Campaign manifest `zl-manifest/1` incl. clean-room rule and D7 arch fields | executor, store, analysis, artifact |
| `profile.schema.json` | Capability profile `zl-profile/1` (features, relaxations, axes with evidence, consistency promises, error map) | adapters, planner, oracles |
| `store.sql` | SQLite result store `zl-store/1`, append-only triggers, clean-room trigger, `triage_current` view | runner/store, analysis, `zl serve` |
| `adapter.go` | Go adapter interface `zl-adapter/1` | adapters, executor |
| `readapi.openapi.yaml` | Read API `zl-readapi/1` with honesty envelope (`meta.source`) and the public_ok filter | `zl serve`, front ends |
| `examples/` | Hand-written examples (`"_example": true`). They are not results and must never be loaded into a reported store | conformance tests |
| `tests/validate.py` | Validates examples, negative cases and store triggers | CI |

## Normative rules that are not expressible in JSON Schema

### IR semantics and well-formedness (checked by the `core/ir` typechecker)
1. Type names are unique, relation names are unique per type, and condition names are unique.
2. `computed(r)` refers to a relation of the same type. `arrow(ts, r')` requires `ts` to be a relation of this type. The rest of the rule is tiered:
   - portable (strict): `ts.allowed` contains only plain object types, and `r'` exists on every type in `ts.allowed`. Both engines accept this shape.
   - extended: `ts.allowed` may contain usersets (`arrow_tupleset_userset`) or wildcards (`arrow_tupleset_wildcard`), and `r'` may be missing on some target types (`arrow_target_partial`). An extended unit lists these features and runs only on engines whose profile marks them `supported`.
   - Reference semantics for extended features:
     - `arrow_target_partial`: a target type without `r'` contributes DENY for that branch. This is proposed; the engine settings study confirms it against both engines' code.
     - `arrow_tupleset_userset` and `arrow_tupleset_wildcard`: undefined in v2. The reference returns `unsupported_feature`, so O1 does not apply, and these units go to O2–O6 only. A later decision will define them once the engine settings study has read both engines' arrow-walk code at a pinned commit.
3. `allowed` is non-empty iff `expr` contains `this` (at any depth).
4. A `SubjRef.condition` and a tuple's `condition.name` must name a declared condition.
5. Stratification: build the relation-dependency graph (edges from `computed`, `arrow` and userset `allowed` entries). Mark an edge negative if it is reached through `exclude.subtract`. A module is `admitted_stratified` iff no SCC contains a negative edge. In v2, `intersect` is monotone, so its edges are positive. Units whose module is not stratified are still valid; they get `admitted_stratified=false` and are routed to O2–O6 only.
6. Three-valued lattice DENY ⊏ COND ⊏ ALLOW. Union = join, Intersect = meet, Exclude(a,b) = a ⊓ ¬b where ¬ALLOW = DENY, ¬DENY = ALLOW, ¬COND = COND. A conditioned tuple contributes COND unless every condition parameter is bound by (tuple context ∪ request context). When all are bound, it contributes ALLOW or DENY by evaluating the condition. Open in v2: what happens when the tuple context and the request context bind the same key. Each engine documents its own policy, and these have not been verified yet. A later decision must settle it after reading both engines' docs. Until then, generators must not produce conflicting keys.
7. `ListObjects(s,r,T) = { o ∈ Obj(T) | ⟦r⟧(o,s) ≠ DENY }`. Limit lattice: `partiality ∈ {limited, continuation_pending}` ⇒ items ⊆ truth; `complete` ⇒ items = truth.

### Canonical form (used for `unit_id`, `canon_shape_sha` and translation round-trip equality)
- Sort types by name, and relations by name within a type. Sort `allowed` by (type, relation, wildcard, condition).
- Flatten nested `union`/`intersect` of the same op and sort args by their canonical JSON. Remove duplicate args (sound by idempotence). Never change `exclude` operand order.
- Shape hash additionally α-renames object ids per type to `o1, o2, …` in order of first appearance in the canonically sorted tuple list.
- Serialise as JSON with sorted keys, no whitespace, UTF-8. Hash with sha256.

### IDs
`u_`, `o_`, `d_`, `c_`, `k_` + the first 16 hex chars of sha256 of the canonical document (ids excluded). `obs_id` hashes (campaign, unit, build, config, query_source, query_index, batch_item_index, repeat_index, op_cursor).

### Clean room
- `run_mode=blind` ⇒ no corpus input or unit has `derived_from_bug=true`, and no corpus sha256 appears in `bench/denylist.sha256`.
- The schema enforces the corpus part, the store trigger enforces the unit part, and the executor startup check enforces the denylist.
- A rejected startup is still written to `campaigns` with `rejected_reason`.

### Disclosure
- `public_ok` is set only by a `triage_events` row authored by the disclosure lead.
- The read API and any export never emit rows whose current triage has `public_ok=0`.

### Honesty (D4)
- Every read API response carries `meta.source ∈ {live, replay, fixture}`. A front end shows a persistent banner unless the source is `live`.
- Fixture stores carry `store_meta('fixture','1')`.
