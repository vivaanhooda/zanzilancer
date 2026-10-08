package semantics_test

// Tiny random instance generator, test code only (this is not the generator).
//
// It produces well-typed tiny modules (≤4 types, ≤6 relations, ≤8 objects in
// G) with arrows, usersets, wildcards, cycles through union/arrow/userset,
// intersect and exclude, and tuples that respect `allowed`. Instances are
// portable by default; about a third run in "extended" mode, where arrows may
// name a relation that some tupleset target type lacks (arrow_target_partial)
// and tuplesets may admit usersets (arrow_tupleset_userset, v3). Conditions
// are never generated. Wildcard tuplesets are never generated: they are
// ill-formed in v3.

import (
	"math/rand/v2"
	"slices"
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"pgregory.net/rapid"
)

// src is the randomness the generator consumes. It is backed either by a
// seeded PCG (differential run) or by rapid (property tests, shrinking).
type src interface{ intn(n int) int }

type pcgSrc struct{ r *rand.Rand }

func (p pcgSrc) intn(n int) int { return p.r.IntN(n) }

func newPCG(seed uint64) pcgSrc { return pcgSrc{rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))} }

type rapidSrc struct{ t *rapid.T }

func (r rapidSrc) intn(n int) int { return rapid.IntRange(0, n-1).Draw(r.t, "g") }

func chance(s src, pct int) bool { return s.intn(100) < pct }

func pick[T any](s src, xs []T) T { return xs[s.intn(len(xs))] }

type instance struct {
	m        ir.Module
	g        []ir.Tuple
	extended bool // generated in extended mode
	features []ir.ExtendedFeature
}

type genOpts struct {
	noExclude      bool // monotone modules only
	keepNonStrat   int  // percent of non-stratified modules kept as such
	maxTuples      int
	forceExtended  bool
	forbidExtended bool
	// wildcardExclusion biases towards enum.excluded: one relation admits
	// user:* and subtracts another relation of its type.
	wildcardExclusion bool
}

var objPools = map[string][]string{"user": {"u1", "u2"}, "doc": {"d1", "d2"}, "folder": {"f1", "f2", "f3"}, "group": {"g1", "g2", "g3"}}

var relPool = []string{"member", "viewer", "parent"}

func yes() *bool { b := true; return &b }

func cloneExpr(e ir.Expr) ir.Expr {
	out := e
	if e.Args != nil {
		out.Args = make([]ir.Expr, len(e.Args))
		for i := range e.Args {
			out.Args[i] = cloneExpr(e.Args[i])
		}
	}
	if e.Base != nil {
		b := cloneExpr(*e.Base)
		out.Base = &b
	}
	if e.Subtract != nil {
		s := cloneExpr(*e.Subtract)
		out.Subtract = &s
	}
	return out
}

func cloneModule(m ir.Module) ir.Module {
	out := ir.Module{IRVersion: m.IRVersion, Types: make([]ir.TypeDef, len(m.Types))}
	for i, t := range m.Types {
		nt := ir.TypeDef{Name: t.Name, Relations: make([]ir.RelDef, len(t.Relations))}
		for j, r := range t.Relations {
			nt.Relations[j] = ir.RelDef{Name: r.Name, Allowed: append([]ir.SubjRef{}, r.Allowed...), Expr: cloneExpr(r.Expr)}
		}
		out.Types[i] = nt
	}
	return out
}

func relDef(m *ir.Module, typ, rel string) *ir.RelDef {
	for i := range m.Types {
		if m.Types[i].Name == typ {
			for j := range m.Types[i].Relations {
				if m.Types[i].Relations[j].Name == rel {
					return &m.Types[i].Relations[j]
				}
			}
		}
	}
	return nil
}

func relNames(m *ir.Module, typ string) []string {
	for _, t := range m.Types {
		if t.Name == typ {
			var out []string
			for _, r := range t.Relations {
				out = append(out, r.Name)
			}
			return out
		}
	}
	return nil
}

