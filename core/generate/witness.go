package generate

import (
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Tuple origins (ir.Tuple.Origin).
const (
	originWitness  = "witness"
	originNearMiss = "near_miss"
	originNoise    = "noise"
)

// maxFreeDepth is how deep the synthesiser may wander before it must follow
// decreasing ranks, which guarantees termination.
const maxFreeDepth = 6

// capability tells, for one subject type and one verdict, which relations can
// produce that verdict and at which fixpoint round they first could (their
// rank; 0 = never). A derivation that always moves to a lower rank terminates.
type capability map[ir.RelKey]int

// capabilities computes the ranks for ALLOW and COND. It over-approximates
// (it treats "subtract at DENY" as always possible); the reference check on
// every synthesised unit removes the difference.
func capabilities(m *ir.Module, ix *ir.Index, subjType string) (allow, cond capability) {
	allow, cond = capability{}, capability{}
	for round, changed := 1, true; changed; round++ {
		changed = false
		type update struct {
			c capability
			k ir.RelKey
		}
		var ups []update
		for _, t := range m.Types {
			for i := range t.Relations {
				k := ir.RelKey{Type: t.Name, Relation: t.Relations[i].Name}
				z := &synth{ix: ix, canA: allow, canC: cond, subj: ir.Subject{Type: subjType}}
				if allow[k] == 0 && z.can(k, &t.Relations[i].Expr, semantics.Allow, 0) {
					ups = append(ups, update{allow, k})
				}
				if cond[k] == 0 && z.can(k, &t.Relations[i].Expr, semantics.Cond, 0) {
					ups = append(ups, update{cond, k})
				}
			}
		}
		for _, u := range ups {
			u.c[u.k] = round
			changed = true
		}
	}
	return allow, cond
}

// synth realises a verdict for one query by adding tuples along the rewrite
// (Algorithm 2). Every object it needs is fresh, so the data is acyclic by
// construction.
type synth struct {
	r          *rand.Rand
	ix         *ir.Index
	p          Policy
	subj       ir.Subject
	canA, canC capability
	tuples     []ir.Tuple
	keys       map[string]bool
	next       map[string]int
	compact    bool // fan-out 1 wanted: always reuse an existing edge

	// Deep chains: while chain > 0, the synthesiser keeps inside the recursive
	// SCCs and spends one unit per tuple edge within an SCC.
	scc           map[ir.RelKey]int
	recursive     map[ir.RelKey]bool // the relation's SCC has a userset or arrow edge
	reaches       map[ir.RelKey]bool // the relation reaches a recursive SCC
	chain         int
	subtractChain int    // a chain held back for the next subtract branch
	chainSide     string // "base" or "subtract"

	decoys []ir.Subject // subjects with a populated subtract side
	rules  map[string]bool
}

func newSynth(r *rand.Rand, m *ir.Module, p Policy, subj ir.Subject) *synth {
	ix := ir.NewIndex(m)
	z := &synth{r: r, ix: ix, p: p, subj: subj, keys: map[string]bool{}, next: map[string]int{},
		recursive: map[ir.RelKey]bool{}, reaches: map[ir.RelKey]bool{}, rules: map[string]bool{}}
	z.canA, z.canC = capabilities(m, ix, subj.Type)
	z.scc, _ = sccs(*m)
	edges := ir.DepEdges(*m)
	recSCC := map[int]bool{}
	for _, e := range edges {
		if z.scc[e.From] == z.scc[e.To] && e.Via != "computed" {
			recSCC[z.scc[e.From]] = true
		}
	}
	for k, s := range z.scc {
		z.recursive[k] = recSCC[s]
		z.reaches[k] = recSCC[s]
	}
	for changed := true; changed; {
		changed = false
		for _, e := range edges {
			if z.reaches[e.To] && !z.reaches[e.From] {
				z.reaches[e.From] = true
				changed = true
			}
		}
	}
	return z
}

func (z *synth) rank(k ir.RelKey, v semantics.Verdict) int {
	if v == semantics.Allow {
		return z.canA[k]
	}
	return z.canC[k]
}

// ok reports whether relation k can produce v at a rank below limit (0 = any).
func (z *synth) ok(k ir.RelKey, v semantics.Verdict, limit int) bool {
	n := z.rank(k, v)
	return n > 0 && (limit == 0 || n < limit)
}

// can reports whether expression e of relation k can produce v (ALLOW or COND).
func (z *synth) can(k ir.RelKey, e *ir.Expr, v semantics.Verdict, limit int) bool {
	switch e.Op {
	case ir.OpThis:
		return len(z.thisOptions(k, v, limit)) > 0
	case ir.OpComputed:
		return z.ok(ir.RelKey{Type: k.Type, Relation: e.Relation}, v, limit)
	case ir.OpArrow:
		return len(z.arrowOptions(k, e, v, limit)) > 0
	case ir.OpUnion:
		return slices.ContainsFunc(e.Args, func(a ir.Expr) bool { return z.can(k, &a, v, limit) })
	case ir.OpIntersect:
		hasCond := false
		for i := range e.Args {
			a := z.can(k, &e.Args[i], semantics.Allow, limit)
			c := v == semantics.Cond && z.can(k, &e.Args[i], semantics.Cond, limit)
			if !a && !c {
				return false
			}
			hasCond = hasCond || c
		}
		return v == semantics.Allow || hasCond
	case ir.OpExclude:
		if z.can(k, e.Base, v, limit) {
			return true
		}
		return v == semantics.Cond && z.can(k, e.Base, semantics.Allow, limit) && z.can(k, e.Subtract, semantics.Cond, limit)
	}
	return false
}

// option is one way to make a `this` or arrow contribute: write a tuple
// admitted by ref (conditioned iff ref.Condition is set) and, if target is a
// relation, realise want there.
type option struct {
	ref    ir.SubjRef
	target ir.RelKey // zero: the tuple names the subject itself
	want   semantics.Verdict
}

func (z *synth) thisOptions(k ir.RelKey, v semantics.Verdict, limit int) []option {
	var out []option
	for _, a := range z.ix.Rels[k].Allowed {
		conditioned := a.Condition == condFlag
		if a.Condition != "" && !conditioned {
			continue // the context-pair relation is never part of a witness
		}
		if a.Relation == "" {
			if a.Type == z.subj.Type && conditioned == (v == semantics.Cond) {
				out = append(out, option{ref: a, want: v})
			}
			continue
		}
		out = z.edgeOptions(out, a, ir.RelKey{Type: a.Type, Relation: a.Relation}, conditioned, v, limit)
	}
	return out
}

func (z *synth) arrowOptions(k ir.RelKey, e *ir.Expr, v semantics.Verdict, limit int) []option {
	var out []option
	ts := z.ix.Rels[ir.RelKey{Type: k.Type, Relation: e.Tupleset}]
	if ts == nil {
		return nil
	}
	for _, a := range ts.Allowed {
		// A userset tupleset entry evaluates r' on the object, relation dropped.
		out = z.edgeOptions(out, a, ir.RelKey{Type: a.Type, Relation: e.Relation}, a.Condition != "", v, limit)
	}
	return out
}

// edgeOptions adds the ways an edge to target can contribute v. The tuple's
// own value caps the contribution, so a conditioned edge yields COND only.
func (z *synth) edgeOptions(out []option, ref ir.SubjRef, target ir.RelKey, conditioned bool, v semantics.Verdict, limit int) []option {
	if v == semantics.Allow {
		if !conditioned && z.ok(target, semantics.Allow, limit) {
			out = append(out, option{ref, target, semantics.Allow})
		}
		return out
	}
	if z.ok(target, semantics.Cond, limit) {
		out = append(out, option{ref, target, semantics.Cond})
	}
	if conditioned && z.ok(target, semantics.Allow, limit) {
		out = append(out, option{ref, target, semantics.Allow})
	}
	return out
}

func (z *synth) fresh(typ string) string {
	z.next[typ]++
	return fmt.Sprintf("%s%d", typ, z.next[typ])
}

// add appends t. It fails if the same object#relation@subject is already
// present with another condition; duplicates are engine-specific (K5 D3).
func (z *synth) add(t ir.Tuple) bool {
	k := ir.TupleString(t)
	if z.keys[k] {
		i := tupleIndex(z.tuples, t)
		return (z.tuples[i].Condition == nil) == (t.Condition == nil)
	}
	z.keys[k] = true
	z.tuples = append(z.tuples, t)
	return true
}

func makeTuple(o ir.ObjectRef, rel string, ref ir.SubjRef, id, origin string) ir.Tuple {
	t := ir.Tuple{Object: o, Relation: rel, Origin: origin,
		Subject: ir.Subject{Type: ref.Type, ID: id, Relation: ref.Relation}}
	if isWild(ref) {
		t.Subject = ir.Subject{Type: ref.Type, Wildcard: true}
	}
	if ref.Condition != "" {
		t.Condition = &ir.TupleCondition{Name: ref.Condition}
	}
	return t
}

// realise adds tuples meant to make ⟦rel⟧(o, subj) = v.
func (z *synth) realise(o ir.ObjectRef, rel string, v semantics.Verdict, depth int) bool {
	k := ir.RelKey{Type: o.Type, Relation: rel}
	limit := 0
	if depth > maxFreeDepth && z.chain == 0 {
		limit = z.rank(k, v)
	}
	return z.expr(o, k, &z.ix.Rels[k].Expr, v, limit, depth)
}

func (z *synth) expr(o ir.ObjectRef, k ir.RelKey, e *ir.Expr, v semantics.Verdict, limit, depth int) bool {
	if v == semantics.Deny {
		return z.deny(o, k, e, depth)
	}
	switch e.Op {
	case ir.OpThis:
		opts := z.thisOptions(k, v, limit)
		if len(opts) == 0 {
			return false
		}
		opt := z.choose(k, opts)
		if opt.target == (ir.RelKey{}) {
			return z.add(makeTuple(o, k.Relation, opt.ref, z.subj.ID, originWitness))
		}
		return z.follow(o, k, k.Relation, opt, depth)
	case ir.OpComputed:
		return z.realise(o, e.Relation, v, depth+1)
	case ir.OpArrow:
		opts := z.arrowOptions(k, e, v, limit)
		if len(opts) == 0 {
			return false
		}
		return z.follow(o, k, e.Tupleset, z.choose(k, opts), depth)
	case ir.OpUnion:
		var able []int
		for i := range e.Args {
			if z.can(k, &e.Args[i], v, limit) {
				able = append(able, i)
			}
		}
		if len(able) == 0 {
			return false
		}
		i := pick(z.r, able)
		if z.chain > 0 {
			for _, j := range able {
				if z.towardsChain(k, &e.Args[j]) {
					i = j
					break
				}
			}
		} else if z.chainSide != "" && z.recursive[k] {
			// The chain is laid out: end it rather than wandering on.
			for _, j := range able {
				if !z.towardsChain(k, &e.Args[j]) {
					i = j
					break
				}
			}
		}
		for j := range e.Args {
			if j != i && chance(z.r, 0.15) && !z.compact && !z.deny(o, k, &e.Args[j], depth) {
				return false
			}
		}
		return z.expr(o, k, &e.Args[i], v, limit, depth)
	case ir.OpIntersect:
		return z.intersect(o, k, e, v, limit, depth)
	case ir.OpExclude:
		return z.exclude(o, k, e, v, limit, depth)
	}
	return false
}

// intersect realises all branches at v where possible. For COND, branches
// that cannot be COND are realised at ALLOW (at least one is COND).
func (z *synth) intersect(o ir.ObjectRef, k ir.RelKey, e *ir.Expr, v semantics.Verdict, limit, depth int) bool {
	if v == semantics.Allow {
		for i := range e.Args {
			if !z.expr(o, k, &e.Args[i], v, limit, depth) {
				return false
			}
		}
		return true
	}
	conds := 0
	for i := range e.Args {
		want := semantics.Allow
		canC := z.can(k, &e.Args[i], semantics.Cond, limit)
		if canC && (conds == 0 || chance(z.r, 0.5) || !z.can(k, &e.Args[i], semantics.Allow, limit)) {
			want = semantics.Cond
			conds++
		}
		if !z.expr(o, k, &e.Args[i], want, limit, depth) {
			return false
		}
	}
	return conds > 0
}

func (z *synth) exclude(o ir.ObjectRef, k ir.RelKey, e *ir.Expr, v semantics.Verdict, limit, depth int) bool {
	if v == semantics.Cond {
		viaSub := z.can(k, e.Base, semantics.Allow, limit) && z.can(k, e.Subtract, semantics.Cond, limit)
		if viaSub && (chance(z.r, 0.5) || !z.can(k, e.Base, semantics.Cond, limit)) {
			z.rules["op:exclude_cond_subtract"] = true
			return z.expr(o, k, e.Base, semantics.Allow, limit, depth) && z.expr(o, k, e.Subtract, semantics.Cond, limit, depth)
		}
	}
	if !z.expr(o, k, e.Base, v, limit, depth) {
		return false
	}
	// Subtract-side structure: populate the subtract for another subject of
	// the same type, who may also satisfy the base. The target subject stays
	// outside it (the reference check confirms that).
	wantChain := z.subtractChain > 0
	if len(z.decoys) < 2 && z.can(k, e.Subtract, semantics.Allow, 0) && (wantChain || chance(z.r, z.p.SubtractShare)) {
		subj := z.subj
		z.subj = ir.Subject{Type: subj.Type, ID: fmt.Sprintf("%s_sub%d", subj.Type, len(z.decoys)+1)}
		z.decoys = append(z.decoys, z.subj)
		ok := true
		if z.can(k, e.Base, semantics.Allow, 0) && chance(z.r, 0.5) {
			ok = z.unchained(func() bool { return z.expr(o, k, e.Base, semantics.Allow, limit, depth) })
		}
		ok = ok && z.subtractBranch(o, k, e.Subtract, depth)
		z.subj = subj
		z.rules["knob:subtract_side"] = true
		return ok
	}
	return true
}

// unchained runs f without a pending chain.
func (z *synth) unchained(f func() bool) bool {
	saved := z.chain
	z.chain = 0
	ok := f()
	z.chain = saved
	return ok
}

// subtractBranch realises a subtract at ALLOW; a chain held back for the
// subtract side is spent here and nowhere else.
func (z *synth) subtractBranch(o ir.ObjectRef, k ir.RelKey, e *ir.Expr, depth int) bool {
	saved, held := z.chain, z.subtractChain
	z.chain, z.subtractChain = held, 0
	ok := z.expr(o, k, e, semantics.Allow, 0, depth)
	z.chain, z.subtractChain = saved, z.chain
	return ok
}

// choose picks an option; a pending chain steers it into a recursive SCC, and
// a finished chain steers it out again.
func (z *synth) choose(k ir.RelKey, opts []option) option {
	prefer := func(f func(option) bool) (option, bool) {
		var xs []option
		for _, o := range opts {
			if f(o) {
				xs = append(xs, o)
			}
		}
		if len(xs) == 0 {
			return option{}, false
		}
		return pick(z.r, xs), true
	}
	if z.chain > 0 {
		if o, ok := prefer(func(o option) bool { return z.inSCC(k, o.target) }); ok {
			return o
		}
		if o, ok := prefer(func(o option) bool { return z.reaches[o.target] }); ok {
			return o
		}
	} else if z.recursive[k] {
		if o, ok := prefer(func(o option) bool { return !z.inSCC(k, o.target) }); ok && (z.chainSide != "" || chance(z.r, 0.6)) {
			return o
		}
	}
	return pick(z.r, opts)
}

func (z *synth) inSCC(k, to ir.RelKey) bool {
	return z.recursive[k] && to != (ir.RelKey{}) && z.scc[k] == z.scc[to]
}

// towardsChain reports whether e leads towards (or stays in) a recursive SCC.
func (z *synth) towardsChain(k ir.RelKey, e *ir.Expr) bool {
	lead := func(to ir.RelKey) bool {
		if z.recursive[k] {
			return z.scc[k] == z.scc[to]
		}
		return z.reaches[to]
	}
	found := false
	walkExpr(e, func(x *ir.Expr) {
		switch x.Op {
		case ir.OpThis:
			for _, a := range z.ix.Rels[k].Allowed {
				found = found || a.Relation != "" && lead(ir.RelKey{Type: a.Type, Relation: a.Relation})
			}
		case ir.OpComputed:
			found = found || lead(ir.RelKey{Type: k.Type, Relation: x.Relation})
		case ir.OpArrow:
			if ts := z.ix.Rels[ir.RelKey{Type: k.Type, Relation: x.Tupleset}]; ts != nil {
				for _, a := range ts.Allowed {
					found = found || lead(ir.RelKey{Type: a.Type, Relation: x.Relation})
				}
			}
		}
	})
	return found
}

// subtractLeadsToChain reports whether k's body, or a body it reaches through
// computed relations, has an exclude whose subtract leads to a recursive SCC.
func (z *synth) subtractLeadsToChain(k ir.RelKey) bool {
	seen := map[ir.RelKey]bool{}
	var visit func(k ir.RelKey) bool
	visit = func(k ir.RelKey) bool {
		d := z.ix.Rels[k]
		if d == nil || seen[k] {
			return false
		}
		seen[k] = true
		found := false
		walkExpr(&d.Expr, func(e *ir.Expr) {
			switch e.Op {
			case ir.OpExclude:
				found = found || z.towardsChain(k, e.Subtract)
			case ir.OpComputed:
				found = found || visit(ir.RelKey{Type: k.Type, Relation: e.Relation})
			}
		})
		return found
	}
	return visit(k)
}

// follow writes the edge o#rel@target-object and realises the option behind
// it. An existing edge is sometimes reused, so that a witness path can share
// objects; the data stays a DAG.
func (z *synth) follow(o ir.ObjectRef, k ir.RelKey, rel string, opt option, depth int) bool {
	if z.inSCC(k, opt.target) && z.chain > 0 {
		z.chain--
	} else if z.compact || chance(z.r, 0.5) {
		for _, t := range z.tuples {
			if t.Object == o && t.Relation == rel && t.Subject.Type == opt.ref.Type && t.Subject.Relation == opt.ref.Relation &&
				!t.Subject.Wildcard && t.Subject.ID != "" && (t.Condition != nil) == (opt.ref.Condition != "") {
				return z.realise(ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID}, opt.target.Relation, opt.want, depth+1)
			}
		}
	}
	id := z.fresh(opt.ref.Type)
	return z.add(makeTuple(o, rel, opt.ref, id, originWitness)) &&
		z.realise(ir.ObjectRef{Type: opt.ref.Type, ID: id}, opt.target.Relation, opt.want, depth+1)
}

