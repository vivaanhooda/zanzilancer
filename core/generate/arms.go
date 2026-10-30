package generate

import (
	"fmt"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// noHistory is the arm-name suffix that turns HistoryKnobs off.
const noHistory = "_nohist"

// Every arm whose generator has history knobs exists twice: name (knobs on)
// and name_nohist (off). The naive generator has none, so it is always off.
var arms = []struct {
	name string
	set  func(*Policy)
}{
	{"naive", func(p *Policy) { p.Arms, p.HistoryKnobs = Arms{}, false }},
	{"naive_filtered", func(p *Policy) { p.Arms, p.HistoryKnobs, p.NaiveFilter = Arms{}, false, true }},
	{"shape", func(p *Policy) { p.Arms = Arms{ShapeCovering: true} }},
	{"witness", func(p *Policy) { p.Arms = Arms{Witness: true} }},
	{"state_seq", func(p *Policy) { p.Arms = Arms{StateSeq: true} }},
	{"shape_witness", func(p *Policy) { p.Arms = Arms{ShapeCovering: true, Witness: true} }},
	{"full", func(p *Policy) { p.Arms = Arms{ShapeCovering: true, Witness: true, StateSeq: true} }},
}

// ArmNames lists the RQ4 arms in reporting order, the arms with the history
// knobs on before those with the knobs off.
func ArmNames() []string {
	var on, off []string
	for _, a := range arms {
		on = append(on, a.name)
		if !strings.HasPrefix(a.name, "naive") {
			off = append(off, a.name+noHistory)
		}
	}
	return append(on, off...)
}

// ArmPolicy returns the default policy of a named arm.
func ArmPolicy(name string, c Constraints) (Policy, error) {
	base, off := strings.CutSuffix(name, noHistory)
	for _, a := range arms {
		if a.name == base && (!off || !strings.HasPrefix(base, "naive")) {
			p := DefaultPolicy(c)
			a.set(&p)
			p.HistoryKnobs = p.HistoryKnobs && !off
			return p, nil
		}
	}
	return Policy{}, fmt.Errorf("generate: unknown arm %q", name)
}

// OpsValid reports whether every write of u creates and every delete removes a
// tuple, and every token_ref names an earlier mutating op.
func OpsValid(u ir.Unit) bool {
	g := u.Tuples
	seen := map[string]bool{}
	for _, t := range g {
		k := ir.TupleString(t)
		if seen[k] {
			return false
		}
		seen[k] = true
	}
	mutating := map[string]bool{}
	tokenOK := func(q ir.Query) bool {
		return q.Consistency == nil || q.Consistency.TokenRef == "" || mutating[q.Consistency.TokenRef]
	}
	for i, op := range u.Opseq {
		for _, t := range op.Tuples {
			present := tupleIndex(g, t) >= 0
			if op.Op == "write" && present || op.Op == "delete" && !present {
				return false
			}
		}
		g = applyOp(g, op)
		if op.Query == nil {
			mutating[fmt.Sprintf("op:%d", i)] = true
		} else if !tokenOK(*op.Query) {
			return false
		}
	}
	for _, q := range u.Queries {
		if !tokenOK(q) {
			return false
		}
	}
	return true
}

// TupleDistance is the number of tuples that occur in only one of the two
// initial graphs (multiset symmetric difference).
func TupleDistance(a, b ir.Unit) int {
	n := map[string]int{}
	key := func(t ir.Tuple) string {
		k := ir.TupleString(t)
		if t.Condition != nil {
			k += fmt.Sprintf(" [%s %s]", t.Condition.Name, t.Condition.Context)
		}
		return k
	}
	for _, t := range a.Tuples {
		n[key(t)]++
	}
	for _, t := range b.Tuples {
		n[key(t)]--
	}
	d := 0
	for _, c := range n {
		d += max(c, -c)
	}
	return d
}
