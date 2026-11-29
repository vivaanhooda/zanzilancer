# ZanziLancer contracts v3

Status: frozen on 2026-11-29 (D15). It supersedes v2 (D8) and v1, which both stay frozen for history. Any change needs a decision and a `v4/` directory.

## Changes from v2 (D15)
| # | Change | Found in |
|---|---|---|
| 1 | Canonical unit form never reorders tuples. Tuple order (and opseq order) is semantics: duplicate/contradictory writes resolve differently per engine (OpenFGA keeps the first write and rejects a condition change; SpiceDB TOUCH keeps the last) | the engine settings study (model 4), the reference evaluator |
| 2 | Shape hash scope: hashes only `{module, tuples (as a sorted multiset), opseq, queries}` after α-renaming. It excludes `unit_id`, `seed` and `provenance`, so identical shapes from different seeds dedupe | the reference evaluator |
| 3 | After flattening and deduplication, a one-argument `union`/`intersect` collapses to its argument | the reference evaluator |
| 4 | Userset match with conditions: a userset tuple contributes `ν(t) ⊓ ⟦body(r)⟧(oid,s)`, not "matches iff ≠ DENY", so conditional membership stays COND. Identical without conditions | the reference evaluator |
| 5 | `arrow_target_partial` is normative: a target type lacking r' contributes DENY for that branch. Both engines do this (OpenFGA `default_resolver.go:172-177`, SpiceDB `check.go:667-680` at the engine settings study pins) | the engine settings study |
| 6 | `arrow_tupleset_userset` is defined with SpiceDB semantics: the subject's relation is dropped, and r' is evaluated on `T:id` (`checkdispatchset.go:68-90`, `check.go:640-646` @ SpiceDB v1.57.1). OpenFGA rejects the schema (`typesystem.go:1429-1438` @ v1.23.0), so these units are SpiceDB-only via the profile | the engine settings study |
| 7 | `arrow_tupleset_wildcard` is removed. Neither engine accepts it, so it is ill-formed in every tier | the engine settings study |
| 8 | Context conflict: tuple context wins over request context for the same key. Both engines' docs say so (`docs/research/engine-settings.md`). It still needs a test on both engines before generators rely on it | the engine settings study |
| 9 | `decision.enum.excluded`: wildcard items in `list_subjects` can carry excluded concrete subjects | the reference evaluator |
| 10 | Profile `features` documents conventional optional keys: `nil`, `duplicate_tuple_write`, `identifier_min_length`, `unbound_condition_param`, `reflexive_userset`, `wildcard_query_subject`, `arrow_tupleset_userset`, `arrow_target_partial` | the engine settings study, the reference evaluator |
| 11 | All version strings `/3`; `$id` uses `urn:zanzilancer:v3:` | — |

| File | Contract | Consumers |
|---|---|---|
| `ir.schema.json` | ReBAC-Core IR `zl-ir/3` | everything |
| `unit.schema.json` | Campaign unit `zl-unit/3` | generator, executor, oracles, minimiser |
| `decision.schema.json` | Canonical decision `zl-decision/3` | adapters, oracles |
| `observation.schema.json` | Observation `zl-obs/3` | executor, oracles, store |
| `discrepancy.schema.json` | Discrepancy `zl-disc/3` + registered invariant ids + dedup signature | oracles, minimiser, triage, UI |
| `manifest.schema.json` | Campaign manifest `zl-manifest/3` | executor, store, analysis, artifact |
| `profile.schema.json` | Capability profile `zl-profile/3` | adapters, planner, oracles |
| `store.sql` | SQLite result store `zl-store/3` | runner/store, analysis, `zl serve` |
| `adapter.go` | Go adapter interface `zl-adapter/3` | adapters, executor |
| `readapi.openapi.yaml` | Read API `zl-readapi/3` | `zl serve`, front ends |
| `examples/` | Hand-written examples (`"_example": true`), never results | conformance tests |
| `tests/validate.py` | Examples, negative cases, store triggers | CI |

## Normative rules not expressible in JSON Schema

### IR well-formedness (`core/ir.Typecheck`)
1. Type names are unique, relation names are unique per type, and condition names are unique.
2. `computed(r)` refers to a relation of the same type. `arrow(ts, r')` requires `ts` to be a relation of this type, and `ts.allowed` never contains a wildcard (any tier). The rest is tiered:
   - portable (Strict): `ts.allowed` holds only plain object types, and r' exists on every type in `ts.allowed`.
   - extended: `ts.allowed` may hold usersets (`arrow_tupleset_userset`), and r' may be missing on some target types (`arrow_target_partial`). Extended units list their features and run only on engines whose profile marks them `supported`.
