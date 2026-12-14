# Decisions

The decisions that shaped ZanziLancer, with the reason for each. Code comments refer to them by number, for example "(D19)". Numbers that are missing were retired.

## Contracts and data

D1. Fixed contracts for every exchanged document. The formats shared between parts of the system live in `contracts/`: JSON schemas, the SQLite store schema, the Go adapter interface and the read API. Go and Python mirror them, and tests check the mirrors against the examples. A contract is not changed in place; a change in meaning gets a new version directory, which is why `contracts/` holds v1, v2 and v3.

D8. Contracts v2. A fixture store could lose its "fixture" label; v2 closes that hole and makes the adapter interface type-safe. It also splits the model language into a portable tier, which every engine accepts, and an extended tier for shapes only some engines accept. The split is needed because a real SpiceDB advisory (GHSA-9m7r-g8hg-x3vr) uses such a shape.

D15. Contracts v3. A unit's id no longer sorts tuples, because the engines resolve duplicate writes by order, so order carries meaning. The shape hash no longer depends on the seed, so identical tests from different seeds deduplicate. Several arrow rules were settled by reading both engines' source code; `docs/research/engine-settings.md` has the evidence.

## Building the system

D2. Reference first. The reference evaluator was built against the contracts from the start, because the early feasibility checks needed it. The first engine harnesses were throwaway prototypes and are not kept in the repository; the results they produced are in `bench/stage0/`.

D3. One repository, with disclosure material kept outside it. Details of unfixed engine faults never enter this repository.

D4. Front ends read only through the read API. Nothing outside the runner opens a result store. Every response says whether its data is live, a replay of a recorded run, or a development fixture, and the API never returns a discrepancy that has not been cleared for publication.

D7. Apple Silicon first. Everything builds natively on arm64 with no cgo, and tests run with the engines embedded in the test process by default. Old engine versions without an arm64 image are built from their git tag rather than emulated, because emulation distorts the cache timing some oracles depend on. At most two engine containers and one database run at once, which fits a 16 GB laptop.

D16. Containers for history, in-process for the rest. Replays of old, vulnerable versions talk to pinned container images through the engines' public APIs. Everything else embeds the current releases.

D17. Shared interfaces and record types. The Go interfaces between the generator, planner, executor and oracles are written down in `docs/design/interfaces.md`, and the record types every package exchanges live in `core/ir`.

D18. Oracle interface. Oracles receive the campaign context and the engine profile. They return discrepancies plus measurements that are not violations, such as skipped comparisons. A profile with an unknown relaxation is rejected at startup.

D19. Runner rules. Worker time and memory limits are recorded in every manifest. Hitting a limit is a harness error, never an engine answer, and harness errors are never oracle inputs. Configuration axes that are equivalent only under a condition are varied only when a test meets that condition. Queries that must share a cache run in the same worker, after the base queries.

D20. SpiceDB baseline. SpiceDB's default "minimize latency" reads may legitimately be slightly stale, so campaigns use fully consistent reads as their baseline.

D24. Engine refusals. When an engine refuses a model or a write, the unit is counted as not accepted rather than as a failure. SpiceDB's dispatch cache is tested both on and off; the reference comparison is never restricted to one cache setting, because the cache is the kind of layer where faults are expected.

D27. Runner details. Fixed baseline settings, such as SpiceDB's fully consistent reads, are recorded in the manifest. One engine per campaign. Real engines run on the wall clock; the toy engine uses an injected clock.

## Scope and claims

D9. What is new and what is not. Generating authorization models and checking an engine against an independent reference has been done before, by authz-proof for SpiceDB and by SpiceDB's own property tests. ZanziLancer does not claim that. Its contribution is using configuration and state as oracles across more than one engine, and evaluating the oracles against the published fault record. authz-proof had also noticed a cache-order symptom in SpiceDB, and that is credited wherever the related finding is mentioned.

D12. Counting undisclosed findings. While a finding is not yet public, the repository reports at most a count by oracle family and fault class.

D13. Compute budget. The original replay protocol needs far more machine time than a laptop provides. Time budgets per subject come from a measured pilot and are fixed in the analysis plan before any final campaign. No comparison uses fewer than 10 seeds.

D14. Third-party files. Copyrighted papers and similar files stay out of the repository and are cited by DOI or URL.

D22. Generator features inspired by known bugs. Some generator features were inspired by historical bugs. They can be switched off as one group (the `_nohist` arms), replay results are reported with them off first, and the generator is never tuned to a specific CVE that is then counted as found.

D23. Undefined answers. Some models have no logically defined answer for some questions, when negation runs through a cycle. The reference answers "undefined" there, using well-founded semantics. An engine answering ALLOW to an undefined question counts as a fault only where the engine's own code or documentation promises to refuse. This rule was designed after seeing CVE-2024-31452, so it is never presented as independent evidence.

D25. Small rulings. An undefined item returned in a list is an over-report, not a false ALLOW. Context keys that a condition does not declare are allowed, and each engine profile records how the engine treats them.

D26. A profile speaks only for its versions. An engine profile is trusted only for the versions it was written for. Older images get no promises they did not make, and reported replays of a version outside its profile's range are refused.

D28. After the first validation run fell short. Run 1 stays the reported result. Any later change to the tester is general, never aimed at a particular planted fault. A second run would be judged on the original 30 faults, plus ten new held-out faults committed only as a fingerprint before the run, to show whether the changes overfit. The second run was not carried out.
