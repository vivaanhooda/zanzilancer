# Seeded faults

Thirty switchable faults of the toy engine (`adapters/toy`). Each one is a single `if` at one site, off by default. They exist to validate the tester before it is pointed at real engines.

These are validation material only. Every trigger unit has `derived_from_bug=true` and is never fed to a generator or a blind run. `denylist.sha256.proposed` lists the files for `bench/denylist.sha256`. Campaigns with a fault on use `run_mode=validation` and name the fault in `seeded_fault_set`.

## Files

- `catalogue.json`: id, mechanism, `modelled_on`, `fidelity`, site, expected families and trigger for each fault. `catalogue.go` loads it.
- `triggers/<id>.unit.json`: one hand-written `zl-unit/3` per fault, written in `define_test.go`.
- `evidence/trigger_matrix.json`: the answer with the fault off and on, and the axes along which the faulty engine contradicts itself. No oracle is involved.
- `evidence/no_fault_agreement.json`: all faults off, toy engine against `core/semantics`, every unit under all 144 configurations.

## The faults

`fidelity` is how close a fault is to its advisory: direct is the advisory's mechanism, variant is the same site with another key or condition, analogue is the same class of mistake at another site, and class means there is no advisory in the seed set. Families are predictions made before any oracle ran.

| # | Fault (`fault.<id>`) | In one line | Modelled on | Fidelity | Site (`adapters/toy/`) | Expected |
|---|---|---|---|---|---|---|
| SF-01 | `cache_key_omits_context` | the decision-cache key leaves out the request context | CVE-2026-33729 | variant | `cache.go:contextKey` | O2, O3 |
| SF-02 | `cache_key_narrows_context` | the key keeps only the context fields of the node's own conditions and forgets those reached through usersets and arrows | CVE-2026-33729 | variant | `cache.go:cacheKey` | O2, O3 |
| SF-03 | `cache_key_delimiter_collision` | context strings enter the key unescaped, so a value can imitate the next field | CVE-2026-33729 | direct | `cache.go:contextKey` | O2, O3 |
| SF-04 | `cache_partial_cycle_result` | the provisional result of a subproblem inside a data cycle is cached | CVE-2025-46331 | direct | `topdown.go:eval` | O1, O2, O3 |
| SF-05 | `cache_key_omits_contextual_condition` | contextual tuples enter the key without their condition and its context | CVE-2024-56323 | direct | `cache.go:contextualKey` | O2, O3 |
| SF-06 | `cache_key_list_structure_lost` | the context hash of batch and list requests flattens lists, so list boundaries are lost | CVE-2026-46668 | variant | `cache.go:contextKey` | O2, O3 |
| SF-07 | `cache_key_omits_revision` | the key leaves out the revision, so a decision outlives a write within the cache TTL | none | class | `cache.go:cacheKey` | O1, O2, O5 |
| SF-08 | `cache_key_drops_subject_relation` | the key renders a userset subject T:id#r like the object subject T:id | CVE-2026-33729 | analogue | `cache.go:subject` | O1, O2, O3 |
| SF-09 | `contextual_restriction_ignored` | the contextual-tuple reader does not apply the subject restriction of the wildcard read, so a contextual userset tuple passes as `T:*` | CVE-2025-48371 | direct | `reader.go:readWildcard` | O1, O3 |
| SF-10 | `unconditioned_wildcard_honoured` | a stored unconditioned `T:*` is honoured although the relation now admits `T:*` only with a condition | CVE-2025-64751 | direct | `reader.go:readWildcard` | O3 |
| SF-11 | `case_insensitive_subject_id` | the point-lookup path compares subject ids case-insensitively | CVE-2026-55170 | direct | `store.go:tuplesFor` | O1, O3 |
| SF-12 | `wildcard_matches_userset_subject` | `T:*` also matches a userset subject T:id#r | CVE-2025-48371 | analogue | `reader.go:readWildcard` | O1, O3 |
| SF-13 | `reverse_index_ignores_delete` | deletes do not reach the reverse index that feeds ListObjects | none | class | `store.go:reverseLive` | O1, O3, O5 |
| SF-14 | `subtract_cycle_is_empty` | a cycle met below a subtract operand makes the operand empty | CVE-2024-31452 | direct | `topdown.go:expr` | O1, O2 |
| SF-15 | `subtract_depth_error_is_empty` | a depth-limit error below a subtract operand is dropped (the d-triggers of the CVE-2024-31452 reproduction) | CVE-2024-31452 | variant | `resolve.go:resolve` | O1, O2, O4 |
| SF-16 | `caveated_arrow_branch_lost` | an arrow stops after its first caveated tupleset tuple | CVE-2025-49011 | direct | `topdown.go:expr` | O2 |
| SF-17 | `strategy_b_inlines_exclusion_base` | strategy B inlines an arrow target's exclusion and keeps only the base operand | CVE-2024-42473 | direct | `fixpoint.go:equation` | O1, O2 |
| SF-18 | `strategy_b_single_pass` | strategy B evaluates a cyclic component once instead of to convergence | CVE-2025-46331 | analogue | `fixpoint.go:evalFixpoint` | O1, O2 |
| SF-19 | `planner_shape_key_omits_type` | plans are shared between equally named relations of different types, so a direct-lookup plan is used where it does not apply | CVE-2024-42473 | analogue | `planner.go:shape` | O1, O2 |
| SF-20 | `batch_drops_item_context` | BatchCheck evaluates items under the batch context only | CVE-2026-34972 | variant | `batch.go:batchItemQuery` | O3 |
| SF-21 | `batch_dedupe_list_collision` | the within-batch dedupe key renders list elements unquoted, so ["p,q"] equals ["p","q"] | CVE-2026-34972 | direct | `batch.go:batchKey` | O2, O3 |
| SF-22 | `batch_dedupe_misaligned_fanout` | a duplicate batch item is given the result at its first occurrence's request position | CVE-2026-34972 | variant | `batch.go:batchCheck` | O1, O2, O3 |
| SF-23 | `list_objects_first_entrypoint_only` | reverse expansion follows one entry point per target relation and drops the arrow branch that reaches it again | GHSA-9m7r-g8hg-x3vr | direct | `listobjects.go:reverseExpand` | O1, O3, O4 |
| SF-24 | `list_objects_intersection_unverified` | candidates of an intersection are returned without the Check they need | GHSA-5278-rrxc-mgf7 | analogue | `listobjects.go:listObjects` | O1, O3 |
| SF-25 | `list_objects_stream_fail_open` | the streaming pipeline returns the base value when the subtract stage fails | GHSA-5278-rrxc-mgf7 | direct | `listobjects.go:verifyStaged` | O1, O2, O3 |
| SF-26 | `list_objects_page_boundary_drop` | the next page starts after the candidate named by the continuation token | GHSA-9m7r-g8hg-x3vr | analogue | `listobjects.go:listObjects` | O1, O2, O3 |
| SF-27 | `list_subjects_wildcard_exclusion_lost` | concrete subjects covered by a wildcard are not checked again, so exclusions do not apply to them | GHSA-5278-rrxc-mgf7 | analogue | `listsubjects.go:listSubjects` | O1, O3 |
| SF-28 | `list_subjects_visited_key_omits_object` | forward expansion visits each relation for one object only | GHSA-9m7r-g8hg-x3vr | analogue | `listsubjects.go:forwardExpand` | O1, O3 |
| SF-29 | `revision_token_ignored` | an at_least_as_fresh read is served by a replica that has not caught up with the token | none | class | `engine.go:revisionFor` | O5 |
| SF-30 | `exact_snapshot_reads_head` | an at_exact_snapshot read runs at the head revision | none | class | `engine.go:revisionFor` | O5 |

