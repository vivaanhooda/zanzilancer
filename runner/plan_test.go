package runner

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/ref"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/runner/matrix"
)

func exampleUnit(t *testing.T) ir.Unit {
	t.Helper()
	b, err := os.ReadFile("../contracts/v3/examples/unit.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var u ir.Unit
	if err := json.Unmarshal(b, &u); err != nil {
		t.Fatal(err)
	}
	return seal(t, u)
}

func seal(t *testing.T, u ir.Unit) ir.Unit {
	t.Helper()
	id, err := ir.UnitID(u)
	if err != nil {
		t.Fatal(err)
	}
	u.UnitID = id
	return u
}

// variant is u with another rule name, so another unit_id.
func variant(t *testing.T, u ir.Unit, name string) ir.Unit {
	u.Provenance.GeneratorRules = []string{name}
	return seal(t, u)
}

type fake struct{ ds []oracles.Derivation }

func (fake) ID() string { return "O4" }
func (f fake) Derive(ir.Unit, ir.Profile) ([]oracles.Derivation, error) {
	return f.ds, nil
}
func (fake) Evaluate(oracles.Input) (oracles.Result, error) { return oracles.Result{}, nil }

func plan(t *testing.T, p *AxisPlanner, u ir.Unit, ds ...oracles.Derivation) (Plan, error) {
	t.Helper()
	prof, err := ref.ProfileTyped()
	if err != nil {
		t.Fatal(err)
	}
	return p.Plan(u, prof, []oracles.Family{fake{ds}}, 0)
}

func TestKIsAtLeastTheManifests(t *testing.T) {
	prof, _ := ref.ProfileTyped()
	p := &AxisPlanner{KRepeats: 3}
	for k, want := range map[int]int{0: 3, 2: 3, 5: 5} {
		got, err := p.Plan(exampleUnit(t), prof, nil, k)
		if err != nil || got.K != want || len(got.Configs) != 3 {
			t.Errorf("k=%d: %d, %d configs, %v", k, got.K, len(got.Configs), err)
		}
	}
}

func TestGroupsRunEachUnitOnce(t *testing.T) {
	u := exampleUnit(t)
	a, b, c := variant(t, u, "a"), variant(t, u, "b"), variant(t, u, "c")
	p, err := plan(t, &AxisPlanner{}, u,
		oracles.Derivation{ID: "1", Unit: b}, oracles.Derivation{ID: "2", Unit: a, CoLocate: true},
		oracles.Derivation{ID: "3", Unit: b}, oracles.Derivation{ID: "4", Unit: c, CoLocate: true},
		oracles.Derivation{ID: "5", Unit: a}, // also wanted alone: the co-located run is kept
		oracles.Derivation{ID: "6", Unit: u})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Derived) != 6 {
		t.Fatalf("%d derivations; the oracles need all of them", len(p.Derived))
	}
	want := []group{{base: u, coLocated: []ir.Unit{a, c}}, {base: b}}
	if got := p.groups(); !reflect.DeepEqual(got, want) {
		t.Fatalf("%d groups: %+v", len(got), got)
	}
}

func TestBadDerivationsAreErrors(t *testing.T) {
	u := exampleUnit(t)
	moved := u
	moved.Tuples = moved.Tuples[1:]
	unsealed := u
	unsealed.Seed++
	bug := u
	bug.Provenance.DerivedFromBug = true
	for name, c := range map[string]struct {
		u    ir.Unit
		d    oracles.Derivation
		want string
	}{
		"co-located with another state": {u, oracles.Derivation{ID: "x", Unit: seal(t, moved), CoLocate: true}, "changes the state"},
		"stale id":                      {u, oracles.Derivation{ID: "x", Unit: unsealed}, "is not its hash"},
		"hides its origin":              {seal(t, bug), oracles.Derivation{ID: "x", Unit: variant(t, u, "y")}, "drops derived_from_bug"},
	} {
		if _, err := plan(t, &AxisPlanner{}, c.u, c.d); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestUnsupportedExtendedFeature(t *testing.T) {
	prof, _ := ref.ProfileTyped()
	u := exampleUnit(t)
	u.Provenance.ExtendedFeatures = []ir.ExtendedFeature{ir.FeatArrowTargetPartial}
	if _, err := (&AxisPlanner{}).Plan(u, prof, nil, 1); err != nil {
		t.Fatal(err)
	}
	delete(prof.Features, "arrow_target_partial")
	if _, err := (&AxisPlanner{}).Plan(u, prof, nil, 1); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestFaultsAreInEveryConfigAndOmissionsAreCounted(t *testing.T) {
	prof, _ := ref.ProfileTyped()
	yes := true
	prof.Axes = append(prof.Axes, ir.ProfileAxis{ID: "cond", Values: []any{false, true}, Default: false, EquivalenceClass: "x",
		Preserving: "conditional", Condition: "nobody registered this text", InprocSettable: &yes})
	p := &AxisPlanner{Faults: []string{"F-1"}}
	for range 2 {
		out, err := p.Plan(exampleUnit(t), prof, nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range out.Configs {
			if c["fault.F-1"] != true {
				t.Errorf("%v", c)
			}
		}
	}
	if n := p.Omissions[matrix.Omission{Axis: "cond", Reason: matrix.OmitConditionUnknown}]; n != 2 {
		t.Errorf("omissions %v", p.Omissions)
	}
}

// Two written forms under one unit_id (here: types reordered) must not run as
// one unit.
func TestTwoFormsOfOneUnit(t *testing.T) {
	u := exampleUnit(t)
	other := u
	other.Module.Types = append([]ir.TypeDef(nil), u.Module.Types...)
	other.Module.Types[0], other.Module.Types[1] = other.Module.Types[1], other.Module.Types[0]
	if seal(t, other).UnitID != u.UnitID {
		t.Fatal("test premise: the forms share an id")
	}
	c := &Campaign{claims: map[claimKey]claim{}, raw: map[string][]byte{}}
	e := &engine{build: "b"}
	if _, err := c.claim(e, Plan{Unit: u, Derived: []oracles.Derivation{{Unit: other}}}); err == nil {
		t.Error("within a plan")
	}
	if _, err := c.claim(e, Plan{Unit: u}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.claim(e, Plan{Unit: other}); err == nil {
		t.Error("across plans")
	}
	// The same form again is fine: it is not run twice.
	cl, err := c.claim(e, Plan{Unit: u})
	if err != nil || len(cl.own) != 0 || len(cl.wait) != 1 {
		t.Error(cl, err)
	}
}

func TestFamiliesOf(t *testing.T) {
	fs, err := FamiliesOf(oracles.Registry(), []string{"O3", "O1"})
	if err != nil || len(fs) != 2 || fs[0].ID() != "O1" {
		t.Fatal(fs, err)
	}
	if _, err := FamiliesOf(oracles.Registry(), []string{"O9"}); err == nil {
		t.Fatal("unknown family accepted")
	}
}
