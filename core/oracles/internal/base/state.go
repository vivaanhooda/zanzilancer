package base

import (
	"strconv"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// State is the engine state a query is defined against.
type State struct {
	Module ir.Module
	Tuples []ir.Tuple
	// Ambiguous: the opseq or the initial graph writes the same key twice in a
	// way engines resolve differently (first wins, last wins, or the whole
	// request is rejected). The reference cannot say what the state is.
	Ambiguous bool
	// Mutations is the number of state-changing ops applied. Two cursors with
	// the same count are the same state.
	Mutations int
	Removals  bool // some applied op deleted, replaced or remodelled
	ModelOps  bool // some applied op replaced the model
	lastMut   int  // opseq index of the last state-changing op, -1 if none
}

func tupleKey(t ir.Tuple) string { return ir.TupleString(t) }

func tupleCond(t ir.Tuple) string {
	if t.Condition == nil {
		return ""
	}
	return string(CanonJSON(t.Condition))
}

// IsMutation reports whether op changes tuples or the model.
func IsMutation(op ir.Op) bool {
	switch op.Op {
	case "write", "delete", "touch", "update_model":
		return true
	}
	return false
}

// StateAt applies the first n ops of u.
func StateAt(u ir.Unit, n int) *State {
	st := &State{Module: u.Module, lastMut: -1}
	at := map[string]int{}
	for _, t := range u.Tuples {
		if i, dup := at[tupleKey(t)]; dup {
			if tupleCond(st.Tuples[i]) != tupleCond(t) {
				st.Ambiguous = true
			}
			continue
		}
		at[tupleKey(t)] = len(st.Tuples)
		st.Tuples = append(st.Tuples, t)
	}
	remove := func(i int) {
		st.Tuples = append(append([]ir.Tuple(nil), st.Tuples[:i]...), st.Tuples[i+1:]...)
		at = map[string]int{}
		for j, t := range st.Tuples {
			at[tupleKey(t)] = j
		}
	}
	for i, op := range u.Opseq[:min(max(n, 0), len(u.Opseq))] {
		if !IsMutation(op) {
			continue
		}
		st.Mutations++
		st.lastMut = i
		switch op.Op {
		case "write":
			for _, t := range op.Tuples {
				if j, dup := at[tupleKey(t)]; dup {
					// A single identical write is a no-op or a rejected
					// request, both leaving the same state.
					if len(op.Tuples) > 1 || tupleCond(st.Tuples[j]) != tupleCond(t) {
						st.Ambiguous = true
					}
					continue
				}
				at[tupleKey(t)] = len(st.Tuples)
				st.Tuples = append(st.Tuples, t)
			}
		case "touch":
			for _, t := range op.Tuples {
				if j, dup := at[tupleKey(t)]; dup {
					if tupleCond(st.Tuples[j]) != tupleCond(t) {
						st.Removals = true
					}
					st.Tuples = append([]ir.Tuple(nil), st.Tuples...)
					st.Tuples[j] = t
					continue
				}
				at[tupleKey(t)] = len(st.Tuples)
				st.Tuples = append(st.Tuples, t)
			}
		case "delete":
			st.Removals = true
			for _, t := range op.Tuples {
				if j, ok := at[tupleKey(t)]; ok {
					remove(j)
				} else if len(op.Tuples) > 1 {
					st.Ambiguous = true // some engines reject the whole request
				}
			}
		case "update_model":
			st.Removals, st.ModelOps = true, true
			if op.Module != nil {
				st.Module = *op.Module
			}
		}
	}
	return st
}

// tokenOp parses "op:<i>".
func tokenOp(c *ir.Consistency) (int, bool) {
	if c == nil || !strings.HasPrefix(c.TokenRef, "op:") {
		return 0, false
	}
	n, err := strconv.Atoi(c.TokenRef[3:])
	return n, err == nil && n >= 0
}

// Mode is the consistency mode in effect for q: the query's own, else the
// config's request.consistency (native names are mapped back), else the
// axis default, else minimize_latency.
func Mode(p ir.Profile, cfg map[string]any, q ir.Query) string {
	if q.Consistency != nil && q.Consistency.Mode != "" {
		return q.Consistency.Mode
	}
	mode, ok := cfg["request.consistency"].(string)
	if !ok {
		for _, a := range p.Axes {
			if a.ID == "request.consistency" {
				mode, _ = a.Default.(string)
			}
		}
	}
	for _, m := range p.ConsistencyModes {
		if mode == m.Mode || (mode != "" && mode == m.NativeName) {
			return m.Mode
		}
	}
	return "minimize_latency"
}

// Promise returns the consistency promise behind q, "" if the profile has none.
func Promise(p ir.Profile, cfg map[string]any, q ir.Query) string {
	mode := Mode(p, cfg, q)
	for _, m := range p.ConsistencyModes {
		if m.Mode == mode {
			return m.Promise
		}
	}
	return ""
}

const quantizationAxis = "datastore.revision_quantization"

// loadWindow reports whether a stale read can miss the initial load. The load
// (schema, then tuples) is itself a series of writes just before the first
// query. An engine whose stale reads pick a quantized revision may read
// between them; SpiceDB v1.57.1 serves head only when the quantized revision
// predates the very first write (internal/datastore/memdb/revisions.go:77-97).
// Engines whose staleness comes from read caches only cannot: their caches
// are cold after Reset, so nothing older exists.
func loadWindow(p ir.Profile, cfg map[string]any) bool {
	for _, a := range p.Axes {
		if a.ID == quantizationAxis {
			v, ok := cfg[a.ID]
			if !ok {
				v = a.Default
			}
			return v != "0s"
		}
	}
	return false
}

// Freshness says which state a query issued after n ops must be answered at.
type Freshness struct {
	Cursor   int  // ops applied in the state the answer must reflect
	Exact    bool // false: the answer may be stale, so nothing may be concluded
	Demanded bool // the query demanded the freshness (O5 applies)
	Pinned   bool // at_exact_snapshot with a token
}

// FreshnessOf resolves q's consistency under a config. Without a demand, the
// answer is exact only if there is nothing older the engine could serve: no
// mutation before the query and no window that reaches into the initial load.
func FreshnessOf(p ir.Profile, cfg map[string]any, u ir.Unit, q ir.Query, n int) Freshness {
	st := StateAt(u, n)
	f := Freshness{Cursor: n, Exact: st.Mutations == 0 && !loadWindow(p, cfg)}
	switch Promise(p, cfg, q) {
	case "linearizable_reads":
		f.Exact, f.Demanded = true, true
	case "read_your_writes_at_token":
		if i, ok := tokenOp(q.Consistency); ok && i < n && i >= st.lastMut {
			f.Exact, f.Demanded = true, true
		}
	case "exact_snapshot":
		if i, ok := tokenOp(q.Consistency); ok && i < n {
			f.Cursor, f.Exact, f.Demanded, f.Pinned = i+1, true, true, true
		}
	}
	return f
}
