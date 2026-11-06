package base

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Pairing says whether two configs may be compared on a query.
type Pairing struct {
	OK           bool
	ModuloErrors bool
	Axes         []string // differing axis ids, sorted
	Pair         string   // "<axis>=<a>|<b>", comma-joined if several axes differ
	Why          string   // measurement kind when !OK
}

func axisValue(cfg map[string]any, a ir.ProfileAxis) string {
	v, ok := cfg[a.ID]
	if !ok {
		v = a.Default
	}
	return string(CanonJSON(v))
}

// axisDiff is the part of a Pairing that does not depend on the query.
type axisDiff struct {
	axes       []ir.ProfileAxis
	ids        []string
	pair       string
	undeclared bool
}

func (v *View) diff(ca, cb string) axisDiff {
	key := [2]string{ca, cb}
	if d, ok := v.pairs[key]; ok {
		return d
	}
	var d axisDiff
	a, b := v.Config(ca), v.Config(cb)
	declared := map[string]bool{}
	var parts []string
	for _, ax := range v.In.Ctx.Profile.Axes {
		declared[ax.ID] = true
		x, y := axisValue(a, ax), axisValue(b, ax)
		if x == y {
			continue
		}
		d.axes = append(d.axes, ax)
		d.ids = append(d.ids, ax.ID)
		parts = append(parts, fmt.Sprintf("%s=%s|%s", ax.ID, min(x, y), max(x, y)))
	}
	for _, c := range []map[string]any{a, b} {
		for k := range c {
			if !declared[k] && string(CanonJSON(a[k])) != string(CanonJSON(b[k])) {
				d.undeclared = true
			}
		}
	}
	sort.Strings(parts)
	d.pair = strings.Join(parts, ",")
	v.pairs[key] = d
	return d
}

// Pair decides whether configs ca and cb are declared equivalent for query s.Q
// at its state. Every axis they differ in must be equivalence-preserving
// there: conditional axes only under their condition, not_preserving never.
func (v *View) Pair(ca, cb string, s *Seq) Pairing {
	d := v.diff(ca, cb)
	out := Pairing{OK: true, Axes: d.ids, Pair: d.pair}
	for _, ax := range d.axes {
		switch ax.Preserving {
		case "preserving":
		case "preserving_modulo_errors":
			out.ModuloErrors = true
		case "conditional":
			ok, modulo, known := conditionHolds(v.In.Ctx.Profile, ax, v.pairing(ca, cb, s))
			switch {
			case !known:
				out.OK, out.Why = false, "skipped_condition_unknown"
			case !ok:
				out.OK, out.Why = false, "skipped_condition_not_met"
			}
			out.ModuloErrors = out.ModuloErrors || modulo
		default:
			out.OK, out.Why = false, "skipped_not_preserving"
		}
	}
	if d.undeclared {
		out.OK, out.Why = false, "skipped_undeclared_axis"
	}
	return out
}

// CondInput is what an axis condition is evaluated on: one query at its state
// under the two configs to be paired.
type CondInput struct {
	P      ir.Profile
	A, B   map[string]any
	Q      ir.Query
	Module ir.Module // at the state the answer must reflect
	Before *State    // everything applied before the query
	FA, FB Freshness
}

func (v *View) pairing(ca, cb string, s *Seq) CondInput {
	return CondInput{P: v.In.Ctx.Profile, A: v.Config(ca), B: v.Config(cb), Q: s.Q, Module: s.St.Module, Before: s.U.State(s.Cursor),
		FA: v.freshness(s.U, ca, s.Q, s.Cursor), FB: v.freshness(s.U, cb, s.Q, s.Cursor)}
}

// AxisCondition decides a conditional axis. moduloErrors: compare only where
// both sides answer.
type AxisCondition func(CondInput) (ok, moduloErrors bool)

type conditionKey struct{ engine, axis, textSHA string }

// conditions is the one registry of conditional axes (D19), used by O2 and,
// through AxisPlannable, by the planner. The profile states a condition in
// prose; the entry here is its machine-checkable form. The key contains the
// hash of that prose, so editing it disables the axis until someone has
// re-read the condition and updated the entry: it fails closed, and
// TestEveryConditionalAxisIsAccountedFor makes the failure loud.
var conditions = map[conditionKey]AxisCondition{}

