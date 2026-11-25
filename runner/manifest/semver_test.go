package manifest

import "testing"

func TestInVersionRange(t *testing.T) {
	for _, c := range []struct {
		v, r string
		ok   bool
	}{
		{"v1.23.0", ">=1.23.0 <1.24.0", true},
		{"v1.23.9", ">=1.23.0 <1.24.0", true},
		{"v1.24.0", ">=1.23.0 <1.24.0", false},
		{"v1.13.0", ">=1.23.0 <1.24.0", false},
		{"v1.24.0-rc.1", ">=1.23.0 <1.24.0", true},
		{"v1.23.0-rc.1", ">=1.23.0 <1.24.0", false},
		{"1.57.1", ">=1.57.1 <1.58.0", true},
		{"v2.0.0", ">=0.0.0", true},
		{"v1.0.0", "=1.0.0", true},
		{"v1.0.1", "1.0.0", false},
	} {
		if ok, err := InVersionRange(c.v, c.r); err != nil || ok != c.ok {
			t.Errorf("%s in %q: %v %v", c.v, c.r, ok, err)
		}
	}
	for _, c := range [][2]string{{"seeded-abc", ">=0.0.0"}, {"v1.2", ">=0.0.0"}, {"v1.2.3", ""}, {"v1.2.3", "~1.2.0"}} {
		if _, err := InVersionRange(c[0], c[1]); err == nil {
			t.Errorf("%v accepted", c)
		}
	}
}
