package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var contractsDir = filepath.Join("..", "..", "contracts", "v3")

func TestSchemaCopyMatchesContract(t *testing.T) {
	frozen, err := os.ReadFile(filepath.Join(contractsDir, "store.sql"))
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile("store.sql")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, frozen) {
		t.Fatal("runner/store/store.sql differs from contracts/v3/store.sql; " +
			"restore it with: cp contracts/v3/store.sql runner/store/store.sql")
	}
	if SchemaSQL() != string(frozen) {
		t.Fatal("embedded schema differs from contracts/v3/store.sql (stale build?)")
	}
}

func openTemp(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// example loads a contract example. It is used only as test input in a temp
// store and is never written to any results location.
func example(t *testing.T, name string) (map[string]any, string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(contractsDir, "examples", name+".example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m, string(b)
}

const insertCampaign = `INSERT INTO campaigns
  (campaign_id, run_mode, manifest_json, manifest_sha, clean_room_sha, started_at, rejected_reason)
  VALUES (?,?,?,?,?,?,NULL)`

const insertUnit = `INSERT INTO units
  (unit_id, campaign_id, seed, generator, admitted_stratified, derived_from_bug,
   shape_sha, n_tuples, n_relations, n_ops, unit_json, created_at)
  VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`

func addCampaign(t *testing.T, db *sql.DB, id, mode string) {
	t.Helper()
	m, raw := example(t, "manifest")
	if _, err := db.Exec(insertCampaign, id, mode, raw, strings.Repeat("a", 64), m["clean_room_sha"], m["started_at"]); err != nil {
		t.Fatalf("insert campaign %s (%s): %v", id, mode, err)
	}
}

func addUnit(db *sql.DB, campaignID string, derivedFromBug int, unitJSON string) error {
	_, err := db.Exec(insertUnit, "u_0057d418c55cd806", campaignID, 42, "handwritten", 1, derivedFromBug,
		"shape", 4, 5, 2, unitJSON, "2026-11-29T00:00:00Z")
	return err
}

func expectAbort(t *testing.T, db *sql.DB, want, query string, args ...any) {
	t.Helper()
	_, err := db.Exec(query, args...)
	if err == nil {
		t.Fatalf("statement succeeded, want abort %q: %s", want, query)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("aborted with %v, want message containing %q", err, want)
	}
}

func count(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpenIsIdempotentAndSetsMeta(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sqlite")
	for i := 0; i < 2; i++ {
		db, err := Open(context.Background(), path)
		if err != nil {
			t.Fatalf("open #%d: %v", i+1, err)
		}
		if n := count(t, db, "SELECT count(*) FROM store_meta WHERE key='store_version' AND value=?", Version); n != 1 {
			t.Fatalf("store_version rows = %d", n)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenRejectsBadPath(t *testing.T) {
	for _, p := range []string{"", "a?b.sqlite", "a#b.sqlite"} {
		if _, err := Open(context.Background(), p); err == nil {
			t.Errorf("Open(%q) succeeded", p)
		}
	}
}

func TestForeignKeysEnforcedOnEveryConnection(t *testing.T) {
	db := openTemp(t)
	db.SetMaxIdleConns(4)
	ctx := context.Background()
	conns := make([]*sql.Conn, 3)
	for i := range conns {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
		var fk int
		if err := c.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatal(err)
		}
		if fk != 1 {
			t.Fatalf("connection %d: foreign_keys=%d", i, fk)
		}
	}
	for _, c := range conns {
		_ = c.Close()
	}
	_, raw := example(t, "unit")
	if err := addUnit(db, "c_doesnotexist0000", 0, raw); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("unit with unknown campaign: err=%v, want FOREIGN KEY failure", err)
	}
}

func TestCleanInsertSucceeds(t *testing.T) {
	db := openTemp(t)
	addCampaign(t, db, "c_2e7d2c03a9507ae2", "blind")
	_, raw := example(t, "unit")
	if err := addUnit(db, "c_2e7d2c03a9507ae2", 0, raw); err != nil {
		t.Fatalf("clean unit in blind campaign rejected: %v", err)
	}
	if n := count(t, db, "SELECT count(*) FROM units"); n != 1 {
		t.Fatalf("units=%d", n)
	}
}

func TestAppendOnlyTriggersAbortUpdateAndDelete(t *testing.T) {
	db := openTemp(t)
	addCampaign(t, db, "c_2e7d2c03a9507ae2", "blind")
	_, raw := example(t, "unit")
	if err := addUnit(db, "c_2e7d2c03a9507ae2", 0, raw); err != nil {
		t.Fatal(err)
	}
	expectAbort(t, db, "append-only", "UPDATE campaigns SET run_mode='dev'")
	expectAbort(t, db, "append-only", "DELETE FROM campaigns")
	expectAbort(t, db, "append-only", "UPDATE units SET derived_from_bug=1")
	expectAbort(t, db, "append-only", "DELETE FROM units")
	expectAbort(t, db, "append-only", "UPDATE store_meta SET value='tampered'")
	expectAbort(t, db, "append-only", "DELETE FROM store_meta")

	if n := count(t, db, "SELECT count(*) FROM campaigns WHERE run_mode='blind'"); n != 1 {
		t.Fatalf("campaign row changed or vanished (n=%d)", n)
	}
	if n := count(t, db, "SELECT count(*) FROM units WHERE derived_from_bug=0"); n != 1 {
		t.Fatalf("unit row changed or vanished (n=%d)", n)
	}
}

func TestCleanRoomTriggerAbortsBugDerivedUnitInBlindCampaign(t *testing.T) {
	db := openTemp(t)
	addCampaign(t, db, "c_2e7d2c03a9507ae2", "blind")
	addCampaign(t, db, "c_00000000000000de", "dev")
	_, raw := example(t, "unit")

	err := addUnit(db, "c_2e7d2c03a9507ae2", 1, raw)
	if err == nil || !strings.Contains(err.Error(), "clean-room violation") {
		t.Fatalf("bug-derived unit in blind campaign: err=%v, want clean-room abort", err)
	}
	if n := count(t, db, "SELECT count(*) FROM units"); n != 0 {
		t.Fatalf("rejected unit was stored (n=%d)", n)
	}
	// The trigger is specific to blind campaigns. A dev campaign accepts the same unit.
	if err := addUnit(db, "c_00000000000000de", 1, raw); err != nil {
		t.Fatalf("bug-derived unit in dev campaign rejected: %v", err)
	}
}

// knownTriggerGaps lists append-only gaps in the frozen DDL. v1 lacked a DELETE
// trigger on store_meta (reported in the first skeleton). v2 added ro_meta_d (D8), so the
// list is empty. Any new gap fails the test. Adding an entry here needs a DR.
var knownTriggerGaps = map[string]bool{}

func TestEveryTableHasAppendOnlyTriggers(t *testing.T) {
	db := openTemp(t)
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	sort.Strings(tables)

	gaps := map[string]bool{}
	for _, tbl := range tables {
		for _, ev := range []string{"UPDATE", "DELETE"} {
			n := count(t, db, `SELECT count(*) FROM sqlite_master WHERE type='trigger' AND tbl_name=?
			   AND upper(sql) LIKE ? AND sql LIKE '%append-only%'`, tbl, "%BEFORE "+ev+" ON%")
			if n == 0 {
				gaps[tbl+":"+ev] = true
			}
		}
	}
	for g := range gaps {
		if !knownTriggerGaps[g] {
			t.Errorf("table/event without append-only trigger: %s", g)
		}
	}
	for g := range knownTriggerGaps {
		if !gaps[g] {
			t.Errorf("known gap %s is closed now; remove it from knownTriggerGaps", g)
		}
	}
	if len(tables) < 14 {
		t.Fatalf("expected the full v3 schema, got tables %v", tables)
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		have, want string
		ok         bool
	}{
		{"3.35.0", "3.35.0", true},
		{"3.46.1", "3.35.0", true},
		{"3.34.9", "3.35.0", false},
		{"4.0", "3.35.0", true},
		{"3.35", "3.35.0", true},
	}
	for _, c := range cases {
		if got := versionAtLeast(c.have, c.want); got != c.ok {
			t.Errorf("versionAtLeast(%q,%q)=%v", c.have, c.want, got)
		}
	}
}
