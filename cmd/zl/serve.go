package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/VivaanHooda/zanzilancer/runner/readapi"
	"github.com/VivaanHooda/zanzilancer/runner/store"
)

// serveFlags are the flags zl serve and zl demo share.
type serveFlags struct {
	fs    *flag.FlagSet
	addr  *string
	speed *float64
	root  *string
}

func newServeFlags(name string) serveFlags {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	return serveFlags{f, f.String("addr", "127.0.0.1:7474", "listen address"),
		f.Float64("replay-speed", 1, "SSE replay pace: 1 is the recorded speed, 10 ten times faster"),
		f.String("root", ".", "repository root: /x/ routes read files below it")}
}

func serveCmd(ctx context.Context, args []string) error {
	sf := newServeFlags("serve")
	var stores, bundles repeated
	sf.fs.Var(&stores, "store", "result store (SQLite file), opened read-only; repeatable")
	sf.fs.Var(&bundles, "bundle", "recorded bundle directory, or a directory of bundles; repeatable")
	if err := sf.fs.Parse(args); err != nil {
		return err
	}
	if len(stores) == 0 && len(bundles) == 0 {
		return errors.New("serve: give -store or -bundle")
	}
	cfg, closeAll, err := openServed(ctx, stores, bundles)
	if err != nil {
		return err
	}
	defer closeAll()
	return listen(ctx, sf, cfg)
}

// demoCmd serves every recorded bundle for the offline demo. It refuses
// fixtures: demo day shows recorded data only.
func demoCmd(ctx context.Context, args []string) error {
	sf := newServeFlags("demo")
	dir := sf.fs.String("dir", "demo-data", "directory of recorded bundles")
	if err := sf.fs.Parse(args); err != nil {
		return err
	}
	cfg, closeAll, err := openServed(ctx, nil, []string{*dir})
	if err != nil {
		return err
	}
	defer closeAll()
	if err := refuseFixtures(cfg); err != nil {
		return err
	}
	for _, b := range cfg.Bundles {
		fmt.Printf("bundle %-16s %d stores, %d files, recorded %s\n", b.Name, len(b.Stores), len(b.Files), b.RecordedAt)
	}
	return listen(ctx, sf, cfg)
}

