# Related-work search

Before building the system, a search tested the premise that no existing approach combines three things for Zanzibar-style engines:

1. generation over the model space (models and data, not only data for a fixed model);
2. an oracle that does not take the engine's own Check or a hand-written expectation as ground truth;
3. systematic exercise of stateful and configuration dimensions: caches and their keys, strategy selection, backends, batching, enumeration with pagination and streaming, and revisions.

Each candidate was scored 0 (none), 1 (partial) or 2 (full) on each dimension.

## Outcome

The premise held only in part, and the project's claim was narrowed accordingly.

One public tool already does randomized semantic testing of a Zanzibar engine with an oracle comparable to O1: authz-proof (October 2026). It generates random schemas, uses an independent reference evaluator, and cross-checks SpiceDB. SpiceDB's maintainers have, since October 2025, generated schemas for property tests that compare the classic evaluator with the query planner, and an external Clingo-based oracle is under review (PR 3500). So the claim that no approach combines dimensions 1 and 2 is false in the sources searched. The combined claim, all three dimensions across engines and evaluated against the fault record, still had no match, and the project continued on that narrower claim (decision D9).

The three closest works:

| Work | Scores (1/2/3) | Assessment |
|---|---|---|
| authz-proof (GitHub, 2026-10) | 2/2/1 | Generated models, an independent reference and a cross-check against a real engine. It covers one engine (SpiceDB, memory datastore), holds configuration fixed with the cache disabled to get clean agreement, has no strategy, backend, pagination or revision axes, no conditions or caveats, no fault-history evaluation, and is not peer-reviewed |
| SpiceDB in-repo property tests (PRs 2652, 3385, 3396, 3515 merged; 3404, 3477, 3500 open) | 2/0→2/1 | Merged code uses the classic `DispatchCheck` as ground truth, and its generator excludes caveats, wildcards and expiration. If PR 3500 merges onto these generators, SpiceDB alone reaches 2/2/1 |
| OpenFGA cross-API harness (PRs 3345, 3350, 3356, 3420) | 2(S)/1/1 | The harness itself is not public, only its pull-request descriptions; the oracle is cross-API only, on one engine. It does show that random-model cross-API testing finds real OpenFGA bugs in 2026 |

Other work credited: the AWS ICSE 2025 paper (a Dafny engine with differential and shadow testing), Cedar's verification-guided development, COMPSAC 2026 metamorphic testing of RBAC, the Daoudagh et al. line on testing XACML engines, and Mozi, differential query plans, distributed-mode DBMS testing and cross-rule Datalog testing as precedents for configuration and strategy differentials. `docs/related-work.md` discusses all of them.

## What ZanziLancer claims instead

1. Configuration and state as oracles across engines: caches and their keys, strategy flags, backends, batching, pagination and streaming, revisions and consistency modes, treated as pairs that must give equal answers. This is the axis authz-proof deliberately switched off, and the one where its single SpiceDB observation lies.
2. Portability: one engine-independent representation and reference covering at least two engines, including conditions and wildcards in the representation.
3. Operation sequences and revisions with an external oracle.
4. An empirical study against the published fault record, with per-family detection results and a generator ablation. None of the works found evaluates against the published CVE record.

## Method and gaps

- The search covered Crossref and OpenAlex metadata, arXiv, GitHub repository and pull-request search, vendor repositories read at pinned commits, and general web search. Every bibliographic entry used in `docs/related-work.md` was checked against its publisher-deposited Crossref record or, where there is no DOI, against the publisher's page.
- ACM DL, IEEE Xplore, Google Scholar, dblp, ProQuest and Semantic Scholar were not searched natively. They were reached only through site-restricted web search, or not at all.
- The OpenFGA cross-API harness could not be inspected.
- GitHub search covers default branches and public repositories only.
- Vendor pull requests move quickly; the status above is as of the search.
- Every novelty statement means "no closely matching work found in the sources searched", not "none exists".
