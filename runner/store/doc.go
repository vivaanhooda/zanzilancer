// Package store opens a ZanziLancer result store (zl-store/3).
//
// The DDL is embedded from store.sql, a byte-identical copy of the frozen
// contracts/v3/store.sql (store_test.go checks this). The driver is the
// pure-Go modernc.org/sqlite, so no cgo is needed and cross-compilation works.
//
// The store is append-only. Triggers abort every UPDATE and DELETE, and a
// clean-room trigger aborts bug-derived units in blind campaigns. Store has the
// executor's append operations; triage writes are not implemented yet.
package store