// deny adds structure that keeps e at DENY for the subject: nothing at all
// (structural miss), an edge whose target denies (semantic miss), or an active
// exclusion.
func (z *synth) deny(o ir.ObjectRef, k ir.RelKey, e *ir.Expr, depth int) bool {
	if depth > maxFreeDepth {
		return true
	}
	switch e.Op {
	case ir.OpThis, ir.OpArrow:
		if chance(z.r, 0.4) {
			z.rules["deny:structural"] = true
			return true
		}
		return z.denyEdge(o, k, e, depth)
	case ir.OpComputed:
		to := ir.RelKey{Type: k.Type, Relation: e.Relation}
		return z.deny(o, to, &z.ix.Rels[to].Expr, depth+1)
	case ir.OpUnion:
		for i := range e.Args {
			if !z.deny(o, k, &e.Args[i], depth) {
				return false
			}
		}
		return true
	case ir.OpIntersect:
		miss := z.r.IntN(len(e.Args))
		for i := range e.Args {
			if i == miss || !z.can(k, &e.Args[i], semantics.Allow, 0) {
				if !z.deny(o, k, &e.Args[i], depth) {
					return false
				}
			} else if !z.expr(o, k, &e.Args[i], semantics.Allow, 0, depth) {
				return false
			}
		}
		return true
	case ir.OpExclude:
		both := z.can(k, e.Base, semantics.Allow, 0) && z.can(k, e.Subtract, semantics.Allow, 0)
		if both && (chance(z.r, 0.6) || z.subtractChain > 0) {
			z.rules["deny:exclusion_active"] = true
			return z.expr(o, k, e.Base, semantics.Allow, 0, depth) && z.subtractBranch(o, k, e.Subtract, depth)
		}
		return z.deny(o, k, e.Base, depth)
	}
	return true
}