// tuplesetOK: a relation usable as an arrow tupleset: direct, no wildcard
// entries, and (unless extended) no userset entries either.
func tuplesetOK(r *ir.RelDef, extended bool) bool {
	if len(r.Allowed) == 0 {
		return false
	}
	for _, a := range r.Allowed {
		if a.Wildcard != nil || (a.Relation != "" && !extended) {
			return false
		}
	}
	return true
}

// wxTarget records the relation the wildcardExclusion bias rewrote.
type wxTarget struct{ typ, rel, sub string }

func genModuleWX(s src, o genOpts) (ir.Module, bool, *wxTarget) {
	extended := !o.forbidExtended && (o.forceExtended || chance(s, 35))
	nonUser := []string{"doc", "folder", "group"}
	nt := 1 + s.intn(3)
	// Random subset of nonUser of size nt, in canonical order.
	perm := []int{0, 1, 2}
	for i := 2; i > 0; i-- {
		j := s.intn(i + 1)
		perm[i], perm[j] = perm[j], perm[i]
	}
	var chosen []string
	for _, i := range perm[:nt] {
		chosen = append(chosen, nonUser[i])
	}
	sort.Strings(chosen)
	m := ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}}}}
	left := 6
	for i, t := range chosen {
		maxHere := min(3, left-(len(chosen)-1-i))
		k := 1 + s.intn(maxHere)
		left -= k
		names := append([]string(nil), relPool...)
		for a := len(names) - 1; a > 0; a-- {
			b := s.intn(a + 1)
			names[a], names[b] = names[b], names[a]
		}
		td := ir.TypeDef{Name: t}
		for _, n := range names[:k] {
			td.Relations = append(td.Relations, ir.RelDef{Name: n, Allowed: []ir.SubjRef{}})
		}
		m.Types = append(m.Types, td)
	}
	allTypes := append([]string{"user"}, chosen...)

	// Phase A: allowed lists (decides which relations are direct).
	for ti := 1; ti < len(m.Types); ti++ {
		for ri := range m.Types[ti].Relations {
			r := &m.Types[ti].Relations[ri]
			if !chance(s, 75) {
				continue
			}
			if chance(s, 35) { // tupleset style: plain non-user types
				n := 1 + s.intn(2)
				for range n {
					r.Allowed = append(r.Allowed, ir.SubjRef{Type: pick(s, chosen)})
				}
				if extended && chance(s, 30) {
					r.Allowed = append(r.Allowed, ir.SubjRef{Type: "user"})
				}
				if extended && chance(s, 50) { // arrow_tupleset_userset
					t := pick(s, chosen)
					r.Allowed = append(r.Allowed, ir.SubjRef{Type: t, Relation: pick(s, relNames(&m, t))})
				}
			} else {
				n := 1 + s.intn(3)
				for range n {
					t := pick(s, allTypes)
					switch {
					case t != "user" && chance(s, 45):
						r.Allowed = append(r.Allowed, ir.SubjRef{Type: t, Relation: pick(s, relNames(&m, t))})
					case chance(s, 20):
						r.Allowed = append(r.Allowed, ir.SubjRef{Type: t, Wildcard: yes()})
					default:
						r.Allowed = append(r.Allowed, ir.SubjRef{Type: t})
					}
				}
			}
			r.Allowed = dedupeAllowed(r.Allowed)
		}
	}

	// Phase B: expressions.
	for ti := 1; ti < len(m.Types); ti++ {
		typ := m.Types[ti].Name
		for ri := range m.Types[ti].Relations {
			r := &m.Types[ti].Relations[ri]
			direct := len(r.Allowed) > 0
			e := genExpr(s, &m, typ, direct, 0, extended, o)
			if direct && !ir.ContainsThis(&e) {
				switch s.intn(4) {
				case 0:
					e = ir.Expr{Op: ir.OpThis}
				case 1:
					if !o.noExclude {
						b, sub := ir.Expr{Op: ir.OpThis}, e
						e = ir.Expr{Op: ir.OpExclude, Base: &b, Subtract: &sub}
						break
					}
					fallthrough
				case 2:
					e = ir.Expr{Op: ir.OpIntersect, Args: []ir.Expr{{Op: ir.OpThis}, e}}
				default:
					e = ir.Expr{Op: ir.OpUnion, Args: []ir.Expr{{Op: ir.OpThis}, e}}
				}
			}
			r.Expr = e
		}
	}
	if extended {
		forcePartial(s, &m)
	}
	if o.wildcardExclusion {
		td := &m.Types[1+s.intn(len(m.Types)-1)]
		// Never a tupleset: a wildcard there is ill-formed in v3.
		used := map[string]bool{}
		for _, r := range td.Relations {
			forEach(&r.Expr, func(e *ir.Expr) {
				if e.Op == ir.OpArrow {
					used[e.Tupleset] = true
				}
			})
		}
		var free []int
		for i, r := range td.Relations {
			if !used[r.Name] {
				free = append(free, i)
			}
		}
		if len(free) == 0 {
			return m, extended, nil
		}
		rname := td.Relations[pick(s, free)].Name
		// Subtract a fresh leaf relation `banned: [user]` when the relation
		// budget allows (no outgoing edges, so stratification is preserved);
		// otherwise another relation of the type. Decided before any change.
		total := 0
		for _, t := range m.Types {
			total += len(t.Relations)
		}
		subRel := ""
		if total < 6 {
			td.Relations = append(td.Relations, ir.RelDef{Name: "banned", Allowed: []ir.SubjRef{{Type: "user"}}, Expr: ir.Expr{Op: ir.OpThis}})
			subRel = "banned"
		} else {
			var others []string
			for _, n := range relNames(&m, td.Name) {
				if n != rname {
					others = append(others, n)
				}
			}
			if len(others) == 0 {
				return m, extended, nil
			}
			subRel = pick(s, others)
		}
		r := relDef(&m, td.Name, rname)
		r.Allowed = dedupeAllowed(append(r.Allowed, ir.SubjRef{Type: "user", Wildcard: yes()}, ir.SubjRef{Type: "user"}))
		base := r.Expr
		if !ir.ContainsThis(&base) {
			base = ir.Expr{Op: ir.OpUnion, Args: []ir.Expr{{Op: ir.OpThis}, base}}
		}
		sub := ir.Expr{Op: ir.OpComputed, Relation: subRel}
		r.Expr = ir.Expr{Op: ir.OpExclude, Base: &base, Subtract: &sub}
		return m, extended, &wxTarget{td.Name, r.Name, subRel}
	}
	return m, extended, nil
}

