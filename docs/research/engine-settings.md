# Engine settings study

This study answered two questions before the adapters were built. Can ReBAC-Core be translated into each engine's model language and parsed back unchanged? And which engine settings are documented or provably answer-preserving, so that O2 can compare them?

It ran on an M1 Pro (darwin/arm64, go1.27.4), with the engines embedded in-process and no Docker. The harness was an early prototype that is not kept in the repository; its inputs and results are in `bench/stage0/nasty/`. Every configuration axis is recorded, with file and line citations at the pinned commits, in `docs/profiles/{openfga,spicedb}.profile.json`. `docs/profiles/_tools/mk_profiles.py` re-checks every citation against clones at the pins: the clone HEAD equals the pin, the file exists, and the cited lines exist. That is 72 OpenFGA and 57 SpiceDB entries, with 0 problems found.

## Pins

| Engine | Release | Commit | Parser used for the round trip |
|---|---|---|---|
| OpenFGA | v1.23.0 (latest, 2026-11-20) | `d67ba7b1d2eaf945cffab3a9129ca1a4c7ad5251` | `github.com/openfga/language/pkg/go/transformer.TransformDSLToProto` at `pkg/go/v0.3.2`, the version OpenFGA v1.23.0's go.mod requires |
| SpiceDB | v1.57.1 (latest, 2026-11-10) | `7074da7242e5aedfeb4586d93a403eca45388ada` | `github.com/authzed/spicedb/pkg/schemadsl/compiler.Compile` |

Both engines were linked into one module, so Go's minimal version selection picked the higher version of any shared dependency (grpc v1.84.0, protobuf v1.36.12). This could differ from what either engine is tested with. The adapters later became separate modules to avoid that.

## Translation round trip

Each model went IR → engine model language → the engine's own Go parser → back to IR → canonical comparison. Acceptance was checked separately by writing the parsed model to an in-process server (`WriteAuthorizationModel` or `WriteSchema`), which runs the engine's typesystem validation; the parsers alone do not.

| Model | Tier | OpenFGA parse → IR equal | OpenFGA accepts | SpiceDB parse → IR equal | SpiceDB accepts | Round trip |
|---|---|---|---|---|---|---|
| 1 exclusion under an arrow | portable | yes | yes | yes | yes | pass / pass |
| 2 conditioned wildcard and type restrictions | portable | yes | yes | yes | yes | pass / pass |
| 3 recursion depth 3 (TTU cycle and self userset) | portable | yes | yes | yes (through the relation/permission split) | yes | pass / pass |
| 4 duplicate and contradictory tuples | portable | yes | yes | yes | yes | pass / pass |
| 5 batch with duplicates | portable | yes | yes | yes | yes | pass / pass |
| 6 GHSA-9m7r shape | extended | yes | no: `Code(2056): the relation type 'group#membership' on 'viewer' in object type 'system' is not valid` | yes | yes | fail (explained) / pass |

11 of 12 round trips pass. Model 6 on OpenFGA is a legitimate refusal, not a translation defect: the parser accepts the model and the reverse mapping is equal, but OpenFGA's typesystem rejects any tupleset relation that admits a userset or wildcard (`pkg/typesystem/typesystem.go:1429-1438@d67ba7b`). The profile records `features.arrow_tupleset_userset = unsupported`, and extended units with this feature are routed away from OpenFGA (D8).

Mappings that are not one to one, each recorded in a profile:

| Mapping | OpenFGA | SpiceDB |
|---|---|---|
| `this` mixed with other operators | native (`[user] or viewer from parent`) | split into `relation zlt_r` and `permission r = zlt_r + …`; tuples on `r` are written to `zlt_r`, and the reverse mapper folds it back (`features.this = relaxed`) |
| Relation and permission | one kind | expression equal to `this` → `relation`; no `this` → `permission`; arrow tuplesets must be relations (`typesystem_validation.go:93-99`) |
| Conditions | CEL text kept verbatim; parameters in a map | caveats compiled to serialised CEL; text recovered through `caveats.ExprString`; parameters in a map |
| Unbound condition parameter | error (code 2000; in BatchCheck a per-item `validation_error`) | COND (`CONDITIONAL_PERMISSION`) |
| Single-operand union | not applicable | `permission p = r` compiles to a one-child union, which the reverse mapper unwraps |
| Exclusion | `Difference{base,subtract}` | n-ary left-associative `SetOperation` (`translator.go:604-610`) |
| `nil` | no model-language form (unsupported) | `nil` |
| Wildcard | `user:*` | `user:*` |
| Naming | IR identifiers accepted as they are | names need at least 3 characters and no trailing `_` (`pkg/tuple/parsing.go:18-24`); the IR allows 1 character. Object ids may not contain `.` or `@` |
| Store naming | a store name must have at least 3 characters | not applicable |

