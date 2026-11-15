package testkit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles/internal/base"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Fault is an injected engine fault; the zero value is the perfect engine.
type Fault struct {
	Name   string
	Mutant Mutant // wrong semantics in every API

	CacheKeyCollides bool // checks: cache key joins context values unescaped (CVE-2026-33729)
	CacheNegatedHit  bool // a cached answer comes back negated
	StaleAfterWrite  bool // cached answers survive writes whatever freshness is demanded
	SnapshotIgnored  bool // at_exact_snapshot reads the latest state
	PlanBExclusion   bool // plan=b ignores the subtract side (one plan only)
	ListDropsUserset bool // list_objects skips usersets of a relation that is also an arrow tupleset (GHSA-9m7r)
	ListDropsArrow   bool // list_objects evaluates unions without their arrow operands
	BatchNoContext   bool // batch items lose their context
	BatchDedup       bool // batch items of one fact share the first item's answer
	StreamDropsLast  bool
	PageDropsLast    bool
	ExpandDropsTuple bool
	NoExclusions     bool   // list_subjects reports T:* without its exclusions
	EmptyIfNamed     string // a model with a type or relation of this prefix denies everything
	EmptyIfDuplicate bool   // a model with a repeated union operand denies everything
	NarrowInvents    bool   // a limited list returns items from outside the truth
	Panics           bool
	Hangs            bool
	LimitFlips       bool // a resource error on odd repeats only
	DepthFailsOpen   bool // past resolve_limit a subtract error reads as empty; checks only
}

// Style selects how the engine presents correct answers: the documented
// deviations its profile declares as relaxations.
type Style struct {
	CondIsError, Reflexive, HideWildcard, HideExclusions, CycleErrors bool
	// StaleWindow: every other minimize_latency read inside a quantization
	// window sees the schema but not the initial tuples.
	StaleWindow bool
}

// Engine is a deterministic engine double.
type Engine struct {
	Fault Fault
	Style Style
}

// session is one engine process: one unit plus its co-located derivations
// under one config.
type session struct {
	e     *Engine
	cfg   contract.Config
	cache map[string]ir.Decision
	evals map[evalKey]evaluator
	facts map[factQuery]semantics.Verdict
	calls int
}

func (e *Engine) start(cfg contract.Config) *session {
	return &session{e: e, cfg: cfg, cache: map[string]ir.Decision{}, evals: map[evalKey]evaluator{}, facts: map[factQuery]semantics.Verdict{}}
}

// evalKey identifies an evaluator: states are pointers the executor shares.
type evalKey struct {
	st   *base.State
	ctx  string // request context and contextual tuples
	mut  Mutant
	list bool
}

type factQuery struct {
	k    evalKey
	subj ir.Subject
	rel  string
	obj  ir.ObjectRef
}

func (s *session) flag(axis string) any { return s.cfg[axis] }

func decision(api string) ir.Decision {
	sum := sha256.Sum256([]byte(api))
	return ir.Decision{API: api, RawSHA256: hex.EncodeToString(sum[:])}
}

func errDecision(api, class, code string) ir.Decision {
	d := decision(api)
	d.Error = &ir.DecisionError{Class: class, EngineCode: code}
	return d
}

func point(api string, v semantics.Verdict) ir.Decision {
	d := decision(api)
	t := v.String()
	d.Verdict = &t
	return d
}

// evalFor builds the evaluator of a ground state.
func (s *session) evalFor(key evalKey, m ir.Module, g []ir.Tuple) (evaluator, error) {
	mut := key.mut
	if ev, ok := s.evals[key]; ok {
		return ev, nil
	}
	var ev evaluator
	if _, err := ir.Stratify(m); err != nil || mut != NoMutant {
		limit := 25
		if n, ok := s.flag("resolve_limit").(int); ok {
			limit = n
		}
		ev = newMiniEval(m, g, mut, limit)
	} else {
		r, err := newRefEval(m, g)
		if err != nil {
			return nil, err
		}
		ev = r
	}
	s.evals[key] = ev
	return ev, nil
}

type request struct {
	st     *base.State
	q      ir.Query
	repeat int
	list   bool // evaluate as the enumeration path does
}

