package semantics_test

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
	"github.com/VivaanHooda/zanzilancer/core/semantics/bruteforce"
)

// project maps a reference Decision onto the brute-force Answer shape, so the
// two can be compared byte for byte as JSON.
func project(d semantics.Decision) bruteforce.Answer {
	a := bruteforce.Answer{API: d.API}
	if d.API == "batch_check" {
		for _, it := range d.Batch {
			a.Batch = append(a.Batch, project(it))
		}
		return a
	}
	if d.Verdict != nil {
		a.Verdict = *d.Verdict
	}
	if d.Error != nil {
		a.ErrorClass = d.Error.Class
	}
	if d.Enum != nil {
		a.Items = d.Enum.Items
		a.ItemVerdicts = d.Enum.ItemVerdicts
		a.Partiality = d.Enum.Partiality
		a.Pages = d.Enum.Pages
		for _, x := range d.Enum.Excluded {
			a.Excluded = append(a.Excluded, bruteforce.Excluded{WildcardIndex: x.WildcardIndex, Subjects: x.Subjects})
		}
	}
	if d.ExpandTree != nil {
		b, err := json.Marshal(d.ExpandTree)
		if err != nil {
			panic(err)
		}
		var t bruteforce.Tree
		if err := json.Unmarshal(b, &t); err != nil {
			panic(err)
		}
		a.Expand = &t
	}
	return a
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// strictGraph mirrors readapi.openapi.yaml WitnessGraph. Decoding a witness
// into it with unknown fields rejected checks that we emit nothing else.
type strictGraph struct {
	Root  *string `json:"root"`
	Nodes *[]struct {
		ID      *string `json:"id"`
		Kind    *string `json:"kind"`
		Label   *string `json:"label"`
		Verdict *string `json:"verdict"`
		ExprOp  string  `json:"expr_op"`
		Object  string  `json:"object"`
		Subject string  `json:"subject"`
	} `json:"nodes"`
	Edges *[]struct {
		From  *string `json:"from"`
		To    *string `json:"to"`
		Label string  `json:"label"`
	} `json:"edges"`
}

// validateWitness checks w against the WitnessGraph shape and the structural
// invariants documented on semantics.Witness. For point decisions the root
// verdict must equal the decision verdict.
func validateWitness(w semantics.Witness, d semantics.Decision) error {
	if err := validateShape(w); err != nil {
		return err
	}
	return validateStructure(w, d)
}

// validateShape round-trips w through JSON and decodes it strictly into the
// WitnessGraph mirror.
func validateShape(w semantics.Witness) error {
	raw, err := w.Export()
	if err != nil {
		return err
	}
	var g strictGraph
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return fmt.Errorf("shape: %v", err)
	}
	if g.Root == nil || g.Nodes == nil || g.Edges == nil {
		return fmt.Errorf("shape: missing root/nodes/edges")
	}
	for i, n := range *g.Nodes {
		if n.ID == nil || n.Kind == nil || n.Label == nil || n.Verdict == nil {
			return fmt.Errorf("shape: node %d lacks a required field", i)
		}
	}
	for _, e := range *g.Edges {
		if e.From == nil || e.To == nil {
			return fmt.Errorf("shape: edge lacks from/to")
		}
	}
	return nil
}

// validateStructure checks the graph invariants on the Go value.
func validateStructure(w semantics.Witness, d semantics.Decision) error {
	if w.Nodes == nil || w.Edges == nil {
		return fmt.Errorf("shape: nodes/edges must be arrays, not null")
	}
	kinds := map[string]bool{"expr": true, "tuple": true, "failed": true}
	verdicts := map[string]bool{"ALLOW": true, "COND": true, "DENY": true}
	byID := map[string]semantics.WitnessNode{}
	for i, n := range w.Nodes {
		if n.ID == "" || n.Label == "" {
			return fmt.Errorf("shape: node %d has empty id or label", i)
		}
		if !kinds[n.Kind] || !verdicts[n.Verdict] {
			return fmt.Errorf("shape: node %s has kind %q verdict %q", n.ID, n.Kind, n.Verdict)
		}
		if _, dup := byID[n.ID]; dup {
			return fmt.Errorf("duplicate node id %s", n.ID)
		}
		if i > 0 && w.Nodes[i-1].ID >= n.ID {
			return fmt.Errorf("nodes not sorted at %s", n.ID)
		}
		byID[n.ID] = n
	}
	root, ok := byID[w.Root]
	if !ok {
		return fmt.Errorf("root %q is not a node", w.Root)
	}
	if v, point := d.VerdictOf(); point && root.Verdict != v.String() {
		return fmt.Errorf("root verdict %s != decision verdict %s", root.Verdict, v)
	}
	out := map[string][]string{}
	for _, e := range w.Edges {
		if _, ok := byID[e.From]; !ok {
			return fmt.Errorf("edge from unknown node %s", e.From)
		}
		if _, ok := byID[e.To]; !ok {
			return fmt.Errorf("edge to unknown node %s", e.To)
		}
		out[e.From] = append(out[e.From], e.To)
	}
	for id, n := range byID {
		switch n.Kind {
		case "expr":
			if len(out[id]) == 0 {
				return fmt.Errorf("expr node %s has no children (leaves must be tuples or failed subgoals)", id)
			}
		default:
			if len(out[id]) != 0 {
				return fmt.Errorf("leaf %s (%s) has children", id, n.Kind)
			}
		}
	}
	// Every node reachable from the root.
	seen := map[string]bool{w.Root: true}
	stack := []string{w.Root}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range out[n] {
			if !seen[c] {
				seen[c] = true
				stack = append(stack, c)
			}
		}
	}
	if len(seen) != len(byID) {
		return fmt.Errorf("%d of %d nodes unreachable from root", len(byID)-len(seen), len(byID))
	}
	// The non-DENY part is acyclic (well-founded derivations).
	state := map[string]int{}
	var visit func(string) error
	visit = func(n string) error {
		state[n] = 1
		for _, c := range out[n] {
			if byID[c].Verdict == "DENY" {
				continue
			}
			switch state[c] {
			case 1:
				return fmt.Errorf("cycle through non-DENY node %s", c)
			case 0:
				if err := visit(c); err != nil {
					return err
				}
			}
		}
		state[n] = 2
		return nil
	}
	for id, n := range byID {
		if n.Verdict != "DENY" && state[id] == 0 {
			if err := visit(id); err != nil {
				return err
			}
		}
	}
	return nil
}

func subj(t, id string) *ir.Subject { return &ir.Subject{Type: t, ID: id} }

func obj(t, id string) *ir.ObjectRef { return &ir.ObjectRef{Type: t, ID: id} }

func check(s *ir.Subject, rel string, o *ir.ObjectRef) ir.Query {
	return ir.Query{Kind: "check", Subject: s, Relation: rel, Object: o}
}