3. `allowed` is non-empty iff `expr` contains `this` (at any depth). Tuples respect `allowed`.
4. A `SubjRef.condition` and a tuple's `condition.name` must name a declared condition.
5. Stratification: build the relation-dependency graph (edges from `computed`, `arrow` to r' on every target type that has it, and userset `allowed` entries). An edge reached through `exclude.subtract` is negative. The module is `admitted_stratified` iff no SCC contains a negative edge. `intersect` is monotone. Non-stratified units are valid, but go to O2–O6 only.

### Reference semantics (`core/semantics`)
6. The lattice is DENY ⊏ COND ⊏ ALLOW. Union = ⊔, Intersect = ⊓, Exclude(a,b) = a ⊓ ¬b, with ¬ALLOW = DENY, ¬DENY = ALLOW, ¬COND = COND. Least fixpoint per stratum.
7. This: ⊔ ν(t) over matching tuples.
   - A concrete subject matches itself.
   - `T:*` matches any non-userset subject of type T.
   - A userset tuple `T:oid#r` contributes `ν(t) ⊓ ⟦body(r)⟧(oid,s)`.
   - A userset query subject matches only a tuple with exactly that userset.
   - Reflexive usersets (`check(doc:1#viewer, viewer, doc:1)`) are DENY in the reference. Engines that return ALLOW declare `reflexive_userset` in their profile, and O1 treats it as a relaxation.
8. Arrow: ⊔ over tupleset tuples `(o#ts@x)` of `ν(t) ⊓ ⟦body(r')⟧(o',s)`, where o' = x for an object subject and o' = `T:id` for a userset subject `T:id#rel` (relation dropped; extended only). A target type lacking r' contributes DENY.
9. Conditions:
   - ν(t) = ALLOW for an unconditioned tuple.
   - For a conditioned tuple, ν(t) = COND unless every parameter is bound by the merged context. Tuple context wins on conflicting keys, pending a test on both engines.
   - If every parameter is bound, ν(t) is ALLOW/DENY by evaluating the condition.
   - An unbound parameter is COND in the reference. Engines that error instead declare `unbound_condition_param: error`.
10. Enumeration: `ListObjects(s,r,T) = { o | ⟦r⟧(o,s) ≠ DENY }`. `ListSubjects` runs over candidate subjects (the subjects in G plus one fresh subject per type). A contributing wildcard is reported as `{type, wildcard:true}`, with `enum.excluded` listing concrete subjects of that type for which the verdict is DENY. Limit lattice: `limited`/`continuation_pending` ⇒ items ⊆ truth; `complete` ⇒ items = truth.

### Canonical form
- Sort types and relations by name; sort `allowed` by (type, relation, wildcard, condition).
- Flatten nested same-op `union`/`intersect`, sort args by canonical JSON, and dedupe. A single remaining arg replaces the node. Never change `exclude` operand order.
- Never reorder `tuples`, `opseq` or `queries` (D15).
- JSON with sorted keys, no whitespace, UTF-8. Go encoders must disable HTML escaping (`SetEscapeHTML(false)`), so `>` stays `>`. Hash with sha256.
- Shape hash: the canonical `{module, tuples, opseq, queries}`, with tuples sorted as a multiset for the hash only, and object ids α-renamed per type to `o1, o2, …` in first-appearance order over those sorted tuples. It excludes `unit_id`, `seed` and `provenance`.

### IDs
`u_`, `o_`, `d_`, `c_`, `k_` + the first 16 hex chars of sha256 of the canonical document (ids excluded). `obs_id` hashes (campaign, unit, build, config, query_source, query_index, batch_item_index, repeat_index, op_cursor).

### Clean room
- `run_mode=blind` ⇒ no corpus input or unit has `derived_from_bug=true`, and no corpus sha256 appears in `bench/denylist.sha256`.
- The schema enforces the corpus part, the store trigger the unit part, and the executor startup check the denylist.
- A rejected startup is still written to `campaigns` with `rejected_reason`.

### Disclosure
- `public_ok` is set only by a `triage_events` row authored by the disclosure lead.
- The read API and any export never emit rows whose current triage has `public_ok=0`.

### Honesty (D4)
- Every read API response carries `meta.source ∈ {live, replay, fixture}`. A front end shows a persistent banner unless the source is `live`.
- Fixture stores carry `store_meta('fixture','1')`, which cannot be deleted (`ro_meta_d`).
