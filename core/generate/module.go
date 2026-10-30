package generate

import (
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/VivaanHooda/zanzilancer/core/coverage"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Type names of shape-driven modules. Every name has at least three
// characters (SpiceDB) and is no keyword of either engine.
const (
	tUser  = "user"
	tRobot = "robot" // deep-only subject type
	tSquad = "squad"
	tGroup = "group"
	tOrg   = "org"
	tFold  = "folder"
	tDoc   = "document"
)

// Condition names.
const (
	condFlag = "flag_set"  // body: flag. Never bound by a generated tuple, so always COND
	condCtx  = "key_match" // used by the context-pair knob only; its body depends on the context shape
	relGated = "gated"     // document relation of the context-pair knob, referenced by nothing
)

func chance(r *rand.Rand, p float64) bool { return r.Float64() < p }

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func shuffled[T any](r *rand.Rand, xs []T) []T {
	out := slices.Clone(xs)
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

func wildcardRef(typ, cond string) ir.SubjRef {
	yes := true
	return ir.SubjRef{Type: typ, Wildcard: &yes, Condition: cond}
}

func eThis() ir.Expr                          { return ir.Expr{Op: ir.OpThis} }
func eComputed(rel string) ir.Expr            { return ir.Expr{Op: ir.OpComputed, Relation: rel} }
func eArrow(ts, rel string) ir.Expr           { return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: rel} }
func eNary(o ir.ExprOp, a ...ir.Expr) ir.Expr { return ir.Expr{Op: o, Args: a} }
func eExclude(b, s ir.Expr) ir.Expr           { return ir.Expr{Op: ir.OpExclude, Base: &b, Subtract: &s} }

// blueprint is a generated module plus what the synthesiser must know about it.
type blueprint struct {
	m       ir.Module
	row     coverage.Row // planned levels
	targets []string     // document relations worth querying, the main target last
	rules   []string     // provenance.generator_rules entries
	ctx     *contextCase // the context pair of the module, if it has one
}

// moduleBuilder builds a module that realises the structural levels of row.
//
// Layout: user (and, for the deep-only knob, robot <- squad) <- group <- org <-
// folder <- document. References only go to earlier types, or to earlier
// relations of the same type, except for the recursion the row asks for, which
// is always positive. Modules are therefore stratified by construction.
type moduleBuilder struct {
	r        *rand.Rand
	row      coverage.Row
	p        Policy
	types    []*ir.TypeDef
	computed bool
	arrow    bool
	groups   bool
	deepOnly bool
	depth    int      // deepest expression AST of the module
	cycle    []string // folder relations of the hierarchy recursion
	names    []string // relations that every arrow target type has
}

func (b *moduleBuilder) typ(name string) *ir.TypeDef {
	for _, t := range b.types {
		if t.Name == name {
			return t
		}
	}
	t := &ir.TypeDef{Name: name, Relations: []ir.RelDef{}}
	b.types = append(b.types, t)
	return t
}

func (b *moduleBuilder) rel(typ, name string) *ir.RelDef {
	t := b.typ(typ)
	for i := range t.Relations {
		if t.Relations[i].Name == name {
			return &t.Relations[i]
		}
	}
	return nil
}

// define adds a relation; allowed is dropped unless the body contains `this`.
func (b *moduleBuilder) define(typ, name string, allowed []ir.SubjRef, e ir.Expr) {
	if !ir.ContainsThis(&e) || allowed == nil {
		allowed = []ir.SubjRef{}
	}
	t := b.typ(typ)
	t.Relations = append(t.Relations, ir.RelDef{Name: name, Allowed: allowed, Expr: e})
}

func (b *moduleBuilder) principals() []ir.SubjRef {
	out := []ir.SubjRef{{Type: tUser}}
	if b.groups && (b.deepOnly || chance(b.r, 0.7)) {
		out = append(out, ir.SubjRef{Type: tGroup, Relation: "member"})
	}
	return out
}

// buildModule draws one module for row. It may break p.Constraints; the caller
// checks and retries.
func buildModule(r *rand.Rand, row coverage.Row, p Policy, extended bool) blueprint {
	b := &moduleBuilder{r: r, row: row, p: p,
		computed: row[coverage.FComputed] == coverage.Yes,
		arrow:    row[coverage.FArrow] == coverage.Yes,
		depth:    row[coverage.FDepth] + 1}
	if row[coverage.FDepth] == coverage.Depth4Plus {
		b.depth += r.IntN(p.Bounds.MaxExprDepth - b.depth + 1)
	}
	rec := row[coverage.FRecursion]
	b.deepOnly = chance(r, p.DeepOnlyShare)
	b.groups = rec == coverage.RecSelfUserset || b.deepOnly || extended || chance(r, 0.8)

	b.principalTypes(rec)
	if b.arrow {
		b.containers(rec)
	}
	targets := b.document()
	bp := blueprint{row: row, targets: targets}
	if b.deepOnly {
		bp.rules = append(bp.rules, "knob:deep_only_subject")
	}
	if extended && b.arrow {
		b.extend()
	}
	b.specials()

	bp.m = ir.Module{IRVersion: ir.IRVersion}
	for _, t := range b.types {
		bp.m.Types = append(bp.m.Types, *t)
	}
	if row[coverage.FCondition] != coverage.CondNone {
		bp.m.Conditions = []ir.CondDef{{Name: condFlag,
			Params: []ir.CondParam{{Name: "flag", Type: "bool"}}, Body: ir.BoolExpr{Param: "flag"}}}
		if chance(r, p.ContextPairShare) {
			c := drawContextCase(r)
			bp.ctx = &c
			addContextRelation(&bp.m, c)
		}
	}
	return bp
}

func (b *moduleBuilder) principalTypes(rec int) {
	b.typ(tUser)
	if b.deepOnly {
		b.typ(tRobot)
		b.define(tSquad, "member", []ir.SubjRef{{Type: tRobot}}, eThis())
	}
	if !b.groups {
		return
	}
	allowed := []ir.SubjRef{{Type: tUser}}
	if rec == coverage.RecSelfUserset || rec >= coverage.RecHierarchy1 && chance(b.r, 0.3) {
		allowed = append(allowed, ir.SubjRef{Type: tGroup, Relation: "member"})
	}
	if b.deepOnly {
		// robot is reachable only through group#member -> squad#member.
		allowed = append(allowed, ir.SubjRef{Type: tSquad, Relation: "member"})
	}
	b.define(tGroup, "member", allowed, eThis())
}

// containers adds org (direct relations only) and folder (the arrow targets
// with the recursion and the arrow-over-exclude/intersect structure).
func (b *moduleBuilder) containers(rec int) {
	b.cycle = []string{"access"}
	if rec == coverage.RecHierarchy2Plus {
		b.cycle = []string{"access", "grant", "share"}[:2+b.r.IntN(2)]
	}
	b.names = append(slices.Clone(b.cycle), "blocked", "approved")
	for _, n := range b.names {
		b.define(tOrg, n, b.principals(), eThis())
	}
	b.define(tFold, "home", []ir.SubjRef{{Type: tOrg}}, eThis())

	union := b.row[coverage.FUnion] == coverage.Yes
	over := b.row[coverage.FArrowOver]
	hier := rec >= coverage.RecHierarchy1
	// Without a union the recursion needs a second tupleset type to end on.
	coreDepth := 1
	if union && b.depth > 1 && (over == coverage.OverNone || b.depth > 2) && chance(b.r, 0.8) {
		coreDepth = 2
	}
	if hier {
		parents := []ir.SubjRef{{Type: tFold}}
		if coreDepth == 1 || chance(b.r, 0.3) {
			parents = append(parents, ir.SubjRef{Type: tOrg})
		}
		b.define(tFold, "parent", parents, eThis())
	}
	b.define(tFold, "blocked", b.principals(), eThis())

	nested := over == coverage.OverBoth && coreDepth+2 <= b.depth && chance(b.r, 0.5)
	approved := eThis()
	if over == coverage.OverBoth && !nested {
		approved = eNary(ir.OpIntersect, eThis(), b.folderLeaf("approved", "blocked"))
	}
	b.define(tFold, "approved", b.principals(), approved)

	for i, n := range b.cycle {
		leaf := eThis()
		if hier {
			leaf = eArrow("parent", b.cycle[(i+1)%len(b.cycle)])
		} else if coreDepth == 1 && chance(b.r, 0.3) {
			leaf = eArrow("home", n)
		}
		core := leaf
		if coreDepth == 2 {
			if !hier {
				leaf = b.folderLeaf(n, "approved")
			}
			core = eNary(ir.OpUnion, eThis(), leaf)
		}
		if i == 0 {
			if over == coverage.OverIntersect || nested {
				core = eNary(ir.OpIntersect, core, b.folderLeaf("approved", "approved"))
			}
			if over == coverage.OverExclude || over == coverage.OverBoth {
				core = eExclude(core, b.folderLeaf("blocked", "blocked"))
			}
		}
		b.define(tFold, n, b.principals(), core)
	}
}

// folderLeaf is a non-recursive folder leaf: an arrow to the org relation
// orgRel, or a reference to the folder relation local.
func (b *moduleBuilder) folderLeaf(orgRel, local string) ir.Expr {
	if b.computed && chance(b.r, 0.6) && b.rel(tFold, local) != nil {
		return eComputed(local)
	}
	return eArrow("home", orgRel)
}

var docDirect = []string{"owner", "editor", "viewer", "banned", "auditor"}

// document adds the resource type and returns its query targets.
func (b *moduleBuilder) document() []string {
	b.typ(tDoc)
	cond := b.row[coverage.FCondition]
	plainModule := cond == coverage.CondNone && b.row[coverage.FWildcard] == coverage.WildNone
	direct := docDirect[:3+b.r.IntN(3)]
	for _, n := range direct {
		al := b.principals()
		if b.arrow && plainModule && chance(b.r, 0.15) {
			al = append(al, ir.SubjRef{Type: tFold, Relation: "access"}) // userset over a rewritten relation
		}
		b.define(tDoc, n, al, eThis())
	}
	var leaves, arrows []ir.Expr
	if b.arrow {
		parents := []ir.SubjRef{{Type: tFold}}
		if chance(b.r, 0.3) {
			parents = append(parents, ir.SubjRef{Type: tOrg})
		}
		b.define(tDoc, "parent", parents, eThis())
		tss := []string{"parent"}
		if cond == coverage.CondNone && chance(b.r, 0.3) {
			b.define(tDoc, "source", []ir.SubjRef{{Type: tFold}}, eThis())
			tss = append(tss, "source")
		}
		for _, ts := range tss {
			for _, n := range b.names {
				arrows = append(arrows, eArrow(ts, n))
			}
		}
		leaves = append(leaves, arrows...)
	}
	if b.computed {
		for _, n := range direct {
			leaves = append(leaves, eComputed(n))
		}
	}

	var ops []ir.ExprOp
	if b.row[coverage.FUnion] == coverage.Yes {
		ops = append(ops, ir.OpUnion)
	}
	if b.row[coverage.FIntersect] == coverage.Yes {
		ops = append(ops, ir.OpIntersect)
	}
	if b.row[coverage.FExclude] == coverage.Yes {
		ops = append(ops, ir.OpExclude)
	}
	queue := shuffled(b.r, ops)
	main := min(len(queue), b.depth-1) // operators that surely fit into the main target
	var targets []string
	derive := func(name string, depth int, queue []ir.ExprOp, forced []ir.Expr) {
		body := b.body(depth, queue, ops, forced, leaves)
		b.define(tDoc, name, b.principals(), body)
		targets = append(targets, name)
		if b.computed {
			leaves = append(leaves, eComputed(name))
		}
	}
	for i, op := range queue[main:] {
		derive(fmt.Sprintf("can_part%d", i+1), 2+b.r.IntN(b.depth-1), []ir.ExprOp{op}, nil)
	}
	if len(ops) > 0 && chance(b.r, 0.5) {
		derive("can_step", 2+b.r.IntN(b.depth-1), nil, nil)
	}
	derive("can_main", b.depth, queue[:main], b.forcedLeaves(arrows))

	// Make sure every planned leaf kind and every arrow target occurs.
	if b.arrow {
		for _, n := range []string{"access", "approved"} {
			needed := n == "access" || b.row[coverage.FArrowOver] == coverage.OverBoth
			if needed && !b.arrowUsed(n) {
				b.define(tDoc, "via_"+n, nil, eArrow("parent", n))
				targets = append([]string{"via_" + n}, targets...)
			}
		}
	}
	if b.computed && !b.uses(ir.OpComputed) {
		b.define(tDoc, "can_alias", nil, eComputed(direct[0]))
		targets = append([]string{"can_alias"}, targets...)
	}
	return append(slices.Clone(direct), targets...)
}

// conditioned returns the two relations that carry the conditions of a
// multi_caveated_branches module, or the one of an on_direct module first.
func (b *moduleBuilder) conditioned() [2]ir.RelKey {
	if b.computed || !b.arrow {
		return [2]ir.RelKey{{Type: tDoc, Relation: "viewer"}, {Type: tDoc, Relation: "editor"}}
	}
	return [2]ir.RelKey{{Type: tFold, Relation: "approved"}, {Type: tFold, Relation: "blocked"}}
}

// forcedLeaves puts the conditioned relations (and one arrow) on the main target.
func (b *moduleBuilder) forcedLeaves(arrows []ir.Expr) []ir.Expr {
	var out []ir.Expr
	ref := func(k ir.RelKey) {
		if k.Type == tDoc && b.computed {
			out = append(out, eComputed(k.Relation))
		} else if k.Type == tFold {
			out = append(out, eArrow("parent", k.Relation))
		}
	}
	c := b.conditioned()
	switch b.row[coverage.FCondition] {
	case coverage.CondMulti:
		ref(c[0])
		ref(c[1])
		return shuffled(b.r, out)
	case coverage.CondDirect, coverage.CondWildcard:
		if chance(b.r, 0.7) {
			ref(c[0])
		}
	}
	if len(arrows) > 0 && chance(b.r, 0.7) {
		out = append(out, pick(b.r, arrows))
	}
	return shuffled(b.r, out)
}

// body grows an expression of exactly the given depth. Operators come from
// queue first, then at random from ops. Leaves come from forced first, then
// without repetition from pool. An optional `this` is always the leftmost leaf (P-4).
func (b *moduleBuilder) body(depth int, queue, ops []ir.ExprOp, forced, pool []ir.Expr) ir.Expr {
	pool = shuffled(b.r, pool)
	if len(pool) == 0 || depth > 1 && len(forced) < 2 && (len(pool) < 3 || chance(b.r, 0.35)) {
		forced = append([]ir.Expr{eThis()}, forced...)
	}
	used := map[string]bool{}
	key := func(e ir.Expr) string { return string(e.Op) + " " + e.Tupleset + " " + e.Relation }
	for _, e := range forced {
		used[key(e)] = true
	}
	next := func() ir.Expr {
		if len(forced) > 0 {
			e := forced[0]
			forced = forced[1:]
			return e
		}
		for _, e := range pool {
			if !used[key(e)] {
				used[key(e)] = true
				return e
			}
		}
		return pick(b.r, pool) // pool exhausted: repeat a leaf
	}
	var grow func(d int) ir.Expr
	grow = func(d int) ir.Expr {
		if d <= 1 {
			return next()
		}
		var op ir.ExprOp
		if len(queue) > 0 {
			op, queue = queue[0], queue[1:]
		} else {
			op = pick(b.r, ops)
		}
		side := func(deep bool) ir.Expr {
			switch {
			case deep:
				return grow(d - 1)
			case d > 2 && chance(b.r, 0.25):
				return grow(d - 1)
			}
			return grow(1)
		}
		if op == ir.OpExclude {
			onBase := chance(b.r, 0.5)
			base := side(onBase)
			return eExclude(base, side(!onBase))
		}
		n := 2
		if chance(b.r, 0.25) {
			n = 3
		}
		deep := b.r.IntN(n)
		args := make([]ir.Expr, n)
		for i := range args {
			args[i] = side(i == deep)
		}
		return eNary(op, args...)
	}
	return grow(depth)
}

func (b *moduleBuilder) uses(op ir.ExprOp) bool {
	for _, t := range b.types {
		for i := range t.Relations {
			if hasOp(&t.Relations[i].Expr, op) {
				return true
			}
		}
	}
	return false
}

// arrowUsed reports whether an arrow targets folder#name (home arrows only
// target org).
func (b *moduleBuilder) arrowUsed(name string) bool {
	found := false
	for _, t := range b.types {
		for i := range t.Relations {
			walkExpr(&t.Relations[i].Expr, func(e *ir.Expr) {
				found = found || e.Op == ir.OpArrow && e.Tupleset != "home" && e.Relation == name
			})
		}
	}
	return found
}

// specials adds the wildcard and condition entries of the row.
func (b *moduleBuilder) specials() {
	wild, cond := b.row[coverage.FWildcard], b.row[coverage.FCondition]
	c := b.conditioned()
	allow := func(k ir.RelKey, a ir.SubjRef) {
		d := b.rel(k.Type, k.Relation)
		d.Allowed = append(d.Allowed, a)
	}
	if cond == coverage.CondDirect || cond == coverage.CondMulti {
		allow(c[0], ir.SubjRef{Type: tUser, Condition: condFlag})
	}
	if cond == coverage.CondMulti && wild != coverage.WildConditioned && wild != coverage.WildMixed {
		allow(c[1], ir.SubjRef{Type: tUser, Condition: condFlag})
	}
	if cond == coverage.CondArrowed {
		d := b.rel(tDoc, "parent")
		keepPlain := chance(b.r, 0.6)
		entry := ir.SubjRef{Type: tFold, Condition: condFlag}
		if keepPlain {
			d.Allowed = append(d.Allowed, entry)
		} else {
			d.Allowed[slices.Index(d.Allowed, ir.SubjRef{Type: tFold})] = entry
		}
	}
	// Conditioned wildcards sit on one relation, chosen so that the condition
	// class stays the planned one (see ShapeVector).
	host := c[0]
	switch {
	case cond == coverage.CondMulti:
		host = c[1]
	case cond == coverage.CondArrowed:
		host = ir.RelKey{Type: tFold, Relation: "blocked"}
	case wild == coverage.WildPlain:
		host = ir.RelKey{Type: tDoc, Relation: pick(b.r, docDirect[:3])}
		if b.arrow && chance(b.r, 0.4) {
			host = ir.RelKey{Type: tFold, Relation: pick(b.r, []string{"approved", "blocked"})}
		}
	}
	if wild == coverage.WildPlain || wild == coverage.WildMixed {
		allow(host, wildcardRef(tUser, ""))
	}
	if wild == coverage.WildConditioned || wild == coverage.WildMixed {
		allow(host, wildcardRef(tUser, condFlag))
	}
}

// extend makes the module extended: it lets document#parent hold groups
// (arrow_target_partial) or group usersets (arrow_tupleset_userset).
func (b *moduleBuilder) extend() {
	feats := b.p.Constraints.Extended
	if len(feats) == 0 {
		return
	}
	entry := ir.SubjRef{Type: tGroup}
	if pick(b.r, feats) == ir.FeatArrowTuplesetUserset {
		entry.Relation = "member"
		if chance(b.r, 0.5) { // give group the targets, so the userset edge can contribute
			for _, n := range b.names {
				b.define(tGroup, n, []ir.SubjRef{{Type: tUser}}, eThis())
			}
		}
	}
	d := b.rel(tDoc, "parent")
	d.Allowed = append(d.Allowed, entry)
}
