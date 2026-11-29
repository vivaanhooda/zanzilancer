# Early units: migration to `zl-unit/3` (contracts v3, D15)

The table below comes from `python3 -I scripts/migrate_units_v3.py`. With `--check` the script exits non-zero if any covered unit is not migrated.

Per unit:

- `unit_version` and `module.ir_version` are bumped to `/3`;
- `ir_tier` and `provenance.extended_features` are computed by `core/ir.Typecheck` (Extended mode);
- `unit_id` is re-derived with the v3 canonical form, which never reorders tuples.

Nothing that affects semantics changed. The script asserts that module (apart from `ir_version`), tuples, opseq, queries and `admitted_stratified` are equal before and after. Every migrated unit validates against `contracts/v3/unit.schema.json` and passes `core/ir.TypecheckUnit`.

## Id table

| file | old version | old id | new id | tier | features | status |
|---|---|---|---|---|---|---|
| `bench/authzbugbench/stage0/cve-2024-31452/unit.json` | zl-unit/1 | `u_e08664656e45f967` | `u_08875cfeb9180537` | portable | — | MIGRATED |
| `bench/authzbugbench/stage0/cve-2024-31452/unit_depth_d1.json` | zl-unit/1 | `u_3102b7cfdfc735a7` | `u_e2bc06fa35f3ab5a` | portable | — | MIGRATED |
| `bench/authzbugbench/stage0/cve-2024-31452/unit_depth_d2.json` | zl-unit/1 | `u_a796dafc7a2cf47c` | `u_7898051fc750fa18` | portable | — | MIGRATED |
| `bench/authzbugbench/stage0/cve-2026-33729/unit.json` | zl-unit/1 | `u_4f73b384f88c46ce` | `u_794fd20339809301` | portable | — | MIGRATED |
| `bench/authzbugbench/stage0/ghsa-9m7r-g8hg-x3vr/unit.json` | zl-unit/1 | `u_24040c63cfb5c31f` | `u_1e1758bc25d4e601` | extended | `arrow_target_partial`, `arrow_tupleset_userset` | MIGRATED |
| `bench/stage0/nasty/1_exclusion_under_arrow.unit.json` | zl-unit/2 | `u_ce953cb522343680` | `u_fb8aa3ae0315f8f8` | portable | — | MIGRATED |
| `bench/stage0/nasty/2_conditioned_wildcard.unit.json` | zl-unit/2 | `u_320ba8d239f4d633` | `u_9df59a7a979765d2` | portable | — | MIGRATED |
| `bench/stage0/nasty/3_recursion_depth3.unit.json` | zl-unit/2 | `u_12799488eaa258cc` | `u_f12fcf4bf35b4cea` | portable | — | MIGRATED |
| `bench/stage0/nasty/4_duplicate_contradictory_tuples.unit.json` | zl-unit/2 | `u_3da5881477d690d7` | `u_e35b46dd5cc53bc4` | portable | — | MIGRATED |
| `bench/stage0/nasty/5_batch_duplicates.unit.json` | zl-unit/2 | `u_609849aa658073ce` | `u_5d05d23788935862` | portable | — | MIGRATED |
| `bench/stage0/nasty/6_ghsa_9m7r_shape.unit.json` | zl-unit/2 | `u_ed1f5657e02e9bdb` | `u_292ccca4483c08ba` | extended | `arrow_target_partial`, `arrow_tupleset_userset` | MIGRATED |
| `bench/stage0/nasty/probes/pa_arrow_tupleset_userset.unit.json` | zl-unit/2 | `u_2be3b9c8c515a42d` | `u_b2e110631dcfd3fd` | extended | `arrow_tupleset_userset` | MIGRATED |
| `bench/stage0/nasty/probes/pb_arrow_tupleset_wildcard.unit.json` | zl-unit/2 | `u_fb98cc917a81b141` | — | — | — | SKIPPED: rule 2 at types[doc].relations[view].expr: arrow(parent,viewer): tupleset "parent" admits wildcard folder:* (removed in v3, ill-formed in every tier) |
| `bench/stage0/nasty/probes/pc_arrow_target_partial.unit.json` | zl-unit/2 | `u_43bd93034b92c5bf` | `u_ba64f7f99d0c3bb8` | extended | `arrow_target_partial` | MIGRATED |
| `bench/stage0/nasty/probes/pd_arrow_target_absent.unit.json` | zl-unit/2 | `u_b5114d0d7481f54f` | `u_7144c54c2315a94c` | extended | `arrow_target_partial` | MIGRATED |

The old ids were already canonical under v3 (`core/ir/testdata/stage0_unit_ids.txt` recorded 15/15 before migration). The new ids differ only because the migrated documents themselves changed: version strings, `ir_tier` and `extended_features`.

`6_ghsa_9m7r_shape` keeps the features it had in the settings study. `core/ir` now counts a userset tupleset entry whose type lacks r' as `arrow_target_partial` too, because v3 drops the relation and evaluates r' on `T:id`. `pb_arrow_tupleset_wildcard` is ill-formed in v3, since `arrow_tupleset_wildcard` was removed. It stays a `zl-unit/2` file as history and gets no v3 id.

## Reference verdicts

`core/semantics/testdata/stage0_verdicts.txt` records the reference answer to all 70 queries of the 15 units. It is identical before and after the migration (`TestStage0Verdicts`). Compared with the v2 reference at `b6e093f` (`core/semantics/testdata/evidence/stage0_verdicts_v2.txt`), only the arrow-over-userset-tupleset units changed. That change is intended (D15, change 6):

| Unit | v2 reference | v3 reference | Why |
|---|---|---|---|
| `bench/authzbugbench/stage0/ghsa-9m7r-g8hg-x3vr/unit.json` (4 queries) | `unsupported_feature` | `[system:somesystem]`, ALLOW, `[special_user:specialuser]`, `[system:somesystem]` | `arrow_tupleset_userset` is now defined. These equal the truth recorded in the unit (witness_target ALLOW; "truth [system:somesystem]") |
| `bench/stage0/nasty/6_ghsa_9m7r_shape.unit.json` (5) | `unsupported_feature` | ALLOW, `[system:somesystem]`, ALLOW, `[system:somesystem]`, `[special_user:specialuser]` | same shape |
| `bench/stage0/nasty/probes/pa_arrow_tupleset_userset.unit.json` (5) | `unsupported_feature` | ALLOW, DENY, `[doc:d1]`, `[]`, `[user:alice]` | relation dropped, r' on `T:id` |
| `bench/stage0/nasty/probes/pb_arrow_tupleset_wildcard.unit.json` (2) | `unsupported_feature` | ill-formed (not migrated) | wildcard tuplesets removed in v3 |

The other 54 query answers are identical in v2 and v3. They include the four witness targets of the CVE reproductions: 31452 is non-stratified, d1 and d2 are DENY, and 33729 is COND because the reference does not evaluate conditions.
