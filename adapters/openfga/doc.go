// Package openfga is the OpenFGA adapter: one contract.Adapter over two
// backends.
//
//   - inproc embeds OpenFGA v1.23.0 on the memory datastore (blind runs,
//     ablations, coverage). Its defaults mirror the `openfga run` binary, not
//     the embedded library (see settings.serverOptions).
//   - container drives the gRPC API of a digest-pinned image on localhost
//     (AuthzBugBench replay of historical versions).
//
// The two differ only in how a request reaches the engine (backend.go); all
// translation and decision normalisation is shared.
//
// # Process-wide state in OpenFGA
//
// The adapter itself holds no mutable package state. The embedded engine does:
//
//   - Prometheus metrics live in the default registry and are shared by every
//     in-process server. Coverage reports deltas since Start or Reset, so its
//     counters are only attributable to one Instance if it is the only
//     in-process Instance alive in the process (the executor runs one per
//     child worker).
//   - The CEL evaluation cost limit is read from viper's global instance
//     (config.MaxConditionEvaluationCost). Nothing here sets it, so it keeps
//     the binary's default of 100.
//   - OpenTelemetry's global tracer provider is left at its no-op default.
//
// The planner, the caches and the datastore belong to one server, so two
// Instances never share decisions.
//
// # Concurrency
//
// Queries on one Instance may run concurrently. LoadModel, Reset and Close
// must not overlap with any other call on the same Instance.
package openfga