Further details:

- The reference does not evaluate conditions, so O1 is not expected for faults that only show on conditioned data (SF-01, 02, 03, 05, 06, 16, 20, 21).
- SF-06: IR condition parameters are flat lists, so the nested-list collision of CVE-2026-46668 is modelled as lost list boundaries between two list parameters.
- SF-10 needs an `update_model` op after the write. A unit without one cannot detect it.
- SF-15 and SF-25 show as an answer where the correct engine reports a depth error (`resolve_limit=25`). At `resolve_limit=100` the correct answer is "blocked".
- SF-29 and SF-30 only show on queries with `at_least_as_fresh` / `at_exact_snapshot` and a token.

## Running the validation

The campaign in `experiments/campaigns/seeded-validation/` does this. For each `f` in `catalogue.json`: run the generated units on `toy.New()` with the planned configurations plus `{"fault.<f.id>": true}` in every one, then read the detecting families from the discrepancies. With no fault key, the same run measures false positives per family. The `seeded_faults` store table takes `id`, `mechanism`, `modelled_on` and `expected_families` unchanged.

Do not count `TestFaultsOnGeneratedUnits` as detection: it compares against the fault-free engine, which no oracle has.

## Reproduce

```
go test ./adapters/toy ./bench/seeded_faults
ZL_TOY_FULL=1 go test ./adapters/toy -run TestNoFaultAgreement -timeout 60m -v   # rewrites no_fault_agreement.json
go test ./bench/seeded_faults -update                                            # rewrites the JSON from define_test.go
```
