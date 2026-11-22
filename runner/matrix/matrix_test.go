package matrix

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

func yes() *bool { b := true; return &b }

func ax(id, pres string, vals ...any) ir.ProfileAxis {
	return ir.ProfileAxis{ID: id, Values: vals, Default: vals[0], EquivalenceClass: "c", Preserving: pres, InprocSettable: yes()}
}

func never(string) (bool, bool) { return false, false }

func prof() ir.Profile {
	return ir.Profile{Axes: []ir.ProfileAxis{
		ax("a", "preserving", 0.0, 1.0, 2.0), ax("b", "preserving", false, true), ax("c", "preserving_modulo_errors", "x", "y", "z"),
		ax("d", "preserving", 0.0, 1.0), ax("bad", "not_preserving", 0.0, 1.0), ax("cond", "conditional", false, true),
	}}
}

func TestDefaultFlipsAndAllPairs(t *testing.T) {
	p := prof()
	cfgs, om, err := Select(p, never, 7, Options{})
	if err != nil {
		t.Fatal(err)
	}
	has := func(want contract.Config) bool {
		for _, c := range cfgs {
			ok := true
			for k, v := range want {
				ok = ok && c[k] == v
			}
			if ok {
				return true
			}
		}
		return false
	}
	exact := func(want contract.Config) bool {
		for _, c := range cfgs {
			if reflect.DeepEqual(c, want) {
				return true
			}
		}
		return false
	}
	def := contract.Config{"a": 0.0, "b": false, "c": "x", "d": 0.0}
	if !reflect.DeepEqual(cfgs[0], def) {
		t.Fatalf("first config %v", cfgs[0])
	}
	varied := p.Axes[:4]
	for i, x := range varied {
		for _, v := range x.Values {
			flip := contract.Config{}
			for k, w := range def {
				flip[k] = w
			}
			flip[x.ID] = v
			if !exact(flip) {
				t.Errorf("no singleton flip %s=%v", x.ID, v)
			}
			for _, y := range varied[i+1:] {
				for _, w := range y.Values {
					if !has(contract.Config{x.ID: v, y.ID: w}) {
						t.Errorf("pair %s=%v %s=%v not covered", x.ID, v, y.ID, w)
					}
				}
			}
		}
	}
	for _, c := range cfgs {
		if _, ok := c["bad"]; ok {
			t.Error("not_preserving axis was set")
		}
		if _, ok := c["cond"]; ok {
			t.Error("conditional axis set without a known condition")
		}
	}
	want := []Omission{{"bad", OmitNotPreserving}, {"cond", OmitConditionUnknown}}
	if !reflect.DeepEqual(om, want) {
		t.Errorf("omissions %v", om)
	}
}

func TestConditionalAxisNeedsKnownAndOK(t *testing.T) {
	for _, c := range []struct {
		ok, known, varied bool
		why               string
	}{{true, true, true, ""}, {false, true, false, OmitConditionNotMet}, {true, false, false, OmitConditionUnknown}, {false, false, false, OmitConditionUnknown}} {
		cfgs, om, err := Select(prof(), func(string) (bool, bool) { return c.ok, c.known }, 1, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if _, got := cfgs[0]["cond"]; got != c.varied {
			t.Errorf("%+v: varied=%v", c, got)
		}
		if !c.varied && om[1] != (Omission{"cond", c.why}) {
			t.Errorf("%+v: omissions %v", c, om)
		}
	}
}

func TestDeterministicBySeed(t *testing.T) {
	a, _, _ := Select(prof(), never, 3, Options{})
	b, _, _ := Select(prof(), never, 3, Options{})
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same seed, different configs")
	}
}

func TestUnsettableAndUndeclaredDefault(t *testing.T) {
	p := ir.Profile{Axes: []ir.ProfileAxis{ax("a", "preserving", 1.0, 2.0), ax("b", "preserving", 1.0, 2.0)}}
	p.Axes[0].InprocSettable = nil
	p.Axes[1].Default = "planner-selected"
	cfgs, om, err := Select(p, never, 1, Options{})
	if err != nil || len(cfgs) != 1 || len(cfgs[0]) != 0 {
		t.Fatal(cfgs, err)
	}
	if fmt.Sprint(om) != "[{a not_settable} {b default_not_among_values}]" {
		t.Fatal(om)
	}
}

func TestUnknownPreservationIsAnError(t *testing.T) {
	if _, _, err := Select(ir.Profile{Axes: []ir.ProfileAxis{ax("a", "maybe", 1.0, 2.0)}}, never, 1, Options{}); err == nil {
		t.Fatal("accepted")
	}
}

// The committed engine profiles must be plannable.
func TestCommittedProfiles(t *testing.T) {
	paths, _ := filepath.Glob("../../docs/profiles/*.profile.json")
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var p ir.Profile
		if err := ir.UnmarshalStrict(b, &p); err != nil {
			t.Fatal(err)
		}
		cfgs, om, err := Select(p, never, 1, Options{})
		if err != nil || len(cfgs) < 2 {
			t.Fatalf("%s: %d configs, %v", path, len(cfgs), err)
		}
		t.Logf("%s: %d configs, %d axes omitted", filepath.Base(path), len(cfgs), len(om))
	}
}

func TestOptions(t *testing.T) {
	p := prof()
	o := Options{Baseline: map[string]any{"c": "y", "bad": 1.0}, Axes: []string{"b", "c"}, SingletonsOnly: true}
	cfgs, om, err := Select(p, never, 1, o)
	if err != nil {
		t.Fatal(err)
	}
	// default (c=y) + flip b + flips c=x, c=z; no pair rows.
	want := []contract.Config{
		{"b": false, "c": "y", "bad": 1.0}, {"b": true, "c": "y", "bad": 1.0},
		{"b": false, "c": "x", "bad": 1.0}, {"b": false, "c": "z", "bad": 1.0},
	}
	if !reflect.DeepEqual(cfgs, want) {
		t.Fatalf("%v", cfgs)
	}
	if fmt.Sprint(om) != "[{a not_selected} {d not_selected} {bad not_selected} {cond not_selected}]" {
		t.Fatal(om)
	}
	for _, bad := range []Options{{Axes: []string{"nope"}}, {Baseline: map[string]any{"nope": 1}}, {Baseline: map[string]any{"b": "maybe"}}} {
		if _, _, err := Select(p, never, 1, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
