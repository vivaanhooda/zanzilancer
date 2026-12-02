package readapi

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/generate"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

func emptyWitness() semantics.Witness {
	return semantics.Witness{Nodes: []semantics.WitnessNode{}, Edges: []semantics.WitnessEdge{}}
}

// queryOf is the query a slot asked and the tuples in effect for it: an
// opseq query sees the ops before it, a final query the final state
// (runner/worker/protocol.go Slots; op_cursor = opseq entries before it).
func queryOf(u ir.Unit, source string, index int) (ir.Query, []ir.Tuple, error) {
	switch source {
	case "opseq":
		if index < 0 || index >= len(u.Opseq) || u.Opseq[index].Query == nil {
			return ir.Query{}, nil, fmt.Errorf("unit %s has no opseq query %d", u.UnitID, index)
		}
		before := u
		before.Opseq = u.Opseq[:index]
		return *u.Opseq[index].Query, generate.FinalState(before), nil
	case "final":
		if index < 0 || index >= len(u.Queries) {
			return ir.Query{}, nil, fmt.Errorf("unit %s has no query %d", u.UnitID, index)
		}
		return u.Queries[index], generate.FinalState(u), nil
	}
	return ir.Query{}, nil, fmt.Errorf("query source %q", source)
}

// witnessOf evaluates one slot of a unit with the reference semantics and
// returns its witness graph and reference verdict. A unit the reference does
// not judge (not stratified, ill-formed) has no witness, with a note why.
func witnessOf(raw json.RawMessage, source string, index int, item *int) (semantics.Witness, *string, string, error) {
	var u ir.Unit
	if err := json.Unmarshal(raw, &u); err != nil {
		return emptyWitness(), nil, "", err
	}
	q, g, err := queryOf(u, source, index)
	if err != nil {
		return emptyWitness(), nil, err.Error(), nil
	}
	d, w, err := semantics.Evaluate(u.Module, g, q)
	if errors.Is(err, semantics.ErrNotStratified) {
		return emptyWitness(), nil, "not stratified: the least-fixpoint reference gives no witness", nil
	}
	if err != nil {
		return emptyWitness(), nil, "the reference refused the unit: " + err.Error(), nil
	}
	if item != nil {
		if *item < 0 || *item >= len(w.Batch) || *item >= len(d.Batch) {
			return emptyWitness(), nil, "no witness for this batch item", nil
		}
		w, d = w.Batch[*item], d.Batch[*item]
	}
	var verdict *string
	if d.Verdict != nil {
		v := *d.Verdict
		verdict = &v
	}
	if w.IsZero() {
		return emptyWitness(), verdict, "the reference gives no witness for this query kind or answer", nil
	}
	if w.Nodes == nil {
		w.Nodes = []semantics.WitnessNode{}
	}
	if w.Edges == nil {
		w.Edges = []semantics.WitnessEdge{}
	}
	return w, verdict, "", nil
}
