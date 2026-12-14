# Reachability and early false-positive probe

Two questions decided whether the approach was worth building:

- Reachability: do generated units reach the layers where faults are expected, the caches and the query planner?
- False positives: on a small run, are the violations the oracles report explained by missing profile entries, or do they show that an oracle is unsound?

The probe ran on 2026-11-30 against contracts v3, with OpenFGA v1.23.0 at d67ba7b1 and SpiceDB v1.57.1 at 7074da72, in-process with the memory datastore on darwin/arm64. The harness was an early prototype, not kept in the repository. Every number below is copied from a generated file: `bench/stage0/probe/k6_summary.{md,json}`, `bench/stage0/probe/k3_summary.{md,json}`, and the manifests `bench/stage0/probe/manifests/{k6,k3}.manifest.json` (campaigns `c_f056c2d2b8762307` and `c_9184e846c66cf9c2`, run mode `dev`). Raw units and violations were kept outside the repository.

Results in short: caches populate and more than one planner strategy is selected on generated units, on both engines. The false-positive run produced 23 violations in 200 units and no real-bug candidates; all 23 trace to profile entries that were missing or too narrow (19 documented behaviour, 4 oracle over-strength), none to an unsound oracle.

## Set-up

Two generator arms:

- naive: a port of the reference evaluator's test generator, adjusted only so the engines accept the models (no `nil`, pure `this` tuplesets), with 9 sampled queries and a batch. About 10% of units use the extended tier.
- witness-lite: a target verdict realised along the rewrite, plus one single-tuple near-miss unit per base unit. It adds context pairs in both orders with delimiter values, a chain 27 deep on the base or subtracted side, and structure on the subtracted side. The extended share (a partial arrow target, SpiceDB only) is at most 15%; in the false-positive run it was 14 of 100.

Reachability used N=500 units per arm and k=3 repeats, with these configurations:

- OpenFGA: `default` (mirrors `openfga run`), `caches_on`, `iterator_caches`, `library_default` (pipeline off), `weighted_graph_check`.
- SpiceDB: `default` (lr2), `dispatch_cache_off`, `lr3`, `query_plan`.

Two independent measurements were taken. The first is the engines' own state, read in-process. For OpenFGA these are Prometheus registry deltas per query; the planner has no metrics, so its per-key Thompson statistics were read from `Server.planner` by reflection. For SpiceDB they are a per-server registry (`spicedb_cache_*{cache=dispatch}`, `spicedb_dispatch_client_*`) and the response trailers (`dispatchedoperationscount`, `cachedoperationscount`). The second is Go coverage (`go build -cover -coverpkg`) of the cache, planner and LookupResources packages.

Every unit ran per engine in a child process with a 30 s or 12 s wall-clock limit and a 1 GiB memory limit.

## Reachability

Fractions are of units whose model the engine accepted.