// denyEdge adds a semantic miss: an edge that exists but leads to DENY, or a
// direct tuple for another subject.
func (z *synth) denyEdge(o ir.ObjectRef, k ir.RelKey, e *ir.Expr, depth int) bool {
	rel, targetRel := k.Relation, ""
	if e.Op == ir.OpArrow {
		rel, targetRel = e.Tupleset, e.Relation
	}
	var refs []ir.SubjRef
	for _, a := range z.ix.Rels[ir.RelKey{Type: k.Type, Relation: rel}].Allowed {
		if !isWild(a) && a.Condition == "" {
			refs = append(refs, a)
		}
	}
	if len(refs) == 0 {
		return true
	}
	a := pick(z.r, refs)
	if targetRel == "" {
		targetRel = a.Relation
	}
	z.rules["deny:semantic"] = true
	if targetRel == "" {
		return z.add(makeTuple(o, rel, a, a.Type+"_other", originWitness))
	}
	id := z.fresh(a.Type)
	if !z.add(makeTuple(o, rel, a, id, originWitness)) {
		return false
	}
	to := ir.RelKey{Type: a.Type, Relation: targetRel}
	d := z.ix.Rels[to]
	if d == nil {
		return true // arrow_target_partial
	}
	return z.deny(ir.ObjectRef{Type: a.Type, ID: id}, to, &d.Expr, depth+2)
}

