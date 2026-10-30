package generate

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Constraints are the model and data restrictions an engine imposes, derived
// from its profile. The zero value imposes nothing beyond IR well-formedness.
type Constraints struct {
	Engine string `json:"engine"`

	NoNil              bool `json:"no_nil"`               // no nil expression
	ThisOnceFirst      bool `json:"this_once_first"`      // P-4: at most one `this` per relation, leftmost
	TuplesetDirect     bool `json:"tupleset_direct"`      // an arrow tupleset's expr is exactly `this`
	ArrowTargetExists  bool `json:"arrow_target_exists"`  // r' exists on at least one tupleset type
	RequireEntrypoints bool `json:"require_entrypoints"`  // P-5: OpenFGA hasEntrypoints
	NoComputedCycle    bool `json:"no_computed_cycle"`    // P-5: OpenFGA HasCycle (computed edges only)
	NoAliasCycle       bool `json:"no_alias_cycle"`       // P-6: SpiceDB permission alias cycle
	NoWildcardUserset  bool `json:"no_wildcard_userset"`  // P-1: T#r may not reach a wildcard
	UniqueAllowed      bool `json:"unique_allowed"`       // no duplicate type restriction
	MinIdentLen        int  `json:"min_ident_len"`        // type, relation and condition names
	PlainObjectIDs     bool `json:"plain_object_ids"`     // object ids without '.' and '@'
	NoConditions       bool `json:"no_conditions"`        // conditions unsupported
	NoContextualTuples bool `json:"no_contextual_tuples"` // contextual tuples unsupported
	NoCyclicData       bool `json:"no_cyclic_data"`       // P-3: cyclic relationship data unsupported

	// Extended features the engine runs. After Merge: features run by at
	// least one engine (extended units are routed, not rejected; README §IR rule 2).
	Extended []ir.ExtendedFeature `json:"extended"`

	// ResolveDepths are the engines' resolution-depth limits, ascending.
	ResolveDepths []int `json:"resolve_depths"`
	MaxBatchItems int   `json:"max_batch_items"` // 0 = no limit
	// ConsistencyModes the engine offers. After Merge: the union, because an
	// unsupported mode is a per-query relaxation, not a unit rejection.
	ConsistencyModes []string `json:"consistency_modes"`
}

// stage0Features fills in the profile edits P-1, P-4, P-5 and P-6 of
// docs/research/reachability-and-false-positives.md for profiles that do not carry the feature key
// yet. A key in the profile always wins. The keys are:
//
//	wildcard_via_userset   P-1  `T#r` whose r reaches a wildcard
//	this_repeated          P-4  `this` more than once or not first
//	no_entrypoint          P-5  relation without entry point
//	computed_cycle         P-5  cycle through computed edges
//	permission_cycle       P-6  permission alias cycle
//	duplicate_allowed           the same type restriction twice
var stage0Features = map[string]map[string]string{
	"openfga": {"this_repeated": "unsupported", "no_entrypoint": "unsupported", "computed_cycle": "unsupported"},
	"spicedb": {"wildcard_via_userset": "unsupported", "permission_cycle": "unsupported", "duplicate_allowed": "unsupported"},
}

