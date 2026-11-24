package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

const camp = "c_2e7d2c03a9507ae2"

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(context.Background(), filepath.Join(t.TempDir(), "s.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func typed[T any](t *testing.T, name string) T {
	t.Helper()
	var v T
	_, raw := example(t, name)
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// filled is a store with one campaign, build, config and unit.
func filled(t *testing.T, mode string) *Store {
	s, ctx := openStore(t), context.Background()
	m := typed[ir.Manifest](t, "manifest")
	m.RunMode = mode
	must(t, s.AddCampaign(ctx, m, []byte(`{}`), strings.Repeat("a", 64), ""))
	must(t, s.AddEngineBuild(ctx, "b", m.Engines[0]))
	must(t, s.AddEngineBuild(ctx, "b", m.Engines[0]))
	must(t, s.AddConfig(ctx, "k_1", "openfga", contract.Config{"a": 1}))
	must(t, s.AddUnits(ctx, camp, []UnitDoc{{Unit: typed[ir.Unit](t, "unit")}}))
	return s
}

func obs(id string, f func(*ir.Observation)) ir.Observation {
	v := "ALLOW"
	o := ir.Observation{ObsID: id, CampaignID: camp, UnitID: "u_0057d418c55cd806", EngineBuildID: "b", ConfigID: "k_1", QuerySource: "final",
		RepeatIndex: 1, Decision: ir.Decision{API: "check", Verdict: &v, RawSHA256: strings.Repeat("a", 64)}, LatencyUS: 3}
	if f != nil {
		f(&o)
	}
	return o
}

func TestObservationsRoundTrip(t *testing.T) {
	s, ctx := filled(t, "dev"), context.Background()
	item, clock, tok := 1, int64(7), "r1"
	in := []ir.Observation{
		obs("o_1", nil),
		obs("o_2", func(o *ir.Observation) {
			o.BatchItemIndex, o.ClockNS, o.RevisionToken, o.Decision.API = &item, &clock, &tok, "batch_check_item"
		}),
		obs("o_3", func(o *ir.Observation) {
			o.Decision.Verdict, o.Decision.Error = nil, &ir.DecisionError{Class: "harness"}
		}),
	}
	must(t, s.AddObservations(ctx, in))
	got, err := s.Observations(ctx, camp, "b", []string{"u_0057d418c55cd806", "u_x"})
	must(t, err)
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("got %+v\nwant %+v", got, in)
	}
	c, err := s.CountsOf(ctx, camp)
	must(t, err)
	if c.Observations != 3 || c.Issued != 2 || c.Units != 1 || c.Configs != 1 {
		t.Fatalf("%+v", c)
	}
	if err := s.AddObservations(ctx, in[:1]); err == nil {
		t.Fatal("duplicate obs_id accepted")
	}
}

func TestUnitsAreStoredAsWritten(t *testing.T) {
	s, ctx := filled(t, "dev"), context.Background()
	// Not canonical: types and operands out of order, and a ">" to escape.
	u := typed[ir.Unit](t, "unit")
	u.UnitID = "u_2"
	u.Module.Types[0], u.Module.Types[3] = u.Module.Types[3], u.Module.Types[0]
	raw := []byte("{ \"unit_id\":\"u_3\",   \"z\":\">\", \"a\":1 }")
	v := u
	v.UnitID = "u_3"
	must(t, s.AddUnits(ctx, camp, []UnitDoc{{Unit: u}, {v, raw}}))
	get := func(id string) (out string) {
		must(t, s.DB().QueryRow("SELECT unit_json FROM units WHERE unit_id=?", id).Scan(&out))
		return
	}
	if get("u_3") != string(raw) {
		t.Fatal(get("u_3"))
	}
	var back ir.Unit
	must(t, json.Unmarshal([]byte(get("u_2")), &back))
	if !reflect.DeepEqual(back, u) || strings.Contains(get("u_2"), "\\u003e") {
		t.Fatal(get("u_2"))
	}
}

// A failing row must not leave part of its batch behind.
func TestObservationsAreAtomic(t *testing.T) {
	s, ctx := filled(t, "dev"), context.Background()
	if err := s.AddObservations(ctx, []ir.Observation{obs("o_1", nil), obs("o_2", func(o *ir.Observation) { o.UnitID = "u_unknown" })}); err == nil {
		t.Fatal("unknown unit accepted")
	}
	if c, _ := s.CountsOf(ctx, camp); c.Observations != 0 {
		t.Fatalf("%d rows left", c.Observations)
	}
}

func TestCleanRoomTriggerIsNotSwallowed(t *testing.T) {
	s := filled(t, "blind")
	u := typed[ir.Unit](t, "unit")
	u.UnitID, u.Provenance.DerivedFromBug = "u_bug", true
	if err := s.AddUnits(context.Background(), camp, []UnitDoc{{Unit: u}}); err == nil || !strings.Contains(err.Error(), "clean-room") {
		t.Fatal(err)
	}
}

func TestConfigBelongsToOneEngine(t *testing.T) {
	s, ctx := filled(t, "dev"), context.Background()
	must(t, s.AddConfig(ctx, "k_1", "openfga", contract.Config{"a": 1}))
	if err := s.AddConfig(ctx, "k_1", "spicedb", contract.Config{"a": 1}); err == nil {
		t.Fatal("config id shared by two engines")
	}
}

func TestDiscrepanciesAreIdempotent(t *testing.T) {
	s, ctx := filled(t, "dev"), context.Background()
	d := typed[ir.Discrepancy](t, "discrepancy")
	d.CampaignID = camp
	for i, want := range []int{1, 0} {
		n, err := s.AddDiscrepancies(ctx, []ir.Discrepancy{d})
		must(t, err)
		if n != want {
			t.Fatalf("round %d: %d new", i, n)
		}
	}
}

func TestRejectedAndEnded(t *testing.T) {
	s, ctx := openStore(t), context.Background()
	m := typed[ir.Manifest](t, "manifest")
	must(t, s.AddCampaign(ctx, m, []byte(`{"x":1}`), strings.Repeat("a", 64), "clean-room: no"))
	must(t, s.EndCampaign(ctx, camp, "aborted", map[string]int{"n": 1}))
	cs, err := s.Campaigns(ctx)
	must(t, err)
	if len(cs) != 1 || cs[0].Rejected != "clean-room: no" || string(cs[0].Manifest) != `{"x":1}` || cs[0].Status != "aborted" || string(cs[0].Summary) != `{"n":1}` {
		t.Fatalf("%+v", cs)
	}
}