// notPlanned are conditional axes left at their default on purpose.
var notPlanned = map[[2]string]string{
	{"openfga", "datastore.engine"}: "only the memory datastore is run; other backends were not studied (the settings study)",
	{"spicedb", "datastore.engine"}: "only the memory datastore is run; other backends were not studied (the settings study)",
}

// RegisterCondition adds a condition for the exact text of a profile.
func RegisterCondition(engine, axis, textSHA string, f AxisCondition) {
	conditions[conditionKey{engine, axis, textSHA}] = f
}

func init() {
	const ofgaCaches = "4576a6dc5ef2882386e0016f98b352065a7c5fced6106f64746768f8191fffc5"
	for _, ax := range []string{"check_query_cache.enabled", "check_query_cache.ttl", "check_cache.limit", "check_iterator_cache.enabled", "list_objects_iterator_cache.enabled",
		"shared_iterator.enabled", "cache_controller.enabled"} {
		RegisterCondition("openfga", ax, ofgaCaches, staticOrLinearizable)
	}
	RegisterCondition("openfga", "request.consistency", "798dbf40c9fe4c2ed730cbd6a07ded6c7f43e2f7d07d89522a1018047250c828", staticOrLinearizable)
	RegisterCondition("openfga", "experimentals.weighted_graph_check", "386662ff8516ce491d4a83094e96b64d0a3bea01e6a1fbe04b4eb04a2191056d", weightedGraph)
	// The limit lattice handles partial results.
	RegisterCondition("openfga", "list_objects.max_results_and_deadline", "1d7f21a84e4265a20b171ef23941cca1e88fbed3cf1019b43c58034a1894d273",
		func(CondInput) (bool, bool) { return true, false })
	RegisterCondition("spicedb", "request.consistency", "04b6ae72620a181eed8345846af90fad5e6abc9bf64023665f1ea30cd466553e", sameExactState)
	RegisterCondition("spicedb", quantizationAxis, "c83d75dedda9681a88feb5248f892635a02e850902c9b46131eea9b2a9bf144c", linearizable)
	RegisterCondition("spicedb", "watchable_schema_cache.enabled", "f31c1b3523d31abd10d199d3fbdf457786354b27247318690c0e56653a97e08b",
		func(c CondInput) (bool, bool) { return !c.Before.ModelOps, false })
}

// linearizable: both sides read the head revision.
func linearizable(c CondInput) (bool, bool) {
	return Promise(c.P, c.A, c.Q) == "linearizable_reads" && Promise(c.P, c.B, c.Q) == "linearizable_reads", false
}

// staticOrLinearizable (OpenFGA caches): no write between a cache fill and
// the read. The initial load precedes every fill, caches being cold.
func staticOrLinearizable(c CondInput) (bool, bool) {
	if c.Before.Mutations == 0 {
		return true, false
	}
	return linearizable(c)
}

// sameExactState (SpiceDB consistency): both sides must reflect one known
// state: fully consistent, the same snapshot, or no window that a write,
// the initial load included, can fall into.
func sameExactState(c CondInput) (bool, bool) {
	return c.FA.Exact && c.FB.Exact && c.FA.Cursor == c.FB.Cursor, false
}

// weightedGraph (P-2): plain-object users, no exclusion that can meet a
// wildcard, and only when both sides answer.
func weightedGraph(c CondInput) (bool, bool) {
	if c.Q.Kind != "check" || c.Q.Subject == nil || c.Q.Subject.Relation != "" || c.Q.Subject.Wildcard {
		return false, true
	}
	return !hasOp(c.Module, ir.OpExclude) || !hasWildcard(c.Module), true
}

