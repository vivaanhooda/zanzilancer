package manifest

import (
	"fmt"
	"strconv"
	"strings"
)

// InVersionRange reports whether an engine version ("v1.23.0", "1.23.0-rc.1")
// satisfies a profile's version_range: space-separated comparators
// (>=, >, <=, <, =), all of which must hold, e.g. ">=1.23.0 <1.24.0".
// A pre-release sorts before its release, as in semver.
func InVersionRange(version, rng string) (bool, error) {
	v, err := parseVersion(version)
	if err != nil {
		return false, err
	}
	fields := strings.Fields(rng)
	if len(fields) == 0 {
		return false, fmt.Errorf("empty version_range")
	}
	for _, c := range fields {
		op := c[:len(c)-len(strings.TrimLeft(c, "<>=~^!"))]
		w, err := parseVersion(c[len(op):])
		if err != nil {
			return false, fmt.Errorf("version_range %q: %w", rng, err)
		}
		d := v.cmp(w)
		ok := false
		switch op {
		case ">=":
			ok = d >= 0
		case ">":
			ok = d > 0
		case "<=":
			ok = d <= 0
		case "<":
			ok = d < 0
		case "=", "":
			ok = d == 0
		default:
			return false, fmt.Errorf("version_range %q: unknown operator %q", rng, op)
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

type version struct {
	n   [3]int
	pre string
}

func parseVersion(s string) (version, error) {
	var v version
	core, pre, _ := strings.Cut(strings.TrimPrefix(s, "v"), "-")
	core, _, _ = strings.Cut(core, "+") // build metadata does not order
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("version %q is not major.minor.patch", s)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, fmt.Errorf("version %q is not major.minor.patch", s)
		}
		v.n[i] = n
	}
	v.pre = pre
	return v, nil
}

func (v version) cmp(w version) int {
	for i := range v.n {
		if v.n[i] != w.n[i] {
			if v.n[i] < w.n[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case v.pre == w.pre:
		return 0
	case v.pre == "":
		return 1
	case w.pre == "":
		return -1
	case v.pre < w.pre:
		return -1
	}
	return 1
}
