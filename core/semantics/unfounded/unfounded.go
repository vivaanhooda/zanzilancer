// Package unfounded is an independent checker for semantics.EvaluateWF. It
// shares no code with core/semantics or core/semantics/bruteforce, and uses
// only the data types of core/ir (not its Stratify, Typecheck or dependency
// graph).
//
// Method: the module and tuples are compiled, for a fixed subject, into a
// propositional normal logic program over every relation, every object and
// one auxiliary atom per subexpression. Its well-founded model is computed
// from the definition of Van Gelder, Ross and Schlipf: iterate
//
//	W(I) = T(I) ∪ ¬U(I)
//
// where T(I) are the heads of rules whose body is true in I and U(I) is the
// greatest unfounded set of I. There is no alternating fixpoint, and the
// program is not restricted to what a query can reach. The class of an answer
// comes from plain reachability in the program's dependency graph.
//
// Only tiny unconditioned inputs are accepted.
package unfounded

import (
	"errors"
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Size limits.
const (
	MaxTypes     = 4
	MaxRelations = 6
	MaxObjects   = 12
)

// Errors.
var (
	ErrTooLarge    = errors.New("unfounded: instance is not tiny")
	ErrConditioned = errors.New("unfounded: conditioned tuple")
)

// Answer is the verdict on one fact: ALLOW, DENY or UNDEFINED, and
// cycle_free, definite or undefined.
type Answer struct{ Verdict, Class string }

type object struct{ typ, id string }

type atomKey struct {
	obj object
	rel string
}

// rule is head ← pos, not neg.
type rule struct {
	head     int
	pos, neg []int
}

// Model is the well-founded model for one subject.
type Model struct {
	m       ir.Module
	g       []ir.Tuple
	subj    ir.Subject
	atoms   map[atomKey]int
	n       int
	rules   []rule
	value   []int8 // +1 true, -1 false, 0 undefined
	succ    [][]int
	reach   map[int][]bool // memo of reachable
	onCycle []bool         // the atom lies on a cycle that has a negative edge
}

// Solve builds the model for subject s. extra names objects, beyond those in
// g, that will be asked about.
func Solve(m ir.Module, g []ir.Tuple, s ir.Subject, extra ...ir.ObjectRef) (*Model, error) {
	x := &Model{m: m, g: g, subj: s, atoms: map[atomKey]int{}, reach: map[int][]bool{}}
	nrel := 0
	for _, t := range m.Types {
		nrel += len(t.Relations)
	}
	objs := map[object]bool{}
	var order []object
	add := func(typ, id string) {
		o := object{typ, id}
		if id != "" && !objs[o] {
			objs[o] = true
			order = append(order, o)
		}
	}
	for _, t := range g {
		if t.Condition != nil {
			return nil, ErrConditioned
		}
		add(t.Object.Type, t.Object.ID)
		add(t.Subject.Type, t.Subject.ID)
	}
	for _, o := range extra {
		add(o.Type, o.ID)
	}
	if len(m.Types) > MaxTypes || nrel > MaxRelations || len(order) > MaxObjects {
		return nil, fmt.Errorf("%w: %d types, %d relations, %d objects", ErrTooLarge, len(m.Types), nrel, len(order))
	}
	for _, o := range order {
		for _, r := range x.relations(o.typ) {
			x.atoms[atomKey{o, r.Name}] = x.fresh()
		}
	}
	for _, o := range order {
		for _, r := range x.relations(o.typ) {
			x.emit(x.atoms[atomKey{o, r.Name}], &r.Expr, o, r.Name)
		}
	}
	x.solve()
	x.dependencies()
	return x, nil
}

// Ask returns the answer for relation rel of object o.
func (x *Model) Ask(o ir.ObjectRef, rel string) (Answer, error) {
	a, ok := x.atoms[atomKey{object{o.Type, o.ID}, rel}]
	if !ok {
		return Answer{}, fmt.Errorf("unfounded: no fact %s:%s#%s", o.Type, o.ID, rel)
	}
	ans := Answer{Verdict: "DENY", Class: "cycle_free"}
	for b, r := range x.reachable(a) {
		if r && x.onCycle[b] {
			ans.Class = "definite"
		}
	}
	switch x.value[a] {
	case 1:
		ans.Verdict = "ALLOW"
	case 0:
		ans = Answer{Verdict: "UNDEFINED", Class: "undefined"}
	}
	return ans, nil
}

func (x *Model) relations(typ string) []ir.RelDef {
	for _, t := range x.m.Types {
		if t.Name == typ {
			return t.Relations
		}
	}
	return nil
}

func (x *Model) fresh() int {
	x.n++
	return x.n - 1
}

// emit adds the rules that define head as expression e of relation rel at o.
func (x *Model) emit(head int, e *ir.Expr, o object, rel string) {
	fact := func() { x.rules = append(x.rules, rule{head: head}) }
	from := func(a int) { x.rules = append(x.rules, rule{head: head, pos: []int{a}}) }
	// sub is a new atom for a subexpression.
	sub := func(y *ir.Expr) int {
		a := x.fresh()
		x.emit(a, y, o, rel)
		return a
	}
	switch e.Op {
	case ir.OpThis:
		for _, t := range x.g {
			if t.Object.Type != o.typ || t.Object.ID != o.id || t.Relation != rel {
				continue
			}
			same := t.Subject.Type == x.subj.Type && t.Subject.ID == x.subj.ID &&
				t.Subject.Relation == x.subj.Relation && t.Subject.Wildcard == x.subj.Wildcard
			plain := x.subj.ID != "" && x.subj.Relation == ""
			if same || (t.Subject.Wildcard && plain && t.Subject.Type == x.subj.Type) {
				fact()
			} else if t.Subject.Relation != "" {
				from(x.atoms[atomKey{object{t.Subject.Type, t.Subject.ID}, t.Subject.Relation}])
			}
		}
	case ir.OpComputed:
		from(x.atoms[atomKey{o, e.Relation}])
	case ir.OpArrow:
		for _, t := range x.g {
			if t.Object.Type != o.typ || t.Object.ID != o.id || t.Relation != e.Tupleset {
				continue
			}
			// No atom: the target type lacks the relation, which is DENY.
			if a, ok := x.atoms[atomKey{object{t.Subject.Type, t.Subject.ID}, e.Relation}]; ok {
				from(a)
			}
		}
	case ir.OpUnion:
		for i := range e.Args {
			from(sub(&e.Args[i]))
		}
	case ir.OpIntersect:
		r := rule{head: head}
		for i := range e.Args {
			r.pos = append(r.pos, sub(&e.Args[i]))
		}
		x.rules = append(x.rules, r)
	case ir.OpExclude:
		x.rules = append(x.rules, rule{head: head, pos: []int{sub(e.Base)}, neg: []int{sub(e.Subtract)}})
	}
}

// solve iterates W from the empty interpretation. W is monotone, so a value
// never changes once it is set.
func (x *Model) solve() {
	x.value = make([]int8, x.n)
	for changed := true; changed; {
		changed = false
		next := append([]int8(nil), x.value...)
		for _, r := range x.rules {
			if x.bodyTrue(r) {
				next[r.head] = 1
			}
		}
		for a, in := range x.unfoundedSet() {
			if in {
				next[a] = -1
			}
		}
		for a := range next {
			changed = changed || next[a] != x.value[a]
		}
		x.value = next
	}
}

func (x *Model) bodyTrue(r rule) bool {
	for _, a := range r.pos {
		if x.value[a] != 1 {
			return false
		}
	}
	for _, a := range r.neg {
		if x.value[a] != -1 {
			return false
		}
	}
	return true
}

// unfoundedSet is the greatest set U such that every rule for a member of U
// has a body literal that is false in the current interpretation, or a
// positive body atom in U. It starts from all atoms and drops those that
// violate the condition until none does.
func (x *Model) unfoundedSet() []bool {
	u := make([]bool, x.n)
	for a := range u {
		u[a] = true
	}
	for dropped := true; dropped; {
		dropped = false
		for _, r := range x.rules {
			if u[r.head] && !x.unusable(r, u) {
				u[r.head], dropped = false, true
			}
		}
	}
	return u
}

func (x *Model) unusable(r rule, u []bool) bool {
	for _, a := range r.pos {
		if x.value[a] == -1 || u[a] {
			return true
		}
	}
	for _, a := range r.neg {
		if x.value[a] == 1 {
			return true
		}
	}
	return false
}

// dependencies finds the atoms on negative cycles: the heads that some atom
// they negate leads back to.
func (x *Model) dependencies() {
	x.succ = make([][]int, x.n)
	for _, r := range x.rules {
		x.succ[r.head] = append(append(x.succ[r.head], r.pos...), r.neg...)
	}
	x.onCycle = make([]bool, x.n)
	for _, r := range x.rules {
		for _, a := range r.neg {
			if x.reachable(a)[r.head] {
				x.onCycle[r.head] = true
			}
		}
	}
}

// reachable is everything a depends on, and a itself.
func (x *Model) reachable(a int) []bool {
	if x.reach[a] != nil {
		return x.reach[a]
	}
	seen := make([]bool, x.n)
	seen[a] = true
	for work := []int{a}; len(work) > 0; {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		for _, c := range x.succ[b] {
			if !seen[c] {
				seen[c] = true
				work = append(work, c)
			}
		}
	}
	x.reach[a] = seen
	return seen
}
