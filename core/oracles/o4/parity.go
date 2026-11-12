package o4

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// parities returns, for each relation reachable from q, the parities of
// subtract nesting along the dependency paths to it (bit 1 even, bit 2 odd).
// ir.DepEdges marks an edge negative under any subtract, which is right for
// stratification; a direction needs the parity, because a subtract inside a
// subtract is positive again.
func parities(m ir.Module, q ir.RelKey) map[ir.RelKey]uint8 {
	type edge struct {
		to  ir.RelKey
		neg bool
	}
	adj := map[ir.RelKey][]edge{}
	for _, s := range allSites(&m) {
		to := func(t, r string) {
			if base.RelDefOf(&m, t, r) != nil {
				adj[s.rel] = append(adj[s.rel], edge{ir.RelKey{Type: t, Relation: r}, s.neg})
			}
		}
		switch s.e.Op {
		case ir.OpComputed:
			to(s.rel.Type, s.e.Relation)
		case ir.OpArrow:
			if ts := base.RelDefOf(&m, s.rel.Type, s.e.Tupleset); ts != nil {
				for _, a := range ts.Allowed {
					to(a.Type, s.e.Relation)
				}
			}
		case ir.OpThis:
			for _, a := range base.RelDefOf(&m, s.rel.Type, s.rel.Relation).Allowed {
				if a.Relation != "" {
					to(a.Type, a.Relation)
				}
			}
		}
	}
	got := map[ir.RelKey]uint8{q: 1}
	type item struct {
		k   ir.RelKey
		odd bool
	}
	for work := []item{{q, false}}; len(work) > 0; {
		it := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range adj[it.k] {
			odd := it.odd != e.neg
			bit := uint8(1)
			if odd {
				bit = 2
			}
			if got[e.to]&bit == 0 {
				got[e.to] |= bit
				work = append(work, item{e.to, odd})
			}
		}
	}
	return got
}

// effect is one place where a change acts: in the body of rel, under an odd
// number of subtracts iff neg.
type effect struct {
	rel ir.RelKey
	neg bool
}

type claim int

const (
	claimNone claim = iota // mixed parities, or the change is not reachable
	claimRise
	claimFall
)

// claimFor says how a raise at the effect sites moves query relation q.
func claimFor(m ir.Module, q ir.RelKey, effs []effect) claim {
	par := parities(m, q)
	out := claimNone
	for _, e := range effs {
		p := par[e.rel]
		if p == 0 {
			continue
		}
		var c claim
		switch {
		case p == 1 && !e.neg, p == 2 && e.neg:
			c = claimRise
		case p == 2 && !e.neg, p == 1 && e.neg:
			c = claimFall
		default:
			return claimNone
		}
		if out != claimNone && out != c {
			return claimNone
		}
		out = c
	}
	return out
}

// tupleEffects: a tuple stored under k acts at every `this` of k's body and
// at every arrow on k's type that reads k as its tupleset.
func tupleEffects(m ir.Module, k ir.RelKey) []effect {
	var out []effect
	for _, s := range allSites(&m) {
		if (s.rel == k && s.e.Op == ir.OpThis) || (s.rel.Type == k.Type && s.e.Op == ir.OpArrow && s.e.Tupleset == k.Relation) {
			out = append(out, effect{s.rel, s.neg})
		}
	}
	return out
}
