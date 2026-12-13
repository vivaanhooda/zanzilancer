# Related work

ZanziLancer combines ideas that each have precedents. This page lists the closest work and states what ZanziLancer does differently. `docs/research/related-work-search.md` describes how the search was done and what it could not reach.

## Zanzibar-style engines

Google's Zanzibar paper ([Pang et al., USENIX ATC 2019](https://www.usenix.org/conference/atc19/presentation/pang)) introduced the model of relationship tuples, userset rewrites and consistency tokens that the open-source engines follow. Relationship-based access control as a protection model goes back further ([Fong, CODASPY 2011](https://doi.org/10.1145/1943513.1943539)).

ZanziLancer tests [OpenFGA](https://github.com/openfga/openfga) and [SpiceDB](https://github.com/authzed/spicedb). [Permify](https://github.com/Permify/permify), [Ory Keto](https://github.com/ory/keto) and [Topaz](https://github.com/aserto-dev/topaz) implement the same idea and were considered as later targets but have no adapters. The [OpenID AuthZEN](https://authzen-interop.net/docs/intro/) working group standardises an authorization request API and runs interoperability events over fixed, hand-written scenarios. That fixes a common request surface; it does not test engine semantics on generated inputs.

## Testing done by the engines themselves

SpiceDB has the strongest in-house testing. A consistency suite over hand-written fixtures cross-checks its enumeration APIs and alternative query plans against an accessible set computed by its own dispatcher. Since late 2025 it also generates random schemas and relationships for property tests that compare the classic Check with the query planner and check each planner optimisation ([PR 3385](https://github.com/authzed/spicedb/pull/3385), [PR 3396](https://github.com/authzed/spicedb/pull/3396), [PR 3515](https://github.com/authzed/spicedb/pull/3515), [PR 3404](https://github.com/authzed/spicedb/pull/3404); the approach is described in [AuthZed's query-planner testing post](https://authzed.com/blog/query-planner-testing-correctness)). Its generators exclude caveats, wildcards and expiration, and the classic evaluator is the ground truth. An external Datalog-based oracle was proposed in [PR 3500](https://github.com/authzed/spicedb/pull/3500).

OpenFGA tests against hand-written YAML corpora and a matrix of tests over one hand-written model. Its shadow resolver runs a second checker next to the main one and compares the results, and a shadow mode for ListObjects compares the pipeline and non-pipeline algorithms. The settings study uses this code as evidence when it classifies OpenFGA's shadow and pipeline settings as answer-preserving. Random models have been used to test cross-API consistency in OpenFGA, as fixes such as [PR 3345](https://github.com/openfga/openfga/pull/3345) show, but the harness behind them is not public.

ZanziLancer differs in three ways: it uses an independent reference instead of the engine's own Check, it treats configuration and state as oracles rather than holding them fixed, and the same oracles run on more than one engine.

## authz-proof

[authz-proof](https://github.com/ahmed-hashim-pro/authz-proof) is the closest public tool. It generates random SpiceDB-style schemas and relationships, checks them against an independent least-fixpoint reference evaluator, and cross-checks SpiceDB with its dispatch cache turned off. Its README also reports order-dependent answers with the dispatch cache on. Generated models checked against an independent reference are therefore not new, and ZanziLancer does not claim them. authz-proof covers one engine, holds the configuration fixed, and has no cross-API, state or fault-history evaluation. ZanziLancer's finding A concerns the same symptom; its cause was traced independently, and authz-proof is credited wherever that finding is described.

## Cedar and verification-guided development

[Cedar](https://doi.org/10.1145/3649835) is an authorization policy language with a Lean formalisation. Its team describes [verification-guided development](https://doi.org/10.1145/3663529.3663854): mechanised proofs about an executable model, differential random testing of the production implementation against that model, and property-based testing of the parts that are not modelled. The harness is public in [cedar-spec](https://github.com/cedar-policy/cedar-spec), and [SymCert](https://doi.org/10.34727/2026/isbn.978-3-85448-093-8_30) extends the line to the SMT-based analyses.

Cedar shows that semantic testing of authorization software finds real bugs. ZanziLancer works in a setting Cedar's method assumes away. Cedar's differential testing needs a mechanised specification maintained alongside one implementation; Zanzibar-style engines have several independent implementations and no specification. Cedar evaluates a pure function of policies, entities and request, while a ReBAC engine answers against stored, versioned state through caches and dispatch, which is where most of its published faults sit. Cedar has no enumeration APIs, so the API-redundancy family has no counterpart there. ZanziLancer includes a reference evaluator as one family among six so that its added value can be measured against the specification-free families.

## Testing authorization engines and policies

Engines outside ReBAC have been tested: AWS re-implemented its authorization engine in Dafny and compared it with production by differential and shadow testing ([Chakarov et al., ICSE 2025](https://doi.org/10.1109/ICSE55347.2025.00166)); metamorphic relations have been applied to an RBAC implementation ([Adwin et al., COMPSAC 2026](https://doi.org/10.1109/COMPSAC69091.2026.00366)); and combinatorial testing to access-control engines ([Daoudagh et al., 2019](https://doi.org/10.5220/0007379401260135)). None of these targets an engine with stored relationship state, caches and enumeration APIs.

A larger body of work analyses policies rather than engines: whether a policy says what its author meant. Examples are verification and change-impact analysis ([Margrave](https://doi.org/10.1109/ICSE.2005.1553562)), mutation testing of policies ([Martin and Xie](https://doi.org/10.1145/1242572.1242663)), NIST's [ACPT](https://csrc.nist.gov/projects/access-control-policy-tool/access-control-policy-testing), SMT reasoning about AWS policies ([Zelkova](https://doi.org/10.23919/FMCAD.2018.8602994)) and permissiveness counting ([Quacky](https://doi.org/10.1145/3551349.3559530)). For ReBAC, policies have been generated ([Clark et al.](https://doi.org/10.1145/3532105.3535032)) and mined with conformance testing ([Iyer](https://doi.org/10.1109/PST65910.2025.11268863)). ZanziLancer asks the other question: does the engine implement the model it was given.

Performance work keeps adding the layers where faults appear. A SpiceDB fork that answers checks from a reachability index ([H K et al., 2026](https://doi.org/10.23919/ICACT68090.2026.11431331); see also [their caching study](https://doi.org/10.1049/icp.2025.2632)) is evaluated by load testing only, not by comparing its answers with SpiceDB's.

## Oracles from data systems

ZanziLancer's specification-free families adapt oracles from database and query-engine testing:

- O3 follows the idea that a system's own redundancy can stand in for ground truth: pivoted query synthesis ([PQS](https://www.usenix.org/conference/osdi20/presentation/rigger)), non-optimising reference engines ([NoREC](https://doi.org/10.1145/3368089.3409710)) and ternary logic partitioning ([TLP](https://doi.org/10.1145/3428279)).
- O2 follows configuration- and plan-differential testing: equivalent configuration transformations ([Mozi](https://doi.org/10.1145/3597503.3639112)), differential query plans ([Ba and Rigger](https://doi.org/10.1145/3654991)), centralised against distributed modes ([Fu et al.](https://doi.org/10.1145/3786673)), and cross-rule optimisation bugs in Datalog engines ([Zhang et al.](https://doi.org/10.1145/3649815)).
- O4 is metamorphic testing ([Chen et al.](https://doi.org/10.1145/3143561)), closest to its use on Datalog engines ([queryFuzz](https://doi.org/10.1145/3468264.3468573), [dependency-aware](https://doi.org/10.1145/3597926.3598052)). Those works transform queries and rules; O4 transforms authorization models and has to respect typed subject restrictions and three-valued conditions.
- O5 borrows from state-aware testing of graph databases ([Dinkel](https://doi.org/10.14778/3797919.3797928)) and black-box isolation checking ([Elle](https://doi.org/10.14778/3430915.3430918)). Its invariants are deliberately weaker than Elle's, matching the consistency the engines actually promise.

Graph database testing ([GDsmith](https://doi.org/10.1145/3597926.3598046), [Grand](https://doi.org/10.1145/3533767.3534409)) and recent DBMS work ([ValScope](https://www.usenix.org/conference/osdi26/presentation/lin-li), [ACME](https://doi.org/10.1145/3797134)) are further neighbours.

The evaluation follows standard practice for randomized techniques ([Arcuri and Briand](https://doi.org/10.1145/1985793.1985795)). Delta debugging ([Zeller and Hildebrandt](https://doi.org/10.1109/32.988498), [HDD](https://doi.org/10.1145/1134285.1134307)) was planned for minimising discrepancies but is not implemented.

## Historical faults

The benchmark in `bench/authzbugbench` starts from the engines' published advisories, including [CVE-2026-33729](https://github.com/openfga/openfga/security/advisories/GHSA-h6c8-cww8-35hf), [CVE-2024-31452](https://github.com/openfga/openfga/security/advisories/GHSA-8cph-m685-6v6r), [GHSA-9m7r-g8hg-x3vr](https://github.com/authzed/spicedb/security/advisories/GHSA-9m7r-g8hg-x3vr), [GHSA-cwwm-hr97-qfxm](https://github.com/authzed/spicedb/security/advisories/GHSA-cwwm-hr97-qfxm), [CVE-2026-46668](https://advisories.gitlab.com/golang/github.com/authzed/spicedb/CVE-2026-46668/) and [CVE-2026-55170](https://github.com/openfga/openfga/security/advisories/GHSA-cf98-j28v-49v6), together with the [OpenFGA changelog](https://github.com/openfga/openfga/blob/main/CHANGELOG.md). `bench/authzbugbench/stage0/s_to_v.md` lists every advisory with the fix that locates it.

## What ZanziLancer adds

- Configuration and state treated as oracles across two engines, with each axis classified from the engine's source code (`docs/research/engine-settings.md`).
- One engine-independent representation and reference evaluator, validated against a brute-force evaluator, used alongside five specification-free families.
- An evaluation against the published fault record: hand reproductions of historical advisories and a seeded-fault validation, including the faults it misses.
