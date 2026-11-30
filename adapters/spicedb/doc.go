// Package spicedb is the SpiceDB adapter. It implements the frozen adapter
// contract (adapters/profile/contract) in two modes:
//
//   - inproc: SpiceDB v1.57.1 embedded, memory datastore, buffered gRPC. Used
//     for blind runs, ablations and coverage.
//   - container: a pinned image (by digest or by the id of a local build),
//     reached over its gRPC API on localhost. Used to replay historical
//     versions.
//
// Both modes drive the same gRPC client code, so they share the translation,
// the decision normalisation and the error mapping.
//
// The package is its own Go module: SpiceDB's dependency graph is large and
// its shared dependencies (grpc, protobuf, prometheus) must stay at the
// versions SpiceDB v1.57.1 is released with, independent of OpenFGA's.
package spicedb
