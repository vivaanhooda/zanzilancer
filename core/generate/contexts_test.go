package generate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// decode returns a JSON value as bool, json.Number, string, []any, map[string]any or nil.
func decode(t testing.TB, raw json.RawMessage) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return v
}

// evalCond evaluates a condition by hand, because the reference skips
// conditions until conditions are added to the reference. It fails the test if a parameter is unbound, bound
// twice or of the wrong type: the condition must be evaluable.
func evalCond(t testing.TB, def ir.CondDef, stored, request ir.Context) string {
	t.Helper()
	env := map[string]any{}
	for _, p := range def.Params {
		raw, inTuple := stored[p.Name]
		if v, inRequest := request[p.Name]; inRequest {
			if inTuple {
				t.Fatalf("%s is bound by the tuple and the request", p.Name)
			}
			raw = v
		} else if !inTuple {
			t.Fatalf("%s is unbound", p.Name)
		}
		v := decode(t, raw)
		ok := false
		switch p.Type {
		case "string":
			_, ok = v.(string)
		case "int":
			_, ok = v.(json.Number)
		case "list_string":
			var l []any
			l, ok = v.([]any)
			for _, x := range l {
				_, s := x.(string)
				ok = ok && s
			}
		}
		if !ok {
			t.Fatalf("%s is %s, want %s", p.Name, raw, p.Type)
		}
		env[p.Name] = v
	}
	var eval func(e ir.BoolExpr) any
	eval = func(e ir.BoolExpr) any {
		switch e.Op {
		case "&&":
			return eval(e.Args[0]).(bool) && eval(e.Args[1]).(bool)
		case "==":
			return eval(e.Args[0]) == eval(e.Args[1])
		case "!=":
			return eval(e.Args[0]) != eval(e.Args[1])
		case "in":
			return slices.Contains(eval(e.Args[1]).([]any), eval(e.Args[0]))
		case "":
			if e.Param != "" {
				return env[e.Param]
			}
			return decode(t, e.Lit)
		}
		t.Fatalf("operator %q", e.Op)
		return nil
	}
	if eval(def.Body).(bool) {
		return "yes"
	}
	return "no"
}

// recorded are the correct answers of the two contexts of a pair, per shape:
// every combination the shape can have.
var recorded = map[string][]string{
	shapeDelimiter:   {"yes no"},
	shapeKeyCount:    {"yes no", "no yes"},
	shapeAbsentEmpty: {"yes yes", "no no"},
	shapeKeyOrder:    {"yes yes", "no no"},
	shapeJSONType:    {"yes no", "yes yes", "no no"},
	shapeNestedList:  {"yes no"},
}

func shapeOf(t testing.TB, u ir.Unit) string {
	t.Helper()
	var out []string
	for _, r := range u.Provenance.GeneratorRules {
		if s, ok := strings.CutPrefix(r, ruleContextShape); ok {
			out = append(out, s)
		}
	}
	if len(out) != 1 {
		t.Fatalf("%s: context shapes %v", u.UnitID, out)
	}
	return out[0]
}

// pairOf returns the two request contexts of a unit with a context pair.
func pairOf(t testing.TB, u ir.Unit) [2]ir.Context {
	t.Helper()
	for i, q := range u.Queries {
		if q.Kind == "check" && q.Object.ID == "document_ctx1" {
			return [2]ir.Context{q.Context, u.Queries[i+1].Context}
		}
	}
	t.Fatal("no context pair")
	return [2]ir.Context{}
}

// contextUnits returns n units of the full arm that carry a context pair.
func contextUnits(t testing.TB, seed uint64, n int) []ir.Unit {
	t.Helper()
	p := armPolicy(t, "full")
	p.ContextPairShare, p.NearMissShare = 1, 0
	g, rng := New(), rand.New(rand.NewPCG(seed, 1))
	var out []ir.Unit
	for len(out) < n {
		u, err := g.Next(rng, p)
		if err != nil {
			t.Fatal(err)
		}
		if hasRule(u, "knob:context_pair_both_orders") {
			out = append(out, u)
		}
	}
	return out
}