Two harness defects were found and fixed along the way. `TransformDSLToProto` emits `&Userset_This{}` with a nil `This` field, so `Userset.GetThis()` returns nil for every direct relation, and reverse mappers must type-switch on the oneof wrapper. And Go's `json.Marshal` escapes `>` as `>`, which breaks byte identity of the canonical JSON and, because argument sorting is keyed on the JSON, can change argument order; the canonical encoder must use `SetEscapeHTML(false)`.

The round trip also produced an input to contracts v3. Model 4 shows that write order changes the state on both engines: OpenFGA keeps the first write and SpiceDB's TOUCH keeps the last. A unit id that sorts tuples would give two units with different behaviour the same id, so v3 keeps tuple order (D15).

The round trip compares one emitter with one reverse mapper, so a symmetric mistake in both directions would cancel out. The cross-engine decision comparison guards against that: on every portable query where the two engines' documented semantics coincide (models 1, 2, 3 for ALLOW, and 5), OpenFGA and SpiceDB returned the same decision, and it matched the expectation worked out by hand. The CEL printer and parser covered only the subset the models use (comparisons, `&&`, `||`, `!`, literals, lists, `startsWith`, `endsWith`).

## Decisions across configurations

Every unit ran under every configuration, once per query (k=1, not a repetition study). Files: `bench/stage0/nasty/results/<unit>.decisions.json` and `bench/stage0/nasty/probes/results/`.

- OpenFGA, 6 configurations: `default` (the `openfga run` defaults), `library_default`, `caches_on`, `experimentals_on`, `weighted_graph_check`, `caches_on_higher_consistency`.
- SpiceDB, 4 configurations: `default`, `dispatch_cache_off`, `lr3`, `query_plan`.
- Model 4 added two write-policy variants: OpenFGA `on_duplicate=ignore` and SpiceDB `OPERATION_CREATE`.

OpenFGA showed 0 differences across its 6 configurations. SpiceDB showed 4, all on model 3 and all of one kind: with `experimental-query-plan=check,lr,ls`, the cyclic-data DENY queries answer DENY, LookupResources returns `{f1,f2,f3}` and LookupSubjects returns `{alice}`, while the default, LR2 and LR3 dispatch paths return `FailedPrecondition: max depth exceeded`. None is an ALLOW against DENY difference, and SpiceDB documents cyclic data as unsupported, so the axis is classified `preserving_modulo_errors`. No candidate fault on a current release came out of this step.

## Configuration axes

| | `preserving` | of which settable in-process | `conditional` | `preserving_modulo_errors` | inert, not counted |
|---|---|---|---|---|---|
| OpenFGA v1.23.0 | 7 | 6 | 9 | 3 | 2 |
| SpiceDB v1.57.1 | 7 | 5 | 4 | 2 | 0 |

The plan required at least 4 preserving axes per engine; both have 7. The preserving axes and the evidence for each:

| Engine | Axis (default) | Evidence |
|---|---|---|
| OpenFGA | `experimentals.shadow_check` (off) | code: the response is always the main resolver's (`internal/graph/shadow_resolver.go:47-112`) |
| OpenFGA | `experimentals.shadow_weighted_graph_check` (off) | code: the shadow runs after the response is built (`pkg/server/check.go:312-316`) |
| OpenFGA | `experimentals.pipeline_list_objects` (on in `openfga run`, off in an embedded library server) | the vendor's own equality harness: shadow mode runs pipeline and non-pipeline and logs differences (`commands/list_objects_shadow.go:97-125`) |
| OpenFGA | `experimentals.enable_list_objects_optimizations` (off) | vendor intent (an optimisation) and the switch site |
| OpenFGA | `experimentals.pipeline_optimizations` (off) | vendor intent and the switch site |
| OpenFGA | `resolve_node_breadth_limit` (10) | a concurrency bound; the reducers are order-independent |
| OpenFGA | `check.resolution_strategy` (planner) | equivalent resolvers chosen by Thompson sampling; not settable in-process (`WithPlanner` takes an `internal/` type) |
| SpiceDB | `dispatch_cache.enabled` (on) | code: cache keys include `AtRevision` (`internal/dispatch/keys/computed.go:41-53`) |
| SpiceDB | `cluster_dispatch_cache.enabled` (on) | the same keys; only built with a dispatch server (`server.go:426-433`), so inert in-process |
| SpiceDB | `namespace_cache.enabled` (on) | intent (a revisioned schema cache) |
| SpiceDB | `experimental_lookup_resources_version` (lr2) | an alternative implementation of the same API (`permissions.go:483-492`) |
| SpiceDB | `dispatch_chunk_size` (100) | batching; results are unioned (`checkdispatchset.go:92-130`) |
| SpiceDB | `global_dispatch_concurrency_limit` (50) | a concurrency bound |
| SpiceDB | `dispatch.topology` (local) | design intent; not testable in-process (needs at least 2 nodes) |

