# ZanziLancer

ZanziLancer tests Zanzibar-style authorization engines for wrong answers. It targets OpenFGA and SpiceDB.

## Why

An application asks an authorization engine one question many times a second: may this user do this to this object? The engine answers ALLOW or DENY from a model (the rules) and a set of stored relationships. A wrong ALLOW lets someone see or change data they should not reach. A wrong DENY locks people out.

These engines have no executable specification, so there is no answer key to test against. Most of their published correctness bugs also sit in caches, batching, query planners and enumeration APIs rather than in the core rules, and ordinary unit tests rarely reach those layers.

## How it works

ZanziLancer generates test units (a model, relationships and a set of questions), runs them against an engine, and makes the engine check itself. It asks the same question in ways whose answers must agree:

- under configurations the vendor documents as equivalent, for example with a cache on and off;
- through different APIs, for example Check against ListObjects;
- after rewriting the model into an equivalent form;
- before and after a write, at a pinned revision.

Any disagreement means at least one answer is wrong. A reference evaluator for a common core of the model languages (ReBAC-Core) gives an independent second opinion where it applies. The reference was checked against a separate brute-force evaluator.

The checks are grouped into six oracle families:

| Family | Compares |
|---|---|
| O1 | the engine against the reference evaluator |
| O2 | equivalent configurations, and repeats of the same query |
| O3 | redundant APIs (Check, BatchCheck, ListObjects, ListUsers, Expand, streaming and paged variants) |
| O4 | equivalent or monotone rewrites of the model |
| O5 | state and revisions: read-your-writes, revocation, snapshot stability |
| O6 | robustness: crashes, unbounded resource use, limits that are not enforced |

Each engine has a capability profile that lists the features it supports, the settings that should not change its answers, and the relaxations its documentation allows. The oracles read the profile, so a documented difference is not reported as a fault.

`docs/design.md` describes the approach in detail. `docs/related-work.md` covers prior work.

## Quick start

You need Go (version in `go.mod`). Docker is only needed to replay old engine versions in containers.

```sh
git clone https://github.com/VivaanHooda/zanzilancer.git
cd zanzilancer
go build -o bin/zl ./cmd/zl
bin/zl help
```

A small run against the toy engine with one planted fault switched on:

```sh
mkdir -p bin/try
bin/zl generate -engine toy -engine-version seeded -n 30 -seed 1 -out bin/try/corpus.jsonl
bin/zl manifest -corpus bin/try/corpus.jsonl -engine toy -engine-version seeded \
  -faults cache_key_omits_context -out bin/try/manifest.json
bin/zl campaign run -manifest bin/try/manifest.json -store bin/try/store.sqlite
bin/zl store summarize -store bin/try/store.sqlite
```

The store is a SQLite file. `bin/zl serve -store bin/try/store.sqlite` serves it read-only over HTTP on `127.0.0.1:7474` (see `contracts/v3/readapi.openapi.yaml`). `bin/zl demo` serves the recorded bundles in `demo-data/`; their SQLite stores are too large to commit and are rebuilt with the scripts in `demo-data/tools/`.

To run the checks CI runs:

```sh
make check
make hooks   # pre-commit hook: leak guard and gofmt
```

## Repository layout

```
cmd/zl/          command-line tool
core/            engine-independent parts
  ir/            intermediate representation, canonical form, typechecking, stratification
  semantics/     ReBAC-Core reference evaluator and a brute-force checker
  generate/      test generation (shape coverage, witness synthesis, state sequences)
  coverage/      shape-coverage bookkeeping
  oracles/       oracle families O1 to O6
runner/          manifests, planner, worker isolation, SQLite store, read API
adapters/        OpenFGA, SpiceDB, a toy engine with seeded faults, the reference as an engine
contracts/       versioned data formats: JSON schemas, store schema, adapter interface, read API
bench/           CVE reproductions, seeded-fault catalogue, small comparison models
experiments/     campaign plans, a draft analysis plan, results
demo-data/       recorded bundles served by zl demo
docs/            design, related work, decisions, research notes
scripts/         leak guard, hooks, module-path helper
tests/           end-to-end integration tests
```

## License

Apache License 2.0. See `LICENSE`. Copyright 2026 Vivaan Hooda.