// ConditionSHA is the registry's hash of a condition text.
func ConditionSHA(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func conditionHolds(p ir.Profile, ax ir.ProfileAxis, c CondInput) (ok, moduloErrors, known bool) {
	f, known := conditions[conditionKey{p.Engine, ax.ID, ConditionSHA(ax.Condition)}]
	if !known {
		return false, false, false
	}
	ok, moduloErrors = f(c)
	return ok, moduloErrors, true
}

// Registered reports whether a conditional axis has a condition for its
// current text, and NotPlanned why it is left alone on purpose.
func Registered(engine string, ax ir.ProfileAxis) bool {
	return conditions[conditionKey{engine, ax.ID, ConditionSHA(ax.Condition)}] != nil
}

// NotPlanned returns the reason a conditional axis is never varied, "" if none.
func NotPlanned(engine, axis string) string { return notPlanned[[2]string{engine, axis}] }

// AxisPlannable reports whether varying axisID can yield an O2 comparison on
// u: some query meets the axis condition under some pair of its values and
// some setting of the axes that decide freshness. known is false for an axis
// the profile does not declare, or whose condition is not registered. O2
// decides per query and stays the authority.
func AxisPlannable(p ir.Profile, axisID string, u ir.Unit) (ok, known bool) {
	var ax *ir.ProfileAxis
	for i := range p.Axes {
		if p.Axes[i].ID == axisID {
			ax = &p.Axes[i]
		}
	}
	switch {
	case ax == nil:
		return false, false
	case ax.Preserving == "not_preserving":
		return false, true
	case ax.Preserving != "conditional":
		return true, true
	case NotPlanned(p.Engine, axisID) != "":
		return false, true
	case !Registered(p.Engine, *ax):
		return false, false
	}
	for _, bg := range freshnessSettings(p, axisID) {
		for i, x := range ax.Values {
			for _, y := range ax.Values[i+1:] {
				a, b := map[string]any{axisID: x}, map[string]any{axisID: y}
				for k, v := range bg {
					a[k], b[k] = v, v
				}
				if plannableUnder(p, *ax, u, a, b) {
					return true, true
				}
			}
		}
	}
	return false, true
}

// freshnessSettings enumerates the values of the freshness axes other than skip.
func freshnessSettings(p ir.Profile, skip string) []map[string]any {
	out := []map[string]any{{}}
	for _, a := range p.Axes {
		if a.ID == skip || (a.ID != "request.consistency" && a.ID != quantizationAxis) {
			continue
		}
		var next []map[string]any
		for _, bg := range out {
			for _, v := range a.Values {
				m := map[string]any{a.ID: v}
				for k, x := range bg {
					m[k] = x
				}
				next = append(next, m)
			}
		}
		out = next
	}
	return out
}

func plannableUnder(p ir.Profile, ax ir.ProfileAxis, u ir.Unit, a, b map[string]any) bool {
	try := func(q ir.Query, n int) bool {
		c := CondInput{P: p, A: a, B: b, Q: q, Before: StateAt(u, n),
			FA: FreshnessOf(p, a, u, q, n), FB: FreshnessOf(p, b, u, q, n)}
		c.Module = StateAt(u, c.FA.Cursor).Module
		ok, _, _ := conditionHolds(p, ax, c)
		return ok && c.FA.Exact && c.FB.Exact
	}
	each := func(q ir.Query, n int) bool {
		if q.Kind != "batch_check" {
			return try(q, n)
		}
		for i := range q.Items {
			if it, _ := BatchItem(q, i); try(it, n) {
				return true
			}
		}
		return false
	}
	for i, op := range u.Opseq {
		if op.Query != nil && each(*op.Query, i) {
			return true
		}
	}
	for _, q := range u.Queries {
		if each(q, len(u.Opseq)) {
			return true
		}
	}
	return false
}

func hasOp(m ir.Module, op ir.ExprOp) bool {
	found := false
	for _, t := range m.Types {
		for i := range t.Relations {
			WalkExpr(&t.Relations[i].Expr, func(e *ir.Expr) { found = found || e.Op == op })
		}
	}
	return found
}

func hasWildcard(m ir.Module) bool {
	for _, t := range m.Types {
		for _, r := range t.Relations {
			for _, a := range r.Allowed {
				if a.Wildcard != nil {
					return true
				}
			}
		}
	}
	return false
}

// WalkExpr visits e and its sub-expressions.
func WalkExpr(e *ir.Expr, f func(*ir.Expr)) {
	if e == nil {
		return
	}
	f(e)
	for i := range e.Args {
		WalkExpr(&e.Args[i], f)
	}
	WalkExpr(e.Base, f)
	WalkExpr(e.Subtract, f)
}