The margin depends on how strictly the axes are read. On OpenFGA the two shadow axes are preserving by construction, so O2 on them has almost no power to find faults. Without them and the planner, exactly 4 in-process, non-trivial axes remain, and only one of those (pipeline ListObjects) has more than vendor-intent evidence. On SpiceDB, 5 axes are settable in-process and the dispatch cache has code evidence. authz-proof's README reports order-dependent SpiceDB answers with the dispatch cache on; that axis is where O2 would see such a fault, and authz-proof is credited for it.

Two settings were excluded as inert at the pins: OpenFGA's `enable-check-optimizations`, whose `LocalChecker.optimizationsEnabled` field is written but never read (`internal/graph/check.go:57,70-73`), and OpenFGA's `shadow_list_objects`, defined at `config.go:117` with no consumer.

Further classifications from the CVE reproductions:

- OpenFGA `request.consistency` is conditional. HIGHER_CONSISTENCY skips the check cache (`internal/graph/cached_resolver.go:151`) and the iterator caches (`storagewrappers/cached_datastore.go:167-169`), and the documentation says MINIMIZE_LATENCY "might not" reflect a tuple change served from the cache. A sound cache on/off pair uses HIGHER_CONSISTENCY on both sides, or MINIMIZE_LATENCY with no write inside the cache TTL. The `caches_on_higher_consistency` configuration agreed with `default` on all units.
- OpenFGA `resolve_node_limit` (25) is `preserving_modulo_errors`: `internal/graph/check.go:413-415` returns `ErrResolutionDepthExceeded`, so a lower limit can only turn a decision into an error.
- OpenFGA `weighted_graph_check` is conditional, not preserving. The vendor ships a catalogue of known differences between the two Check implementations (`pkg/server/commands/v2breaking/v2breaking.go:1-31,104-117`): self-referential, alias, computed-userset-self-object and ttu_userset userset users, and usersets or wildcards under exclusion. The condition is recorded in the profile.
- Library defaults are not binary defaults. `openfga run` prepends `pipeline_list_objects` (`config.go:871`, `cmd/run/run.go:987`), while an embedded `NewServerWithOpts` starts with no experimentals, which turns the ListObjects pipeline off (`commands/list_objects.go:276-278`). The first run got this wrong. The adapters' `default` configuration mirrors the binary, and `library_default` is kept as a separate configuration.

## Arrow semantics

Read in the source at the pins and confirmed by four probe units (`bench/stage0/nasty/probes/`). Probe `pa` is built so that the two readings of a userset subject give different answers: alice is reachable only if the arrow drops `#member`, and carol only if it expands the userset.

| Tupleset subject | OpenFGA v1.23.0 | SpiceDB v1.57.1 |
|---|---|---|
| (a) userset `T:id#rel` | schema rejected at WriteAuthorizationModel, code 2056 (`typesystem.go:1429-1438`); the parser alone accepts it. The run-time code would strip the relation (`default_resolver.go:172`), but that path is unreachable | accepted. The subject is grouped by `T#rel` (`checkdispatchset.go:68-90,125-129`), then `checkComputedUserset` starts at `rr.ObjectType` only (`internal/graph/check.go:640-646`): the subject relation is dropped and r' is evaluated on object `T:id`; the userset is not expanded. Probe `pa`: alice ALLOW, carol DENY; LookupResources `{d1}` for alice and `{}` for carol; LookupSubjects `{alice}`. All three APIs agree |
| (b) wildcard `T:*` | schema rejected, code 2056 (same rule) | schema rejected at WriteSchema: "wildcard relations cannot be used on the left side of arrows" (`pkg/schema/typesystem_validation.go:101-116`; the transitive walk is at `:322-341`) |
| (c) a type lacking r' | accepted if at least one tupleset type has r' (`typesystem.go:1355-1366`); probe `pd`, where no type has r', is rejected. At run time the tuple is skipped, so that branch is DENY, in Check (`default_resolver.go:172-177`) and in the ListObjects edge builder (`internal/graph/graph.go:241-247`). Probe `pc`: alice DENY, carol ALLOW | accepted, even if no type has r' (probe `pd` → DENY). The branch contributes no members, so DENY, in Check (`internal/graph/check.go:667-680`), the LookupResources reachability graph (`pkg/schema/reachabilitygraphbuilder.go:196-211`) and the query-plan builder (`pkg/query/build_tree.go:353-363`). Probe `pc`: identical to OpenFGA |