// FromProfile derives the constraints of one engine.
func FromProfile(p ir.Profile) Constraints {
	level := func(key string) string {
		if s, ok := p.Features[key]; ok {
			return s.Level
		}
		return stage0Features[p.Engine][key]
	}
	no := func(key string) bool { return level(key) == "unsupported" }
	c := Constraints{
		Engine:             p.Engine,
		NoNil:              no("nil"),
		ThisOnceFirst:      no("this_repeated"),
		TuplesetDirect:     true, // both P0 profiles: features.arrow, features.this
		ArrowTargetExists:  p.Engine == "openfga",
		RequireEntrypoints: no("no_entrypoint"),
		NoComputedCycle:    no("computed_cycle"),
		NoAliasCycle:       no("permission_cycle"),
		NoWildcardUserset:  no("wildcard_via_userset"),
		UniqueAllowed:      no("duplicate_allowed"),
		NoConditions:       no("conditions"),
		NoContextualTuples: no("contextual_tuples"),
		NoCyclicData:       no("cycles"),
	}
	if _, ok := p.Features["identifier_min_length_3"]; ok {
		c.MinIdentLen, c.PlainObjectIDs = 3, true
	}
	if _, ok := p.Features["identifier_min_length"]; ok { // README §v3 change 10 spelling
		c.MinIdentLen, c.PlainObjectIDs = 3, true
	}
	for _, f := range []ir.ExtendedFeature{ir.FeatArrowTargetPartial, ir.FeatArrowTuplesetUserset} {
		if level(string(f)) == "supported" {
			c.Extended = append(c.Extended, f)
		}
	}
	if d, ok := intLimit(p, "max_resolution_depth"); ok {
		c.ResolveDepths = []int{d}
	}
	c.MaxBatchItems, _ = intLimit(p, "max_batch_items")
	for _, m := range p.ConsistencyModes {
		c.ConsistencyModes = append(c.ConsistencyModes, m.Mode)
	}
	slices.Sort(c.ConsistencyModes)
	return c
}

func intLimit(p ir.Profile, key string) (int, bool) {
	f, ok := p.Limits[key].(float64) // limits decode as JSON numbers
	return int(f), ok
}

// Merge combines per-engine constraints: a unit that satisfies the result
// satisfies every input.
func Merge(cs ...Constraints) Constraints {
	var out Constraints
	names := make([]string, 0, len(cs))
	for _, c := range cs {
		names = append(names, c.Engine)
		out.NoNil = out.NoNil || c.NoNil
		out.ThisOnceFirst = out.ThisOnceFirst || c.ThisOnceFirst
		out.TuplesetDirect = out.TuplesetDirect || c.TuplesetDirect
		out.ArrowTargetExists = out.ArrowTargetExists || c.ArrowTargetExists
		out.RequireEntrypoints = out.RequireEntrypoints || c.RequireEntrypoints
		out.NoComputedCycle = out.NoComputedCycle || c.NoComputedCycle
		out.NoAliasCycle = out.NoAliasCycle || c.NoAliasCycle
		out.NoWildcardUserset = out.NoWildcardUserset || c.NoWildcardUserset
		out.UniqueAllowed = out.UniqueAllowed || c.UniqueAllowed
		out.MinIdentLen = max(out.MinIdentLen, c.MinIdentLen)
		out.PlainObjectIDs = out.PlainObjectIDs || c.PlainObjectIDs
		out.NoConditions = out.NoConditions || c.NoConditions
		out.NoContextualTuples = out.NoContextualTuples || c.NoContextualTuples
		// NoCyclicData is not merged into a hard rule: the CyclicData knob
		// decides, and cyclic units are routed away from such engines (P-3).
		out.Extended = append(out.Extended, c.Extended...)
		out.ResolveDepths = append(out.ResolveDepths, c.ResolveDepths...)
		if c.MaxBatchItems > 0 && (out.MaxBatchItems == 0 || c.MaxBatchItems < out.MaxBatchItems) {
			out.MaxBatchItems = c.MaxBatchItems
		}
		out.ConsistencyModes = append(out.ConsistencyModes, c.ConsistencyModes...)
	}
	out.Engine = strings.Join(names, "+")
	slices.Sort(out.Extended)
	out.Extended = slices.Compact(out.Extended)
	slices.Sort(out.ResolveDepths)
	out.ResolveDepths = slices.Compact(out.ResolveDepths)
	slices.Sort(out.ConsistencyModes)
	out.ConsistencyModes = slices.Compact(out.ConsistencyModes)
	return out
}

// Rejection is one broken engine constraint.
type Rejection struct {
	Rule string // stable id, used to tally rejections
	Path string
	Msg  string
}

func (r Rejection) String() string { return r.Rule + " at " + r.Path + ": " + r.Msg }

