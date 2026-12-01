package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner/ids"
)

const commit = "00112233445566778899aabbccddeeff00112233"

var clean = Tool{Commit: commit, Known: true}

// unitDoc is the contract's example unit with provenance changed.
func unitDoc(t *testing.T, bug bool) []byte {
	t.Helper()
	b, err := os.ReadFile("../../contracts/v3/examples/unit.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var u ir.Unit
	if err := json.Unmarshal(b, &u); err != nil {
		t.Fatal(err)
	}
	u.Provenance.DerivedFromBug = bug
	if u.UnitID, err = ir.UnitID(u); err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(u); err != nil {
		t.Fatal(err)
	}
	return b
}

type setup struct {
	root string
	m    ir.Manifest
}

// newSetup is an admissible campaign on one corpus file.
func newSetup(t *testing.T, mode string, unitIsBug, declaredBug bool) *setup {
	t.Helper()
	root := t.TempDir()
	write(t, root, "corpus/units.jsonl", append(unitDoc(t, unitIsBug), '\n'))
	write(t, root, DenylistPath, []byte("# empty\n"))
	b, _ := os.ReadFile(filepath.Join(root, "corpus/units.jsonl"))
	n, k := int64(1), 3
	m := ir.Manifest{RunMode: mode, ToolCommit: commit,
		Engines: []ir.EngineRef{{Name: "openfga", Version: "v1", Mode: "inproc", Source: "go:example.org/x@v1"}},
		Seeds:   []int64{1}, Budget: ir.Budget{Units: &n}, KRepeats: &k,
		GeneratorPolicy: map[string]any{"executor": map[string]any{"wall_ms": 1000, "rss_mib": 256}},
		OracleSet:       []string{"O1"}, ConfigMatrix: []map[string]any{{"a": 1}},
		CorpusInputs: []ir.CorpusInput{{Path: "corpus/units.jsonl", SHA256: ids.Sum(b), DerivedFromBug: declaredBug}},
		ClockMode:    "injected", StartedAt: "2026-12-01T00:00:00Z"}
	if mode == ModeReplay {
		m.BenchSubject = "SUBJECT"
	}
	return &setup{root, m}
}

func write(t *testing.T, root, path string, b []byte) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (s *setup) admit(t *testing.T, tool Tool) ([]CorpusUnit, string) {
	t.Helper()
	l, err := Seal(s.m)
	if err != nil {
		t.Fatal(err)
	}
	us, rs := Admit(l, tool, s.root)
	return us, strings.Join(rs, "; ")
}

func (s *setup) accepted(t *testing.T) {
	t.Helper()
	if us, why := s.admit(t, clean); why != "" || len(us) != 1 {
		t.Fatalf("rejected: %s (%d units)", why, len(us))
	}
}

func (s *setup) rejected(t *testing.T, tool Tool, want string) {
	t.Helper()
	if us, why := s.admit(t, tool); !strings.Contains(why, want) || us != nil {
		t.Fatalf("reasons %q, want %q", why, want)
	}
}

func TestAcceptedInEveryMode(t *testing.T) {
	for _, mode := range []string{ModeBlind, ModeReplay, ModeValidation, ModeDev} {
		t.Run(mode, func(t *testing.T) { newSetup(t, mode, false, false).accepted(t) })
	}
}

func TestBugDerivedCorpus(t *testing.T) {
	newSetup(t, ModeBlind, true, true).rejected(t, clean, "is derived from a bug")
	newSetup(t, ModeReplay, true, true).accepted(t)
	// A corpus that hides its units' origin is refused in every mode.
	for _, mode := range []string{ModeBlind, ModeReplay, ModeDev} {
		newSetup(t, mode, true, false).rejected(t, clean, "does not say so")
	}
}

func TestDenylist(t *testing.T) {
	s := newSetup(t, ModeBlind, false, false)
	b, _ := os.ReadFile(filepath.Join(s.root, "corpus/units.jsonl"))
	write(t, s.root, DenylistPath, []byte(ids.Sum(b)+"  some/file\n"))
	s.rejected(t, clean, "corpus corpus/units.jsonl is on the denylist")

	// The unit's own document is listed, not the file that carries it.
	write(t, s.root, DenylistPath, []byte(ids.Sum(unitDoc(t, false))+"  some/unit.json\n"))
	s.rejected(t, clean, "is on the denylist")

	// Other modes do not consult the list.
	s.m.RunMode = ModeDev
	s.accepted(t)
}

func TestDenylistMissingFailsClosed(t *testing.T) {
	s := newSetup(t, ModeBlind, false, false)
	if err := os.Remove(filepath.Join(s.root, DenylistPath)); err != nil {
		t.Fatal(err)
	}
	s.rejected(t, clean, "denylist.sha256 is missing")
	write(t, s.root, DenylistPath, []byte("garbage\n"))
	s.rejected(t, clean, "cannot read")
}

func TestBlindNeverReadsBench(t *testing.T) {
	s := newSetup(t, ModeBlind, false, false)
	write(t, s.root, "bench/u.jsonl", unitDoc(t, false))
	b, _ := os.ReadFile(filepath.Join(s.root, "bench/u.jsonl"))
	s.m.CorpusInputs = []ir.CorpusInput{{Path: "bench/u.jsonl", SHA256: ids.Sum(b)}}
	s.rejected(t, clean, "below bench/")
	// also through a link from elsewhere
	if err := os.Symlink(filepath.Join(s.root, "bench"), filepath.Join(s.root, "innocent")); err != nil {
		t.Skip(err)
	}
	s.m.CorpusInputs[0].Path = "innocent/u.jsonl"
	s.rejected(t, clean, "below bench/")
}

func TestCorpusIntegrity(t *testing.T) {
	s := newSetup(t, ModeDev, false, false)
	s.m.CorpusInputs[0].SHA256 = strings.Repeat("a", 64)
	s.rejected(t, clean, "sha256 differs")
	s = newSetup(t, ModeDev, false, false)
	s.m.CorpusInputs[0].Path = "../outside.jsonl"
	s.rejected(t, clean, "not relative to the root")
	s = newSetup(t, ModeDev, false, false)
	bad := strings.Replace(string(unitDoc(t, false)), `"seed":42`, `"seed":43`, 1)
	write(t, s.root, "corpus/units.jsonl", []byte(bad))
	s.m.CorpusInputs[0].SHA256 = ids.Sum([]byte(bad))
	s.rejected(t, clean, "is not its hash")
}

// Two written forms of one unit (here: types reordered) share a unit_id.
func TestTwoFormsOfOneUnit(t *testing.T) {
	s := newSetup(t, ModeDev, false, false)
	var u ir.Unit
	if err := json.Unmarshal(unitDoc(t, false), &u); err != nil {
		t.Fatal(err)
	}
	u.Module.Types[0], u.Module.Types[1] = u.Module.Types[1], u.Module.Types[0]
	b, _ := json.Marshal(u)
	both := append(append(unitDoc(t, false), '\n'), b...)
	write(t, s.root, "corpus/units.jsonl", both)
	s.m.CorpusInputs[0].SHA256 = ids.Sum(both)
	s.rejected(t, clean, "two different written forms")
}

func TestRelativeRootBehindALink(t *testing.T) {
	s := newSetup(t, ModeDev, false, false)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(s.root, link); err != nil {
		t.Skip(err)
	}
	t.Chdir(link)
	s.root = "."
	s.accepted(t)
}

func TestToolState(t *testing.T) {
	for _, mode := range []string{ModeBlind, ModeReplay, ModeValidation} {
		s := newSetup(t, mode, false, false)
		s.m.ToolDirty = true
		s.rejected(t, clean, "need a clean tool")
		s = newSetup(t, mode, false, false)
		s.rejected(t, Tool{Commit: commit, Known: true, Dirty: true}, "need a clean tool")
		s.rejected(t, Tool{}, "VCS stamp")
		s.rejected(t, Tool{Commit: strings.Repeat("f", 40), Known: true}, "not the commit of the running binary")
	}
	s := newSetup(t, ModeDev, false, false)
	s.rejected(t, Tool{Commit: commit, Known: true, Dirty: true}, "tool_dirty=false")
	s.m.ToolDirty = true
	if _, why := s.admit(t, Tool{}); why != "" {
		t.Fatal(why)
	}
}

func TestToyEnginesOnlyInDevAndValidation(t *testing.T) {
	for _, prefix := range []string{"ref-", "seeded-"} {
		for mode, ok := range map[string]bool{ModeDev: true, ModeValidation: true, ModeBlind: false, ModeReplay: false} {
			s := newSetup(t, mode, false, false)
			s.m.Engines = append(s.m.Engines, ir.EngineRef{Name: "toy", Version: prefix + commit, Mode: "inproc", Source: "go:example.org/x@" + commit})
			if ok {
				s.accepted(t)
			} else {
				s.rejected(t, clean, "must not appear in a "+mode+" campaign")
			}
		}
	}
	s := newSetup(t, ModeDev, false, false)
	for _, v := range []string{"v1", "ref-" + strings.Repeat("f", 40), "seeded-"} {
		s.m.Engines[0] = ir.EngineRef{Name: "toy", Version: v, Mode: "inproc", Source: "go:example.org/x@v1"}
		s.rejected(t, clean, "neither ref- nor seeded-")
	}
}

func TestTamperedManifest(t *testing.T) {
	s := newSetup(t, ModeDev, false, false)
	l, err := Seal(s.m)
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.Replace(string(l.Raw), `"wall_ms":1000`, `"wall_ms":9000`, 1)
	l2, err := Load([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(l2.Validate(), ";"); !strings.Contains(got, "campaign_id") || !strings.Contains(got, "policy_sha") {
		t.Fatal(got)
	}
	if _, err := Load([]byte(strings.Replace(string(l.Raw), `"seeds"`, `"extra":1,"seeds"`, 1))); err == nil {
		t.Fatal("unknown key accepted")
	}
}

func TestLimitsAreRequired(t *testing.T) {
	for _, x := range []any{nil, map[string]any{}, map[string]any{"wall_ms": 1.0}, map[string]any{"wall_ms": 0.0, "rss_mib": 1.0},
		map[string]any{"wall_ms": 1.5, "rss_mib": 1.0}, map[string]any{"wall_ms": 1.0, "rss_mib": 1.0, "x": 1.0}} {
		if _, err := LimitsOf(ir.Manifest{GeneratorPolicy: map[string]any{"executor": x}}); err == nil {
			t.Errorf("accepted %v", x)
		}
	}
	l, err := LimitsOf(ir.Manifest{GeneratorPolicy: map[string]any{"executor": map[string]any{"wall_ms": 30000.0, "rss_mib": 1024.0}}})
	if err != nil || l.Wall != 30*time.Second || l.RSSMiB != 1024 {
		t.Fatal(l, err)
	}
	for _, mode := range []string{ModeBlind, ModeReplay, ModeValidation, ModeDev} {
		s := newSetup(t, mode, false, false)
		s.m.GeneratorPolicy = map[string]any{}
		s.rejected(t, clean, "generator_policy.executor is missing")
	}
}

func TestValidationKeepsEmptyFaultSet(t *testing.T) {
	s := newSetup(t, ModeValidation, false, false)
	l, err := Seal(s.m)
	if err != nil || !strings.Contains(string(l.Raw), `"seeded_fault_set":[]`) {
		t.Fatal(err, string(l.Raw))
	}
}

func TestCleanRoomSHAIgnoresCorpusOrder(t *testing.T) {
	a := ir.CorpusInput{SHA256: strings.Repeat("a", 64)}
	b := ir.CorpusInput{SHA256: strings.Repeat("b", 64)}
	if CleanRoomSHA([]ir.CorpusInput{a, b}, "p") != CleanRoomSHA([]ir.CorpusInput{b, a}, "p") {
		t.Fatal("order matters")
	}
}
