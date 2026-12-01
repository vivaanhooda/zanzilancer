package openfga

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
)

func TestProfileCopy(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot, "docs/profiles/openfga.profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, profileJSON) {
		t.Error("openfga.profile.json differs from docs/profiles/openfga.profile.json")
	}
}

func TestProfileMatchesAdapter(t *testing.T) {
	p, err := ProfileTyped()
	if err != nil {
		t.Fatal(err)
	}
	if p.ProfileVersion != "zl-profile/3" || p.Engine != Name {
		t.Errorf("got %s for %s", p.ProfileVersion, p.Engine)
	}
	if !inVersionRange(inprocVersion) || inVersionRange("v1.13.0") || inVersionRange("v1.24.0") {
		t.Errorf("version_range %q", p.VersionRange)
	}
	ids := map[string]bool{}
	for i, a := range p.Axes {
		ids[a.ID] = true
		if axisSetters[a.ID] == nil {
			t.Errorf("axis %s has no setter", a.ID)
		}
		if _, ok := matchValue(a, a.Default); !ok {
			t.Errorf("axis %s: default %v is not one of its values", a.ID, a.Default)
		}
		if got := New().ConfigAxes()[i]; got.ID != a.ID || len(got.Values) != len(a.Values) {
			t.Errorf("ConfigAxes()[%d] = %+v", i, got)
		}
	}
	for id := range axisSetters {
		if !ids[id] {
			t.Errorf("setter %s is not a profile axis", id)
		}
	}
}

// TestPromiseIsDroppedOutsideVersionRange: an image the profile does not cover
// is served the same profile without negative_cycle, and nobody else's copy
// changes. No container starts.
func TestPromiseIsDroppedOutsideVersionRange(t *testing.T) {
	full, err := toMap(engineProfile.typed)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := engineProfile.typed.Features["negative_cycle"]; !ok || f.Note != "fail_closed" {
		t.Fatalf("the pinned profile makes no promise to drop: %+v", f)
	}
	without, err := toMap(engineProfile.typed)
	if err != nil {
		t.Fatal(err)
	}
	delete(without["features"].(map[string]any), "negative_cycle")

	for version, covered := range map[string]bool{
		"v1.23.0": true, "v1.23.9": true, "1.23.0": true,
		"v1.5.2": false, "v1.5.3": false, "v1.13.1": false, "v1.22.9": false, "v1.24.0": false, "v2.23.0": false,
		"v1.23.0-rc1": false, "v1.23": false, "": false, "latest": false,
	} {
		want := without
		if covered {
			want = full
		}
		if got := NewContainer(Image{Version: version}).Profile(); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: served profile is not the expected one (covered %v)", version, covered)
		}
	}
	if !reflect.DeepEqual(New().Profile(), full) {
		t.Error("New() lost part of its profile")
	}
	if p, err := ProfileTyped(); err != nil || p.Features["negative_cycle"].Note != "fail_closed" {
		t.Errorf("ProfileTyped lost the promise (%v)", err)
	}
}

func TestRelaxationsAreRegistered(t *testing.T) {
	p, err := ProfileTyped()
	if err != nil {
		t.Fatal(err)
	}
	if err := oracles.ValidateProfile(p); err != nil {
		t.Error(err)
	}
	ids := oracles.RelaxationIDs()
	declared := map[string]bool{}
	for _, r := range p.Relaxations {
		if declared[r.ID] = true; ids[r.ID] != r.Weakening {
			t.Errorf("relaxation %s: weakening %q, registered %q", r.ID, r.Weakening, ids[r.ID])
		}
	}
	if !declared["excluded_not_listed"] {
		t.Error("excluded_not_listed is not declared")
	}
}

// TestListUsersOmitsExclusions is the evidence for excluded_not_listed: a
// wildcard is listed, and the subject excluded from it is nowhere.
func TestListUsersOmitsExclusions(t *testing.T) {
	m := tiny()
	m.Types[2].Relations[0].Expr = exclude(this, computed("banned"))
	m.Types[2].Relations = append(m.Types[2].Relations, ir.RelDef{Name: "banned", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: this})
	in := startInprocT(t, nil)
	load(t, in, m, []ir.Tuple{tup("doc", "d1", "viewer", ir.Subject{Type: "user", Wildcard: true}), tup("doc", "d1", "banned", user("u1"))})
	d := ask(t, in, ir.Query{Kind: "list_subjects", Relation: "viewer", Object: &ir.ObjectRef{Type: "doc", ID: "d1"}, SubjectType: "user"}, "")[0]
	if got := render([]ir.Decision{d}, ""); got != "{user:*}" || d.Enum.Excluded != nil {
		t.Errorf("%s, excluded %+v", got, d.Enum.Excluded)
	}
	if got := verdict(ask(t, in, check(user("u1"), "viewer", "doc", "d1"), "")[0]); got != "DENY" {
		t.Errorf("excluded user: %s", got)
	}
}
