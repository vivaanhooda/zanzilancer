# Design

This document describes what ZanziLancer tests, how it decides that an answer is wrong, and how the code is organised. `docs/decisions.md` records individual decisions and their reasons; `docs/related-work.md` places the approach next to prior work.

## Problem

A Zanzibar-style engine stores relationship tuples such as `document:readme#viewer@user:alice` and evaluates a model that defines, per object type, how relations and permissions follow from other relations. Clients use four kinds of call:

- point decisions: Check (OpenFGA) or CheckPermission (SpiceDB);
- batch decisions: BatchCheck or CheckBulkPermissions;
- enumeration: ListObjects or LookupResources (objects a subject can reach), ListUsers or LookupSubjects (subjects that reach an object), and Expand (the userset tree), with limits, pagination and streaming variants;
- writes: tuple writes and deletes, and model updates. Some engines return a revision token that later reads can use to demand fresh results.

An engine is therefore a stateful, versioned and cached query processor over a typed graph, and its output decides access. ZanziLancer targets semantic faults, where the engine returns a decision or a result set that its own documented semantics do not entail:

- F1, false ALLOW: access granted that the model and tuples do not entail;
- F2, false DENY: access refused that is entailed;
- F3, incomplete or over-reported enumeration relative to the point decision;
- F4, state faults: a write not visible at a revision where the engine promised it would be, a revocation that keeps granting, a cached decision that outlives the state behind it;
- F5, different answers under configurations that are supposed to be equivalent (cache on or off, one evaluation strategy or another, page size, batch or single);
- F6, robustness: crashes, unbounded recursion or resource exhaustion on well-typed input. These are reported but are not the focus.

F5 is less a separate population than the way F1 to F4 become visible without a specification.

Three things make this hard. There is no reference implementation or engine-independent specification of how arrows, exclusion and wildcards interact. Models combine recursion with exclusion, so negation can appear inside a fixpoint, and engines handle cycles differently. And uniformly random inputs almost always produce a trivial DENY that never reaches a cache, planner or enumeration path.

## Approach

ZanziLancer generates test units and asks each engine questions whose answers must agree. Most checks need no specification: they compare the engine with itself. A reference evaluator for a small common core of the model languages gives an absolute answer where the core applies.

Each engine has a capability profile (`docs/profiles/*.profile.json`, `adapters/*/*.profile.json`). It lists the core features the engine supports, its configuration axes and which of them the vendor documents as answer-preserving, the relaxations its documentation allows (ordering, partial enumeration under limits, wildcard reporting, duplicate writes), and how its errors map to the common error classes. Every profile entry cites the engine's source code or documentation. Oracles weaken their invariants exactly as far as the profile allows. A false positive is treated as a defect in an oracle or a profile, not as noise to triage.

## ReBAC-Core

ReBAC-Core is the intermediate representation in `core/ir` and the semantics in `core/semantics`. It is deliberately smaller than any engine's own language: everything in it must translate into each target engine.

A module is a set of types, each with relations. A relation has type restrictions on its direct tuples (a type, a userset `T#r`, or a wildcard `T:*`, optionally with a condition) and a rewrite expression built from:

- `This`, the direct tuples of the relation;
- `Computed(r)`, another relation on the same object;
- `Arrow(rt, r')`, relation `r'` on the objects reached through tupleset relation `rt`;
- `Union`, `Intersect` and `Exclude` ("but not");
- `Nil`.

Decisions are three-valued over DENY < COND < ALLOW, where COND means "granted if a condition holds". Union is the join, intersection the meet, and exclusion meets the base with the complement of the subtracted side.

Recursion is allowed. A module is admitted for the main reference only if it is stratified: cycles in the relation dependency graph may cross only monotone operators, never an exclusion. The reference computes a least fixpoint stratum by stratum (`core/semantics/eval.go`). For modules that are not stratified, a well-founded extension (`core/semantics/wf.go`) answers "undefined" where negation through a cycle leaves no defined answer (decision D23).

Enumeration is derived from point decisions. ListObjects for a subject returns every object for which the decision is not DENY. Under a limit `k`, an engine must return a subset of the true set, and if it returns fewer than `k` items without a continuation, the set must be complete. Every oracle that compares enumerations is stated against this weaker rule.

Two arrow cases differ between engines and are encoded in the extended tier rather than in the portable core: an arrow whose tupleset holds a userset (accepted only by SpiceDB, which drops the subject relation), and an arrow whose target type lacks the relation (both engines treat that branch as DENY). The settings study in `docs/research/engine-settings.md` has the evidence.

The reference itself is checked three ways. A brute-force evaluator (`core/semantics/bruteforce`) unfolds derivations to a fixed depth on tiny instances and must agree on every query. The reference must satisfy the same metamorphic relations as the engines (`core/semantics/props_test.go`). And deliberately broken versions of the reference must be caught by these checks. The numbers are in `docs/facts.md`.

Conditions are not evaluated yet. A conditioned tuple contributes COND, and O1 skips queries that depend on request context.

## Oracle families

The families live in `core/oracles/o1` to `o6`. Relative families (O2, O3, O4) show that some answer is wrong without saying which; O1 and agreement across configurations decide the direction where they can.

O1, reference differential. For every admitted unit and query, the engine's decision equals the reference verdict, under the limit lattice and the engine's profile. It catches faults in rewrite operators, exclusion and intersection, wildcards and type restrictions. It cannot judge features outside ReBAC-Core or behaviour defined only by documentation, such as ordering and consistency.

