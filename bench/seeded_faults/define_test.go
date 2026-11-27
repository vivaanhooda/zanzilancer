package seededfaults

// The hand-written definition of every catalogue entry and its trigger unit.
// `go test ./bench/seeded_faults -run TestGenerated -update` renders it to
// catalogue.json and triggers/*.json; without -update the test checks that the
// committed files match.

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

type definition struct {
	Fault
	module  ir.Module
	tuples  []string
	ops     []ir.Op
	queries []ir.Query
}

// --- model shorthand ------------------------------------------------------------

var this = ir.Expr{Op: ir.OpThis}

func comp(rel string) ir.Expr      { return ir.Expr{Op: ir.OpComputed, Relation: rel} }
func arrow(ts, rel string) ir.Expr { return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: rel} }
func union(a ...ir.Expr) ir.Expr   { return ir.Expr{Op: ir.OpUnion, Args: a} }
func inter(a ...ir.Expr) ir.Expr   { return ir.Expr{Op: ir.OpIntersect, Args: a} }
func minus(base, sub ir.Expr) ir.Expr {
	return ir.Expr{Op: ir.OpExclude, Base: &base, Subtract: &sub}
}

// rel defines a relation. allowed entries: "user", "user:*", "group#member",
// each optionally followed by " with <condition>".
func rel(name string, e ir.Expr, allowed ...string) ir.RelDef {
	rd := ir.RelDef{Name: name, Expr: e, Allowed: []ir.SubjRef{}}
	for _, a := range allowed {
		subj, condition, _ := strings.Cut(a, " with ")
		ref := ir.SubjRef{Condition: condition}
		if t, ok := strings.CutSuffix(subj, ":*"); ok {
			yes := true
			ref.Type, ref.Wildcard = t, &yes
		} else {
			ref.Type, ref.Relation, _ = strings.Cut(subj, "#")
		}
		rd.Allowed = append(rd.Allowed, ref)
	}
	return rd
}

func typ(name string, rels ...ir.RelDef) ir.TypeDef {
	if rels == nil {
		rels = []ir.RelDef{}
	}
	return ir.TypeDef{Name: name, Relations: rels}
}

func model(types ...ir.TypeDef) ir.Module {
	return ir.Module{IRVersion: ir.IRVersion, Types: append([]ir.TypeDef{typ("user")}, types...), Conditions: []ir.CondDef{}}
}

func withConditions(m ir.Module, cs ...ir.CondDef) ir.Module {
	m.Conditions = cs
	return m
}

func str(s string) ir.BoolExpr {
	return ir.BoolExpr{Lit: json.RawMessage(fmt.Sprintf("%q", s)), Kind: "string"}
}
func param(p string) ir.BoolExpr { return ir.BoolExpr{Param: p} }
func op(o string, a ...ir.BoolExpr) ir.BoolExpr {
	return ir.BoolExpr{Op: o, Args: a}
}

var (
	// is_ok: x == "ok"
	condOK = ir.CondDef{Name: "is_ok", Params: []ir.CondParam{{Name: "x", Type: "string"}}, Body: op("==", param("x"), str("ok"))}
	// both: a == "x" && b == "y"
	condBoth = ir.CondDef{Name: "both", Params: []ir.CondParam{{Name: "a", Type: "string"}, {Name: "b", Type: "string"}},
		Body: op("&&", op("==", param("a"), str("x")), op("==", param("b"), str("y")))}
	// has_p: "p" in l
	condHasP = ir.CondDef{Name: "has_p", Params: []ir.CondParam{{Name: "l", Type: "list_string"}}, Body: op("in", str("p"), param("l"))}
	// two_lists: "q" in q (p is a second list parameter)
	condTwoLists = ir.CondDef{Name: "two_lists", Params: []ir.CondParam{{Name: "p", Type: "list_string"}, {Name: "q", Type: "list_string"}},
		Body: op("in", str("q"), param("q"))}
)