func forEach(e *ir.Expr, f func(*ir.Expr)) {
	f(e)
	for i := range e.Args {
		forEach(&e.Args[i], f)
	}
	if e.Base != nil {
		forEach(e.Base, f)
		forEach(e.Subtract, f)
	}
}

func dedupeAllowed(as []ir.SubjRef) []ir.SubjRef {
	var out []ir.SubjRef
	for _, a := range as {
		if !slices.ContainsFunc(out, func(b ir.SubjRef) bool {
			return a.Type == b.Type && a.Relation == b.Relation && (a.Wildcard != nil) == (b.Wildcard != nil)
		}) {
			out = append(out, a)
		}
	}
	return out
}

func genExpr(s src, m *ir.Module, typ string, direct bool, depth int, extended bool, o genOpts) ir.Expr {
	leaf := depth >= 2 || chance(s, 45)
	if !leaf {
		switch k := s.intn(10); {
		case k < 4:
			n := 2 + s.intn(2)
			args := make([]ir.Expr, n)
			for i := range args {
				args[i] = genExpr(s, m, typ, direct, depth+1, extended, o)
			}
			return ir.Expr{Op: ir.OpUnion, Args: args}
		case k < 7:
			args := []ir.Expr{genExpr(s, m, typ, direct, depth+1, extended, o), genExpr(s, m, typ, direct, depth+1, extended, o)}
			return ir.Expr{Op: ir.OpIntersect, Args: args}
		default:
			if o.noExclude {
				return ir.Expr{Op: ir.OpUnion, Args: []ir.Expr{genExpr(s, m, typ, direct, depth+1, extended, o), genExpr(s, m, typ, direct, depth+1, extended, o)}}
			}
			b := genExpr(s, m, typ, direct, depth+1, extended, o)
			sub := genExpr(s, m, typ, direct, depth+1, extended, o)
			return ir.Expr{Op: ir.OpExclude, Base: &b, Subtract: &sub}
		}
	}
	k := s.intn(100)
	switch {
	case k < 30 && direct:
		return ir.Expr{Op: ir.OpThis}
	case k < 62:
		if a, ok := genArrow(s, m, typ, extended); ok {
			return a
		}
	case k < 66:
		return ir.Expr{Op: ir.OpNil}
	}
	return ir.Expr{Op: ir.OpComputed, Relation: pick(s, relNames(m, typ))}
}