| Engine | Layer | Measure | naive | witness-lite |
|---|---|---|---|---|
| OpenFGA | acceptance | model accepted | 82/488 (16.8%) | 428/428 (100%) |
| OpenFGA | check-query cache | ≥1 hit / ≥1 hit in round 1 / ≥1 store | 100% / 100% / 100% | 100% / 100% / 100% |
| OpenFGA | iterator cache (`iterator_caches`) | ≥1 hit | 74/82 (90.2%) | 428/428 (100%) |
| OpenFGA | shared iterator | ≥1 created / ≥1 clone | 90.2% / 0/82 (0%) | 100% / 41/428 (9.6%) |
| OpenFGA | planner, v1 Check (`default`) | ≥1 selection / >1 strategy per unit / >1 for the same key across k | 26.8% / 2/82 (2.4%) / 2.4% | 71.0% / 56/428 (13.1%) / 34/428 (7.9%) |
| OpenFGA | planner, weighted graph | the same three | 32.9% / 3.7% / 1.2% | 93.2% / 68.5% / 7.5% |
| OpenFGA | strategies reached (`default`) | default / weight2 / recursive | 2.4% / 18.3% / 8.5% | 8.2% / 56.5% / 20.8% |
| OpenFGA | coverage | `graph/recursive_resolver.go` / `check/recursive.go` / `graph/weight_two_resolver.go` | 13.0% / 16.7% / 36.5% | 94.2% / 89.1% / 58.5% |
| OpenFGA | coverage | `cached_resolver.go` / `cached_datastore.go` / `shared_iterator_datastore.go` / `listobjects/pipeline` / `reverseexpand` | 85.2 / 81.5 / 81.0 / 63.5 / 32.6% | 83.3 / 82.5 / 82.7 / 63.0 / 32.9% |
| SpiceDB | acceptance | model accepted (default) | 315/500 (63.0%) | 500/500 (100%) |
| SpiceDB | dispatch cache (`default`) | ≥1 hit (registry) / ≥1 cached op in round 1 (trailer) / ≥1 entry added | 100% / 97.1% / 100% | 100% / 100% / 100% |
| SpiceDB | dispatch | ≥1 request with >1 dispatched op (`default`) | 93.7% | 100% |
| SpiceDB | LookupResources paths | lr2 issued / lr3 issued / query-plan dispatch | 93.0% / 93.0% / 90.2% | 100% / 100% / 100% |
| SpiceDB | coverage | `dispatch/caching/caching.go` / `lookupresources2.go` / `lookupresources3.go` / `pkg/query` | 82.3 / 73.4 / 65.5 / 41.1% | 82.8 / 74.3 / 67.1 / 41.8% |

Not reached or not measured:

- OpenFGA's iterator cache never hits under `caches_on`, because the check-query cache answers the repeats first; it needs its own configuration.
- OpenFGA's shared-iterator sharing (clone) is rare, at most 9.6%.
- OpenFGA's pipeline and non-pipeline ListObjects are told apart only by configuration and coverage, with no per-query counter.
- SpiceDB's `cluster_dispatch_cache` and `dispatch.topology` are inert in-process.
- SpiceDB's "local only or dispatched" is measured only as the trailer's dispatch count per request.
- Planner choices depend on wall-clock latency (Thompson sampling), so counts move slightly between runs even though inputs are seeded.

The generator comparison shows up on OpenFGA only. Witness-lite reaches the planner in 71.0% of accepted units against 26.8%, and selects more than one strategy in 13.1% against 2.4%. It covers the recursive resolvers at 94.2% against 13.0% (v1) and 89.1% against 16.7% (v2). Of the naive units OpenFGA sees, 83% are rejected outright: 259 by the typesystem (code 2056) and 147 because the model language cannot express a nested or repeated `this`. SpiceDB shows no gap: both arms saturate its dispatch cache and LookupResources paths.

## Early false positives

100 witness-lite units per engine, k=3.

| Engine | Comparisons (O1 / O2 / O2-repeat / O3 / O4) | Violations | Real-bug candidates | Documented behaviour | Oracle over-strength | Other |
|---|---|---|---|---|---|---|
| OpenFGA | 1028 / 15900 / 33744 / 794 / 5826 | 4 (all O2) | 0 | 0 | 4 | 0 |
| SpiceDB | 1022 / 8116 / 18088 / 721 / 5480 | 19 (O2 3, O2-repeat 1, O4 3, harness timeouts 12) | 0 | 19 | 0 | 0 |

Every violation was inspected by hand; the generated table is `k3_summary.md`.

- C1: an OpenFGA chain deeper than 25 levels on the base or subtracted side. The v1 Check stops at `resolve_node_limit` (error 2002), while the weighted-graph Check returns the reference verdict. This is an error against an answer, never ALLOW against DENY.
- C2 to C4: all 19 SpiceDB violations are on 3 units whose generated data has a cycle in group membership, which SpiceDB documents as unsupported. The outcomes split between error and answer, or time out, depending on configuration, concurrency or repeat.
- O1 against the v3 reference: 0 disagreements in 2,050 comparisons. 160 context-carrying queries were skipped, because the reference ignores request context.
- The later false-positive threshold (fewer than about 1 false positive per 3 true findings) cannot be evaluated, because there were 0 true findings. Every false positive would be removed by one of the profile edits below.

One robustness observation on a current SpiceDB release was set aside under the disclosure rules in `docs/facts.md`. In `k6_summary`, time-limit and memory-limit rejections are merged into one row for that reason.

