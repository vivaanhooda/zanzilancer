package generate

import (
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// State-sequence patterns, recorded as generator rule "seq:<pattern>".
const (
	seqReadYourWrites = "read_your_writes"
	seqRevocation     = "revocation"
	seqSnapshotPair   = "snapshot_pair"
	seqNewEnemy       = "new_enemy"
)

// sequence is an initial graph plus the ops that run on it.
type sequence struct {
	initial []ir.Tuple
	ops     []ir.Op
	rules   []string
}

// seqBuilder appends ops and keeps token references straight.
type seqBuilder struct {
	r      *rand.Rand
	q      ir.Query // the target check
	tokens bool     // use revision tokens besides fully_consistent
	ops    []ir.Op
}

func (b *seqBuilder) mutate(op string, t ir.Tuple) int {
	b.ops = append(b.ops, ir.Op{Op: op, Tuples: []ir.Tuple{t}})
	return len(b.ops) - 1
}

func (b *seqBuilder) ask(mode string, token int) {
	q := b.q
	q.Consistency = &ir.Consistency{Mode: mode}
	if token >= 0 {
		q.Consistency.TokenRef = fmt.Sprintf("op:%d", token)
	}
	b.ops = append(b.ops, ir.Op{Op: "query", Query: &q})
}

// prime issues the query at the weakest consistency, to fill the caches.
func (b *seqBuilder) prime() { b.ask("minimize_latency", -1) }

// fresh reads what the write at token made visible. Both forms demand
// freshness: the token form where engines have tokens, fully_consistent for all.
func (b *seqBuilder) fresh(token int) {
	if b.tokens {
		b.ask("at_least_as_fresh", token)
	}
	b.ask("fully_consistent", -1)
}

// snapshot reads the state exactly at token.
func (b *seqBuilder) snapshot(token int) { b.ask("at_exact_snapshot", token) }

// restore re-adds t. Touch and write both create it, t being absent.
func (b *seqBuilder) restore(t ir.Tuple) int {
	if chance(b.r, 0.5) {
		return b.mutate("touch", t)
	}
	return b.mutate("write", t)
}

// flips returns the witness tuples of g whose removal changes the reference
// verdict of q, at most max of them, in random order.
func flips(r *rand.Rand, m ir.Module, g []ir.Tuple, q ir.Query, v semantics.Verdict, max int) ([]ir.Tuple, error) {
	var out []ir.Tuple
	tries := 0
	for _, t := range shuffled(r, g) {
		if t.Origin != originWitness || tries >= maxEdits || len(out) >= max {
			continue
		}
		tries++
		got, err := refVerdict(m, without(g, t), q)
		if err != nil {
			return nil, err
		}
		if got != v {
			out = append(out, t)
		}
	}
	return out, nil
}

func without(g []ir.Tuple, t ir.Tuple) []ir.Tuple {
	i := tupleIndex(g, t)
	if i < 0 {
		return g
	}
	return slices.Delete(slices.Clone(g), i, i+1)
}

// buildSequence turns graph g into a state sequence around tuples of g.
// candidates are tuples whose presence matters for q (see flips). If revoke is
// set the sequence ends without the first candidate, otherwise it ends in a
// state equal to g as a set. It returns false if no pattern fits.
func buildSequence(r *rand.Rand, p Policy, g []ir.Tuple, q ir.Query, candidates []ir.Tuple, revoke bool) (sequence, bool) {
	if len(candidates) == 0 {
		return sequence{}, false
	}
	leaf := candidates[0]
	modes := p.Constraints.ConsistencyModes
	b := &seqBuilder{r: r, q: q, tokens: slices.Contains(modes, "at_least_as_fresh") && chance(r, p.TokenShare)}

	patterns := []string{seqRevocation}
	if !revoke {
		patterns = append(patterns, seqReadYourWrites)
	}
	if b.tokens && slices.Contains(modes, "at_exact_snapshot") {
		patterns = append(patterns, seqSnapshotPair)
	}
	if len(candidates) > 1 {
		patterns = append(patterns, seqNewEnemy)
	}
	pattern := pick(r, patterns)
	s := sequence{initial: slices.Clone(g), rules: []string{"state_seq", "seq:" + pattern}}

	if chance(r, 0.3) { // idempotent touch of a tuple that no other op uses
		for _, t := range shuffled(r, g) {
			if !slices.ContainsFunc(candidates, func(c ir.Tuple) bool { return ir.TupleString(c) == ir.TupleString(t) }) {
				b.mutate("touch", t)
				break
			}
		}
	}
	if chance(r, 0.7) {
		b.prime()
	}
	switch pattern {
	case seqReadYourWrites:
		s.initial = without(g, leaf)
		b.fresh(b.mutate("write", leaf))
	case seqRevocation:
		b.fresh(b.mutate("delete", leaf))
		if !revoke {
			b.fresh(b.restore(leaf))
		}
	case seqSnapshotPair:
		// Two revisions around a change; the older snapshot must stay readable
		// and unchanged after the newer one was read.
		before := b.mutate("delete", leaf)
		b.snapshot(before)
		after := b.restore(leaf)
		b.snapshot(after)
		b.snapshot(before)
		if revoke {
			b.fresh(b.mutate("delete", leaf))
		}
	case seqNewEnemy:
		// First revoke the subject's access, then add the content it would
		// have reached: reading at the second token must not combine the new
		// edge with the revoked tuple.
		edge := candidates[1]
		s.initial = without(g, edge)
		b.mutate("delete", leaf)
		b.fresh(b.mutate("write", edge))
		if !revoke {
			b.fresh(b.restore(leaf))
		}
	}
	if chance(r, 0.3) {
		b.prime()
	}
	s.ops = b.ops
	return s, len(s.ops) <= p.Bounds.MaxOps
}