func genArrow(s src, m *ir.Module, typ string, extended bool) (ir.Expr, bool) {
	var tss []string
	for _, n := range relNames(m, typ) {
		if tuplesetOK(relDef(m, typ, n), extended) {
			tss = append(tss, n)
		}
	}
	if len(tss) == 0 {
		return ir.Expr{}, false
	}
	ts := pick(s, tss)
	var common, some []string
	for _, cand := range relPool {
		all, has := true, false
		for _, a := range relDef(m, typ, ts).Allowed {
			if relDef(m, a.Type, cand) != nil {
				has = true
			} else {
				all = false
			}
		}
		if all {
			common = append(common, cand)
		}
		if has {
			some = append(some, cand)
		}
	}
	switch {
	case extended && len(some) > 0 && chance(s, 50):
		return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: pick(s, some)}, true
	case len(common) > 0:
		return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: pick(s, common)}, true
	case extended && len(some) > 0:
		return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: pick(s, some)}, true
	}
	return ir.Expr{}, false
}

// forcePartial makes sure an extended-mode module really uses
// arrow_target_partial, by adding a union branch arrow(ts, r') whose r' is
// missing on some target of ts.
func forcePartial(s src, m *ir.Module) {
	if _, fs := ir.Typecheck(*m, ir.Extended); slices.Contains(fs, ir.FeatArrowTargetPartial) {
		return
	}
	type opt struct{ typ, ts, rel string }
	var opts []opt
	for _, t := range m.Types[1:] {
		for _, r := range t.Relations {
			if !tuplesetOK(&r, true) {
				continue
			}
			for _, cand := range relPool {
				missing := false
				for _, a := range r.Allowed {
					missing = missing || relDef(m, a.Type, cand) == nil
				}
				if missing {
					opts = append(opts, opt{t.Name, r.Name, cand})
				}
			}
		}
	}
	if len(opts) == 0 {
		return
	}
	o := pick(s, opts)
	host := relDef(m, o.typ, pick(s, relNames(m, o.typ)))
	host.Expr = ir.Expr{Op: ir.OpUnion, Args: []ir.Expr{host.Expr, {Op: ir.OpArrow, Tupleset: o.ts, Relation: o.rel}}}
}

// repairStrat replaces excludes inside an offending SCC by their base until
// the module is stratified, restoring `this` where allowed requires it.
func repairStrat(m *ir.Module) {
	for {
		_, err := ir.Stratify(*m)
		nse, ok := err.(*ir.NotStratifiedError)
		if !ok {
			return
		}
		in := map[ir.RelKey]bool{}
		for _, k := range nse.SCC {
			in[k] = true
		}
		for ti := range m.Types {
			for ri := range m.Types[ti].Relations {
				r := &m.Types[ti].Relations[ri]
				if !in[ir.RelKey{Type: m.Types[ti].Name, Relation: r.Name}] {
					continue
				}
				r.Expr = dropExcludes(r.Expr)
				if len(r.Allowed) > 0 && !ir.ContainsThis(&r.Expr) {
					r.Expr = ir.Expr{Op: ir.OpUnion, Args: []ir.Expr{{Op: ir.OpThis}, r.Expr}}
				}
			}
		}
	}
}