Consequences for contracts v3 (D15): a partial arrow target contributes DENY for that branch in both engines, so it became part of the core, with one degenerate difference (OpenFGA rejects a schema where no target type has the relation; SpiceDB accepts it as always DENY). A wildcard tupleset is accepted by neither engine and was removed. A userset tupleset is accepted only by SpiceDB, with drop-the-relation semantics, so it is defined to match SpiceDB and is SpiceDB-only.

## Cross-engine differences

Candidates only, never counted as faults. Source: `bench/stage0/nasty/results/divergences.json`, default configurations.

| # | Unit and queries | OpenFGA | SpiceDB | Class |
|---|---|---|---|---|
| D1 | m2 q2, m5 q3, m5 batch item 3 (unbound condition parameter) | error code 2000 / `validation_error` | COND | representation of COND; relaxation `condition_unbound_is_error` |
| D2 | m3 q1, q3, q4, q6 (cyclic data) | DENY; ListObjects `{f1,f2,f3}`; ListUsers `{alice}` | `FailedPrecondition: max depth exceeded` (default, LR2, LR3); correct answers with the experimental query plan | SpiceDB documents cycles as unsupported; feature `cycles` unsupported |
| D3 | m4 q0–q5 (the same tuple twice, conditioned and unconditioned) | first write wins: a duplicate gets `2017 already exists`; a condition change is rejected even with `on_duplicate=ignore` (Aborted, `pkg/storage/errors.go:44-75`) | TOUCH: last write wins and the caveat is replaced or removed. CREATE: first write wins, the rest get `AlreadyExists` | write semantics. With SpiceDB CREATE, decisions match OpenFGA except bob's check without context (COND against error, which is D1) |
| D4 | m6, all queries (9m7r shape) | model rejected | Check ALLOW; LookupResources `{somesystem}`; LookupSubjects `{specialuser}` (the fixed release matches the fix's test) | feature support (`arrow_tupleset_userset`) |
| D5 | probes pa, pd | model rejected | accepted (semantics above) | feature support |

None of these is an ALLOW against DENY disagreement on a model and state that both engines accept with the same documented semantics.

## Questions left open

These were not put to the maintainers.

1. OpenFGA: is `enable-check-optimizations` intentionally a no-op for Check at v1.23.0, and is `shadow_list_objects` meant to be wired?
2. OpenFGA: is the `v2breaking` catalogue the complete set of differences between the two Check implementations?
3. OpenFGA: apart from collation, is the choice of backend declared answer-preserving?
4. SpiceDB: is "an arrow over a userset subject evaluates r' on the subject's object and ignores the subject relation" the intended semantics, and is it documented?
5. SpiceDB: is the experimental query plan meant to be equivalent to dispatch, including on cyclic data, where it answers rather than erroring?
6. SpiceDB: is the watchable schema cache keyed by revision?

## Reproducing

```sh
python3 -I bench/stage0/nasty/_tools/mk_nasty.py     # 20/20 documents valid (6 units and 4 probes, module and unit each)
git clone --depth 1 --branch v1.23.0 https://github.com/openfga/openfga.git /tmp/zlsrc/openfga
git clone --depth 1 --branch v1.57.1 https://github.com/authzed/spicedb.git /tmp/zlsrc/spicedb
python3 -I docs/profiles/_tools/mk_profiles.py       # validates both profiles and every citation
```

The decisions themselves are reproduced by the adapters' conformance tests (`adapters/openfga/conformance_test.go`, `adapters/spicedb/conformance_test.go`), which compare every recorded decision with the adapter's answer.
