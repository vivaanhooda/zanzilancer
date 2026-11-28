package ref

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

const moduleJSON = `{"ir_version":"zl-ir/3","types":[{"name":"user","relations":[]},
 {"name":"doc","relations":[{"name":"blocked","allowed":[{"type":"user"}],"expr":{"op":"this"}},
 {"name":"viewer","allowed":[{"type":"user"}],"expr":{"op":"exclude","base":{"op":"this"},"subtract":{"op":"computed","relation":"blocked"}}}]}]}`

func m(t *testing.T, s string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func tuple(t *testing.T, rel, user string) contract.Tuple {
	return m(t, `{"object":{"type":"doc","id":"d1"},"relation":"`+rel+`","subject":{"type":"user","id":"`+user+`"}}`)
}

func start(t *testing.T, cfg contract.Config) contract.Instance {
	t.Helper()
	in, err := New().Start(context.Background(), "inproc", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.LoadModel(context.Background(), m(t, moduleJSON)); err != nil {
		t.Fatal(err)
	}
	return in
}

func check(t *testing.T, in contract.Instance, c contract.Consistency, tok contract.Token) any {
	t.Helper()
	d, err := in.Check(context.Background(), m(t, `{"kind":"check","subject":{"type":"user","id":"a"},"relation":"viewer","object":{"type":"doc","id":"d1"}}`), c, tok)
	if err != nil {
		t.Fatal(err)
	}
	return d["verdict"]
}

func TestProfile(t *testing.T) {
	p, err := ProfileTyped()
	if err != nil {
		t.Fatal(err)
	}
	a := New()
	if a.Name() != "toy" || a.Version()[:4] != "ref-" || len(a.ConfigAxes()) != len(p.Axes) {
		t.Fatal("identity or axes")
	}
	if NewAt("abc").Version() != "ref-abc" {
		t.Fatal("version")
	}
}

func TestStateAndSnapshots(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"fresh", "shared", "shared_nowitness"} {
		in := start(t, contract.Config{axisMode: mode})
		t1, err := in.Write(ctx, []contract.Tuple{tuple(t, "viewer", "a")})
		if err != nil {
			t.Fatal(err)
		}
		if v := check(t, in, nil, ""); v != "ALLOW" {
			t.Fatalf("%s: %v", mode, v)
		}
		if _, err := in.Write(ctx, []contract.Tuple{tuple(t, "blocked", "a")}); err != nil {
			t.Fatal(err)
		}
		if v := check(t, in, nil, ""); v != "DENY" {
			t.Fatalf("%s: %v", mode, v)
		}
		if v := check(t, in, contract.Consistency{"mode": "at_exact_snapshot"}, t1); v != "ALLOW" {
			t.Fatalf("%s snapshot: %v", mode, v)
		}
		if _, err := in.Delete(ctx, []contract.Tuple{tuple(t, "blocked", "a"), tuple(t, "blocked", "zz")}); err != nil {
			t.Fatal(err)
		}
		if v := check(t, in, nil, ""); v != "ALLOW" {
			t.Fatalf("%s after delete: %v", mode, v)
		}
		if err := in.Reset(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := in.LoadModel(ctx, m(t, moduleJSON)); err != nil {
			t.Fatal(err)
		}
		if v := check(t, in, nil, ""); v != "DENY" {
			t.Fatalf("%s after reset: %v", mode, v)
		}
	}
}

func TestStartRejectsUnknown(t *testing.T) {
	for _, c := range []contract.Config{{"nope": 1}, {axisMode: "bogus"}, {axisMode: 3}} {
		if _, err := New().Start(context.Background(), "inproc", c); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	if _, err := New().Start(context.Background(), "container", nil); err == nil {
		t.Error("accepted container mode")
	}
}

func TestIllFormedIsAHarnessError(t *testing.T) {
	in := start(t, nil)
	if _, err := in.Write(context.Background(), []contract.Tuple{tuple(t, "nope", "a")}); err == nil {
		t.Error("ill-formed tuple accepted")
	}
}

func TestTranslateRoundTrips(t *testing.T) {
	var mod ir.Module
	if err := json.Unmarshal([]byte(moduleJSON), &mod); err != nil {
		t.Fatal(err)
	}
	_, rt, equal, err := TranslateTyped(mod)
	if err != nil || !equal || len(rt.Types) != len(mod.Types) {
		t.Fatalf("equal=%v err=%v", equal, err)
	}
}

func TestClock(t *testing.T) {
	c, ok := start(t, nil).Clock()
	if !ok {
		t.Fatal("no clock")
	}
	before := c.Now()
	c.Advance(time.Second)
	if c.Now().Sub(before) != time.Second {
		t.Fatal("clock did not advance")
	}
}

func TestBatchItemsShareContextualTuples(t *testing.T) {
	in := start(t, nil)
	ds, err := in.BatchCheck(context.Background(), m(t, `{"kind":"batch_check","contextual_tuples":[{"object":{"type":"doc","id":"d1"},"relation":"viewer","subject":{"type":"user","id":"a"}}],
	 "items":[{"kind":"check","subject":{"type":"user","id":"a"},"relation":"viewer","object":{"type":"doc","id":"d1"}},
	          {"kind":"check","subject":{"type":"user","id":"b"},"relation":"viewer","object":{"type":"doc","id":"d1"}}]}`), nil, "")
	if err != nil || len(ds) != 2 || ds[0]["verdict"] != "ALLOW" || ds[1]["verdict"] != "DENY" || ds[0]["api"] != "batch_check_item" {
		t.Fatalf("%v %v", ds, err)
	}
}