// addNoise adds up to n random unconditioned tuples that do not name the
// subject, do not raise the fan-out above limit (0 = any) and keep the data acyclic.
func (z *synth) addNoise(m ir.Module, n, limit int) {
	for range n {
		t, ok := z.randomTuple(m)
		if !ok {
			continue
		}
		t.Origin = originNoise
		g := append(z.tuples[:len(z.tuples):len(z.tuples)], t)
		if z.keys[ir.TupleString(t)] || limit > 0 && maxFanout(g) > limit || HasDataCycle(m, g) {
			continue
		}
		z.add(t)
	}
}

func (z *synth) randomTuple(m ir.Module) (ir.Tuple, bool) {
	type slot struct {
		k ir.RelKey
		a ir.SubjRef
	}
	var slots []slot
	for _, t := range m.Types {
		for _, r := range t.Relations {
			for _, a := range r.Allowed {
				if a.Condition == "" && !isWild(a) {
					slots = append(slots, slot{ir.RelKey{Type: t.Name, Relation: r.Name}, a})
				}
			}
		}
	}
	if len(slots) == 0 {
		return ir.Tuple{}, false
	}
	s := pick(z.r, slots)
	id := func(typ string) string {
		if (typ == tUser || typ == tRobot) && chance(z.r, 0.8) {
			return typ + "_other"
		}
		if n := z.next[typ]; n > 0 && chance(z.r, 0.8) {
			return fmt.Sprintf("%s%d", typ, 1+z.r.IntN(n))
		}
		return z.fresh(typ)
	}
	return makeTuple(ir.ObjectRef{Type: s.k.Type, ID: id(s.k.Type)}, s.k.Relation, s.a, id(s.a.Type), originNoise), true
}