O2, configuration differential. For two configurations the profile declares equivalent, the same query at the same state gives the same answer; within one configuration, repeating a query at an unchanged state gives the same answer. Each query is asked `k` times (3 by default), because several historical faults only appear once a cache is populated. Axes that are equivalent only under a condition, such as OpenFGA's consistency mode, are varied only for queries that meet it (D19). O2 targets cache keys and reuse, strategy selection, pipeline and optimisation flags, and batching. It cannot see a fault present in every configuration.

O3, API redundancy. At a fixed state the APIs must agree: an object is in ListObjects exactly when Check does not deny it, and symmetrically for ListUsers; BatchCheck agrees item by item with Check, including for duplicate items with different contexts; Expand's leaves, resolved, equal ListUsers; streaming and paged variants, once exhausted, equal the unary call. Queries that must share a cache lifetime with the query that poisons it run in the same worker after it.

O4, model rewrites. Answer-preserving rewrites (naming or inlining a subexpression, duplicating a union branch, commuting or reassociating operands, renaming, adding unused types, splitting a multi-type restriction) must not change any answer. Directional rewrites must move answers only one way: adding a union branch can only raise a verdict, adding a tuple to an excluded branch can only lower it. A monotonicity violation is a fault whatever the correct answer is.

O5, state and revisions. Read-your-writes: a query that demands freshness at least as new as a write's token reflects that write. Revocation: after an acknowledged delete, no sufficiently fresh query grants access because of the deleted tuple. Snapshot stability: two queries pinned to the same revision agree. Staleness that a default consistency mode permits is recorded as a measurement, never as a violation.

O6, robustness. Well-typed input must not crash the engine or exhaust resources outside its declared limits, and declared limits must be enforced deterministically.

Every comparison uses an error lattice: a depth-limit or cycle error compared with an answer is measured, not flagged, while ALLOW against DENY is always a violation (`core/oracles/internal/base/lattice.go`).

## Generation

`core/generate` builds units from three switchable parts, so their effect can be measured by ablation:

- Shape covering picks module features so that every pairwise combination of shape-feature levels appears (`module.go`). The shape vector covers operator pairs such as an arrow over an exclusion, recursion class, wildcard and condition classes, and query class (`core/coverage`).
- Witness synthesis picks a target verdict for a query and builds the tuples that realise it along the rewrite, then adds near-miss units that differ by one tuple (`witness.go`, `nearmiss.go`). Without it, almost every random query is a shallow DENY.
- State sequences wrap the graph in writes, deletes and queries at pinned revisions (`stateseq.go`).

With all three off, the generator is the naive random baseline. A separate group of history knobs, inspired by known bugs, adds context pairs that a careless cache key would confuse, deep chains past resolution limits, and optional cyclic data; the arms without them carry the suffix `_nohist`. The generator reads no files, and every unit it emits has `derived_from_bug` set to false. Each unit is typechecked and evaluated by the reference before it is emitted.

## Architecture

```
generate ──units──► manifest + planner ──plan──► executor ──► worker processes ──► adapters ──► engines
                                                    │
                                                    ▼
                                          SQLite result store ──► oracles ──► discrepancies
                                                    │
                                                    ▼
                                                read API
```

- `runner/manifest` writes and admits campaign manifests: engine, version and source (a Go module, a pinned image digest, or a build recipe), configurations, seeds, limits, run mode, and the clean-room checks against `bench/denylist.sha256`.
- `runner/plan.go` expands each unit into the configurations to run and the derived units the oracle families need (rewrites for O4, query expansions for O3).
- `runner/worker` runs each unit-and-configuration job in a child process with a wall-clock and memory limit. A limit hit is stored as a harness error and never reaches an oracle.
- `runner/store` is an append-only SQLite store with the schema of `contracts/v3/store.sql`. Triggers reject updates, deletes, and bug-derived units in blind campaigns.
- `adapters/openfga` and `adapters/spicedb` translate ReBAC-Core into each engine's model language, write tuples, issue queries and normalise answers. They run the engine in-process by default and against pinned container images for historical replays (D16). Each is a separate Go module so the root module never depends on an engine.
- `adapters/toy` is a small engine with 30 switchable seeded faults, used to measure the tester itself. `adapters/ref` exposes the reference evaluator as an engine.
- `runner/readapi` serves stores and recorded bundles read-only over HTTP and never returns a discrepancy that has not been cleared for publication (D4).

The Go interfaces between these parts are in `docs/design/interfaces.md`.

Run modes separate kinds of evidence. `replay` campaigns may use inputs derived from known bugs; `blind` campaigns may not, and the store enforces it; `validation` campaigns run the toy engine with seeded faults; `dev` is for development and is never reported.

## Limitations

- The first seeded-fault validation run detected 13 of 30 planted faults against a target of 24. The bottleneck was the generator's reach, not the oracles (`experiments/results/seeded-validation-run1/REPORT.md`).
- The cycle trigger of CVE-2024-31452 is missed by every oracle, because the vulnerable engine is wrong in every configuration and API. Catching it needs a reference answer for non-stratified models or a cross-engine comparison.
- The reference does not evaluate conditions, so O1 skips context-dependent queries.
- Only the in-memory datastores were exercised. Storage backends, multi-node dispatch, and engines other than OpenFGA and SpiceDB are not covered.
- Discrepancies are not minimised automatically, and there is no coverage feedback loop from results back into generation.
- Cross-engine differences are catalogued as candidates (`demo-data/divergences/`), never counted as faults on their own.
