package readapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// BundleVersion is the bundle.json format.
const BundleVersion = "zl-bundle/1"

// BundleFileName is the manifest of a recorded bundle directory.
const BundleFileName = "bundle.json"

// Bundle is a recorded campaign bundle: a directory with bundle.json, its
// result stores and data files, each pinned by sha256
// (docs/design/readapi_extensions.md §Bundles).
type Bundle struct {
	Dir string `json:"-"`

	Version     string `json:"bundle_version"`
	Name        string `json:"name"`
	Kind        string `json:"kind"` // replay | fixture
	Title       string `json:"title"`
	Description string `json:"description"`
	RecordedAt  string `json:"recorded_at"`

	// ToolCommits are the tool commits of the campaigns (from their
	// manifests); SealedBy is the commit of the zl that sealed the bundle.
	ToolCommits []string `json:"tool_commits"`
	SealedBy    string   `json:"sealed_by_commit"`
	SealedAt    string   `json:"sealed_at"`

	Stores []BundleStore `json:"stores"`
	Files  []BundleFile  `json:"files"`

	// Labels name campaigns for people ("fault-off twin").
	Labels map[string]string `json:"campaign_labels,omitempty"`

	// BenchSubject marks a replay bundle of one AuthzBugBench subject.
	BenchSubject json.RawMessage `json:"bench_subject,omitempty"`
}

// BundleStore is one result store of a bundle.
type BundleStore struct {
	Path      string   `json:"path"` // relative to the bundle directory
	SHA256    string   `json:"sha256"`
	Bytes     int64    `json:"bytes"`
	Campaigns []string `json:"campaign_ids"`
}

// BundleFile is one data file of a bundle.
type BundleFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
	Role   string `json:"role"` // divergences | step_truth | ...
}

// LoadBundles reads dir as one bundle (dir/bundle.json) or as a directory of
// bundles (dir/*/bundle.json), and checks every store and file against its
// sha256. A mismatch, a missing file or a store with a -wal is an error: a
// recording that changed is no longer the recording.
func LoadBundles(dir string) ([]*Bundle, error) {
	if _, err := os.Stat(filepath.Join(dir, BundleFileName)); err == nil {
		b, err := LoadBundle(dir)
		if err != nil {
			return nil, err
		}
		return []*Bundle{b}, nil
	}
	ms, err := filepath.Glob(filepath.Join(dir, "*", BundleFileName))
	if err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		return nil, fmt.Errorf("readapi: no %s in %s or its subdirectories", BundleFileName, dir)
	}
	sort.Strings(ms)
	var out []*Bundle
	for _, m := range ms {
		b, err := LoadBundle(filepath.Dir(m))
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// LoadBundle reads and verifies one bundle directory.
func LoadBundle(dir string) (*Bundle, error) {
	raw, err := os.ReadFile(filepath.Join(dir, BundleFileName))
	if err != nil {
		return nil, err
	}
	b := &Bundle{Dir: dir}
	if err := json.Unmarshal(raw, b); err != nil {
		return nil, fmt.Errorf("readapi: %s/%s: %w", dir, BundleFileName, err)
	}
	if b.Version != BundleVersion {
		return nil, fmt.Errorf("readapi: %s: bundle_version %q, want %s", dir, b.Version, BundleVersion)
	}
	if b.Kind != SourceReplay && b.Kind != SourceFixture {
		return nil, fmt.Errorf("readapi: %s: kind %q, want replay or fixture", dir, b.Kind)
	}
	var errs []error
	check := func(rel, want string, bytes int64) {
		if !filepath.IsLocal(rel) {
			errs = append(errs, fmt.Errorf("%s: path %q is not inside the bundle", dir, rel))
			return
		}
		p := filepath.Join(dir, rel)
		fi, err := os.Stat(p)
		if err != nil {
			errs = append(errs, err)
			return
		}
		got, err := FileSHA256(p)
		switch {
		case err != nil:
			errs = append(errs, err)
		case got != want || fi.Size() != bytes:
			errs = append(errs, fmt.Errorf("%s: sha256 %s (%d bytes), bundle.json says %s (%d bytes)", p, got, fi.Size(), want, bytes))
		}
	}
	for _, s := range b.Stores {
		check(s.Path, s.SHA256, s.Bytes)
		if fi, err := os.Stat(filepath.Join(dir, s.Path+"-wal")); err == nil && fi.Size() > 0 {
			errs = append(errs, fmt.Errorf("%s/%s has a non-empty -wal: seal it again", dir, s.Path))
		}
	}
	for _, f := range b.Files {
		check(f.Path, f.SHA256, f.Bytes)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("readapi: bundle %s: %w", b.Name, errors.Join(errs...))
	}
	return b, nil
}

// File is the path of the bundle's data file with a role, or "".
func (b *Bundle) File(role string) string {
	for _, f := range b.Files {
		if f.Role == role {
			return filepath.Join(b.Dir, f.Path)
		}
	}
	return ""
}

// fileSHA is the recorded sha256 of the data file with a role.
func (b *Bundle) fileSHA(role string) string {
	for _, f := range b.Files {
		if f.Role == role {
			return f.SHA256
		}
	}
	return ""
}