func dropExcludes(e ir.Expr) ir.Expr {
	switch e.Op {
	case ir.OpExclude:
		return dropExcludes(*e.Base)
	case ir.OpUnion, ir.OpIntersect:
		out := e
		out.Args = make([]ir.Expr, len(e.Args))
		for i := range e.Args {
			out.Args[i] = dropExcludes(e.Args[i])
		}
		return out
	}
	return e
}

func genTuples(s src, m *ir.Module, maxN int) []ir.Tuple {
	type dr struct {
		typ string
		r   *ir.RelDef
	}
	var directs []dr
	for ti := range m.Types {
		for ri := range m.Types[ti].Relations {
			if len(m.Types[ti].Relations[ri].Allowed) > 0 {
				directs = append(directs, dr{m.Types[ti].Name, &m.Types[ti].Relations[ri]})
			}
		}
	}
	if len(directs) == 0 || maxN == 0 {
		return []ir.Tuple{}
	}
	// Per-type id budgets keep G at <=8 objects (2 more for fresh query refs).
	pools := map[string][]string{}
	total := 0
	for _, t := range m.Types {
		p := objPools[t.Name]
		n := min(len(p), 1+s.intn(len(p)))
		pools[t.Name] = p[:n]
		total += n
	}
	for total > 8 {
		for _, t := range []string{"group", "folder", "doc", "user"} {
			if len(pools[t]) > 1 && total > 8 {
				pools[t] = pools[t][:len(pools[t])-1]
				total--
			}
		}
	}
	n := s.intn(maxN + 1)
	seen := map[string]bool{}
	out := []ir.Tuple{}
	for range n {
		d := pick(s, directs)
		a := pick(s, d.r.Allowed)
		t := ir.Tuple{Object: ir.ObjectRef{Type: d.typ, ID: pick(s, pools[d.typ])}, Relation: d.r.Name}
		switch {
		case a.Wildcard != nil:
			t.Subject = ir.Subject{Type: a.Type, Wildcard: true}
		default:
			t.Subject = ir.Subject{Type: a.Type, ID: pick(s, pools[a.Type]), Relation: a.Relation}
		}
		if k := ir.TupleString(t); !seen[k] {
			seen[k] = true
			out = append(out, t)
		}
	}
	return out
}

func countObjects(g []ir.Tuple) int {
	set := map[string]bool{}
	for _, t := range g {
		set[t.Object.Type+":"+t.Object.ID] = true
		if !t.Subject.Wildcard {
			set[t.Subject.Type+":"+t.Subject.ID] = true
		}
	}
	return len(set)
}

func dedupeTuples(g []ir.Tuple) []ir.Tuple {
	seen := map[string]bool{}
	var out []ir.Tuple
	for _, t := range g {
		if k := ir.TupleString(t); !seen[k] {
			seen[k] = true
			out = append(out, t)
		}
	}
	return out
}