// TestKnobContextPairs: every shape occurs, in both orders and in batches, and
// the answers computed from the condition are the recorded ones.
func TestKnobContextPairs(t *testing.T) {
	answers := map[string]map[string]int{}
	for _, s := range ContextShapes() {
		answers[s] = map[string]int{}
	}
	delims := map[string]bool{}
	for _, u := range contextUnits(t, 19, max(150, unitsPerArm()/10)) {
		// Through JSON, as the units are stored.
		b, err := json.Marshal(u)
		if err != nil {
			t.Fatal(err)
		}
		var back ir.Unit
		if err := ir.UnmarshalStrict(b, &back); err != nil {
			t.Fatal(err)
		}
		u = back

		shape, pair := shapeOf(t, u), pairOf(t, u)
		i := slices.IndexFunc(u.Module.Conditions, func(c ir.CondDef) bool { return c.Name == condCtx })
		var stored []ir.Tuple
		for _, x := range u.Tuples {
			if x.Relation == relGated {
				stored = append(stored, x)
			}
		}
		if len(stored) != 2 || !reflect.DeepEqual(stored[0].Condition, stored[1].Condition) {
			t.Fatalf("%s: gated tuples %v", u.UnitID, stored)
		}
		outcome := func(c ir.Context) string {
			return evalCond(t, u.Module.Conditions[i], stored[0].Condition.Context, c)
		}
		got := outcome(pair[0]) + " " + outcome(pair[1])
		if !slices.Contains(recorded[shape], got) {
			t.Fatalf("%s: shape %s answers %q, recorded %v", u.UnitID, shape, got, recorded[shape])
		}
		answers[shape][got]++

		// Both orders on twin objects, then both orders in batches.
		sequences := map[string][]ir.Context{}
		var batches [][]ir.Context
		for _, q := range u.Queries {
			switch {
			case q.Kind == "check" && q.Relation == relGated:
				sequences[q.Object.ID] = append(sequences[q.Object.ID], q.Context)
			case q.Kind == "batch_check" && q.Items[0].Relation == relGated:
				batches = append(batches, []ir.Context{q.Items[0].Context, q.Items[1].Context})
			}
		}
		ab, ba := []ir.Context{pair[0], pair[1]}, []ir.Context{pair[1], pair[0]}
		if want := (map[string][]ir.Context{"document_ctx1": ab, "document_ctx2": ba}); !reflect.DeepEqual(sequences, want) {
			t.Fatalf("%s: orders %v", u.UnitID, sequences)
		}
		if !reflect.DeepEqual(batches, [][]ir.Context{ba, ab}) {
			t.Fatalf("%s: batches %v", u.UnitID, batches)
		}
		checkShape(t, u, shape, pair, delims)
	}
	t.Logf("answers per shape: %v", answers)
	for _, s := range ContextShapes() {
		for _, want := range recorded[s] {
			if answers[s][want] == 0 {
				t.Errorf("%s: answers %q never occur", s, want)
			}
		}
	}
	if len(delims) < 5 {
		t.Errorf("only %d delimiters", len(delims))
	}
}