// padFanout adds decoy subjects to one (object, relation) until it holds want
// tuples. Decoys are leaves that no query names as the target subject.
func (z *synth) padFanout(o ir.ObjectRef, want int) {
	type cand struct {
		o   ir.ObjectRef
		rel string
		ref ir.SubjRef
	}
	var cands []cand
	consider := func(o ir.ObjectRef, rel string) {
		for _, a := range z.ix.Rels[ir.RelKey{Type: o.Type, Relation: rel}].Allowed {
			if a.Relation == "" && !isWild(a) && a.Condition == "" {
				cands = append(cands, cand{o, rel, a})
				return
			}
		}
	}
	for _, t := range z.tuples {
		consider(t.Object, t.Relation)
	}
	if len(cands) == 0 {
		for i := range z.ix.Types[o.Type].Relations {
			consider(o, z.ix.Types[o.Type].Relations[i].Name)
		}
	}
	if len(cands) == 0 {
		return
	}
	c := pick(z.r, cands)
	have := 0
	for _, t := range z.tuples {
		if t.Object == c.o && t.Relation == c.rel {
			have++
		}
	}
	for i := have; i < want; i++ {
		z.add(makeTuple(c.o, c.rel, c.ref, fmt.Sprintf("%s_pad%d", c.ref.Type, i), originNoise))
	}
}