// Routed lists the extended features and data features of u that the engine
// does not run. Such a unit is routed to another engine (README §IR rule 2,
// P-3), so it does not count as a rejection.
func (c Constraints) Routed(u ir.Unit) []string {
	var out []string
	_, feats := ir.Typecheck(u.Module, ir.Extended)
	for _, f := range feats {
		if !slices.Contains(c.Extended, f) {
			out = append(out, string(f))
		}
	}
	if c.NoCyclicData && HasDataCycle(u.Module, everWritten(u)) {
		out = append(out, "cyclic_data")
	}
	return out
}

// CheckUnit is Check on the unit's module plus the data and query limits.
func (c Constraints) CheckUnit(u ir.Unit) []Rejection {
	out := c.Check(u.Module)
	add := func(rule, path, msg string) { out = append(out, Rejection{rule, path, msg}) }
	if c.PlainObjectIDs {
		for _, t := range everWritten(u) {
			if strings.ContainsAny(t.Object.ID+t.Subject.ID, ".@") {
				add("object_id", ir.TupleString(t), "object id contains '.' or '@'")
			}
		}
	}
	for _, q := range allQueries(u) {
		if c.MaxBatchItems > 0 && len(q.Items) > c.MaxBatchItems {
			add("batch_items", "queries", fmt.Sprintf("%d items, limit %d", len(q.Items), c.MaxBatchItems))
		}
		if c.NoContextualTuples && len(q.ContextualTuples) > 0 {
			add("contextual_tuples", "queries", "unsupported")
		}
	}
	return out
}

// UnsupportedModes counts the queries of u whose consistency mode the engine
// does not offer. Adapters answer those with an error decision.
func (c Constraints) UnsupportedModes(u ir.Unit) (unsupported, total int) {
	for _, q := range allQueries(u) {
		total++
		if q.Consistency != nil && !slices.Contains(c.ConsistencyModes, q.Consistency.Mode) {
			unsupported++
		}
	}
	return unsupported, total
}

func allQueries(u ir.Unit) []ir.Query {
	out := slices.Clone(u.Queries)
	for _, op := range u.Opseq {
		if op.Query != nil {
			out = append(out, *op.Query)
		}
	}
	return out
}

var spicedbIdent = regexp.MustCompile(`^[a-z][a-z0-9_]{1,62}[a-z0-9]$`)

// Check reports every constraint that module m breaks, in a fixed order.
// Extended features are not checked here (see Routed).
func (c Constraints) Check(m ir.Module) []Rejection {
	var out []Rejection
	add := func(rule, path, format string, a ...any) {
		out = append(out, Rejection{rule, path, fmt.Sprintf(format, a...)})
	}
	ix := ir.NewIndex(&m)
	ident := func(path, name string) {
		if c.MinIdentLen > 0 && !spicedbIdent.MatchString(name) {
			add("ident", path, "name %q", name)
		}
	}
	if c.NoConditions && len(m.Conditions) > 0 {
		add("conditions", "conditions", "unsupported")
	}
	for _, cd := range m.Conditions {
		ident("conditions", cd.Name)
	}
	for _, t := range m.Types {
		ident("types", t.Name)
		for ri := range t.Relations {
			r := &t.Relations[ri]
			k := ir.RelKey{Type: t.Name, Relation: r.Name}
			path := k.String()
			ident(path, r.Name)
			thisCount := 0
			walkExpr(&r.Expr, func(e *ir.Expr) {
				switch e.Op {
				case ir.OpNil:
					if c.NoNil {
						add("nil", path, "nil expression")
					}
				case ir.OpThis:
					thisCount++
				case ir.OpArrow:
					ts := ix.Rels[ir.RelKey{Type: t.Name, Relation: e.Tupleset}]
					if ts == nil {
						return // a Typecheck violation, not an engine matter
					}
					if c.TuplesetDirect && ts.Expr.Op != ir.OpThis {
						add("tupleset_direct", path, "tupleset %s is not a direct relation", e.Tupleset)
					}
					if c.ArrowTargetExists && !slices.ContainsFunc(ts.Allowed, func(a ir.SubjRef) bool {
						return ix.Rels[ir.RelKey{Type: a.Type, Relation: e.Relation}] != nil
					}) {
						add("arrow_target", path, "no tupleset type has %s", e.Relation)
					}
				}
			})
			if c.ThisOnceFirst && (thisCount > 1 || thisCount == 1 && leftmost(&r.Expr).Op != ir.OpThis) {
				add("this_once_first", path, "direct restriction is repeated or not the first operand")
			}
			if c.UniqueAllowed {
				seen := map[string]bool{}
				for _, a := range r.Allowed {
					key := subjRefString(a)
					if seen[key] {
						add("duplicate_allowed", path, "%s", key)
					}
					seen[key] = true
				}
			}
			if c.RequireEntrypoints {
				if selfComputed(&r.Expr, r.Name) {
					add("invalid_rewrite", path, "computed userset of the relation itself")
				} else if ok, _ := hasEntrypoints(ix, k, &r.Expr, visited{}); !ok {
					add("no_entrypoint", path, "relation has no entry point")
				}
			}
			if c.NoComputedCycle && computedCycle(ix, k) {
				add("computed_cycle", path, "cycle through computed relations")
			}
			if c.NoWildcardUserset {
				for _, a := range r.Allowed {
					if a.Relation != "" && a.Type != t.Name && reachesWildcard(ix, ir.RelKey{Type: a.Type, Relation: a.Relation}, map[ir.RelKey]bool{}) {
						add("wildcard_via_userset", path, "%s reaches a wildcard", subjRefString(a))
					}
				}
			}
		}
		if c.NoAliasCycle && aliasCycle(ix, &t) {
			add("permission_cycle", t.Name, "permission alias cycle")
		}
	}
	return out
}

