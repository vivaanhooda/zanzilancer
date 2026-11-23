package store

import (
	"context"
	"database/sql"
	_ "embed" // for //go:embed store.sql
	"errors"
	"fmt"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver
)

//go:embed store.sql
var schemaSQL string

// Version is the store contract version written to store_meta by store.sql.
const Version = "zl-store/3"

// MinSQLiteVersion is the minimum SQLite version required by store.sql.
const MinSQLiteVersion = "3.35.0"

// SchemaSQL returns the embedded DDL.
func SchemaSQL() string { return schemaSQL }

// Open opens (creating if needed) the SQLite store at path, enables foreign
// keys on every pooled connection, applies the v2 DDL idempotently and checks
// the SQLite version and the store_version marker.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	if path == "" || strings.ContainsAny(path, "?#") {
		return nil, fmt.Errorf("store: invalid path %q", path)
	}
	// _pragma is applied by the driver on every new connection. foreign_keys is
	// per-connection in SQLite, so setting it only in store.sql would leave other
	// pooled connections without it.
	dsn := path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	if err := initialise(ctx, db); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func initialise(ctx context.Context, db *sql.DB) error {
	var ver string
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver); err != nil {
		return fmt.Errorf("store: sqlite_version: %w", err)
	}
	if !versionAtLeast(ver, MinSQLiteVersion) {
		return fmt.Errorf("store: SQLite %s < required %s", ver, MinSQLiteVersion)
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("store: apply schema: %w", err)
	}
	var sv string
	if err := db.QueryRowContext(ctx, "SELECT value FROM store_meta WHERE key='store_version'").Scan(&sv); err != nil {
		return fmt.Errorf("store: read store_version: %w", err)
	}
	if sv != Version {
		return fmt.Errorf("store: store_version %q, want %q", sv, Version)
	}
	return nil
}

// versionAtLeast compares dotted numeric versions ("3.46.1" >= "3.35.0").
func versionAtLeast(have, want string) bool {
	h, w := strings.Split(have, "."), strings.Split(want, ".")
	for i := 0; i < len(w); i++ {
		var hv int
		if i < len(h) {
			hv, _ = strconv.Atoi(h[i])
		}
		wv, _ := strconv.Atoi(w[i])
		if hv != wv {
			return hv > wv
		}
	}
	return true
}
