package readapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver
)

// Data sources (Meta.source).
const (
	SourceLive    = "live"
	SourceReplay  = "replay"
	SourceFixture = "fixture"
)

// LiveWindow is how recently a store must have been written for a running
// campaign in it to count as live.
const LiveWindow = 2 * time.Minute

// Store is one result store, opened read-only.
type Store struct {
	Path    string
	DB      *sql.DB
	Fixture bool    // store_meta has the 'fixture' key
	Bundle  *Bundle // the recorded bundle it belongs to, or nil (-store)

	// Campaigns are the campaign ids in the store, sorted.
	Campaigns []string

	mu  sync.Mutex
	sha string
	key [4]int64 // size and mtime of the file and its -wal when sha was taken
}

// OpenStore opens a zl-store/3 file read-only. A store of a recorded bundle
// is opened immutable: nothing writes it, and it needs no lock or -shm file.
// A store opened with -store may be written by a running campaign.
func OpenStore(ctx context.Context, path string, b *Bundle) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("mode", "ro")
	if b != nil {
		q.Set("immutable", "1")
	}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "query_only(1)")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: abs, RawQuery: q.Encode()}).String())
	if err != nil {
		return nil, err
	}
	s := &Store{Path: path, DB: db, Bundle: b}
	if err := s.load(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("readapi: %s: %w", path, err), db.Close())
	}
	return s, nil
}

func (s *Store) load(ctx context.Context) error {
	var ver string
	if err := s.DB.QueryRowContext(ctx, `SELECT value FROM store_meta WHERE key='store_version'`).Scan(&ver); err != nil {
		return fmt.Errorf("not a result store: %w", err)
	}
	if ver != "zl-store/3" {
		return fmt.Errorf("store_version %q, want zl-store/3", ver)
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM store_meta WHERE key='fixture'`).Scan(&n); err != nil {
		return err
	}
	s.Fixture = n > 0
	rows, err := s.DB.QueryContext(ctx, `SELECT campaign_id FROM campaigns ORDER BY campaign_id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		s.Campaigns = append(s.Campaigns, id)
	}
	return rows.Err()
}

// Close closes the store.
func (s *Store) Close() error { return s.DB.Close() }

func statKey(path string) (size, mtime int64) {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size(), fi.ModTime().UnixNano()
	}
	return -1, 0
}

// SHA256 is the sha256 of the store file. It is computed again when the
// file or its -wal changed (a live store).
func (s *Store) SHA256() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var k [4]int64
	k[0], k[1] = statKey(s.Path)
	k[2], k[3] = statKey(s.Path + "-wal")
	if s.sha != "" && k == s.key {
		return s.sha, nil
	}
	sha, err := FileSHA256(s.Path)
	if err != nil {
		return "", err
	}
	s.sha, s.key = sha, k
	return sha, nil
}

// FileSHA256 is the hex sha256 of a file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Source is where the data of a campaign of this store comes from:
// fixture if the store is marked so, replay for a recorded bundle, and live
// only while a campaign runs into the store: it has not ended and the store
// was written within LiveWindow. A store given with -store whose campaigns
// have all ended is a recording too.
func (s *Store) Source(ctx context.Context, campaign string, now time.Time) string {
	switch {
	case s.Fixture:
		return SourceFixture
	case s.Bundle != nil:
		return SourceReplay
	}
	var running int
	q := `SELECT count(*) FROM campaigns c WHERE c.rejected_reason IS NULL
	  AND NOT EXISTS (SELECT 1 FROM campaign_end e WHERE e.campaign_id = c.campaign_id)`
	args := []any{}
	if campaign != "" {
		q += ` AND c.campaign_id = ?`
		args = append(args, campaign)
	}
	if err := s.DB.QueryRowContext(ctx, q, args...).Scan(&running); err != nil || running == 0 {
		return SourceReplay
	}
	// An empty -wal (left by a checkpoint, or by a writer long gone) says
	// nothing about recent writes.
	_, newest := statKey(s.Path)
	if n, m := statKey(s.Path + "-wal"); n > 0 && m > newest {
		newest = m
	}
	if now.Sub(time.Unix(0, newest)) <= LiveWindow {
		return SourceLive
	}
	return SourceReplay
}

// refresh reads the campaign ids again (a store a campaign runs into).
func (s *Store) refresh(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT campaign_id FROM campaigns ORDER BY campaign_id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.Campaigns = ids
	s.mu.Unlock()
	return nil
}

// IDs are the campaign ids of the store.
func (s *Store) IDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Campaigns...)
}

// Has reports whether the store holds a campaign.
func (s *Store) Has(campaign string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.Campaigns {
		if c == campaign {
			return true
		}
	}
	return false
}