func walkExpr(e *ir.Expr, f func(*ir.Expr)) {
	f(e)
	for i := range e.Args {
		walkExpr(&e.Args[i], f)
	}
	if e.Base != nil {
		walkExpr(e.Base, f)
	}
	if e.Subtract != nil {
		walkExpr(e.Subtract, f)
	}
}

func leftmost(e *ir.Expr) *ir.Expr {
	for {
		switch {
		case len(e.Args) > 0:
			e = &e.Args[0]
		case e.Base != nil:
			e = e.Base
		default:
			return e
		}
	}
}

func isWild(a ir.SubjRef) bool { return a.Wildcard != nil && *a.Wildcard }

func subjRefString(a ir.SubjRef) string {
	s := a.Type
	if a.Relation != "" {
		s += "#" + a.Relation
	}
	if isWild(a) {
		s += ":*"
	}
	if a.Condition != "" {
		s += " with " + a.Condition
	}
	return s
}

func selfComputed(e *ir.Expr, rel string) bool {
	found := false
	walkExpr(e, func(x *ir.Expr) { found = found || x.Op == ir.OpComputed && x.Relation == rel })
	return found
}

// visited mirrors OpenFGA's visitedRelations map (type -> relation -> found).
type visited map[string]map[string]bool

// hasEntrypoints re-implements the decision procedure of OpenFGA's
// typesystem.hasEntrypoints (v1.23.0, pkg/typesystem/typesystem.go:981). It
// keeps the shallow clone of the visited map, which lets sibling branches see
// each other's marks: the engine rejects some relations for that reason alone,
// and a constraint must predict what the engine does.
func hasEntrypoints(ix *ir.Index, k ir.RelKey, e *ir.Expr, seen visited) (ok, loop bool) {
	v := maps.Clone(seen)
	if v[k.Type] == nil {
		v[k.Type] = map[string]bool{}
	}
	v[k.Type][k.Relation] = false
	switch e.Op {
	case ir.OpThis:
		for _, a := range ix.Rels[k].Allowed {
			if a.Relation == "" {
				v[k.Type][k.Relation] = true
				return true, false
			}
			if _, done := v[a.Type][a.Relation]; done {
				continue
			}
			to := ir.RelKey{Type: a.Type, Relation: a.Relation}
			if d := ix.Rels[to]; d != nil {
				if ok, _ := hasEntrypoints(ix, to, &d.Expr, v); ok {
					return true, false
				}
			}
		}
		return false, false
	case ir.OpComputed:
		if found, done := v[k.Type][e.Relation]; done {
			return found, true
		}
		to := ir.RelKey{Type: k.Type, Relation: e.Relation}
		d := ix.Rels[to]
		if d == nil {
			return false, false
		}
		return hasEntrypoints(ix, to, &d.Expr, v)
	case ir.OpArrow:
		ts := ix.Rels[ir.RelKey{Type: k.Type, Relation: e.Tupleset}]
		if ts == nil {
			return false, false
		}
		for _, a := range ts.Allowed {
			to := ir.RelKey{Type: a.Type, Relation: e.Relation}
			d := ix.Rels[to]
			if d == nil {
				continue
			}
			if found, done := v[to.Type][to.Relation]; done {
				if found {
					return true, false
				}
				continue
			}
			if ok, _ := hasEntrypoints(ix, to, &d.Expr, v); ok {
				return true, false
			}
		}
		return false, false
	case ir.OpUnion:
		for i := range e.Args {
			ok, l := hasEntrypoints(ix, k, &e.Args[i], seen)
			if ok {
				return true, false
			}
			loop = loop || l
		}
		return false, loop
	case ir.OpIntersect:
		for i := range e.Args {
			if ok, l := hasEntrypoints(ix, k, &e.Args[i], seen); !ok {
				return false, l
			}
		}
		return true, false
	case ir.OpExclude:
		if ok, l := hasEntrypoints(ix, k, e.Base, seen); !ok {
			return false, l
		}
		if ok, l := hasEntrypoints(ix, k, e.Subtract, seen); !ok {
			return false, l
		}
		return true, false
	}
	return false, false // nil: not expressible
}

