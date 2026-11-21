package ids

import (
	"testing"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

func TestCanonicalKeepsHTMLAndSortsKeys(t *testing.T) {
	b, err := CanonicalRaw([]byte(`{"b": "<>&", "a": 12345678901234567890}`))
	if err != nil || string(b) != `{"a":12345678901234567890,"b":"<>&"}` {
		t.Fatalf("%s %v", b, err)
	}
	if _, err := CanonicalRaw([]byte(`{} {}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
}

// Axis values reach the id both from Go code and from decoded JSON.
func TestConfigIDIgnoresNumberType(t *testing.T) {
	a, _ := Config(contract.Config{"x": 25, "y": true})
	b, _ := Config(contract.Config{"y": true, "x": 25.0})
	c, _ := Config(contract.Config{"y": false, "x": 25.0})
	if a != b || a == c || len(a) != 18 {
		t.Fatal(a, b, c)
	}
}

func TestObservationIDCoversEveryField(t *testing.T) {
	zero, one := 0, 1
	base := ir.Observation{CampaignID: "c", UnitID: "u", EngineBuildID: "b", ConfigID: "k", QuerySource: "final", QueryIndex: 1, RepeatIndex: 1, OpCursor: 1}
	seen := map[string]int{}
	for i, f := range []func(*ir.Observation){
		func(*ir.Observation) {},
		func(o *ir.Observation) { o.CampaignID = "x" },
		func(o *ir.Observation) { o.UnitID = "x" },
		func(o *ir.Observation) { o.EngineBuildID = "x" },
		func(o *ir.Observation) { o.ConfigID = "x" },
		func(o *ir.Observation) { o.QuerySource = "opseq" },
		func(o *ir.Observation) { o.QueryIndex = 2 },
		func(o *ir.Observation) { o.BatchItemIndex = &zero },
		func(o *ir.Observation) { o.BatchItemIndex = &one },
		func(o *ir.Observation) { o.RepeatIndex = 2 },
		func(o *ir.Observation) { o.OpCursor = 2 },
	} {
		o := base
		f(&o)
		id, err := Observation(o)
		if err != nil || len(id) != 18 {
			t.Fatal(id, err)
		}
		if j, dup := seen[id]; dup {
			t.Fatalf("variants %d and %d collide", i, j)
		}
		seen[id] = i
	}
	// Outcome fields are not part of the id.
	o := base
	o.LatencyUS = 99
	id, _ := Observation(o)
	if _, ok := seen[id]; !ok {
		t.Fatal("latency changed the id")
	}
}

func TestCampaignIDIgnoresOnlyItself(t *testing.T) {
	a, _ := Campaign([]byte(`{"campaign_id":"c_1","x":1}`))
	b, _ := Campaign([]byte(`{"x":1}`))
	c, _ := Campaign([]byte(`{"x":2}`))
	if a != b || a == c {
		t.Fatal(a, b, c)
	}
}