func genInstance(s src, o genOpts) instance {
	if o.maxTuples == 0 {
		o.maxTuples = 12
	}
	m, ext, wx := genModuleWX(s, o)
	if _, err := ir.Stratify(m); err != nil && !chance(s, o.keepNonStrat) {
		repairStrat(&m)
	}
	g := genTuples(s, &m, o.maxTuples)
	if wx != nil {
		// Grant user:* on one object of the rewritten relation and, when the
		// subtracted relation admits plain users, subtract one concrete user.
		id := pick(s, objPools[wx.typ])
		g = append(g, ir.Tuple{Object: ir.ObjectRef{Type: wx.typ, ID: id}, Relation: wx.rel, Subject: ir.Subject{Type: "user", Wildcard: true}})
		if d := relDef(&m, wx.typ, wx.sub); d != nil && slices.ContainsFunc(d.Allowed, func(a ir.SubjRef) bool {
			return a.Type == "user" && a.Relation == "" && a.Wildcard == nil && a.Condition == ""
		}) {
			g = append(g, ir.Tuple{Object: ir.ObjectRef{Type: wx.typ, ID: id}, Relation: wx.sub, Subject: ir.Subject{Type: "user", ID: pick(s, objPools["user"])}})
		}
		g = dedupeTuples(g)
		// Keep G within the tiny budget (<=8 objects, 2 left for fresh refs).
		for countObjects(g) > 8 {
			g = g[:len(g)-1]
		}
	}
	vs, fs := ir.Typecheck(m, ir.Extended)
	vs = append(vs, ir.CheckTuples(m, g)...)
	if len(vs) > 0 {
		panic("generator produced an ill-formed instance: " + vs[0].String())
	}
	return instance{m: m, g: g, extended: ext, features: fs}
}

// queries enumerates every query the differential test issues for inst.
func queries(inst instance) []ir.Query {
	m := inst.m
	var subjects []ir.Subject
	seen := map[string]bool{}
	addS := func(s ir.Subject) {
		if k := ir.SubjectString(s); !seen[k] {
			seen[k] = true
			subjects = append(subjects, s)
		}
	}
	idsOf := map[string][]string{}
	seenID := map[string]bool{}
	addID := func(t, id string) {
		if id != "" && !seenID[t+":"+id] {
			seenID[t+":"+id] = true
			idsOf[t] = append(idsOf[t], id)
		}
	}
	for _, t := range inst.g {
		addS(t.Subject)
		addID(t.Object.Type, t.Object.ID)
		if !t.Subject.Wildcard {
			addID(t.Subject.Type, t.Subject.ID)
		}
	}
	for _, t := range m.Types {
		addS(ir.Subject{Type: t.Name, ID: "fresh"})
	}
	var qs []ir.Query
	one := 1
	two := 2
	for _, t := range m.Types {
		objs := append(append([]string(nil), idsOf[t.Name]...), "fresh")
		for _, r := range t.Relations {
			for _, o := range objs {
				for _, s := range subjects {
					qs = append(qs, ir.Query{Kind: "check", Subject: &s, Relation: r.Name, Object: &ir.ObjectRef{Type: t.Name, ID: o}})
				}
				qs = append(qs, ir.Query{Kind: "expand", Relation: r.Name, Object: &ir.ObjectRef{Type: t.Name, ID: o}})
			}
			for _, s := range subjects {
				qs = append(qs, ir.Query{Kind: "list_objects", Subject: &s, Relation: r.Name, ObjectType: t.Name})
			}
			if len(subjects) > 0 {
				qs = append(qs, ir.Query{Kind: "list_objects", Subject: &subjects[0], Relation: r.Name, ObjectType: t.Name, Limit: &one, PageSize: &one})
			}
			for _, o := range idsOf[t.Name] {
				for _, st := range m.Types {
					qs = append(qs, ir.Query{Kind: "list_subjects", Object: &ir.ObjectRef{Type: t.Name, ID: o}, Relation: r.Name, SubjectType: st.Name})
					for _, sr := range st.Relations {
						qs = append(qs, ir.Query{Kind: "list_subjects", Object: &ir.ObjectRef{Type: t.Name, ID: o}, Relation: r.Name, SubjectType: st.Name, SubjectRelation: sr.Name})
					}
				}
				qs = append(qs, ir.Query{Kind: "list_subjects", Object: &ir.ObjectRef{Type: t.Name, ID: o}, Relation: r.Name, SubjectType: "user", Limit: &one, PageSize: &two})
			}
		}
	}
	var items []ir.Query
	for _, q := range qs {
		if q.Kind == "check" && len(items) < 6 {
			items = append(items, q)
		}
	}
	if len(items) > 0 {
		qs = append(qs, ir.Query{Kind: "batch_check", Items: items})
	}
	return qs
}
