# Benchmarks

`authzbugbench/` holds historical authorization bugs reproduced by hand: the vulnerable and fixed engine versions, the exact requests, the logs, and which oracles catch each one. They are replay material only. Every unit derived from them is listed in `authzbugbench/stage0/denylist.sha256.proposed` so that a blind run cannot pick one up by accident.

`seeded_faults/` describes the 30 faults planted in the toy engine (`adapters/toy`) that are used to check the tester itself.

`stage0/` has the small hand-written models used to compare the two engines at the start, and the summaries of the first reachability and false-positive probes.

`stage0_units_v3_migration.md` records how the early test units were moved to the v3 contract format.
