package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// cli runs the built zl binary and keeps a transcript.
type cli struct {
	t          *testing.T
	bin, dir   string
	transcript strings.Builder
}

func (c *cli) run(wantOK bool, args ...string) string {
	c.t.Helper()
	cmd := exec.Command(c.bin, args...)
	cmd.Dir = c.dir
	out, err := cmd.CombinedOutput()
	fmt.Fprintf(&c.transcript, "$ zl %s\n%s\n", strings.Join(args, " "), out)
	if (err == nil) != wantOK {
		c.t.Fatalf("zl %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// The acceptance run through the command line: 200 seeded units × the reference
// engine × 3 configs × k=3. With ZL_EVIDENCE=<file> the transcript is written
// there (run it from a clean checkout, so that the binary is stamped clean).
func TestCommandLine(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "zl")
	build := exec.Command("go", "build", "-o", bin, "./cmd/zl")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The binary reads the checkout's commit if it carries no stamp, so the
	// corpus directory must be inside a repository.
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.org", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "x")

	units := generated(t, 1, 200)
	issued, rows := 0, 0
	var corpus []byte
	for _, u := range units {
		i, r := issuances(u)
		issued, rows = issued+i*9, rows+r*9
		corpus = append(corpus, encode(t, u)...)
	}
	if err := os.WriteFile(filepath.Join(dir, "units.jsonl"), corpus, 0o644); err != nil {
		t.Fatal(err)
	}
	var bug []byte
	for _, u := range bugUnits(t) {
		bug = append(bug, encode(t, u)...)
	}
	if err := os.WriteFile(filepath.Join(dir, "bug.jsonl"), bug, 0o644); err != nil {
		t.Fatal(err)
	}

	c := &cli{t: t, bin: bin, dir: dir}
	c.run(true, "manifest", "-corpus", "units.jsonl", "-oracles", "O1,O2,O6", "-out", "m.json")
	c.run(true, "campaign", "run", "-manifest", "m.json", "-store", "a.sqlite")
	sum := c.run(true, "store", "summarize", "-store", "a.sqlite")
	for _, want := range []string{"completed", "plan - refused vs store: MATCH",
		fmt.Sprintf("units 200, configs 3, engine builds 1, issued queries %d, observations %d, discrepancies 0", issued, rows)} {
		if !strings.Contains(sum, want) {
			t.Errorf("summary lacks %q:\n%s", want, sum)
		}
	}
	// Same manifest, second store: same summary.
	c.run(true, "campaign", "run", "-manifest", "m.json", "-store", "b.sqlite")
	if c.run(true, "store", "summarize", "-store", "b.sqlite") != sum {
		t.Error("second run differs")
	}
	// The same campaign does not run twice into one store.
	c.run(false, "campaign", "run", "-manifest", "m.json", "-store", "a.sqlite")
	if out := c.run(true, "oracles", "-store", "a.sqlite"); !strings.Contains(out, "0 new discrepancies") {
		t.Error(out)
	}
	// All families, derived units included, on a prefix of the corpus.
	var few []byte
	for _, u := range units[:size(8, 8, 200)] {
		few = append(few, encode(t, u)...)
	}
	if err := os.WriteFile(filepath.Join(dir, "few.jsonl"), few, 0o644); err != nil {
		t.Fatal(err)
	}
	c.run(true, "manifest", "-corpus", "few.jsonl", "-out", "all.json")
	c.run(true, "campaign", "run", "-manifest", "all.json", "-store", "e.sqlite")
	if out := c.run(true, "store", "summarize", "-store", "e.sqlite"); !strings.Contains(out, "MATCH") || strings.Contains(out, "MISMATCH") ||
		!strings.Contains(out, "discrepancies 0") || strings.Contains(out, "+ 0 derived") {
		t.Error(out)
	}
	// A refused blind campaign is visible in the store.
	c.run(true, "manifest", "-run-mode", "blind", "-bug-corpus", "bug.jsonl", "-out", "blind.json")
	c.run(false, "campaign", "run", "-manifest", "blind.json", "-store", "c.sqlite")
	if out := c.run(true, "store", "summarize", "-store", "c.sqlite"); !strings.Contains(out, "REJECTED") || !strings.Contains(out, "derived from a bug") {
		t.Error(out)
	}
	c.run(false, "replay", "-store", "d.sqlite", "NO-SUCH-SUBJECT")
	c.run(false, "serve")

	if path := os.Getenv("ZL_EVIDENCE"); path != "" {
		text := regexp.MustCompile(`(?m)[ \t]+$`).ReplaceAllString(c.transcript.String(), "")
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