// refuseFixtures fails if any bundle or store is a fixture.
func refuseFixtures(cfg readapi.Config) error {
	var bad []string
	for _, b := range cfg.Bundles {
		if b.Kind == readapi.SourceFixture {
			bad = append(bad, "bundle "+b.Name+" is kind fixture")
		}
	}
	for _, s := range cfg.Stores {
		if s.Fixture {
			bad = append(bad, s.Path+" has store_meta 'fixture'")
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("demo: refusing fixture data: %s", strings.Join(bad, "; "))
	}
	return nil
}

func openServed(ctx context.Context, stores, bundleDirs []string) (readapi.Config, func(), error) {
	var cfg readapi.Config
	closeAll := func() {
		for _, s := range cfg.Stores {
			_ = s.Close()
		}
	}
	for _, d := range bundleDirs {
		bs, err := readapi.LoadBundles(d)
		if err != nil {
			return cfg, closeAll, err
		}
		for _, b := range bs {
			cfg.Bundles = append(cfg.Bundles, b)
			for _, bs := range b.Stores {
				s, err := readapi.OpenStore(ctx, filepath.Join(b.Dir, bs.Path), b)
				if err != nil {
					closeAll()
					return cfg, func() {}, err
				}
				cfg.Stores = append(cfg.Stores, s)
			}
		}
	}
	for _, p := range stores {
		s, err := readapi.OpenStore(ctx, p, nil)
		if err != nil {
			closeAll()
			return cfg, func() {}, err
		}
		cfg.Stores = append(cfg.Stores, s)
	}
	seen := map[string]string{}
	for _, s := range cfg.Stores {
		for _, id := range s.IDs() {
			if prev, dup := seen[id]; dup {
				closeAll()
				return cfg, func() {}, fmt.Errorf("campaign %s is in both %s and %s", id, prev, s.Path)
			}
			seen[id] = s.Path
		}
	}
	return cfg, closeAll, nil
}

func listen(ctx context.Context, sf serveFlags, cfg readapi.Config) error {
	cfg.Root, cfg.ReplaySpeed = *sf.root, *sf.speed
	srv := &http.Server{Handler: readapi.New(cfg), ReadHeaderTimeout: 10 * time.Second}
	ln, err := net.Listen("tcp", *sf.addr)
	if err != nil {
		return err
	}
	fmt.Printf("zl serve: http://%s/api/v1/meta (%d stores)\n", ln.Addr(), len(cfg.Stores))
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
}

// bundleSeal pins a bundle directory: every store and data file gets its
// sha256 and size in bundle.json, with the campaigns' tool commits and the
// sealing commit. The descriptive fields of bundle.json are kept.
func bundleSeal(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("bundle seal", flag.ContinueOnError)
	dir := f.String("dir", "", "bundle directory (holds bundle.json)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("bundle seal: -dir is required")
	}
	path := filepath.Join(*dir, readapi.BundleFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	doc := map[string]any{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	doc["bundle_version"] = readapi.BundleVersion
	names, err := filepath.Glob(filepath.Join(*dir, "*.sqlite"))
	if err != nil {
		return err
	}
	sort.Strings(names)
	commits := map[string]bool{}
	recorded := ""
	stores := []map[string]any{}
	for _, p := range names {
		if fi, err := os.Stat(p + "-wal"); err == nil && fi.Size() > 0 {
			return fmt.Errorf("%s has a non-empty -wal: close the writer first", p)
		}
		b := &readapi.Bundle{Dir: *dir}
		s, err := readapi.OpenStore(ctx, p, b)
		if err != nil {
			return err
		}
		ids := s.IDs()
		for _, id := range ids {
			var m struct {
				ToolCommit string `json:"tool_commit"`
				ToolDirty  bool   `json:"tool_dirty"`
			}
			var man, ended string
			if err := s.DB.QueryRowContext(ctx, `SELECT c.manifest_json, COALESCE(e.ended_at,'') FROM campaigns c
			  LEFT JOIN campaign_end e USING (campaign_id) WHERE c.campaign_id=?`, id).Scan(&man, &ended); err != nil {
				_ = s.Close()
				return err
			}
			if err := json.Unmarshal([]byte(man), &m); err != nil {
				_ = s.Close()
				return err
			}
			c := m.ToolCommit
			if m.ToolDirty {
				c += " (dirty)"
			}
			commits[c] = true
			recorded = max(recorded, ended)
		}
		if err := s.Close(); err != nil {
			return err
		}
		sha, err := readapi.FileSHA256(p)
		if err != nil {
			return err
		}
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		if ids == nil {
			ids = []string{}
		}
		stores = append(stores, map[string]any{"path": filepath.Base(p), "sha256": sha, "bytes": fi.Size(), "campaign_ids": ids})
	}
	doc["stores"] = stores
	files, _ := doc["files"].([]any)
	for _, x := range files {
		fm, ok := x.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: files entries must be objects", path)
		}
		rel, _ := fm["path"].(string)
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("%s: file path %q is not inside the bundle", path, rel)
		}
		p := filepath.Join(*dir, rel)
		sha, err := readapi.FileSHA256(p)
		if err != nil {
			return err
		}
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		fm["sha256"], fm["bytes"] = sha, fi.Size()
	}
	if files == nil {
		files = []any{}
	}
	doc["files"] = files
	doc["tool_commits"] = slices.Sorted(maps.Keys(commits))
	if doc["tool_commits"] == nil {
		doc["tool_commits"] = []string{}
	}
	if recorded != "" {
		doc["recorded_at"] = recorded
	}
	t := tool()
	sealed := t.Commit
	if !t.Known {
		sealed = "unknown"
	} else if t.Dirty {
		sealed += " (dirty)"
	}
	doc["sealed_by_commit"] = sealed
	doc["sealed_at"] = time.Now().UTC().Format(time.RFC3339)
	out, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o644); err != nil {
		return err
	}
	if _, err := readapi.LoadBundle(*dir); err != nil {
		return err
	}
	fmt.Printf("%s: %d stores, %d files sealed\n", path, len(stores), len(files))
	return nil
}

