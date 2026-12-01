package ir_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// TestRepoProfilesDecodeStrict checks that the committed engine profiles
// (docs/profiles, the settings study) decode into the typed Profile with no unknown keys.
func TestRepoProfilesDecodeStrict(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "docs", "profiles", "*.profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Skip("no profiles committed")
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var prof ir.Profile
		if err := ir.UnmarshalStrict(b, &prof); err != nil {
			t.Errorf("%s: %v", filepath.Base(p), err)
			continue
		}
		if len(prof.Axes) == 0 {
			t.Errorf("%s: no axes", filepath.Base(p))
		}
	}
}
