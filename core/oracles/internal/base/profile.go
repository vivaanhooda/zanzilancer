package base

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Relax is the set of weakenings a profile declares.
type Relax struct {
	Reflexive         bool // userset query subjects: reflexive ALLOW
	CondAsError       bool // an unbound condition parameter is an error, not COND
	WildcardNotListed bool // list_subjects does not report T:*
	ExcludedNotListed bool // list_subjects reports T:* without its exclusions
	CycleIsError      bool // cyclic data: error or timeout instead of an answer (P-3: every API)
	MayUnderfill      bool // list_objects may stop at a deadline without saying so
	DepthLimit        bool // limits.max_resolution_depth: deep chains end in an error

	DefaultListLimit int
	DeadlineUS       int64
}

// weakenings maps each weakening id to its effect. enum_unordered has none:
// decisions carry sorted items and every comparison is on sets.
var weakenings = map[string]func(*Relax){
	"enum_unordered":       func(*Relax) {},
	"limit_may_underfill":  func(r *Relax) { r.MayUnderfill = true },
	"cond_as_error":        func(r *Relax) { r.CondAsError = true },
	"error_on_cycle":       func(r *Relax) { r.CycleIsError = true },
	"reflexive_allow":      func(r *Relax) { r.Reflexive = true },
	"wildcard_not_listed":  func(r *Relax) { r.WildcardNotListed = true },
	"excluded_not_listed":  func(r *Relax) { r.ExcludedNotListed = true },
	"depth_limit_is_error": func(r *Relax) { r.DepthLimit = true },
}

// relaxationWeakening gives the weakening each registered relaxation id has.
// A profile that pairs an id with a different weakening is rejected.
var relaxationWeakening = map[string]string{
	"enum_unordered":             "enum_unordered",
	"list_objects_deadline":      "limit_may_underfill",
	"condition_unbound_is_error": "cond_as_error",
	"unbound_condition_param":    "cond_as_error",
	"cycle_is_error":             "error_on_cycle",
	"reflexive_userset":          "reflexive_allow",
	"wildcard_not_listed":        "wildcard_not_listed",
	"excluded_not_listed":        "excluded_not_listed",
	"depth_limit_is_error":       "depth_limit_is_error",
}

// RelaxationIDs lists the registered relaxation ids and their weakenings.
func RelaxationIDs() map[string]string {
	out := make(map[string]string, len(relaxationWeakening))
	for k, v := range relaxationWeakening {
		out[k] = v
	}
	return out
}

var preservations = map[string]bool{"preserving": true, "not_preserving": true, "conditional": true, "preserving_modulo_errors": true}

// ValidateProfile rejects unknown relaxation and weakening ids and ill-formed axes.
func ValidateProfile(p ir.Profile) error {
	seen := map[string]bool{}
	for _, r := range p.Relaxations {
		want, ok := relaxationWeakening[r.ID]
		if !ok {
			return fmt.Errorf("oracles: profile %s: unknown relaxation id %q", p.Engine, r.ID)
		}
		if _, ok := weakenings[r.Weakening]; !ok {
			return fmt.Errorf("oracles: profile %s: relaxation %q: unknown weakening id %q", p.Engine, r.ID, r.Weakening)
		}
		if r.Weakening != want {
			return fmt.Errorf("oracles: profile %s: relaxation %q has weakening %q, want %q", p.Engine, r.ID, r.Weakening, want)
		}
	}
	for _, a := range p.Axes {
		switch {
		case a.ID == "":
			return fmt.Errorf("oracles: profile %s: axis without id", p.Engine)
		case seen[a.ID]:
			return fmt.Errorf("oracles: profile %s: duplicate axis %q", p.Engine, a.ID)
		case len(a.Values) < 2:
			return fmt.Errorf("oracles: profile %s: axis %q needs at least two values", p.Engine, a.ID)
		case a.EquivalenceClass == "":
			return fmt.Errorf("oracles: profile %s: axis %q has no equivalence class", p.Engine, a.ID)
		case !preservations[a.Preserving]:
			return fmt.Errorf("oracles: profile %s: axis %q has unknown preservation %q", p.Engine, a.ID, a.Preserving)
		case a.Preserving == "conditional" && a.Condition == "":
			return fmt.Errorf("oracles: profile %s: conditional axis %q has no condition", p.Engine, a.ID)
		}
		seen[a.ID] = true
	}
	return nil
}

// RelaxOf collects the weakenings of a validated profile: its relaxations
// plus the conventional feature keys and limits that mean the same thing.
func RelaxOf(p ir.Profile) Relax {
	var r Relax
	for _, x := range p.Relaxations {
		if f := weakenings[x.Weakening]; f != nil {
			f(&r)
		}
	}
	// contracts/v3 feature keys: note cond|error; "relaxed" = deviates from the reference.
	if f, ok := p.Features["unbound_condition_param"]; ok && (f.Level == "relaxed" || f.Note == "error") {
		r.CondAsError = true
	}
	if f, ok := p.Features["reflexive_userset"]; ok && f.Level != "unsupported" {
		r.Reflexive = true
	}
	if _, ok := p.Limits["max_resolution_depth"]; ok {
		r.DepthLimit = true
	}
	r.DefaultListLimit = limitInt(p, "default_list_limit")
	r.DeadlineUS = int64(limitInt(p, "list_objects_deadline_ms")) * 1000
	return r
}

func limitInt(p ir.Profile, k string) int {
	switch x := p.Limits[k].(type) {
	case float64:
		return int(x)
	case int:
		return x
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	}
	return 0
}

// Supports reports whether feature f is not declared unsupported. A key the
// profile does not mention counts as supported.
func Supports(p ir.Profile, f string) bool {
	s, ok := p.Features[f]
	return !ok || s.Level != "unsupported"
}

// CanonJSON encodes v with sorted keys, no whitespace and no HTML escaping.
func CanonJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("oracles: cannot encode %T: %v", v, err)) // only contract records are passed
	}
	var g any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&g); err != nil {
		panic(err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(g); err != nil {
		panic(err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}