// verdict is the uncached point answer.
func (s *session) verdict(rq request, subj ir.Subject, rel string, o ir.ObjectRef) (semantics.Verdict, error) {
	f := s.e.Fault
	mut := f.Mutant
	if f.PlanBExclusion && s.flag("plan") == "b" {
		mut = ExcludeIgnoresSubtract
	}
	if f.DepthFailsOpen && !rq.list {
		mut = DepthFailsOpen
	}
	if (f.EmptyIfNamed != "" && named(rq.st.Module, f.EmptyIfNamed)) || (f.EmptyIfDuplicate && duplicated(rq.st.Module)) {
		return semantics.Deny, nil
	}
	if s.e.Style.Reflexive && subj.Relation == rel && subj.Type == o.Type && subj.ID == o.ID {
		return semantics.Allow, nil
	}
	key := evalKey{rq.st, "", mut, rq.list}
	if len(rq.q.Context) > 0 || len(rq.q.ContextualTuples) > 0 {
		key.ctx = base.ContextKey(rq.q)
	}
	fq := factQuery{key, subj, rel, o}
	if v, ok := s.facts[fq]; ok {
		return v, nil
	}
	m, g := ground(rq.st.Module, append(append([]ir.Tuple(nil), rq.st.Tuples...), rq.q.ContextualTuples...), rq.q.Context)
	if rq.list && f.ListDropsUserset {
		g = dropTuplesetUsersets(m, g)
	}
	if rq.list && f.ListDropsArrow {
		m = dropArrows(m)
	}
	ev, err := s.evalFor(key, m, g)
	if err != nil {
		return 0, err
	}
	v, why := ev.check(subj, rel, o)
	if why != "" {
		return 0, fmt.Errorf("%s", why)
	}
	s.facts[fq] = v
	return v, nil
}

// naiveKey serialises a context the way the vulnerable cache key did: no
// escaping and no length prefix.
func naiveKey(c ir.Context) string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "'%s:'%s,", k, strings.Trim(string(c[k]), `"`))
	}
	return b.String()
}

// check is the Check API, with the decision cache if the config has it on.
func (s *session) check(rq request) ir.Decision {
	f := s.e.Fault
	useCache := s.flag("cache.enabled") == true
	if c := rq.q.Consistency; c != nil && c.Mode == "fully_consistent" && !f.StaleAfterWrite {
		useCache = false // bypasses the cache, as HIGHER_CONSISTENCY does
	}
	if !useCache {
		return s.checkUncached(rq)
	}
	ctx := string(base.CanonJSON(rq.q.Context))
	if f.CacheKeyCollides {
		ctx = naiveKey(rq.q.Context)
	}
	state := fmt.Sprintf("%p", rq.st)
	if f.StaleAfterWrite {
		state = ""
	}
	key := fmt.Sprintf("%v|%s|%v|%s|%s|%s", *rq.q.Subject, rq.q.Relation, *rq.q.Object, ctx, state, base.CanonJSON(rq.q.ContextualTuples))
	if d, ok := s.cache[key]; ok {
		if f.CacheNegatedHit && d.Verdict != nil {
			v, _ := semantics.Decision{Decision: d}.VerdictOf()
			return point("check", semantics.Not(v))
		}
		return d
	}
	d := s.checkUncached(rq)
	s.cache[key] = d
	return d
}

func (s *session) checkUncached(rq request) ir.Decision {
	v, err := s.verdict(rq, *rq.q.Subject, rq.q.Relation, *rq.q.Object)
	if err != nil {
		return errDecision("check", base.ClassInvalid, "rejected")
	}
	if v == semantics.Cond && s.e.Style.CondIsError {
		return errDecision("check", base.ClassInvalid, "missing context parameters")
	}
	return point("check", v)
}

// answer returns one decision, or one per item for a batch.
func (s *session) answer(rq request) []ir.Decision {
	f := s.e.Fault
	s.calls++
	api := rq.q.Kind
	if f.Panics && rq.q.Kind == "list_subjects" {
		return []ir.Decision{errDecision(api, base.ClassInternal, "panic")}
	}
	if f.Hangs && rq.q.Kind == "expand" {
		return []ir.Decision{errDecision(api, base.ClassTimeout, "deadline")}
	}
	if f.LimitFlips && rq.repeat == 1 && rq.q.Kind == "check" {
		return []ir.Decision{errDecision(api, base.ClassExhausted, "depth")}
	}
	if s.e.Style.CycleErrors && cyclic(rq.st) && (s.calls%3 == 0 || s.flag("plan") == "b") && rq.q.Kind != "batch_check" {
		return []ir.Decision{errDecision(api, base.ClassExhausted, "max depth exceeded")}
	}
	switch rq.q.Kind {
	case "check":
		return []ir.Decision{s.check(rq)}
	case "batch_check":
		return s.batch(rq)
	case "expand":
		return []ir.Decision{s.expand(rq)}
	}
	return []ir.Decision{s.list(rq)}
}