// closeCycle adds tuples that make the data cyclic (the CyclicData knob): it
// looks for an allowed edge between two objects of a recursive relation and
// writes both directions.
func closeCycle(r *rand.Rand, m ir.Module, g []ir.Tuple) ([]ir.Tuple, bool) {
	type slot struct {
		typ, rel string
		ref      ir.SubjRef
	}
	var slots []slot
	for _, t := range m.Types {
		for _, rd := range t.Relations {
			for _, a := range rd.Allowed {
				if a.Type == t.Name && !isWild(a) && a.Condition == "" {
					slots = append(slots, slot{t.Name, rd.Name, a})
				}
			}
		}
	}
	for _, s := range shuffled(r, slots) {
		x, y := s.typ+"_cyc1", s.typ+"_cyc2"
		for _, t := range g { // prefer to bend an existing edge back
			if t.Object.Type == s.typ && t.Relation == s.rel && t.Subject.Type == s.typ && t.Subject.Relation == s.ref.Relation {
				x, y = t.Object.ID, t.Subject.ID
				break
			}
		}
		out := slices.Clone(g)
		for _, e := range [][2]string{{x, y}, {y, x}} {
			t := makeTuple(ir.ObjectRef{Type: s.typ, ID: e[0]}, s.rel, s.ref, e[1], originNoise)
			if tupleIndex(out, t) < 0 {
				out = append(out, t)
			}
		}
		if HasDataCycle(m, out) {
			return out, true
		}
	}
	return g, false
}
