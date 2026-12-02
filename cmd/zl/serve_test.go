package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/runner/readapi"
	"github.com/VivaanHooda/zanzilancer/runner/store"
)

// demoStore writes a store with one ended campaign on an engine and one
// discrepancy; outside marks the build outside its profile range.
func demoStore(t *testing.T, path, campaign, engine string, outside, fixture bool) {
	t.Helper()
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	sum := `{"plan":{}}`
	if outside {
		sum = `{"plan":{},"outside_profile_range":["` + engine + `@old"]}`
	}
	for _, q := range []string{
		`INSERT INTO campaigns VALUES ('` + campaign + `','dev','{"tool_commit":"abc","engines":[{"name":"` + engine + `"}]}','` +
			strings.Repeat("a", 64) + `','x','2026-12-01T00:00:00Z',NULL)`,
		`INSERT INTO campaign_end VALUES ('` + campaign + `','2026-12-02T00:00:00Z','completed','` + sum + `')`,
		`INSERT INTO units VALUES ('u_1','` + campaign + `',1,'t',1,0,'s',0,0,0,'{}','2026-12-01T00:00:00Z')`,
		`INSERT INTO discrepancies VALUES ('d_1','` + campaign + `','u_1','O2','O2.config_equal','up','none','F1','s','dev','{}','t')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if fixture {
		if _, err := db.Exec(`INSERT INTO store_meta VALUES ('fixture','1')`); err != nil {
			t.Fatal(err)
		}
	}
}

func publicCount(t *testing.T, path string) int {
	t.Helper()
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM triage_current WHERE public_ok=1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTriagePublishGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cur := filepath.Join(dir, "current.sqlite")
	demoStore(t, cur, "c_1", "spicedb", false, false)
	if err := triagePublish(ctx, []string{"-store", cur, "-author", "vivaan"}); err == nil || !strings.Contains(err.Error(), "inside its profile") {
		t.Fatalf("published a campaign on a current release: %v", err)
	}
	if publicCount(t, cur) != 0 {
		t.Fatal("rows published")
	}
	old := filepath.Join(dir, "old.sqlite")
	demoStore(t, old, "c_2", "openfga", true, false)
	if err := triagePublish(ctx, []string{"-store", old, "-author", "someone"}); err == nil {
		t.Fatal("a non-lead published")
	}
	if err := triagePublish(ctx, []string{"-store", old, "-author", "vivaan", "-locus", "cache"}); err != nil {
		t.Fatal(err)
	}
	if err := triagePublish(ctx, []string{"-store", old, "-author", "vivaan", "-locus", "cache"}); err != nil {
		t.Fatal(err)
	}
	if n := publicCount(t, old); n != 1 {
		t.Fatalf("public rows %d, want 1 (published once)", n)
	}
}

func TestSealAndDemoRefusesFixtures(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, b := range []struct {
		name    string
		fixture bool
	}{{"good", false}, {"fx", true}} {
		dir := filepath.Join(root, b.name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		demoStore(t, filepath.Join(dir, "s.sqlite"), "c_"+b.name, "toy", false, b.fixture)
		if err := os.WriteFile(filepath.Join(dir, "data.json"), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, readapi.BundleFileName),
			[]byte(`{"name":"`+b.name+`","kind":"replay","files":[{"path":"data.json","role":"x"}]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := bundleSeal(ctx, []string{"-dir", dir}); err != nil {
			t.Fatal(err)
		}
	}
	cfg, closeAll, err := openServed(ctx, nil, []string{filepath.Join(root, "good")})
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseFixtures(cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Bundles[0].Files) != 1 || len(cfg.Bundles[0].Stores[0].SHA256) != 64 {
		t.Fatalf("sealed bundle: %+v", cfg.Bundles[0])
	}
	closeAll()
	cfg, closeAll, err = openServed(ctx, nil, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	defer closeAll()
	if err := refuseFixtures(cfg); err == nil || !strings.Contains(err.Error(), "fixture") {
		t.Fatalf("demo accepted a fixture store: %v", err)
	}
	if err := demoCmd(ctx, []string{"-dir", root, "-addr", "127.0.0.1:0"}); err == nil || !strings.Contains(err.Error(), "fixture") {
		t.Fatalf("zl demo started on fixtures: %v", err)
	}
}
