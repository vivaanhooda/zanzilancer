package manifest

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner/ids"
)

// CorpusUnit is one unit of a corpus file with the hashes the denylist is
// compared against.
type CorpusUnit struct {
	Unit   ir.Unit
	Raw    []byte   // the document exactly as written in the corpus
	Hashes []string // sha256 of the unit's bytes and of its canonical form
}

// CorpusFile is a corpus input as found on disk.
type CorpusFile struct {
	Input ir.CorpusInput
	SHA   string // of the file as read
	Units []CorpusUnit
}

// insideRoot resolves a corpus path below root and refuses to leave it.
func insideRoot(root, path string) (string, string, error) {
	if !filepath.IsLocal(path) {
		return "", "", fmt.Errorf("corpus path %q is not relative to the root", path)
	}
	// Absolute first: the working directory itself may be reached by a link.
	r, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	if r, err = filepath.EvalSymlinks(r); err != nil {
		return "", "", err
	}
	full, err := filepath.EvalSymlinks(filepath.Join(r, path))
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(r, full)
	if err != nil || !filepath.IsLocal(rel) {
		return "", "", fmt.Errorf("corpus path %q leaves the root", path)
	}
	return full, filepath.ToSlash(rel), nil
}

func inBench(rel string) bool { return rel == "bench" || strings.HasPrefix(rel, "bench/") }

// ReadCorpus reads one corpus file: a unit document (.json) or one unit per
// line (.jsonl).
func ReadCorpus(root, path string) (CorpusFile, error) {
	full, _, err := insideRoot(root, path)
	if err != nil {
		return CorpusFile{}, err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return CorpusFile{}, err
	}
	f := CorpusFile{Input: ir.CorpusInput{Path: path}, SHA: ids.Sum(b)}
	docs := [][]byte{b}
	if strings.HasSuffix(path, ".jsonl") {
		docs = nil
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(nil, 64<<20)
		for sc.Scan() {
			if len(bytes.TrimSpace(sc.Bytes())) > 0 {
				docs = append(docs, bytes.Clone(sc.Bytes()))
			}
		}
		if err := sc.Err(); err != nil {
			return f, err
		}
	}
	for i, d := range docs {
		var u ir.Unit
		if err := ir.UnmarshalStrict(d, &u); err != nil {
			return f, fmt.Errorf("%s: unit %d: %w", path, i, err)
		}
		canon, err := ids.CanonicalRaw(d)
		if err != nil {
			return f, err
		}
		if want, err := ir.UnitIDFromJSON(d); err != nil || want != u.UnitID {
			return f, fmt.Errorf("%s: unit %d: unit_id %s is not its hash", path, i, u.UnitID)
		}
		f.Units = append(f.Units, CorpusUnit{u, bytes.TrimSpace(d), []string{ids.Sum(d), ids.Sum(bytes.TrimSpace(d)), ids.Sum(canon)}})
	}
	return f, nil
}

// ReadDenylist reads a sha256sum-style file: hash, whitespace, anything.
func ReadDenylist(path string) (map[string]bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for n, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		h := strings.Fields(line)[0]
		if !hex64.MatchString(h) {
			return nil, fmt.Errorf("%s:%d: not a sha256", path, n+1)
		}
		out[h] = true
	}
	return out, nil
}