func (s *session) batch(rq request) []ir.Decision {
	first := map[string]ir.Decision{}
	var out []ir.Decision
	for i := range rq.q.Items {
		it, _ := base.BatchItem(rq.q, i)
		if s.e.Fault.BatchNoContext {
			it.Context = nil
		}
		r := rq
		r.q = it
		d := s.checkUncached(r)
		d.API = "batch_check_item"
		if s.e.Fault.BatchDedup {
			k := fmt.Sprintf("%s|%s|%s", base.CanonJSON(it.Subject), it.Relation, base.CanonJSON(it.Object))
			if prev, ok := first[k]; ok {
				d = prev
			}
			first[k] = d
		}
		out = append(out, d)
	}
	return out
}

func (s *session) list(rq request) ir.Decision {
	f, q := s.e.Fault, rq.q
	rq.list = true
	var items []ir.Subject
	var verdicts []string
	var denied []ir.Subject
	wild := false
	ask := func(subj ir.Subject, o ir.ObjectRef, it ir.Subject) error {
		v, err := s.verdict(rq, subj, q.Relation, o)
		if err != nil {
			return err
		}
		if v == semantics.Cond && s.e.Style.CondIsError {
			return fmt.Errorf("missing context parameters")
		}
		if v == semantics.Deny {
			denied = append(denied, it)
			return nil
		}
		items = append(items, it)
		verdicts = append(verdicts, v.String())
		return nil
	}
	fail := func() ir.Decision { return errDecision(q.Kind, base.ClassInvalid, "rejected") }
	if q.Kind == "list_objects" {
		for _, id := range objectIDs(rq.st, q) {
			if ask(*q.Subject, ir.ObjectRef{Type: q.ObjectType, ID: id}, ir.Subject{Type: q.ObjectType, ID: id}) != nil {
				return fail()
			}
		}
	} else {
		if q.SubjectRelation == "" {
			fresh := ir.Subject{Type: q.SubjectType, ID: "qqfresh"}
			v, err := s.verdict(rq, fresh, q.Relation, *q.Object)
			if err != nil || (v == semantics.Cond && s.e.Style.CondIsError) {
				return fail()
			}
			if wild = v != semantics.Deny; wild {
				items = append(items, ir.Subject{Type: q.SubjectType, Wildcard: true})
				verdicts = append(verdicts, v.String())
			}
		}
		for _, c := range base.Candidates(rq.st, q) {
			if strings.HasPrefix(c.ID, "zlfreshprobe") {
				continue
			}
			if ask(c, *q.Object, c) != nil {
				return fail()
			}
		}
	}
	e := &ir.Enum{Items: items, Partiality: semantics.PartialityComplete, Pages: 1}
	for _, v := range verdicts {
		if v == "COND" {
			e.ItemVerdicts = verdicts
		}
	}
	switch {
	case wild && s.e.Style.HideWildcard:
		// Only explicitly granted subjects survive, as a listing that does
		// not know about the wildcard would show.
		e.Items, e.ItemVerdicts = nil, nil
		for _, it := range items {
			if !it.Wildcard && it.ID != "u1" {
				e.Items = append(e.Items, it)
			}
		}
	case wild && len(denied) > 0 && !s.e.Style.HideExclusions && !f.NoExclusions:
		e.Excluded = []ir.EnumExcluded{{WildcardIndex: 0, Subjects: denied}}
	}
	if (f.StreamDropsLast && q.Streaming != nil || f.PageDropsLast && q.PageSize != nil) && len(e.Items) > 0 {
		e.Items, e.ItemVerdicts = e.Items[:len(e.Items)-1], nil
	}
	if q.Limit != nil && len(e.Items) > *q.Limit {
		e.Items, e.Partiality, e.ItemVerdicts = e.Items[:*q.Limit], semantics.PartialityLimited, nil
		if f.NarrowInvents && len(denied) > 0 {
			e.Items = denied[:1]
		}
	}
	// A wildcard cut away takes its exclusions along.
	if len(e.Items) == 0 || !e.Items[0].Wildcard {
		e.Excluded = nil
	}
	if e.Items == nil {
		e.Items = []ir.Subject{}
	}
	d := decision(q.Kind)
	d.Enum = e
	return d
}