// viaFolder: doc.viewer is an arrow to folder.viewer with the given restrictions.
func viaFolder(allowed ...string) ir.Module {
	return model(
		typ("group", rel("member", this, "user", "group#member")),
		typ("folder", rel("viewer", this, allowed...)),
		typ("doc", rel("parent", this, "folder"), rel("viewer", arrow("parent", "viewer"))),
	)
}

func groupDoc(rels ...ir.RelDef) ir.Module {
	return model(typ("group", rel("member", this, "user", "group#member")), typ("doc", rels...))
}

// --- tuples, queries, ops ---------------------------------------------------------

func subject(s string) ir.Subject {
	t, id, _ := strings.Cut(s, ":")
	if id == "*" {
		return ir.Subject{Type: t, Wildcard: true}
	}
	id, r, _ := strings.Cut(id, "#")
	return ir.Subject{Type: t, ID: id, Relation: r}
}

func object(s string) ir.ObjectRef {
	t, id, _ := strings.Cut(s, ":")
	return ir.ObjectRef{Type: t, ID: id}
}

// tuple parses "doc:1#viewer@user:al" with an optional " with cond" or
// " with cond {json context}".
func tuple(s string) ir.Tuple {
	key, condition, conditioned := strings.Cut(s, " with ")
	left, subj, _ := strings.Cut(key, "@")
	obj, r, _ := strings.Cut(left, "#")
	t := ir.Tuple{Object: object(obj), Relation: r, Subject: subject(subj), Origin: "handwritten"}
	if conditioned {
		name, ctx, hasCtx := strings.Cut(condition, " ")
		t.Condition = &ir.TupleCondition{Name: name}
		if hasCtx {
			t.Condition.Context = context(ctx)
		}
	}
	return t
}

func tuples(ss ...string) []ir.Tuple {
	out := make([]ir.Tuple, len(ss))
	for i, s := range ss {
		out[i] = tuple(s)
	}
	return out
}

func context(s string) ir.Context {
	var c ir.Context
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		panic(err)
	}
	return c
}

func check(subj, r, obj string) ir.Query {
	s, o := subject(subj), object(obj)
	return ir.Query{Kind: "check", Subject: &s, Relation: r, Object: &o}
}

func checkCtx(subj, r, obj, ctx string) ir.Query {
	q := check(subj, r, obj)
	q.Context = context(ctx)
	return q
}

func checkWith(subj, r, obj string, contextual ...string) ir.Query {
	q := check(subj, r, obj)
	q.ContextualTuples = tuples(contextual...)
	return q
}

func checkAt(subj, r, obj, mode, token string) ir.Query {
	q := check(subj, r, obj)
	q.Consistency = &ir.Consistency{Mode: mode, TokenRef: token}
	return q
}

func batch(items ...ir.Query) ir.Query { return ir.Query{Kind: "batch_check", Items: items} }

func listObjects(subj, r, t string) ir.Query {
	s := subject(subj)
	return ir.Query{Kind: "list_objects", Subject: &s, Relation: r, ObjectType: t}
}

func streamObjects(subj, r, t string) ir.Query {
	q := listObjects(subj, r, t)
	yes := true
	q.Streaming = &yes
	return q
}

func listSubjects(obj, r, t string) ir.Query {
	o := object(obj)
	return ir.Query{Kind: "list_subjects", Object: &o, Relation: r, SubjectType: t}
}

func write(ss ...string) ir.Op  { return ir.Op{Op: "write", Tuples: tuples(ss...)} }
func remove(ss ...string) ir.Op { return ir.Op{Op: "delete", Tuples: tuples(ss...)} }
func ask(q ir.Query) ir.Op      { return ir.Op{Op: "query", Query: &q} }
func update(m ir.Module) ir.Op  { return ir.Op{Op: "update_model", Module: &m} }

// chain makes group g0 contain g1 contain ... g<n-1>.
func chain(n int) []string {
	var out []string
	for i := range n - 1 {
		out = append(out, fmt.Sprintf("group:g%d#member@group:g%d#member", i, i+1))
	}
	return out
}

