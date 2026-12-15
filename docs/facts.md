# Facts and their sources

This is the list of numbers quoted in the README and the other documents. Each row names the file the number comes from. The source file is authoritative: if the two ever disagree, the source file is right and this list is out of date.

| What | Value | Source |
|---|---|---|
| Engines tested | OpenFGA v1.23.0 and SpiceDB v1.57.1, the latest releases when the settings study ran, plus older versions in containers for the CVE replays | `docs/profiles/*.profile.json`, `adapters/` |
| Historical semantic advisories studied | 13. Eight of them sit in caches, batching, streaming, enumeration or storage backends rather than in the core rules (one rater) | `bench/authzbugbench/stage0/s_to_v.md` |
| CVEs reproduced by hand | 3. The oracles flag two of them: CVE-2026-33729 (configuration and cross-API checks) and GHSA-9m7r-g8hg-x3vr (cross-API checks and model rewrites). The third, the cycle trigger of CVE-2024-31452, is missed by every oracle | `bench/authzbugbench/stage0/k2_memo.md` |
| Reference evaluator against brute force | 1,200 random instances, 163,335 queries, no disagreements. All 8 deliberately broken versions of the evaluator were caught. 99.0% statement coverage | `core/semantics/testdata/bruteforce_run.txt`, `core/semantics/testdata/evidence/cover_report.txt` |
| Well-founded extension | 2,603 instances with negation through a cycle, 344,889 facts, no disagreements with an independent checker. 10 of 10 broken versions caught | `core/semantics/testdata/evidence/wf_unfounded.txt`, `wf_mutants.txt` |
| Oracle soundness | 5,200 generated units against three styles of correct engine, no false discrepancies | `core/oracles/testdata/soundness.txt` |
| Oracle sensitivity | 34 injected faults; every predicted detection happened | `core/oracles/testdata/detection_matrix.txt` |
| Reachability | Generated tests hit both engines' caches in every accepted unit. Witness-directed generation reaches OpenFGA's planner in 71.0% of accepted units, against 26.8% for naive generation, and covers 94.2% of the recursive resolver against 13.0% | `bench/stage0/probe/k6_summary.md` |
| Early false-positive probe | 23 violations in 200 units, all traced to missing or too-narrow profile entries, none to an unsound oracle | `bench/stage0/probe/k3_summary.md` |
| Seeded-fault validation, run 1 | 13 of 30 planted faults detected in the `full` arm, against a target of 24 set before the run. 0 false positives in 38.8 million comparisons over all arms. 16 of the 17 misses are generator reach: no unit made the faulty engine answer differently | `experiments/results/seeded-validation-run1/REPORT.md`, `summary.json` |
| Generator | 10,000 units per arm, all valid against the schema; every pairwise combination of shape features (667 of 667) covered | `core/generate/testdata/evidence/` |

## Engine findings

ZanziLancer found faults in the then-latest releases under default settings. They have been reported to the vendors. They are described here, and everywhere else in the repository, by engine, layer and symptom only.

| Finding | Engine | Description |
|---|---|---|
| A | SpiceDB | The order in which questions are asked can change an answer, through the dispatch cache. A third party (authz-proof) had publicly noticed the symptom; the cause was traced independently |
| B | OpenFGA | The same question on unchanged data can get different answers on repeated asks |
| C | SpiceDB | A schema the engine accepts can make evaluation use memory without bound |

A fourth candidate turned out to be intended behaviour of an experimental SpiceDB mode. The machine-readable version is `docs/design/findings_public.json`.

## Disclosure rules

- Findings are described by engine, layer and symptom. No models, tuples, query sequences, seeds or reproducers for them are committed.
- Demonstrations use public, fixed bugs (CVE-2026-33729, GHSA-9m7r-g8hg-x3vr) or the seeded-fault toy engine.
- `scripts/leak-guard.sh` rejects paths named `disclosure/` or `quarantine/`, files named `*.poc.*`, and the embargo marker. It runs in CI and in the pre-commit hook.
- Prior work is credited by name: authz-proof, Cedar's verification-guided development, SpiceDB's consistency and property tests, and OpenFGA's shadow resolver.