// disclosureLeads may mark discrepancies public (contracts/v3 README, "Disclosure").
// The project has one disclosure lead, its author.
var disclosureLeads = []string{"vivaan"}

// triagePublish appends a public triage event for every discrepancy of a
// store (or of one campaign) whose current triage is not public. It is for
// recorded demo campaigns only: seeded faults in the toy engine, and public,
// fixed advisories replayed on images outside the profile range. It refuses
// any campaign on an engine release inside its profile's range.
func triagePublish(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("triage publish", flag.ContinueOnError)
	path := f.String("store", "", "result store (SQLite file)")
	author := f.String("author", "", "disclosure lead publishing the rows")
	state := f.String("state", "known", "triage state")
	locus := f.String("locus", "", "fault locus (parser_typesystem|rewrite_eval|cache|planner|enumeration|backend|batching|state)")
	note := f.String("note", "", "note on every event")
	campaign := f.String("campaign", "", "only this campaign")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !slices.Contains(disclosureLeads, *author) {
		return fmt.Errorf("triage publish: -author must be the disclosure lead (%s)", strings.Join(disclosureLeads, ", "))
	}
	if *locus != "" && !slices.Contains([]string{"parser_typesystem", "rewrite_eval", "cache", "planner", "enumeration", "backend",
		"batching", "state"}, *locus) {
		return fmt.Errorf("triage publish: unknown locus %q", *locus)
	}
	if _, err := os.Stat(*path); err != nil {
		return err
	}
	s, err := store.OpenStore(ctx, *path)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	cs, err := s.Campaigns(ctx)
	if err != nil {
		return err
	}
	var ids []string
	for _, c := range cs {
		if *campaign != "" && c.ID != *campaign {
			continue
		}
		if err := publishable(c); err != nil {
			return fmt.Errorf("triage publish: %s: %w", c.ID, err)
		}
		ids = append(ids, c.ID)
	}
	if len(ids) == 0 {
		return errors.New("triage publish: no campaign selected")
	}
	db := s.DB()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(time.RFC3339)
	total := 0
	for _, id := range ids {
		r, err := tx.ExecContext(ctx, `INSERT INTO triage_events (disc_id, state, public_ok, locus, author, note, at)
		  SELECT d.disc_id, ?, 1, NULLIF(?, ''), ?, NULLIF(?, ''), ? FROM discrepancies d WHERE d.campaign_id = ?
		  AND NOT EXISTS (SELECT 1 FROM triage_current tc WHERE tc.disc_id = d.disc_id AND tc.public_ok = 1) ORDER BY d.disc_id`,
			*state, *locus, *author, *note, now, id)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		total += int(n)
		fmt.Printf("%s: %d discrepancies published\n", id, n)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Leave a single self-contained file: the bundle is pinned by sha256.
	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	fmt.Printf("%d triage events written\n", total)
	return nil
}

// publishable admits seeded-fault toy campaigns and campaigns whose engine
// builds are all outside their profile's version_range (historical images).
func publishable(c store.Campaign) error {
	if c.Rejected != "" {
		return errors.New("rejected campaign")
	}
	var m struct {
		Engines []struct {
			Name string `json:"name"`
		} `json:"engines"`
	}
	if err := json.Unmarshal(c.Manifest, &m); err != nil {
		return err
	}
	toy := len(m.Engines) > 0
	for _, e := range m.Engines {
		toy = toy && e.Name == "toy"
	}
	if toy {
		return nil
	}
	var sum struct {
		OutsideRange []string `json:"outside_profile_range"`
	}
	if len(c.Summary) > 0 {
		if err := json.Unmarshal(c.Summary, &sum); err != nil {
			return err
		}
	}
	if len(sum.OutsideRange) == len(m.Engines) && len(m.Engines) > 0 {
		return nil
	}
	return errors.New("an engine build is inside its profile's version range: findings on current releases are never published this way")
}