// computedCycle mirrors OpenFGA's typesystem.HasCycle: a path of computed
// edges from k that returns to a relation already on the path.
func computedCycle(ix *ir.Index, k ir.RelKey) bool {
	var visit func(rel string, onPath map[string]bool) bool
	visit = func(rel string, onPath map[string]bool) bool {
		d := ix.Rels[ir.RelKey{Type: k.Type, Relation: rel}]
		if d == nil {
			return false
		}
		onPath[rel] = true
		defer delete(onPath, rel)
		cyc := false
		walkExpr(&d.Expr, func(e *ir.Expr) {
			if cyc || e.Op != ir.OpComputed {
				return
			}
			cyc = onPath[e.Relation] || visit(e.Relation, onPath)
		})
		return cyc
	}
	return visit(k.Relation, map[string]bool{})
}

// aliasCycle mirrors SpiceDB's computePermissionAliases
// (v1.57.1, internal/namespace/aliasing.go): permissions that are nothing but
// a reference to another permission of the same type must not form a cycle.
func aliasCycle(ix *ir.Index, t *ir.TypeDef) bool {
	for i := range t.Relations {
		slow := t.Relations[i].Name
		for range t.Relations {
			d := ix.Rels[ir.RelKey{Type: t.Name, Relation: slow}]
			if d == nil || d.Expr.Op != ir.OpComputed {
				slow = ""
				break
			}
			slow = d.Expr.Relation
		}
		if slow != "" {
			return true // still following aliases after len(Relations) steps
		}
	}
	return false
}

// reachesWildcard mirrors SpiceDB's referencesWildcardType (v1.57.1,
// pkg/schema/typesystem_validation.go): only direct relations are followed,
// because a permission has no type restrictions of its own. Mixed relations
// are emitted as relation + permission, so a userset on them names the permission.
func reachesWildcard(ix *ir.Index, k ir.RelKey, seen map[ir.RelKey]bool) bool {
	d := ix.Rels[k]
	if d == nil || seen[k] || d.Expr.Op != ir.OpThis {
		return false
	}
	seen[k] = true
	for _, a := range d.Allowed {
		if isWild(a) || a.Relation != "" && reachesWildcard(ix, ir.RelKey{Type: a.Type, Relation: a.Relation}, seen) {
			return true
		}
	}
	return false
}
