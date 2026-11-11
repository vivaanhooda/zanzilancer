package o3

import (
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
)

// nodeKey is an expandable userset o#r.
type nodeKey struct {
	obj ir.ObjectRef
	rel string
}

// expand resolves Expand trees recursively and compares their leaf closure
// with list_subjects. A question is decided only if every tree the closure
// needs was observed, no conditioned tuple is involved (trees do not carry
// conditions) and the closure does not run into itself.
func (e *eval) expand(p *pool) {
	if len(p.expands) == 0 || len(p.subs) == 0 {
		return
	}
	trees := map[nodeKey]base.Answer{}
	for _, s := range p.expands {
		if len(s.Q.ContextualTuples) > 0 || len(s.Answers) == 0 || s.Answers[0].Out.Dec.ExpandTree == nil {
			continue
		}
		k := nodeKey{*s.Q.Object, s.Q.Relation}
		if _, ok := trees[k]; !ok {
			trees[k] = s.Answers[0]
		}
	}
	done := map[string]bool{}
	for _, l := range p.subs {
		k := nodeKey{*l.Q.Object, l.Q.Relation}
		top, ok := trees[k]
		if !ok || done[question(l)] || len(l.Answers) == 0 || len(l.Q.ContextualTuples) > 0 {
			continue
		}
		done[question(l)] = true
		a := l.Answers[0]
		switch {
		case conditioned(l.St):
			e.v.Meter.Add("skipped_condition", "expand")
			continue
		case a.Out.Dec.Enum == nil || a.Out.Err != nil:
			e.v.Meter.Add("error_vs_answer", "expand")
			continue
		}
		for _, s := range base.Candidates(l.St, l.Q, a.Out) {
			m := base.Member(e.v.Rx, l.Q, a.Out, s)
			c := closure{trees: trees, subj: s, busy: map[nodeKey]bool{}}
			in, known := c.node(k)
			if m == base.Unknown || !known {
				e.v.Meter.Add("skipped_expand_undecided", "")
				continue
			}
			e.v.Meter.Add("comparisons", "O3.expand_vs_list_subjects")
			if in == (m == base.Yes) {
				continue
			}
			if e.v.Rx.Reflexive && s.Relation != "" {
				e.v.Meter.Add("relaxed_reflexive_userset", "")
				continue
			}
			f := base.Finding{Invariant: "O3.expand_vs_list_subjects", U: l.U, API: "expand|list_subjects", Enum: true,
				Obs: []ir.Observation{top.Obs, a.Obs}, Claims: []base.Claim{base.MemberClaim(in), base.MemberClaim(m == base.Yes)}}
			if fact, ok := base.FactOf(l.St, l.Q, &s); ok {
				f.Fact = &fact
			}
			e.out = append(e.out, f)
			break
		}
	}
}

func conditioned(st *base.State) bool {
	for _, t := range st.Tuples {
		if t.Condition != nil {
			return true
		}
	}
	return false
}

// closure decides subj ∈ closure(o#r) from observed trees.
type closure struct {
	trees map[nodeKey]base.Answer
	subj  ir.Subject
	busy  map[nodeKey]bool
}

func (c *closure) node(k nodeKey) (in, known bool) {
	a, ok := c.trees[k]
	if !ok || c.busy[k] {
		return false, false
	}
	c.busy[k] = true
	defer delete(c.busy, k)
	return c.tree(a.Out.Dec.ExpandTree)
}

func (c *closure) tree(t *ir.UsersetTree) (in, known bool) {
	switch t.Kind {
	case "leaf_subjects":
		known = true
		for _, s := range t.Subjects {
			switch {
			case s == c.subj, s.Wildcard && !c.subj.Wildcard && c.subj.Relation == "" && s.Type == c.subj.Type:
				return true, true
			case s.Relation != "":
				i, k := c.node(nodeKey{ir.ObjectRef{Type: s.Type, ID: s.ID}, s.Relation})
				if i && k {
					return true, true
				}
				known = known && k
			}
		}
		return false, known
	case "leaf_computed":
		if t.Object == nil {
			return false, false
		}
		return c.node(nodeKey{*t.Object, t.Relation})
	case "union", "leaf_tupleset":
		known = true
		for i := range t.Children {
			in, k := c.tree(&t.Children[i])
			if in && k {
				return true, true
			}
			known = known && k
		}
		return false, known
	case "intersect":
		known = true
		for i := range t.Children {
			in, k := c.tree(&t.Children[i])
			if !in && k {
				return false, true
			}
			known = known && k
		}
		return known, known
	case "exclude":
		if len(t.Children) != 2 {
			return false, false
		}
		b, kb := c.tree(&t.Children[0])
		s, ks := c.tree(&t.Children[1])
		if (kb && !b) || (ks && s) {
			return false, true
		}
		return b && !s, kb && ks
	}
	return false, false
}