func entry(id, mechanism, modelledOn, fidelity, site string, families ...string) Fault {
	return Fault{ID: id, Mechanism: mechanism, ModelledOn: modelledOn, Fidelity: fidelity,
		Site: "adapters/toy/" + site, ExpectedFamilies: families}
}

// probe fills in the trigger's expectation: query index, batch item, answers.
func (f Fault) probe(query, item int, off, on string, config map[string]any) Fault {
	if config == nil {
		config = map[string]any{}
	}
	f.Trigger = Trigger{Unit: "triggers/" + f.ID + ".unit.json", Config: config,
		ProbeQuery: query, ProbeItem: item, FaultOff: off, FaultOn: on}
	return f
}

var (
	cacheOn = map[string]any{"cache.enabled": true}
	stratA  = map[string]any{"planner.strategy": "A"}
	stratB  = map[string]any{"planner.strategy": "B"}
)

const (
	noAdvisory = "none"
	al         = "user:al"
)

func definitions() []definition {
	folderOK := withConditions(viaFolder("user with is_ok"), condOK)
	okTuples := []string{"doc:1#parent@folder:f", "folder:f#viewer@user:al with is_ok"}
	blockedByGroup := groupDoc(rel("blocked", this, "group#member"), rel("viewer", minus(this, comp("blocked")), "user"))
	deepBlock := append(chain(30), "group:g29#member@user:al", "doc:1#viewer@user:al", "doc:1#blocked@group:g0#member")

	return []definition{
		// --- decision cache ---
		{
			Fault: entry("cache_key_omits_context", "the decision-cache key leaves out the request context",
				"CVE-2026-33729", "variant", "cache.go:contextKey", "O2", "O3").
				probe(1, 0, "DENY", "ALLOW", cacheOn),
			module: folderOK, tuples: okTuples,
			queries: []ir.Query{checkCtx(al, "viewer", "doc:1", `{"x":"ok"}`), checkCtx(al, "viewer", "doc:1", `{"x":"no"}`)},
		},
		{
			Fault: entry("cache_key_narrows_context", "the key keeps only the context fields of the node's own conditions and forgets those reached through usersets and arrows",
				"CVE-2026-33729", "variant", "cache.go:cacheKey", "O2", "O3").
				probe(1, 0, "ALLOW", "DENY", cacheOn),
			module: folderOK, tuples: okTuples,
			queries: []ir.Query{checkCtx(al, "viewer", "doc:1", `{"x":"no"}`), checkCtx(al, "viewer", "doc:1", `{"x":"ok"}`)},
		},
		{
			Fault: entry("cache_key_delimiter_collision", "context strings enter the key unescaped, so a value can imitate the next field",
				"CVE-2026-33729", "direct", "cache.go:contextKey", "O2", "O3").
				probe(1, 0, "ALLOW", "COND", cacheOn),
			module: withConditions(viaFolder("user with both"), condBoth),
			tuples: []string{"doc:1#parent@folder:f", "folder:f#viewer@user:al with both"},
			queries: []ir.Query{checkCtx(al, "viewer", "doc:1", `{"a":"x,'b:'y"}`),
				checkCtx(al, "viewer", "doc:1", `{"a":"x","b":"y"}`)},
		},
		{
			Fault: entry("cache_partial_cycle_result", "the provisional result of a subproblem inside a data cycle is cached",
				"CVE-2025-46331", "direct", "topdown.go:eval", "O1", "O2", "O3").
				probe(1, 0, "ALLOW", "DENY", cacheOn),
			module: groupDoc(),
			tuples: []string{"group:g1#member@group:g2#member", "group:g1#member@group:g3#member",
				"group:g2#member@group:g1#member", "group:g3#member@user:al"},
			queries: []ir.Query{check(al, "member", "group:g1"), check(al, "member", "group:g2")},
		},
		{
			Fault: entry("cache_key_omits_contextual_condition", "contextual tuples enter the key without their condition and its context",
				"CVE-2024-56323", "direct", "cache.go:contextualKey", "O2", "O3").
				probe(1, 0, "DENY", "ALLOW", cacheOn),
			module: folderOK, tuples: okTuples[:1],
			queries: []ir.Query{
				checkWith(al, "viewer", "doc:1", `folder:f#viewer@user:al with is_ok {"x":"ok"}`),
				checkWith(al, "viewer", "doc:1", `folder:f#viewer@user:al with is_ok {"x":"no"}`),
			},
		},
		{
			Fault: entry("cache_key_list_structure_lost", "the context hash of batch and list requests flattens lists, so list boundaries are lost",
				"CVE-2026-46668", "variant", "cache.go:contextKey", "O2", "O3").
				probe(0, 1, "ALLOW", "DENY", cacheOn),
			module: withConditions(viaFolder("user with two_lists"), condTwoLists),
			tuples: []string{"doc:1#parent@folder:f", "folder:f#viewer@user:al with two_lists"},
			queries: []ir.Query{batch(checkCtx(al, "viewer", "doc:1", `{"p":["a","q"],"q":["b"]}`),
				checkCtx(al, "viewer", "doc:1", `{"p":["a"],"q":["q","b"]}`))},
		},
		{
			Fault: entry("cache_key_omits_revision", "the key leaves out the revision, so a decision outlives a write within the cache TTL",
				noAdvisory, "class", "cache.go:cacheKey", "O1", "O2", "O5").
				probe(0, 0, "DENY", "ALLOW", cacheOn),
			module: viaFolder("user"), tuples: []string{"doc:1#parent@folder:f", "folder:f#viewer@user:al"},
			ops:     []ir.Op{ask(check(al, "viewer", "doc:1")), remove("folder:f#viewer@user:al")},
			queries: []ir.Query{checkAt(al, "viewer", "doc:1", "fully_consistent", "")},
		},
		{
			Fault: entry("cache_key_drops_subject_relation", "the key renders a userset subject T:id#r like the object subject T:id",
				"CVE-2026-33729", "analogue", "cache.go:subject", "O1", "O2", "O3").
				probe(1, 0, "DENY", "ALLOW", cacheOn),
			module:  viaFolder("group", "group#member"),
			tuples:  []string{"doc:1#parent@folder:f", "folder:f#viewer@group:g#member"},
			queries: []ir.Query{check("group:g#member", "viewer", "doc:1"), check("group:g", "viewer", "doc:1")},
		},

		// --- read layer and store ---
		{
			Fault: entry("contextual_restriction_ignored", "the contextual-tuple reader does not apply the subject restriction of the wildcard read, so a contextual userset tuple passes as T:*",
				"CVE-2025-48371", "direct", "reader.go:readWildcard", "O1", "O3").
				probe(0, 0, "DENY", "ALLOW", nil),
			module:  groupDoc(rel("viewer", this, "user:*", "group#member")),
			queries: []ir.Query{checkWith(al, "viewer", "doc:1", "doc:1#viewer@group:g#member")},
		},
		{
			Fault: entry("unconditioned_wildcard_honoured", "a stored unconditioned T:* is honoured although the relation now admits T:* only with a condition",
				"CVE-2025-64751", "direct", "reader.go:readWildcard", "O3").
				probe(0, 0, "DENY", "ALLOW", nil),
			module:  withConditions(groupDoc(rel("viewer", this, "user:*")), condOK),
			tuples:  []string{"doc:1#viewer@user:*"},
			ops:     []ir.Op{update(withConditions(groupDoc(rel("viewer", this, "user:* with is_ok")), condOK))},
			queries: []ir.Query{check(al, "viewer", "doc:1"), listObjects(al, "viewer", "doc")},
		},
		{
			Fault: entry("case_insensitive_subject_id", "the point-lookup path compares subject ids case-insensitively",
				"CVE-2026-55170", "direct", "store.go:tuplesFor", "O1", "O3").
				probe(0, 0, "DENY", "ALLOW", nil),
			module: groupDoc(rel("viewer", this, "user")), tuples: []string{"doc:1#viewer@user:Al"},
			queries: []ir.Query{check(al, "viewer", "doc:1")},
		},
		{
			Fault: entry("wildcard_matches_userset_subject", "T:* also matches a userset subject T:id#r",
				"CVE-2025-48371", "analogue", "reader.go:readWildcard", "O1", "O3").
				probe(0, 0, "DENY", "ALLOW", nil),
			module: groupDoc(rel("viewer", this, "group:*")), tuples: []string{"doc:1#viewer@group:*"},
			queries: []ir.Query{check("group:g#member", "viewer", "doc:1")},
		},
		{
			Fault: entry("reverse_index_ignores_delete", "deletes do not reach the reverse index that feeds ListObjects",
				noAdvisory, "class", "store.go:reverseLive", "O1", "O3", "O5").
				probe(0, 0, "", "1", nil),
			module: groupDoc(rel("viewer", this, "user")), tuples: []string{"doc:1#viewer@user:al"},
			ops:     []ir.Op{remove("doc:1#viewer@user:al")},
			queries: []ir.Query{listObjects(al, "viewer", "doc")},
		},

		// --- request resolution and strategy A ---
		{
			Fault: entry("subtract_cycle_is_empty", "a cycle met below a subtract operand makes the operand empty",
				"CVE-2024-31452", "direct", "topdown.go:expr", "O1", "O2").
				probe(0, 0, "DENY", "ALLOW", stratA),
			module: blockedByGroup,
			tuples: []string{"doc:1#viewer@user:al", "doc:1#blocked@group:g1#member", "group:g1#member@group:g2#member",
				"group:g1#member@group:g3#member", "group:g2#member@group:g1#member", "group:g3#member@user:al"},
			queries: []ir.Query{check(al, "viewer", "doc:1")},
		},
		{
			Fault: entry("subtract_depth_error_is_empty", "a depth-limit error below a subtract operand is dropped (the d-triggers of the Stage-0 reproduction)",
				"CVE-2024-31452", "variant", "resolve.go:resolve", "O1", "O2", "O4").
				probe(0, 0, "error:resource_exhausted", "ALLOW", nil),
			module: blockedByGroup, tuples: deepBlock,
			queries: []ir.Query{check(al, "viewer", "doc:1")},
		},
		{
			Fault: entry("caveated_arrow_branch_lost", "an arrow stops after its first caveated tupleset tuple",
				"CVE-2025-49011", "direct", "topdown.go:expr", "O2").
				probe(0, 0, "ALLOW", "DENY", stratA),
			module: withConditions(model(typ("folder", rel("viewer", this, "user")),
				typ("doc", rel("owner", this, "folder with is_ok"), rel("viewer", arrow("owner", "viewer")))), condOK),
			tuples: []string{`doc:1#owner@folder:f1 with is_ok {"x":"no"}`, `doc:1#owner@folder:f2 with is_ok {"x":"ok"}`,
				"folder:f1#viewer@user:al", "folder:f2#viewer@user:al"},
			queries: []ir.Query{check(al, "viewer", "doc:1")},
		},

		// --- strategy B and planner ---
		{
			Fault: entry("strategy_b_inlines_exclusion_base", "strategy B inlines an arrow target's exclusion and keeps only the base operand",
				"CVE-2024-42473", "direct", "fixpoint.go:equation", "O1", "O2").
				probe(0, 0, "DENY", "ALLOW", stratB),
			module: model(typ("folder", rel("blocked", this, "user"), rel("viewer", minus(this, comp("blocked")), "user")),
				typ("doc", rel("parent", this, "folder"), rel("viewer", arrow("parent", "viewer")))),
			tuples:  []string{"doc:1#parent@folder:f", "folder:f#viewer@user:al", "folder:f#blocked@user:al"},
			queries: []ir.Query{check(al, "viewer", "doc:1")},
		},
		{
			Fault: entry("strategy_b_single_pass", "strategy B evaluates a cyclic component once instead of to convergence",
				"CVE-2025-46331", "analogue", "fixpoint.go:evalFixpoint", "O1", "O2").
				probe(0, 0, "ALLOW", "DENY", stratB),
			module: groupDoc(rel("staff", this, "group#member"), rel("cleared", this, "group#member"),
				rel("viewer", inter(comp("staff"), comp("cleared")))),
			tuples: []string{"doc:1#staff@group:g1#member", "doc:1#cleared@group:g2#member",
				"group:g1#member@user:al", "group:g1#member@group:g2#member", "group:g2#member@group:g1#member"},
			queries: []ir.Query{check(al, "viewer", "doc:1")},
		},
		{
			Fault: entry("planner_shape_key_omits_type", "plans are shared between equally named relations of different types, so a direct-lookup plan is used where it does not apply",
				"CVE-2024-42473", "analogue", "planner.go:shape", "O1", "O2").
				probe(1, 0, "ALLOW", "DENY", nil),
			module: viaFolder("user"), tuples: []string{"doc:1#parent@folder:f", "folder:f#viewer@user:al"},
			queries: []ir.Query{check(al, "viewer", "folder:f"), check(al, "viewer", "doc:1")},
		},

		// --- batch ---
		{
			Fault: entry("batch_drops_item_context", "BatchCheck evaluates items under the batch context only",
				"CVE-2026-34972", "variant", "batch.go:batchItemQuery", "O3").
				probe(0, 0, "ALLOW", "COND", nil),
			module: folderOK, tuples: okTuples,
			queries: []ir.Query{batch(checkCtx(al, "viewer", "doc:1", `{"x":"ok"}`))},
		},
		{
			Fault: entry("batch_dedupe_list_collision", "the within-batch dedupe key renders list elements unquoted, so [\"p,q\"] equals [\"p\",\"q\"]",
				"CVE-2026-34972", "direct", "batch.go:batchKey", "O2", "O3").
				probe(0, 1, "ALLOW", "DENY", nil),
			module: withConditions(viaFolder("user with has_p"), condHasP),
			tuples: []string{"doc:1#parent@folder:f", "folder:f#viewer@user:al with has_p"},
			queries: []ir.Query{batch(checkCtx(al, "viewer", "doc:1", `{"l":["p,q"]}`),
				checkCtx(al, "viewer", "doc:1", `{"l":["p","q"]}`))},
		},
		{
			Fault: entry("batch_dedupe_misaligned_fanout", "a duplicate batch item is given the result at its first occurrence's request position",
				"CVE-2026-34972", "variant", "batch.go:batchCheck", "O1", "O2", "O3").
				probe(0, 3, "ALLOW", "DENY", nil),
			module: groupDoc(rel("viewer", this, "user")), tuples: []string{"doc:2#viewer@user:al"},
			queries: []ir.Query{batch(check(al, "viewer", "doc:1"), check(al, "viewer", "doc:1"),
				check(al, "viewer", "doc:2"), check(al, "viewer", "doc:2"))},
		},

		// --- enumeration ---
		{
			Fault: entry("list_objects_first_entrypoint_only", "reverse expansion follows one entry point per target relation and drops the arrow branch that reaches it again",
				"GHSA-9m7r-g8hg-x3vr", "direct", "listobjects.go:reverseExpand", "O1", "O3", "O4").
				probe(0, 0, "1,2", "1", nil),
			module: model(typ("doc", rel("parent", this, "doc"), rel("viewer", this, "user"),
				rel("view", union(comp("viewer"), arrow("parent", "viewer"))))),
			tuples:  []string{"doc:1#viewer@user:al", "doc:2#parent@doc:1"},
			queries: []ir.Query{listObjects(al, "view", "doc")},
		},
		{
			Fault: entry("list_objects_intersection_unverified", "candidates of an intersection are returned without the Check they need",
				"GHSA-5278-rrxc-mgf7", "analogue", "listobjects.go:listObjects", "O1", "O3").
				probe(0, 0, "", "1", nil),
			module:  model(typ("doc", rel("a", this, "user"), rel("b", this, "user"), rel("viewer", inter(comp("a"), comp("b"))))),
			tuples:  []string{"doc:1#a@user:al"},
			queries: []ir.Query{listObjects(al, "viewer", "doc")},
		},
		{
			Fault: entry("list_objects_stream_fail_open", "the streaming pipeline returns the base value when the subtract stage fails",
				"GHSA-5278-rrxc-mgf7", "direct", "listobjects.go:verifyStaged", "O1", "O2", "O3").
				probe(0, 0, "error:resource_exhausted", "1", nil),
			module: blockedByGroup, tuples: deepBlock,
			queries: []ir.Query{streamObjects(al, "viewer", "doc")},
		},
		{
			Fault: entry("list_objects_page_boundary_drop", "the next page starts after the candidate named by the continuation token",
				"GHSA-9m7r-g8hg-x3vr", "analogue", "listobjects.go:listObjects", "O1", "O2", "O3").
				probe(0, 0, "1,2,3", "1,3", map[string]any{"list.page_size": 1}),
			module:  groupDoc(rel("viewer", this, "user")),
			tuples:  []string{"doc:1#viewer@user:al", "doc:2#viewer@user:al", "doc:3#viewer@user:al"},
			queries: []ir.Query{listObjects(al, "viewer", "doc")},
		},
		{
			Fault: entry("list_subjects_wildcard_exclusion_lost", "concrete subjects covered by a wildcard are not checked again, so exclusions do not apply to them",
				"GHSA-5278-rrxc-mgf7", "analogue", "listsubjects.go:listSubjects", "O1", "O3").
				probe(0, 0, "*", "*,bo", nil),
			module:  groupDoc(rel("blocked", this, "user"), rel("viewer", minus(this, comp("blocked")), "user:*")),
			tuples:  []string{"doc:1#viewer@user:*", "doc:1#blocked@user:bo"},
			queries: []ir.Query{listSubjects("doc:1", "viewer", "user")},
		},
		{
			Fault: entry("list_subjects_visited_key_omits_object", "forward expansion visits each relation for one object only",
				"GHSA-9m7r-g8hg-x3vr", "analogue", "listsubjects.go:forwardExpand", "O1", "O3").
				probe(0, 0, "al,bo", "al", nil),
			module: groupDoc(rel("viewer", this, "group#member")),
			tuples: []string{"doc:1#viewer@group:g1#member", "doc:1#viewer@group:g2#member",
				"group:g1#member@user:al", "group:g2#member@user:bo"},
			queries: []ir.Query{listSubjects("doc:1", "viewer", "user")},
		},

		// --- revisions ---
		{
			Fault: entry("revision_token_ignored", "an at_least_as_fresh read is served by a replica that has not caught up with the token",
				noAdvisory, "class", "engine.go:revisionFor", "O5").
				probe(0, 0, "ALLOW", "DENY", nil),
			module:  groupDoc(rel("viewer", this, "user")),
			ops:     []ir.Op{write("doc:1#viewer@user:al")},
			queries: []ir.Query{checkAt(al, "viewer", "doc:1", "at_least_as_fresh", "op:0")},
		},
		{
			Fault: entry("exact_snapshot_reads_head", "an at_exact_snapshot read runs at the head revision",
				noAdvisory, "class", "engine.go:revisionFor", "O5").
				probe(0, 0, "ALLOW", "DENY", nil),
			module:  groupDoc(rel("viewer", this, "user")),
			ops:     []ir.Op{write("doc:1#viewer@user:al"), remove("doc:1#viewer@user:al")},
			queries: []ir.Query{checkAt(al, "viewer", "doc:1", "at_exact_snapshot", "op:0")},
		},
	}
}