func objectIDs(st *base.State, q ir.Query) []string {
	seen := map[string]bool{}
	for _, ts := range [][]ir.Tuple{st.Tuples, q.ContextualTuples} {
		for _, t := range ts {
			for _, r := range []ir.ObjectRef{t.Object, {Type: t.Subject.Type, ID: t.Subject.ID}} {
				if r.Type == q.ObjectType && r.ID != "" {
					seen[r.ID] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (s *session) expand(rq request) ir.Decision {
	g := rq.st.Tuples
	m := rq.st.Module
	if s.e.Fault.ExpandDropsTuple {
		for i, t := range g {
			if t.Object == *rq.q.Object {
				g = append(append([]ir.Tuple(nil), g[:i]...), g[i+1:]...)
				break
			}
		}
	}
	ev, err := semantics.NewEvaluator(m, g, semantics.Options{NoWitness: true})
	if err != nil {
		return errDecision("expand", base.ClassInvalid, "rejected")
	}
	d, _, err := ev.Evaluate(ir.Query{Kind: "expand", Object: rq.q.Object, Relation: rq.q.Relation})
	if err != nil {
		return errDecision("expand", base.ClassInvalid, "rejected")
	}
	return d.Decision
}

// dropTuplesetUsersets is GHSA-9m7r's effect on enumeration: a relation that
// some arrow reads as its tupleset is not expanded through its usersets.
func dropTuplesetUsersets(m ir.Module, g []ir.Tuple) []ir.Tuple {
	ts := base.Tuplesets(m)
	var out []ir.Tuple
	for _, t := range g {
		if t.Subject.Relation != "" && ts[ir.RelKey{Type: t.Object.Type, Relation: t.Relation}] {
			continue
		}
		out = append(out, t)
	}
	return out
}

func dropArrows(m ir.Module) ir.Module {
	out := base.CloneModule(m)
	for ti := range out.Types {
		for ri := range out.Types[ti].Relations {
			base.WalkExpr(&out.Types[ti].Relations[ri].Expr, func(e *ir.Expr) {
				if e.Op != ir.OpUnion {
					return
				}
				for i := range e.Args {
					if e.Args[i].Op == ir.OpArrow {
						e.Args[i] = ir.Expr{Op: ir.OpNil}
					}
				}
			})
		}
	}
	return out
}

// cyclic reports a cycle in the ground object graph.
func cyclic(st *base.State) bool {
	succ := map[ir.ObjectRef][]ir.ObjectRef{}
	for _, t := range st.Tuples {
		if !t.Subject.Wildcard {
			succ[t.Object] = append(succ[t.Object], ir.ObjectRef{Type: t.Subject.Type, ID: t.Subject.ID})
		}
	}
	color := map[ir.ObjectRef]int{}
	var visit func(ir.ObjectRef) bool
	visit = func(o ir.ObjectRef) bool {
		color[o] = 1
		for _, n := range succ[o] {
			if color[n] == 1 || (color[n] == 0 && visit(n)) {
				return true
			}
		}
		color[o] = 2
		return false
	}
	for o := range succ {
		if color[o] == 0 && visit(o) {
			return true
		}
	}
	return false
}

func named(m ir.Module, prefix string) bool {
	for _, t := range m.Types {
		if strings.HasPrefix(t.Name, prefix) {
			return true
		}
		for _, r := range t.Relations {
			if strings.HasPrefix(r.Name, prefix) {
				return true
			}
		}
	}
	return false
}

func duplicated(m ir.Module) bool {
	found := false
	for _, t := range m.Types {
		for i := range t.Relations {
			base.WalkExpr(&t.Relations[i].Expr, func(e *ir.Expr) {
				seen := map[string]bool{}
				for _, a := range e.Args {
					k := string(base.CanonJSON(a))
					found = found || seen[k]
					seen[k] = true
				}
			})
		}
	}
	return found
}
