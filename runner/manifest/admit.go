package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// DenylistPath is the clean-room denylist, relative to the repository root.
const DenylistPath = "bench/denylist.sha256"

// Versions of the two engines named "toy".
const (
	refPrefix    = "ref-"
	seededPrefix = "seeded-"
)

// Tool is the commit the running binary was built from. Known is false if
// the binary carries no VCS stamp (go run, go test).
type Tool struct {
	Commit string
	Dirty  bool
	Known  bool
}

// Reported says whether results of a run mode may be reported.
func Reported(mode string) bool {
	return mode == ModeBlind || mode == ModeReplay || mode == ModeValidation
}

// Admit is the startup check (contracts/v3 README, clean-room and honesty). It
// returns the units to run and the reasons to reject the campaign; a campaign
// with reasons must not run, and its rejection must be recorded.
//
// Blind campaigns fail closed: a missing or unreadable denylist is a reason,
// and nothing below bench/ is even opened.
func Admit(l Loaded, tool Tool, root string) (units []CorpusUnit, reasons []string) {
	m := l.M
	bad := func(f string, a ...any) { reasons = append(reasons, fmt.Sprintf(f, a...)) }
	for _, p := range l.Validate() {
		bad("invalid manifest: %s", p)
	}

	// Tool state.
	if tool.Known && tool.Commit != m.ToolCommit {
		bad("tool_commit is not the commit of the running binary")
	}
	if Reported(m.RunMode) {
		if m.ToolDirty || tool.Dirty {
			bad("%s campaigns need a clean tool (tool_dirty=false)", m.RunMode)
		}
		if !tool.Known {
			bad("%s campaigns need a binary with a VCS stamp", m.RunMode)
		}
	} else if tool.Known && tool.Dirty && !m.ToolDirty {
		bad("tool_dirty=false, but the running binary was built from a dirty tree")
	}

	// The two engines named "toy" are test instruments, never engines under test.
	for _, e := range m.Engines {
		if e.Name != "toy" {
			continue
		}
		if e.Version != refPrefix+m.ToolCommit && e.Version != seededPrefix+m.ToolCommit {
			bad("engine toy: version %q is neither ref- nor seeded- at the tool commit", e.Version)
		}
		if m.RunMode != ModeDev && m.RunMode != ModeValidation {
			bad("engine toy@%s must not appear in a %s campaign", e.Version, m.RunMode)
		}
	}

	blind := m.RunMode == ModeBlind
	var deny map[string]bool
	if blind {
		var err error
		if deny, err = ReadDenylist(filepath.Join(root, DenylistPath)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				bad("clean-room: %s is missing", DenylistPath)
			} else {
				bad("clean-room: cannot read %s", DenylistPath)
			}
		}
	}
	seen := map[string]CorpusUnit{}
	for _, c := range m.CorpusInputs {
		if blind {
			stop := false
			if c.DerivedFromBug {
				bad("clean-room: corpus %s is derived from a bug", c.Path)
				stop = true
			}
			if deny[c.SHA256] {
				bad("clean-room: corpus %s is on the denylist", c.Path)
				stop = true
			}
			if _, rel, err := insideRoot(root, c.Path); err == nil && inBench(rel) {
				bad("clean-room: corpus %s is below bench/", c.Path)
				stop = true
			}
			if stop {
				continue
			}
		}
		f, err := ReadCorpus(root, c.Path)
		if f.SHA != "" && f.SHA != c.SHA256 {
			bad("corpus %s: sha256 differs from the manifest", c.Path)
			if deny[f.SHA] {
				bad("clean-room: corpus %s is on the denylist", c.Path)
			}
			continue
		}
		if err != nil {
			bad("corpus %s: unreadable: %v", c.Path, err)
			continue
		}
		for _, cu := range f.Units {
			u := cu.Unit
			if u.Provenance.DerivedFromBug && !c.DerivedFromBug {
				bad("clean-room: unit %s is derived from a bug, but corpus %s does not say so", u.UnitID, c.Path)
			}
			for _, h := range cu.Hashes {
				if deny[h] {
					bad("clean-room: unit %s is on the denylist", u.UnitID)
					break
				}
			}
			if v, ok := illFormed(u); ok {
				bad("unit %s is ill-formed: %s", u.UnitID, v)
			}
			// The unit_id hashes the canonical form, so two different documents
			// can share it. Only one of them would run.
			if have, dup := seen[u.UnitID]; !dup {
				seen[u.UnitID] = cu
				units = append(units, cu)
			} else if !bytes.Equal(have.Raw, cu.Raw) {
				bad("unit %s occurs in two different written forms", u.UnitID)
			}
		}
	}
	if len(reasons) > 0 {
		return nil, reasons
	}
	return units, nil
}

// illFormed returns the first violation of u. TypecheckUnit checks opseq tuples
// against the initial module, which is not their module after an update_model
// op, so those findings are ignored for such units.
func illFormed(u ir.Unit) (ir.Violation, bool) {
	remodels := false
	for _, op := range u.Opseq {
		remodels = remodels || op.Op == "update_model"
	}
	for _, v := range ir.TypecheckUnit(u) {
		if !remodels || !strings.HasPrefix(v.Path, "opseq[") {
			return v, true
		}
	}
	return ir.Violation{}, false
}

// RejectedError is returned when a campaign is refused at startup.
type RejectedError struct{ Reasons []string }

func (e *RejectedError) Error() string { return "campaign rejected: " + strings.Join(e.Reasons, "; ") }