// checkShape checks what defines a shape.
func checkShape(t *testing.T, u ir.Unit, shape string, pair [2]ir.Context, delims map[string]bool) {
	t.Helper()
	keys := func(c ir.Context) []string {
		out := make([]string, 0, len(c))
		for k := range c {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	a, b := pair[0], pair[1]
	sameKeys := slices.Equal(keys(a), keys(b))
	str := func(c ir.Context, k string) string { return fmt.Sprint(decode(t, c[k])) }
	ok := false
	switch shape {
	case shapeDelimiter:
		for _, d := range contextDelims {
			if str(a, "left")+d+str(a, "right") == str(b, "left")+d+str(b, "right") {
				ok = sameKeys
				delims[d] = true
			}
		}
	case shapeKeyCount:
		ok = len(a) == len(b)+1
		for k := range b { // the missing key and its value occur in a value of b
			for _, extra := range []string{"mid", "tail"} {
				if v := str(b, k); ok && a[extra] != nil && strings.HasPrefix(v, str(a, k)) &&
					strings.Contains(v, extra) && strings.Contains(v, str(a, extra)) {
					return
				}
			}
		}
		ok = false
	case shapeAbsentEmpty:
		ok = len(b) == len(a)+1 && str(b, "note") == ""
	case shapeKeyOrder:
		ok = sameKeys && !bytes.Equal(a["note"], b["note"]) && reflect.DeepEqual(decode(t, a["note"]), decode(t, b["note"]))
	case shapeJSONType:
		va, vb := []string{}, []string{}
		for k := range a {
			va, vb = append(va, str(a, k)), append(vb, str(b, k))
		}
		sort.Strings(va)
		sort.Strings(vb)
		// null prints as <nil>
		ok = sameKeys && (slices.Equal(va, vb) || str(a, "note") == "null" && decode(t, b["note"]) == nil) && !reflect.DeepEqual(a, b)
	case shapeNestedList:
		ok = sameKeys && strings.Trim(string(a["items"]), "[]") != strings.Trim(string(b["items"]), "[]")
	}
	if !ok {
		t.Errorf("%s: not a %s pair: %s / %s", u.UnitID, shape, a, b)
	}
}

// TestHistorySwitch: with the switch off no rule of the group is emitted,
// whatever the shares; the other content is still there.
func TestHistorySwitch(t *testing.T) {
	for _, arm := range []string{"full", "full_nohist"} {
		p := armPolicy(t, arm)
		p.ContextPairShare, p.DeepChainShare, p.SubtractShare, p.DeepOnlyShare = 1, 1, 1, 1
		b, err := json.Marshal(p)
		if err != nil || !strings.Contains(string(b), fmt.Sprintf(`"history_knobs":%t`, arm == "full")) {
			t.Fatalf("%s: switch not recorded: %s %v", arm, b, err)
		}
		seen := map[string]int{}
		near, seq := 0, 0
		for _, u := range take(t, p, 47, unitsPerArm()) {
			for _, r := range u.Provenance.GeneratorRules {
				for _, h := range historyRules {
					if strings.HasPrefix(r, h) {
						seen[h]++
					}
				}
				if arm == "full_nohist" && (IsHistoryRule(r) || strings.HasPrefix(r, "knob:")) {
					t.Fatalf("%s: rule %s with the switch off", u.UnitID, r)
				}
			}
			if arm == "full_nohist" && slices.ContainsFunc(u.Module.Conditions, func(c ir.CondDef) bool { return c.Name == condCtx }) {
				t.Fatalf("%s: context condition with the switch off", u.UnitID)
			}
			if arm == "full_nohist" && slices.ContainsFunc(u.Module.Types, func(d ir.TypeDef) bool { return d.Name == tRobot }) {
				t.Fatalf("%s: deep-only type with the switch off", u.UnitID)
			}
			if u.Provenance.NearMissOf != "" {
				near++
			}
			if len(u.Opseq) > 0 {
				seq++
			}
		}
		if near == 0 || seq == 0 {
			t.Errorf("%s: near-misses %d, sequences %d", arm, near, seq)
		}
		if arm == "full" && len(seen) != len(historyRules) {
			t.Errorf("rules with the switch on: %v", seen)
		}
	}
}

// TestStyleGrammar: the grammar contains the common formats, without duplicates.
func TestStyleGrammar(t *testing.T) {
	seen, texts := map[style]bool{}, map[string]bool{}
	for _, s := range styles {
		if seen[s] {
			t.Errorf("style %s listed twice", s)
		}
		seen[s] = true
		texts[s.embed("V", "k", "w")] = true
	}
	for format, text := range map[string]string{
		"JSON": `V","k":"w`, "query string": "V&k=w", "logfmt": `V k=w`, "quoted logfmt": `V" k="w`,
		"pipe-joined": "V|k|w", "comma-joined": "V,k,w", "Go map": "V k:w", "Python dict": "V', 'k': 'w",
		"trailing separator": "V;k=w;", "prefix mark": "V,$k=w",
	} {
		if !texts[text] {
			t.Errorf("no style prints %s %q", format, text)
		}
	}
	t.Logf("%d styles, %d distinct texts", len(styles), len(texts))
}

// serialisers are key builders invented for this test, written before any
// count was seen and not adjusted afterwards. They are deliberately careless;
// none models an engine. canonical is the control: it is injective up to
// the order of nested map keys.
var serialisers = []struct {
	name string
	f    func(keys []string, vals map[string]any) string
}{
	{"json_unescaped", func(ks []string, vs map[string]any) string {
		return "{" + joinKV(ks, vs, ",", func(k, v string) string { return `"` + k + `":"` + v + `"` }) + "}"
	}},
	{"query_string", func(ks []string, vs map[string]any) string {
		return joinKV(ks, vs, "&", func(k, v string) string { return k + "=" + v })
	}},
	{"logfmt", func(ks []string, vs map[string]any) string {
		return joinKV(ks, vs, " ", func(k, v string) string { return k + "=" + v })
	}},
	{"go_map_print", func(_ []string, vs map[string]any) string { return fmt.Sprint(vs) }},
	{"python_dict", func(ks []string, vs map[string]any) string {
		return "{" + joinKV(ks, vs, ", ", func(k, v string) string { return "'" + k + "': '" + v + "'" }) + "}"
	}},
	{"pipe_flat", func(ks []string, vs map[string]any) string {
		return joinKV(ks, vs, "|", func(k, v string) string { return k + "|" + v })
	}},
	{"semicolon_terminated", func(ks []string, vs map[string]any) string {
		return joinKV(ks, vs, "", func(k, v string) string { return k + ":" + v + ";" })
	}},
	{"values_only_comma", func(ks []string, vs map[string]any) string {
		return joinKV(ks, vs, ",", func(_, v string) string { return v })
	}},
	{"skip_empty_values", func(ks []string, vs map[string]any) string {
		ks = slices.DeleteFunc(slices.Clone(ks), func(k string) bool { return vs[k] == "" })
		return joinKV(ks, vs, "\n", func(k, v string) string { return k + "=" + v })
	}},
	{"canonical_json_control", func(_ []string, vs map[string]any) string {
		b, err := json.Marshal(vs)
		if err != nil {
			panic(err)
		}
		return string(b)
	}},
}

func joinKV(ks []string, vs map[string]any, sep string, entry func(k, v string) string) string {
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = entry(k, fmt.Sprint(vs[k]))
	}
	return strings.Join(out, sep)
}

// TestKeyCollisions reports how many context pairs get one key for both
// contexts. The counts have no target; only the control is checked.
func TestKeyCollisions(t *testing.T) {
	total, hit := map[string]int{}, map[string]map[string]int{}
	differ, wrong := 0, map[string]int{} // pairs whose correct answers differ: all, and colliding
	for _, u := range contextUnits(t, 53, max(150, unitsPerArm())) {
		shape := shapeOf(t, u)
		total[shape]++
		pair := pairOf(t, u)
		i := slices.IndexFunc(u.Module.Conditions, func(c ir.CondDef) bool { return c.Name == condCtx })
		j := slices.IndexFunc(u.Tuples, func(x ir.Tuple) bool { return x.Relation == relGated })
		def, stored := u.Module.Conditions[i], u.Tuples[j].Condition.Context
		distinct := evalCond(t, def, stored, pair[0]) != evalCond(t, def, stored, pair[1])
		if distinct {
			differ++
		}
		for _, s := range serialisers {
			var out [2]string
			for i, c := range pair {
				vals := map[string]any{}
				keys := make([]string, 0, len(c))
				for k, raw := range c {
					vals[k] = decode(t, raw)
					keys = append(keys, k)
				}
				sort.Strings(keys)
				out[i] = s.f(keys, vals)
			}
			if out[0] != out[1] {
				continue
			}
			if hit[s.name] == nil {
				hit[s.name] = map[string]int{}
			}
			hit[s.name][shape]++
			if distinct {
				wrong[s.name]++
			}
		}
	}
	pairs, all := 0, []string{}
	for _, shape := range ContextShapes() {
		pairs += total[shape]
		all = append(all, fmt.Sprintf("%s %d", shape, total[shape]))
	}
	t.Logf("%d pairs: %s", pairs, strings.Join(all, ", "))
	for _, s := range serialisers {
		n, parts := 0, []string{}
		for _, shape := range ContextShapes() {
			n += hit[s.name][shape]
			parts = append(parts, fmt.Sprintf("%s %d/%d", shape, hit[s.name][shape], total[shape]))
		}
		t.Logf("%-22s %d/%d collide (%s); with different answers %d/%d", s.name, n, pairs, strings.Join(parts, ", "), wrong[s.name], differ)
	}
	reach(t)
	control := hit["canonical_json_control"]
	if len(control) != 1 || control[shapeKeyOrder] != total[shapeKeyOrder] {
		t.Errorf("the canonical control collides on %v", control)
	}
}

// reach reports, for each serialiser, how many styles of the whole grammar
// make the contexts of a key_count pair collide (drawn pairs sample these).
func reach(t *testing.T) {
	for _, s := range serialisers {
		n := 0
		for _, st := range styles {
			a := s.f([]string{"left", "right", "tail"}, map[string]any{"left": "p", "right": "q", "tail": "r"})
			b := s.f([]string{"left", "right"}, map[string]any{"left": "p", "right": st.embed("q", "tail", "r")})
			if a == b {
				n++
			}
		}
		t.Logf("%-22s %d of %d styles collide on key_count", s.name, n, len(styles))
	}
}