## Profile edits that followed

| # | Profile | Edit | Removes |
|---|---|---|---|
| P-1 | spicedb | `features.wildcard_via_userset: unsupported`. A type restriction `T#r` whose `r` transitively includes a wildcard is rejected ("wildcard relations cannot be transitively included") | generator rejections (6 of 40 witness-lite units in development) |
| P-2 | openfga | `experimentals.weighted_graph_check`: compare only when both sides answer (it is also modulo `resolve_node_limit`) | C1 (4) |
| P-3 | spicedb | new `features.cycles: unsupported`; widen the `cycle_is_error` relaxation from `check` to every API and oracle family (O2, O2-repeat, O3, O4), including time exhaustion; route cyclic-data units away from SpiceDB O2 and O4 | C2 to C4 (19) |
| P-4 | openfga | `features.this`: the model language accepts a direct type restriction once per relation, and only as the first operand, so the adapter emits the protobuf model rather than the DSL | 147 naive rejections and one commute-rewrite rejection |
| P-5 | openfga | record the typesystem rejections (2056: "invalid userset rewrite definition", "no entrypoints", "potential loop") as generator constraints | 259 naive rejections |
| P-6 | spicedb | `features.permission_cycle: unsupported` (schema validation: "there exists a cycle in permissions") | 96 naive rejections |

## Design changes that followed

- Generator: witness-lite is what reaches the OpenFGA planner, so it became the base distribution. The id-reuse step had created cyclic data by accident (all of C2 to C4); cyclic data became an explicit knob, routed by P-3. The deep chain is emitted on both sides.
- Oracles: every comparison got an error-versus-answer lattice, where limit and cycle errors relax but ALLOW against DENY never does. A per-request error and a per-item error compare as equal. O1 needs condition evaluation in the reference before it can cover context pairs.
- Adapters and runner: engines run in child processes with memory and time limits, and the in-process defaults mirror the engine binary's experimentals.

## The CVE subject table

The same review classified 13 historical advisories by fault locus and by the oracle families expected to catch them. "Measured" rows come from the hand reproductions in `bench/authzbugbench/stage0/`; "expected" rows are derived from the preconditions in `bench/authzbugbench/stage0/s_to_v.md` and were never replayed. Rows 5, 6, 8, 9, 12 and 13 need conditions or contextual tuples, which the reference does not evaluate.

| # | Subject | Engine | Locus | Oracle label | Source |
|---|---|---|---|---|---|
| 1 | CVE-2026-33729 | OpenFGA | cache key | O2 (cache) + O3 | measured |
| 2 | CVE-2025-65111 (GHSA-9m7r) | SpiceDB | enumeration | O3 + O4-directional | measured |
| 3 | CVE-2024-31452 | OpenFGA | exclusion × cycle | cycle trigger: O1 or cross-engine only; depth variant: O2 (limit) + O3 + O4 | measured |
| 4 | CVE-2024-42473 | OpenFGA | planner fast path | O1, O2-repeat | expected (precondition) |
| 5 | CVE-2024-56323 | OpenFGA | cache key (contextual tuples) | O2 (check-query cache) | expected |
| 6 | CVE-2025-46331 | OpenFGA | cache × cycles | O2 (cache), O2-repeat (TTL) | expected |
| 7 | CVE-2025-48371 | OpenFGA | contextual-tuple read path | O1, O3 | expected |
| 8 | CVE-2025-64751 | OpenFGA | wildcard × conditions | O1 | expected |
| 9 | CVE-2026-34972 | OpenFGA | BatchCheck dedup key | O3 (Check ⇔ BatchCheck) | expected |
| 10 | CVE-2026-55170 | OpenFGA | storage collation | O2 (backend; not in-process) | expected |
| 11 | GHSA-5278-rrxc-mgf7 | OpenFGA | pipeline streaming | O2 (pipeline axis) + O3 | expected |
| 12 | CVE-2025-49011 | SpiceDB | caveats × arrows | O1, O4 | expected |
| 13 | CVE-2026-46668 | SpiceDB | cache key × caveats | O3 (CheckBulk / LR3), O2 (lr3) | expected |
