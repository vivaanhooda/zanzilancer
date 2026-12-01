package openfga

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// profileJSON is a copy of docs/profiles/openfga.profile.json: go:embed cannot
// reach outside the package. TestProfileCopy keeps the two identical.
//
//go:embed openfga.profile.json
var profileJSON []byte

type loadedProfile struct {
	typed ir.Profile
	raw   contract.Profile
}

// engineProfile is immutable after package initialisation.
var engineProfile = mustLoadProfile()

func mustLoadProfile() *loadedProfile {
	p, err := ProfileTyped()
	if err != nil {
		panic(err) // the embedded file is checked by the tests
	}
	raw, err := toMap(p)
	if err != nil {
		panic(err)
	}
	return &loadedProfile{typed: p, raw: raw}
}

// ProfileTyped returns the OpenFGA capability profile (zl-profile/3).
func ProfileTyped() (ir.Profile, error) {
	var p ir.Profile
	if err := ir.UnmarshalStrict(profileJSON, &p); err != nil {
		return p, fmt.Errorf("openfga: embedded profile: %w", err)
	}
	return p, nil
}

var releaseVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

// inVersionRange reports whether v ("v1.23.0") is in the profile's
// version_range, i.e. whether the profile was read at that version. Anything
// but a plain release version (a pre-release, a typo) is outside.
func inVersionRange(v string) bool {
	if !releaseVersion.MatchString(v) {
		return false
	}
	for _, bound := range strings.Fields(engineProfile.typed.VersionRange) {
		lower, isLower := strings.CutPrefix(bound, ">=")
		upper, isUpper := strings.CutPrefix(bound, "<")
		if isLower && versionLess(v, lower) || isUpper && !versionLess(v, upper) {
			return false
		}
	}
	return true
}

// versionLess compares x.y.z versions, with or without a leading v.
func versionLess(a, b string) bool {
	var x, y [3]int
	_, _ = fmt.Sscanf(strings.TrimPrefix(a, "v"), "%d.%d.%d", &x[0], &x[1], &x[2])
	_, _ = fmt.Sscanf(strings.TrimPrefix(b, "v"), "%d.%d.%d", &y[0], &y[1], &y[2])
	for i := range x {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return false
}
