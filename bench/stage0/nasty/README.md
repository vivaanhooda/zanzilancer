# Hand-written models for the engine settings study

Hand-written `zl-ir/2` modules (`<n>_<name>.ir.json`) and units (`<n>_<name>.unit.json`), generated and validated by `_tools/mk_nasty.py` (`python3 -I bench/stage0/nasty/_tools/mk_nasty.py`). The units were later migrated to `zl-unit/3` (see `../stage0_units_v3_migration.md`). All units are `generator="handwritten"`.

| # | Unit | Tier | `derived_from_bug` | What it stresses |
|---|---|---|---|---|
| 1 | `1_exclusion_under_arrow` | portable | false | arrow onto an exclusion; exclusion of two arrows |
| 2 | `2_conditioned_wildcard` | portable | false | `user:* with level_ok` alongside `user` and `group#member` |
| 3 | `3_recursion_depth3` | portable | false | 3-hop TTU hierarchy with a data cycle + 3-hop self-referential `group#member` cycle |
| 4 | `4_duplicate_contradictory_tuples` | portable | false | the same tuple twice; conditioned vs unconditioned, in both orders |
| 5 | `5_batch_duplicates` | portable | false | the same check in one batch with different and repeated contexts |
| 6 | `6_ghsa_9m7r_shape` | extended (`arrow_tupleset_userset`, `arrow_target_partial`) | true (GHSA-9m7r-g8hg-x3vr); replay only, never blind | the 9m7r trigger shape |

`probes/` holds four extended-tier arrow-walk probes (userset or wildcard tupleset, partial or absent r'), all with `derived_from_bug=false`.

`results/` and `probes/results/` hold the study's outputs: per-unit decisions for every engine and configuration, the round-trip table, and the divergence candidates. Unit ids use the canonical form of `core/ir.Canonicalize`, and `core/ir` tests check them.
