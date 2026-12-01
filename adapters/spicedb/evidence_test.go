package spicedb

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

var citation = regexp.MustCompile(`^([A-Za-z0-9_./-]+)(?::(\d+)(?:-(\d+))?)?@([0-9a-f]{40})$`)

// TestProfileEvidenceAtThePin is the settings-study check against the module cache:
// the sum-verified sources of exactly the version this adapter links. Every
// cited file must exist and have the cited lines.
func TestProfileEvidenceAtThePin(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Version}} {{.Dir}}", "github.com/authzed/spicedb").Output()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	version, dir, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	if version != EngineVersion {
		t.Fatalf("linked %s, profile is for %s", version, EngineVersion)
	}
	p, err := ProfileTyped()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	check := func(where string, ev []string) {
		for _, e := range ev {
			n++
			if strings.HasPrefix(e, "https://") {
				continue
			}
			m := citation.FindStringSubmatch(e)
			if m == nil || m[4] != EngineCommit {
				t.Errorf("%s: bad citation %q", where, e)
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, m[1]))
			if err != nil {
				t.Errorf("%s: %v", where, err)
				continue
			}
			last := m[3]
			if last == "" {
				last = m[2]
			}
			if want, _ := strconv.Atoi(last); want > strings.Count(string(b), "\n")+1 {
				t.Errorf("%s: %s has fewer than %d lines", where, m[1], want)
			}
		}
	}
	for k, f := range p.Features {
		check("features."+k, f.Evidence)
	}
	for _, r := range p.Relaxations {
		check("relaxations."+r.ID, r.Evidence)
	}
	counts := map[string]int{}
	for _, a := range p.Axes {
		check("axes."+a.ID, a.Evidence)
		counts[a.Preserving]++
	}
	for _, c := range p.ConsistencyModes {
		check("consistency_modes."+c.Mode, c.Evidence)
	}
	line := fmt.Sprintf("%d evidence entries checked against %s; axes %v; profile %s (%s)\n", n, version, counts, p.ProfileVersion, ir.ProfileVersion)
	t.Log(line)
	evidence(t, "profile_check.txt", []byte(line))
}
