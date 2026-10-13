# ZanziLancer

ZanziLancer tests Zanzibar-style authorization engines for wrong answers. The first targets are OpenFGA and SpiceDB.

## Why

An application asks an authorization engine one question many times a second: may this user do this to this object? The engine answers ALLOW or DENY from a model (the rules) and a set of stored relationships. A wrong ALLOW lets someone see or change data they should not reach. A wrong DENY locks people out.

These engines have no executable specification, so there is no answer key to test against.

## What is here

- `core/ir`: the intermediate representation for a common core of the model languages (ReBAC-Core), with a canonical form, a typechecker and stratification.
- `core/semantics`: a reference evaluator for ReBAC-Core, checked against a separate brute-force evaluator.
- `contracts/`: versioned data formats (JSON schemas, store schema, adapter interface).

```sh
go test ./...
```

## License

Apache License 2.0. See `LICENSE`. Copyright 2026 Vivaan Hooda.
