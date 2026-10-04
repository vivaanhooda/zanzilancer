package semantics_test

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
	"github.com/VivaanHooda/zanzilancer/core/semantics/bruteforce"
)

var updateStage0 = flag.Bool("zl.update-stage0", false, "rewrite testdata/stage0_verdicts.txt")

// ---- tiny IR builders --------------------------------------------------------

func mod(types ...ir.TypeDef) ir.Module { return ir.Module{IRVersion: ir.IRVersion, Types: types} }

func typ(name string, rels ...ir.RelDef) ir.TypeDef {
	if rels == nil {
		rels = []ir.RelDef{}
	}
	return ir.TypeDef{Name: name, Relations: rels}
}

func rel(name string, e ir.Expr, allowed ...ir.SubjRef) ir.RelDef {
	if allowed == nil {
		allowed = []ir.SubjRef{}
	}
	return ir.RelDef{Name: name, Allowed: allowed, Expr: e}
}

func this() ir.Expr               { return ir.Expr{Op: ir.OpThis} }
func cmp(r string) ir.Expr        { return ir.Expr{Op: ir.OpComputed, Relation: r} }
func arr(ts, r string) ir.Expr    { return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: r} }
func union(a ...ir.Expr) ir.Expr  { return ir.Expr{Op: ir.OpUnion, Args: a} }
func inter(a ...ir.Expr) ir.Expr  { return ir.Expr{Op: ir.OpIntersect, Args: a} }
func excl(b, s ir.Expr) ir.Expr   { return ir.Expr{Op: ir.OpExclude, Base: &b, Subtract: &s} }
func plain(t string) ir.SubjRef   { return ir.SubjRef{Type: t} }
func us(t, r string) ir.SubjRef   { return ir.SubjRef{Type: t, Relation: r} }
func wildRef(t string) ir.SubjRef { return ir.SubjRef{Type: t, Wildcard: yes()} }

func tup(ot, oid, r string, s ir.Subject) ir.Tuple {
	return ir.Tuple{Object: ir.ObjectRef{Type: ot, ID: oid}, Relation: r, Subject: s}
}
func S(t, id string) ir.Subject    { return ir.Subject{Type: t, ID: id} }
func U(t, id, r string) ir.Subject { return ir.Subject{Type: t, ID: id, Relation: r} }
func W(t string) ir.Subject        { return ir.Subject{Type: t, Wildcard: true} }
func sp(s ir.Subject) *ir.Subject  { return &s }

// run evaluates q, checks the decision documents and the witness, and
// cross-checks with the brute force when the instance is tiny.
func run(t *testing.T, m ir.Module, g []ir.Tuple, q ir.Query) (semantics.Decision, semantics.Witness) {
	t.Helper()
	d, w, err := semantics.Evaluate(m, g, q)
	if err != nil {
		t.Fatalf("Evaluate(%s): %v", mustJSON(q), err)
	}
	for _, doc := range d.Documents() {
		if err := validateDecision(doc); err != nil {
			t.Fatalf("decision %s: %v", mustJSON(doc), err)
		}
	}
	ws, ds := []semantics.Witness{w}, []semantics.Decision{d}
	if d.API == "batch_check" {
		ws, ds = w.Batch, d.Batch
	}
	for i := range ws {
		if !ws[i].IsZero() {
			if err := validateWitness(ws[i], ds[i]); err != nil {
				t.Fatalf("witness: %v\n%s", err, mustJSON(ws[i]))
			}
		}
	}
	if bf, err := bruteforce.New(m, g); err == nil {
		if a, err := bf.Answer(q); err == nil {
			if got, want := mustJSON(project(d)), mustJSON(a); got != want {
				t.Fatalf("reference and brute force disagree on %s:\n ref   %s\n brute %s", mustJSON(q), got, want)
			}
		} else if !errors.Is(err, bruteforce.ErrTooLarge) {
			t.Fatalf("brute force: %v", err)
		}
	}
	return d, w
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// validateDecision checks the zl-decision/3 rules the reference must honour.
func validateDecision(d semantics.Decision) error {
	apis := map[string]bool{"check": true, "batch_check_item": true, "list_objects": true, "list_subjects": true, "expand": true}
	if !apis[d.API] {
		return errors.New("bad api " + d.API)
	}
	if !hex64.MatchString(d.RawSHA256) {
		return errors.New("bad raw_sha256")
	}
	enumAPI := d.API == "list_objects" || d.API == "list_subjects"
	pointAPI := d.API == "check" || d.API == "batch_check_item"
	if (d.Verdict == nil) != (d.Error != nil || !pointAPI) {
		return errors.New("verdict must be null iff error or non-point api")
	}
	if d.Error != nil {
		if d.Enum != nil || d.ExpandTree != nil {
			return errors.New("error decision carries a result")
		}
		return nil
	}
	if enumAPI != (d.Enum != nil) || (d.API == "expand") != (d.ExpandTree != nil) {
		return errors.New("result field does not match api")
	}
	if d.Enum != nil {
		if d.Enum.Items == nil || d.Enum.Pages < 1 || (d.Enum.Partiality != "complete" && d.Enum.Partiality != "limited") {
			return errors.New("bad enum")
		}
		if !sort.SliceIsSorted(d.Enum.Items, func(i, j int) bool {
			a, b := d.Enum.Items[i], d.Enum.Items[j]
			if a.Type != b.Type {
				return a.Type < b.Type
			}
			if a.ID != b.ID {
				return a.ID < b.ID
			}
			return a.Relation < b.Relation
		}) {
			return errors.New("enum items not sorted")
		}
		if d.Enum.ItemVerdicts != nil && len(d.Enum.ItemVerdicts) != len(d.Enum.Items) {
			return errors.New("item_verdicts not parallel to items")
		}
	}
	// Strict round trip: no field outside the schema.
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	for k := range m {
		switch k {
		case "api", "verdict", "error", "enum", "expand_tree", "raw_sha256":
			if k == "enum" {
				var e struct {
					Excluded []struct {
						WildcardIndex int `json:"wildcard_index"`
					} `json:"excluded"`
				}
				eb, _ := json.Marshal(m[k])
				_ = json.Unmarshal(eb, &e)
				for _, x := range e.Excluded {
					if x.WildcardIndex >= len(d.Enum.Items) || !d.Enum.Items[x.WildcardIndex].Wildcard {
						return errors.New("excluded must point at a wildcard item")
					}
				}
			}
		default:
			return errors.New("unexpected field " + k)
		}
	}
	return nil
}

func verdictOf(t *testing.T, d semantics.Decision) string {
	t.Helper()
	if d.Verdict == nil {
		t.Fatalf("no verdict in %s", mustJSON(d))
	}
	return *d.Verdict
}

func items(d semantics.Decision) string {
	var s []string
	for _, it := range d.Enum.Items {
		s = append(s, ir.SubjectString(it))
	}
	return strings.Join(s, ",")
}

// ---- tests ---------------------------------------------------------------------

func TestLattice(t *testing.T) {
	vs := []semantics.Verdict{semantics.Deny, semantics.Cond, semantics.Allow}
	for _, a := range vs {
		if semantics.Not(semantics.Not(a)) != a {
			t.Fatal("¬¬a != a")
		}
		for _, b := range vs {
			if semantics.Join(a, b) != max(a, b) || semantics.Meet(a, b) != min(a, b) {
				t.Fatal("join/meet")
			}
		}
	}
	if semantics.Not(semantics.Cond) != semantics.Cond || semantics.Not(semantics.Allow) != semantics.Deny {
		t.Fatal("negation")
	}
	if semantics.PartialArrowTargetVerdict != semantics.Deny || bruteforce.PartialTargetVerdict() != "DENY" {
		t.Fatal("arrow_target_partial must contribute DENY in both evaluators (PROPOSED, README §IR rule 2)")
	}
}

func TestStratificationRejection(t *testing.T) {
	m := mod(typ("user"), typ("document",
		rel("restricted", this(), plain("user"), us("document", "viewer")),
		rel("viewer", excl(this(), cmp("restricted")), plain("user")),
	))
	g := []ir.Tuple{tup("document", "1", "viewer", S("user", "jon")), tup("document", "1", "restricted", U("document", "1", "viewer"))}
	_, _, err := semantics.Evaluate(m, g, check(subj("user", "jon"), "viewer", obj("document", "1")))
	var nse *ir.NotStratifiedError
	if !errors.Is(err, semantics.ErrNotStratified) || !errors.As(err, &nse) || len(nse.SCC) != 2 {
		t.Fatalf("want ErrNotStratified with the 2-relation SCC, got %v", err)
	}
	if _, err := bruteforce.New(m, g); !errors.Is(err, bruteforce.ErrNotStratified) {
		t.Fatalf("brute force must refuse too: %v", err)
	}
	ev, _ := semantics.NewEvaluator(m, g, semantics.Options{})
	if _, err := ev.Check(S("user", "jon"), ir.RelKey{Type: "document", Relation: "viewer"}, "1"); !errors.Is(err, semantics.ErrNotStratified) {
		t.Fatal("Check must refuse too")
	}
}

func groupModule() ir.Module {
	return mod(typ("user"),
		typ("group", rel("member", this(), plain("user"), us("group", "member"))),
		typ("doc", rel("viewer", this(), us("group", "member"), wildRef("user"), plain("user"))))
}

func TestNestedGroupDepth3(t *testing.T) {
	m := groupModule()
	g := []ir.Tuple{
		tup("group", "g1", "member", S("user", "alice")),
		tup("group", "g2", "member", U("group", "g1", "member")),
		tup("group", "g3", "member", U("group", "g2", "member")),
		tup("group", "g1", "member", U("group", "g3", "member")), // closes a cycle g1 -> g3 -> g2 -> g1
		tup("doc", "d", "viewer", U("group", "g3", "member")),
	}
	d, w := run(t, m, g, check(subj("user", "alice"), "viewer", obj("doc", "d")))
	if verdictOf(t, d) != "ALLOW" {
		t.Fatal("alice reaches doc:d through g3 <- g2 <- g1")
	}
	// The witness walks the three membership levels down to alice's tuple.
	ids := map[string]bool{}
	for _, n := range w.Nodes {
		ids[n.ID] = true
	}
	for _, want := range []string{
		"rel:group:g3#member@user:alice", "rel:group:g2#member@user:alice", "rel:group:g1#member@user:alice",
		"tuple:group:g1#member@user:alice",
	} {
		if !ids[want] {
			t.Fatalf("witness lacks %s:\n%s", want, mustJSON(w))
		}
	}
	// The cycle alone supports nobody: least fixpoint DENY.
	d, _ = run(t, m, g, check(subj("user", "bob"), "viewer", obj("doc", "d")))
	if verdictOf(t, d) != "DENY" {
		t.Fatal("bob is not in any group")
	}
	d, _ = run(t, m, g, ir.Query{Kind: "list_objects", Subject: subj("user", "alice"), Relation: "member", ObjectType: "group"})
	if items(d) != "group:g1,group:g2,group:g3" {
		t.Fatalf("alice is in all three groups via the cycle: %s", items(d))
	}
}

func TestWildcardVersusFreshSubject(t *testing.T) {
	m := groupModule()
	g := []ir.Tuple{tup("doc", "d", "viewer", W("user")), tup("group", "g1", "member", S("user", "alice"))}
	for _, c := range []struct {
		s    ir.Subject
		want string
	}{
		{S("user", "never_seen"), "ALLOW"},   // wildcard matches any concrete user
		{S("user", "alice"), "ALLOW"},        // also one that occurs in G
		{W("user"), "ALLOW"},                 // T:* queried directly matches the T:* tuple
		{U("group", "g1", "member"), "DENY"}, // a userset is not matched by user:*
		{S("group", "g1"), "DENY"},           // other type
	} {
		d, _ := run(t, m, g, check(sp(c.s), "viewer", obj("doc", "d")))
		if verdictOf(t, d) != c.want {
			t.Errorf("check(%s, viewer, doc:d) = %s, want %s", ir.SubjectString(c.s), *d.Verdict, c.want)
		}
	}
}

func TestUsersetSubjects(t *testing.T) {
	m := groupModule()
	g := []ir.Tuple{
		tup("doc", "d", "viewer", U("group", "g2", "member")),
		tup("group", "g2", "member", U("group", "g1", "member")),
		tup("group", "g1", "member", S("user", "alice")),
	}
	for _, c := range []struct {
		s    ir.Subject
		want string
	}{
		{U("group", "g2", "member"), "ALLOW"}, // exactly the stored userset
		{U("group", "g1", "member"), "ALLOW"}, // nested: g1#member is a member of g2
		{U("group", "g3", "member"), "DENY"},
		{S("user", "alice"), "ALLOW"},
	} {
		d, _ := run(t, m, g, check(sp(c.s), "viewer", obj("doc", "d")))
		if verdictOf(t, d) != c.want {
			t.Errorf("check(%s) = %s, want %s", ir.SubjectString(c.s), *d.Verdict, c.want)
		}
	}
	d, _ := run(t, m, g, ir.Query{Kind: "list_subjects", Object: obj("doc", "d"), Relation: "viewer", SubjectType: "group", SubjectRelation: "member"})
	if items(d) != "group:g1#member,group:g2#member" {
		t.Fatalf("userset list_subjects: %s", items(d))
	}
}

func TestExclusionUnderArrow(t *testing.T) {
	m := mod(typ("user"),
		typ("folder", rel("blocked", this(), plain("user")), rel("viewer", excl(this(), cmp("blocked")), plain("user"))),
		typ("doc", rel("parent", this(), plain("folder")), rel("viewer", arr("parent", "viewer"))))
	g := []ir.Tuple{
		tup("doc", "d", "parent", S("folder", "f")),
		tup("folder", "f", "viewer", S("user", "alice")), tup("folder", "f", "viewer", S("user", "bob")),
		tup("folder", "f", "blocked", S("user", "bob")),
	}
	if d, _ := run(t, m, g, check(subj("user", "alice"), "viewer", obj("doc", "d"))); verdictOf(t, d) != "ALLOW" {
		t.Fatal("alice")
	}
	d, w := run(t, m, g, check(subj("user", "bob"), "viewer", obj("doc", "d")))
	if verdictOf(t, d) != "DENY" {
		t.Fatal("bob is blocked on the parent folder")
	}
	// The DENY witness names the ALLOW subtract derivation (bob's block tuple).
	found := false
	for _, n := range w.Nodes {
		found = found || n.ID == "tuple:folder:f#blocked@user:bob"
	}
	if !found {
		t.Fatalf("witness must show the blocking tuple:\n%s", mustJSON(w))
	}
}

func TestIntersectionWithEmptyBranch(t *testing.T) {
	m := mod(typ("user"), typ("doc",
		rel("approved", this(), plain("user")),
		rel("viewer", inter(this(), cmp("approved")), plain("user"))))
	g := []ir.Tuple{tup("doc", "d", "viewer", S("user", "alice"))}
	d, w := run(t, m, g, check(subj("user", "alice"), "viewer", obj("doc", "d")))
	if verdictOf(t, d) != "DENY" {
		t.Fatal("approved is empty, so the intersection is empty")
	}
	var failed []string
	for _, n := range w.Nodes {
		if n.Kind == semantics.KindFailed {
			failed = append(failed, n.Label)
		}
	}
	if len(failed) != 1 || !strings.Contains(failed[0], "doc:d#approved") {
		t.Fatalf("exactly the empty branch should fail: %v", failed)
	}
}

func TestListSubjectsWildcardReporting(t *testing.T) {
	m := mod(typ("user"), typ("doc",
		rel("banned", this(), plain("user")),
		rel("viewer", excl(this(), cmp("banned")), plain("user"), wildRef("user"))))
	g := []ir.Tuple{
		tup("doc", "d", "viewer", W("user")), tup("doc", "d", "viewer", S("user", "alice")),
		tup("doc", "d", "banned", S("user", "bob")), tup("doc", "e", "viewer", S("user", "carol")),
	}
	d, w := run(t, m, g, ir.Query{Kind: "list_subjects", Object: obj("doc", "d"), Relation: "viewer", SubjectType: "user"})
	// user:* is a distinct item (the fresh probe is allowed); alice and carol are
	// enumerated candidates; bob is excluded.
	if items(d) != "user:*,user:alice,user:carol" {
		t.Fatalf("items: %s", items(d))
	}
	// v3 enum.excluded: bob is a concrete candidate of the wildcard's type
	// whose verdict is DENY, so he is excluded from user:* (items[0]).
	if got := mustJSON(d.Enum.Excluded); got != `[{"wildcard_index":0,"subjects":[{"type":"user","id":"bob"}]}]` {
		t.Fatalf("excluded: %s", got)
	}
	probe := false
	for _, e := range w.Edges {
		probe = probe || e.Label == "wildcard_probe"
	}
	if !probe {
		t.Fatal("witness must show the fresh-subject probe")
	}
	// No wildcard tuple: the fresh probe is DENY and no wildcard item appears.
	d, _ = run(t, m, g[1:], ir.Query{Kind: "list_subjects", Object: obj("doc", "d"), Relation: "viewer", SubjectType: "user"})
	if items(d) != "user:alice" || d.Enum.Excluded != nil {
		t.Fatalf("items without wildcard: %s (no wildcard item, so no excluded)", mustJSON(d.Enum))
	}
	// A limit that keeps the wildcard item keeps its exclusions.
	one := 1
	d, _ = run(t, m, g, ir.Query{Kind: "list_subjects", Object: obj("doc", "d"), Relation: "viewer", SubjectType: "user", Limit: &one})
	if items(d) != "user:*" || len(d.Enum.Excluded) != 1 || d.Enum.Partiality != "limited" {
		t.Fatalf("limited: %s", mustJSON(d.Enum))
	}
}

// TestReflexiveUsersetIsDeny: check(doc:1#viewer, viewer, doc:1) is DENY in
// the reference (v3 README rule 7); engines answering ALLOW declare the
// reflexive_userset profile relaxation.
func TestReflexiveUsersetIsDeny(t *testing.T) {
	m := mod(typ("user"), typ("doc", rel("viewer", this(), plain("user"), us("doc", "viewer"))))
	g := []ir.Tuple{tup("doc", "1", "viewer", S("user", "a"))}
	if d, _ := run(t, m, g, check(sp(U("doc", "1", "viewer")), "viewer", obj("doc", "1"))); verdictOf(t, d) != "DENY" {
		t.Fatal("reflexive userset must be DENY")
	}
}

// TestCVE202431452StratifiedShape is the regression test for the class of
// CVE-2024-31452 (OpenFGA v1.5.2: a cycle met while resolving the subtract
// side of an exclusion was taken as "nothing to subtract", failing open).
//
// The legal (stratified) form of that shape: doc#viewer subtracts
// folder#blocked through an arrow. folder#blocked is recursive over the
// folder hierarchy, so it sits in a lower stratum with a cycle of its own.
// The tuples make the hierarchy itself cyclic (f1 -> f2 -> f1).
//
// Hand derivation of the least fixpoint for s = user:jon:
//
//	blocked(f2) ⊒ this: f2#blocked@user:jon                      = ALLOW
//	blocked(f1) ⊒ arrow parent: f1#parent@folder:f2, blocked(f2) = ALLOW
//	(blocked(f2) ⊒ blocked(f1) through the cycle adds nothing new.)
//	viewer(d)   = this(d) ⊓ ¬ arrow(parent->blocked)(d)
//	            = ALLOW ⊓ ¬ blocked(f1) = ALLOW ⊓ DENY            = DENY
//
// An engine that starts at blocked(f1), walks to f2 and back to f1, and
// treats meeting f1 again as "nothing to subtract" answers ALLOW: that is
// the bug. For s = user:amy (not blocked anywhere) the cycle holds no
// support, so blocked(f1) = blocked(f2) = DENY (least fixpoint) and
// viewer(d) = ALLOW ⊓ ¬DENY = ALLOW.
func TestCVE202431452StratifiedShape(t *testing.T) {
	m := mod(typ("user"),
		typ("folder",
			rel("blocked", union(this(), arr("parent", "blocked")), plain("user")),
			rel("parent", this(), plain("folder"))),
		typ("doc",
			rel("parent", this(), plain("folder")),
			rel("viewer", excl(this(), arr("parent", "blocked")), plain("user"))))
	if _, err := ir.Stratify(m); err != nil {
		t.Fatalf("the shape must be stratified: %v", err)
	}
	g := []ir.Tuple{
		tup("folder", "f1", "parent", S("folder", "f2")),
		tup("folder", "f2", "parent", S("folder", "f1")),
		tup("folder", "f2", "blocked", S("user", "jon")),
		tup("doc", "d", "parent", S("folder", "f1")),
		tup("doc", "d", "viewer", S("user", "jon")),
		tup("doc", "d", "viewer", S("user", "amy")),
	}
	d, w := run(t, m, g, check(subj("user", "jon"), "viewer", obj("doc", "d")))
	if verdictOf(t, d) != "DENY" {
		t.Fatal("jon is blocked through the cyclic hierarchy: least fixpoint DENY")
	}
	if !strings.Contains(mustJSON(w), "tuple:folder:f2#blocked@user:jon") {
		t.Fatal("the DENY witness must reach the blocking tuple on the far side of the cycle")
	}
	d, _ = run(t, m, g, check(subj("user", "amy"), "viewer", obj("doc", "d")))
	if verdictOf(t, d) != "ALLOW" {
		t.Fatal("amy is not blocked: the cycle supports nothing to subtract")
	}
	d, _ = run(t, m, g, ir.Query{Kind: "list_objects", Subject: subj("user", "jon"), Relation: "viewer", ObjectType: "doc"})
	if items(d) != "" {
		t.Fatalf("list_objects must agree with check: %s", items(d))
	}
	// The mutant that implements the bug is caught on exactly this instance.
	restore := semantics.SetMutant(7)
	d, _, _ = semantics.Evaluate(m, g, check(subj("user", "jon"), "viewer", obj("doc", "d")))
	restore()
	if *d.Verdict != "ALLOW" {
		t.Fatal("the CVE mutant should fail open here")
	}
}

func TestPartialTargetDeny(t *testing.T) {
	m := mod(typ("user"),
		typ("folder", rel("viewer", this(), plain("user"))),
		typ("team"),
		typ("doc", rel("parent", this(), plain("folder"), plain("team")), rel("viewer", arr("parent", "viewer"))))
	if _, fs := ir.Typecheck(m, ir.Strict); len(fs) != 1 || fs[0] != ir.FeatArrowTargetPartial {
		t.Fatalf("features: %v", fs)
	}
	g := []ir.Tuple{
		tup("doc", "d", "parent", S("team", "t")), tup("doc", "d", "parent", S("folder", "f")),
		tup("folder", "f", "viewer", S("user", "alice")),
	}
	d, w := run(t, m, g, check(subj("user", "bob"), "viewer", obj("doc", "d")))
	if verdictOf(t, d) != "DENY" || !strings.Contains(mustJSON(w), "arrow_target_partial") {
		t.Fatalf("team has no viewer: that branch contributes DENY, shown as a failed leaf\n%s", mustJSON(w))
	}
	if d, _ := run(t, m, g, check(subj("user", "alice"), "viewer", obj("doc", "d"))); verdictOf(t, d) != "ALLOW" {
		t.Fatal("the folder branch still works")
	}
	d, _ = run(t, m, g, ir.Query{Kind: "expand", Object: obj("doc", "d"), Relation: "viewer"})
	if got := mustJSON(d.ExpandTree); got != `{"kind":"leaf_tupleset","object":{"type":"doc","id":"d"},"relation":"parent","children":[{"kind":"leaf_computed","object":{"type":"folder","id":"f"},"relation":"viewer"}]}` {
		t.Fatalf("expand omits the partial target: %s", got)
	}
}

// TestArrowOverUsersetTupleset: v3 defines arrow_tupleset_userset with
// SpiceDB semantics. For a tupleset tuple doc:d#parent@group:g#member, the
// subject's relation is dropped and r' is evaluated on group:g.
func TestArrowOverUsersetTupleset(t *testing.T) {
	m := mod(typ("user"),
		typ("group", rel("member", this(), plain("user")), rel("owner", this(), plain("user"))),
		typ("doc",
			rel("parent", this(), us("group", "member"), plain("group")),
			rel("viewer", arr("parent", "owner")),
			rel("editor", this(), plain("user")),
			rel("reader", union(cmp("viewer"), cmp("editor")))))
	if vs, fs := ir.Typecheck(m, ir.Strict); len(fs) != 1 || fs[0] != ir.FeatArrowTuplesetUserset || len(vs) != 1 {
		t.Fatalf("strict: %v %v", vs, fs)
	}
	if vs, _ := ir.Typecheck(m, ir.Extended); len(vs) != 0 {
		t.Fatalf("extended: %v", vs)
	}
	g := []ir.Tuple{
		tup("doc", "d", "parent", U("group", "g", "member")),
		tup("group", "g", "owner", S("user", "own")),
		tup("group", "g", "member", S("user", "mem")),
		tup("doc", "d", "editor", S("user", "ed")),
	}
	for _, c := range []struct {
		s, rel, want string
	}{
		{"own", "viewer", "ALLOW"}, // owner of group:g: the #member is dropped
		{"mem", "viewer", "DENY"},  // membership of the userset is irrelevant
		{"own", "reader", "ALLOW"},
		{"ed", "reader", "ALLOW"},
		{"ed", "viewer", "DENY"},
	} {
		d, w := run(t, m, g, check(subj("user", c.s), c.rel, obj("doc", "d")))
		if verdictOf(t, d) != c.want {
			t.Errorf("check(user:%s, %s, doc:d) = %s, want %s\n%s", c.s, c.rel, *d.Verdict, c.want, mustJSON(w))
		}
	}
	d, _ := run(t, m, g, ir.Query{Kind: "list_objects", Subject: subj("user", "own"), Relation: "viewer", ObjectType: "doc"})
	if items(d) != "doc:d" {
		t.Fatalf("list_objects: %s", items(d))
	}
	d, _ = run(t, m, g, ir.Query{Kind: "expand", Object: obj("doc", "d"), Relation: "viewer"})
	if got := mustJSON(d.ExpandTree); got != `{"kind":"leaf_tupleset","object":{"type":"doc","id":"d"},"relation":"parent","children":[{"kind":"leaf_computed","object":{"type":"group","id":"g"},"relation":"owner"}]}` {
		t.Fatalf("expand: %s", got)
	}
	// Mutant 8 (expand the userset instead of dropping the relation) gets the
	// owner wrong: g#member's members are users, which have no owner.
	restore := semantics.SetMutant(8)
	d, _, _ = semantics.Evaluate(m, g, check(subj("user", "own"), "viewer", obj("doc", "d")))
	restore()
	if *d.Verdict != "DENY" {
		t.Fatal("mutant 8 should differ here")
	}
	ev, _ := semantics.NewEvaluator(m, g, semantics.Options{})
	if len(ev.Features()) != 1 || ev.Features()[0] != ir.FeatArrowTuplesetUserset {
		t.Fatalf("features: %v", ev.Features())
	}
}

// TestWildcardTuplesetRejected: removed in v3, ill-formed in every tier.
func TestWildcardTuplesetRejected(t *testing.T) {
	m := mod(typ("user"),
		typ("group", rel("member", this(), plain("user"))),
		typ("doc", rel("parent", this(), wildRef("group")), rel("viewer", arr("parent", "member"))))
	for _, mode := range []ir.Mode{ir.Strict, ir.Extended} {
		vs, _ := ir.Typecheck(m, mode)
		if len(vs) == 0 || !strings.Contains(vs[0].String(), "wildcard") {
			t.Fatalf("mode %d: %v", mode, vs)
		}
	}
	_, _, err := semantics.Evaluate(m, []ir.Tuple{tup("doc", "d", "parent", W("group"))}, check(subj("user", "a"), "viewer", obj("doc", "d")))
	if !errors.Is(err, semantics.ErrIllFormed) {
		t.Fatalf("want ErrIllFormed, got %v", err)
	}
}

// TestStage0Units evaluates the CVE reproduction units and checks the reference
// against each witness_target. The module version is relabelled to the
// current IR version in memory, so the test runs on the files before and
// after their migration.
func TestStage0Units(t *testing.T) {
	want := map[string]string{
		"cve-2024-31452/unit.json":          "not_stratified",
		"cve-2024-31452/unit_depth_d1.json": "DENY",
		"cve-2024-31452/unit_depth_d2.json": "DENY",
		"cve-2026-33729/unit.json":          "COND",  // conditions not evaluated (condition support is not built yet): conditioned tuple => COND
		"ghsa-9m7r-g8hg-x3vr/unit.json":     "ALLOW", // arrow over a userset tupleset: defined in v3 (v2: unsupported_feature)
	}
	for p, w := range want {
		raw, err := os.ReadFile(filepath.Join("../../bench/authzbugbench/stage0", p))
		if err != nil {
			t.Fatal(err)
		}
		var u stage0Unit
		if err := json.Unmarshal(raw, &u); err != nil {
			t.Fatal(err)
		}
		got := stage0Result(u, u.Provenance.WitnessTarget.QueryIndex)
		if got != w {
			t.Errorf("%s: got %s, want %s (witness_target %s)", p, got, w, u.Provenance.WitnessTarget.Verdict)
		}
	}
}

type stage0Unit struct {
	Module     ir.Module  `json:"module"`
	Tuples     []ir.Tuple `json:"tuples"`
	Queries    []ir.Query `json:"queries"`
	Provenance struct {
		WitnessTarget ir.WitnessTarget `json:"witness_target"`
	} `json:"provenance"`
}

// stage0Result renders the reference's answer to query qi of u.
func stage0Result(u stage0Unit, qi int) string {
	u.Module.IRVersion = ir.IRVersion
	d, _, err := semantics.Evaluate(u.Module, u.Tuples, u.Queries[qi])
	switch {
	case errors.Is(err, semantics.ErrNotStratified):
		return "not_stratified"
	case errors.Is(err, semantics.ErrIllFormed):
		return "ill_formed"
	case err != nil:
		return "error: " + err.Error()
	}
	var parts []string
	for _, doc := range d.Documents() {
		switch {
		case doc.Error != nil:
			parts = append(parts, doc.Error.Class)
		case doc.Verdict != nil:
			parts = append(parts, *doc.Verdict)
		case doc.Enum != nil:
			parts = append(parts, "["+items(doc)+"]")
		default:
			parts = append(parts, "expand")
		}
	}
	return strings.Join(parts, " ")
}

// TestStage0Verdicts records the reference answer to every query of every
// Stage-0 unit (golden: testdata/stage0_verdicts.txt, -zl.update-stage0).
func TestStage0Verdicts(t *testing.T) {
	var paths []string
	for _, g := range []string{"../../bench/authzbugbench/stage0/*/unit*.json", "../../bench/stage0/nasty/*.unit.json", "../../bench/stage0/nasty/probes/*.unit.json"} {
		ps, _ := filepath.Glob(g)
		paths = append(paths, ps...)
	}
	sort.Strings(paths)
	var b strings.Builder
	b.WriteString("# reference answer per query of each Stage-0 unit: path | query_index | kind | result\n")
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var u stage0Unit
		if err := json.Unmarshal(raw, &u); err != nil {
			t.Fatal(err)
		}
		for i, q := range u.Queries {
			fmt.Fprintf(&b, "%s | %d | %s | %s\n", strings.TrimPrefix(filepath.ToSlash(p), "../../"), i, q.Kind, stage0Result(u, i))
		}
	}
	const path = "testdata/stage0_verdicts.txt"
	if *updateStage0 {
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != b.String() {
		t.Fatalf("Stage-0 verdicts changed:\n%s", b.String())
	}
}

func TestDeterminismAndTupleOrder(t *testing.T) {
	for seed := uint64(1); seed <= 60; seed++ {
		inst := genInstance(newPCG(seed), genOpts{})
		qs := queries(inst)
		rev := append([]ir.Tuple(nil), inst.g...)
		for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
			rev[i], rev[j] = rev[j], rev[i]
		}
		e1, err := semantics.NewEvaluator(inst.m, inst.g, semantics.Options{})
		if err != nil {
			t.Fatal(err)
		}
		e2, _ := semantics.NewEvaluator(inst.m, rev, semantics.Options{})
		for _, q := range qs[:min(len(qs), 80)] {
			d1, w1, _ := e1.Evaluate(q)
			d2, w2, _ := e2.Evaluate(q)
			d3, w3, _ := semantics.Evaluate(inst.m, inst.g, q) // cold evaluator
			if mustJSON(d1) != mustJSON(d2) || mustJSON(w1) != mustJSON(w2) || mustJSON(d1) != mustJSON(d3) || mustJSON(w1) != mustJSON(w3) {
				t.Fatalf("seed %d: non-deterministic result for %s", seed, mustJSON(q))
			}
		}
	}
}

func TestQueryErrorsAndOptions(t *testing.T) {
	m := groupModule()
	g := []ir.Tuple{tup("doc", "d", "viewer", S("user", "a"))}
	ev, err := semantics.NewEvaluator(m, g, semantics.Options{NoWitness: true})
	if err != nil {
		t.Fatal(err)
	}
	bad := []ir.Query{
		{Kind: "nope"},
		check(nil, "viewer", obj("doc", "d")),
		check(subj("ghost", "x"), "viewer", obj("doc", "d")),
		check(subj("user", ""), "viewer", obj("doc", "d")),
		check(&ir.Subject{Type: "user", Wildcard: true, ID: "x"}, "viewer", obj("doc", "d")),
		check(sp(U("group", "g", "nope")), "viewer", obj("doc", "d")),
		check(subj("user", "a"), "viewer", nil),
		check(subj("user", "a"), "nope", obj("doc", "d")),
		check(subj("user", "a"), "viewer", obj("ghost", "d")),
		{Kind: "batch_check"},
		{Kind: "list_objects", Subject: nil, Relation: "viewer", ObjectType: "doc"},
		{Kind: "list_objects", Subject: subj("user", "a"), Relation: "nope", ObjectType: "doc"},
		{Kind: "list_subjects", Relation: "viewer", SubjectType: "user"},
		{Kind: "list_subjects", Object: obj("doc", "d"), Relation: "nope", SubjectType: "user"},
		{Kind: "list_subjects", Object: obj("doc", "d"), Relation: "viewer", SubjectType: "ghost"},
		{Kind: "list_subjects", Object: obj("doc", "d"), Relation: "viewer", SubjectType: "group", SubjectRelation: "nope"},
		{Kind: "expand", Relation: "viewer"},
		{Kind: "expand", Object: obj("doc", "d"), Relation: "nope"},
	}
	for _, q := range bad {
		d, w, err := ev.Evaluate(q)
		if err != nil {
			t.Fatal(err)
		}
		doc := d.Documents()[0]
		if doc.Error == nil || doc.Error.Class != semantics.ClassInvalidInput || !w.IsZero() {
			t.Fatalf("%s: want invalid_input, got %s", mustJSON(q), mustJSON(doc))
		}
		if err := validateDecision(doc); err != nil {
			t.Fatal(err)
		}
	}
	d, w, _ := ev.Evaluate(check(subj("user", "a"), "viewer", obj("doc", "d")))
	if *d.Verdict != "ALLOW" || !w.IsZero() {
		t.Fatal("NoWitness")
	}
	for _, q := range []ir.Query{
		{Kind: "list_objects", Subject: subj("user", "a"), Relation: "viewer", ObjectType: "doc"},
		{Kind: "list_subjects", Object: obj("doc", "d"), Relation: "viewer", SubjectType: "user"},
	} {
		if _, w, _ := ev.Evaluate(q); !w.IsZero() {
			t.Fatal("NoWitness for enumerations")
		}
	}
	if v, err := ev.Check(S("user", "a"), ir.RelKey{Type: "doc", Relation: "viewer"}, "d"); err != nil || v != semantics.Allow {
		t.Fatal("Check")
	}
	if _, err := ev.Check(S("user", "a"), ir.RelKey{Type: "doc", Relation: "zz"}, "d"); err == nil {
		t.Fatal("Check on unknown relation")
	}
	// Ill-formed inputs are Go errors.
	if _, err := semantics.NewEvaluator(m, []ir.Tuple{tup("doc", "d", "viewer", S("group", "g"))}, semantics.Options{}); !errors.Is(err, semantics.ErrIllFormed) || !strings.Contains(err.Error(), "not in allowed") {
		t.Fatalf("ill-formed tuples: %v", err)
	}
	var many []ir.Tuple
	for range 7 {
		many = append(many, tup("doc", "d", "viewer", S("group", "g")))
	}
	if _, err := semantics.NewEvaluator(m, many, semantics.Options{}); err == nil || !strings.Contains(err.Error(), "more") {
		t.Fatalf("long error list: %v", err)
	}
	if _, _, err := semantics.Evaluate(mod(typ("x", rel("r", this()))), nil, ir.Query{Kind: "check"}); !errors.Is(err, semantics.ErrIllFormed) {
		t.Fatal("ill-formed module")
	}
}

func TestContextualTuplesLimitsAndCond(t *testing.T) {
	m := groupModule()
	m.Conditions = []ir.CondDef{{Name: "c", Params: []ir.CondParam{}, Body: ir.BoolExpr{Lit: json.RawMessage("true")}}}
	m.Types[2].Relations[0].Allowed = append(m.Types[2].Relations[0].Allowed, ir.SubjRef{Type: "user", Condition: "c"})
	g := []ir.Tuple{
		tup("doc", "a", "viewer", S("user", "u")), tup("doc", "b", "viewer", S("user", "u")), tup("doc", "c", "viewer", S("user", "u")),
	}
	condT := tup("doc", "z", "viewer", S("user", "u"))
	condT.Condition = &ir.TupleCondition{Name: "c"}
	g = append(g, condT)
	lim, ps := 2, 1
	d, _ := run(t, m, g, ir.Query{Kind: "list_objects", Subject: subj("user", "u"), Relation: "viewer", ObjectType: "doc", Limit: &lim, PageSize: &ps})
	if items(d) != "doc:a,doc:b" || d.Enum.Partiality != "limited" || d.Enum.Pages != 2 || d.Enum.ItemVerdicts != nil {
		t.Fatalf("limit: %s", mustJSON(d))
	}
	d, _ = run(t, m, g, ir.Query{Kind: "list_objects", Subject: subj("user", "u"), Relation: "viewer", ObjectType: "doc"})
	if d.Enum.Partiality != "complete" || strings.Join(d.Enum.ItemVerdicts, ",") != "ALLOW,ALLOW,ALLOW,COND" {
		t.Fatalf("COND items: %s", mustJSON(d))
	}
	d, w := run(t, m, g, check(subj("user", "u"), "viewer", obj("doc", "z")))
	if *d.Verdict != "COND" || !strings.Contains(mustJSON(w), "[condition c]") {
		t.Fatalf("conditioned tuple => COND: %s", mustJSON(w))
	}
	// Contextual tuples join G for one query only.
	ct := []ir.Tuple{tup("doc", "n", "viewer", S("user", "v"))}
	q := check(subj("user", "v"), "viewer", obj("doc", "n"))
	q.ContextualTuples = ct
	ev, _ := semantics.NewEvaluator(m, g, semantics.Options{})
	if d, _, _ := ev.Evaluate(q); *d.Verdict != "ALLOW" {
		t.Fatal("contextual tuple ignored")
	}
	if d, _, _ := ev.Evaluate(check(subj("user", "v"), "viewer", obj("doc", "n"))); *d.Verdict != "DENY" {
		t.Fatal("contextual tuple leaked into G")
	}
	item := check(subj("user", "v"), "viewer", obj("doc", "n"))
	item.ContextualTuples = ct
	d, _, _ = ev.Evaluate(ir.Query{Kind: "batch_check", Items: []ir.Query{item, check(subj("user", "v"), "viewer", obj("doc", "n"))}})
	if *d.Batch[0].Verdict != "ALLOW" || *d.Batch[1].Verdict != "DENY" || d.Batch[0].API != "batch_check_item" {
		t.Fatalf("per-item contextual tuples: %s", mustJSON(d.Batch))
	}
	bad := q
	bad.ContextualTuples = []ir.Tuple{tup("doc", "n", "nope", S("user", "v"))}
	if _, _, err := ev.Evaluate(bad); !errors.Is(err, semantics.ErrIllFormed) {
		t.Fatal("ill-formed contextual tuple")
	}
	bi := item
	bi.ContextualTuples = bad.ContextualTuples
	if _, _, err := ev.Evaluate(ir.Query{Kind: "batch_check", Items: []ir.Query{bi}}); !errors.Is(err, semantics.ErrIllFormed) {
		t.Fatal("ill-formed contextual tuple in a batch item")
	}
	if ev.FreshID("user") != "zl_fresh" {
		t.Fatal("fresh id")
	}
	g2 := []ir.Tuple{tup("doc", "a", "viewer", S("user", "zl_fresh"))}
	ev2, _ := semantics.NewEvaluator(m, g2, semantics.Options{})
	if ev2.FreshID("user") != "zl_fresh_" {
		t.Fatal("fresh id must avoid ids in G")
	}
}

func TestExpandShapes(t *testing.T) {
	m := mod(typ("user"),
		typ("folder", rel("viewer", this(), plain("user"))),
		typ("doc",
			rel("parent", this(), plain("folder")),
			rel("owner", this(), plain("user")),
			rel("viewer", excl(union(this(), cmp("owner"), arr("parent", "viewer")), inter(cmp("owner"), ir.Expr{Op: ir.OpNil})), plain("user"), wildRef("user"))))
	g := []ir.Tuple{
		tup("doc", "d", "viewer", S("user", "b")), tup("doc", "d", "viewer", W("user")), tup("doc", "d", "viewer", S("user", "a")),
		tup("doc", "d", "parent", S("folder", "f2")), tup("doc", "d", "parent", S("folder", "f1")),
	}
	d, _ := run(t, m, g, ir.Query{Kind: "expand", Object: obj("doc", "d"), Relation: "viewer"})
	want := `{"kind":"exclude","children":[{"kind":"union","children":[` +
		`{"kind":"leaf_subjects","object":{"type":"doc","id":"d"},"relation":"viewer","subjects":[{"type":"user","wildcard":true},{"type":"user","id":"a"},{"type":"user","id":"b"}]},` +
		`{"kind":"leaf_computed","object":{"type":"doc","id":"d"},"relation":"owner"},` +
		`{"kind":"leaf_tupleset","object":{"type":"doc","id":"d"},"relation":"parent","children":[{"kind":"leaf_computed","object":{"type":"folder","id":"f1"},"relation":"viewer"},{"kind":"leaf_computed","object":{"type":"folder","id":"f2"},"relation":"viewer"}]}]},` +
		`{"kind":"intersect","children":[{"kind":"leaf_computed","object":{"type":"doc","id":"d"},"relation":"owner"},{"kind":"union","children":[]}]}]}`
	if got := mustJSON(d.ExpandTree); got != want {
		t.Fatalf("expand:\n got %s\nwant %s", got, want)
	}
	d, _ = run(t, m, g, ir.Query{Kind: "expand", Object: obj("doc", "none"), Relation: "owner"})
	if got := mustJSON(d.ExpandTree); got != `{"kind":"leaf_subjects","object":{"type":"doc","id":"none"},"relation":"owner","subjects":[]}` {
		t.Fatalf("empty leaf: %s", got)
	}
}

func TestWitnessExportGolden(t *testing.T) {
	m := mod(typ("user"),
		typ("folder", rel("viewer", this(), plain("user"))),
		typ("doc", rel("parent", this(), plain("folder")), rel("viewer", union(this(), arr("parent", "viewer")), plain("user"))))
	g := []ir.Tuple{tup("doc", "d", "parent", S("folder", "f")), tup("folder", "f", "viewer", S("user", "a"))}
	_, w := run(t, m, g, check(subj("user", "a"), "viewer", obj("doc", "d")))
	got, err := w.Export()
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"root":"rel:doc:d#viewer@user:a","nodes":[` +
		`{"id":"rel:doc:d#viewer@user:a","kind":"expr","label":"doc:d#viewer","verdict":"ALLOW","expr_op":"relation","object":"doc:d","subject":"user:a"},` +
		`{"id":"rel:doc:d#viewer@user:a/e","kind":"expr","label":"union","verdict":"ALLOW","expr_op":"union","object":"doc:d","subject":"user:a"},` +
		`{"id":"rel:doc:d#viewer@user:a/e.1","kind":"expr","label":"arrow parent-\u003eviewer","verdict":"ALLOW","expr_op":"arrow","object":"doc:d","subject":"user:a"},` +
		`{"id":"rel:folder:f#viewer@user:a","kind":"expr","label":"folder:f#viewer","verdict":"ALLOW","expr_op":"relation","object":"folder:f","subject":"user:a"},` +
		`{"id":"rel:folder:f#viewer@user:a/e","kind":"expr","label":"this viewer","verdict":"ALLOW","expr_op":"this","object":"folder:f","subject":"user:a"},` +
		`{"id":"tuple:doc:d#parent@folder:f","kind":"tuple","label":"doc:d#parent@folder:f","verdict":"ALLOW","object":"doc:d","subject":"folder:f"},` +
		`{"id":"tuple:folder:f#viewer@user:a","kind":"tuple","label":"folder:f#viewer@user:a","verdict":"ALLOW","object":"folder:f","subject":"user:a"}],` +
		`"edges":[{"from":"rel:doc:d#viewer@user:a","to":"rel:doc:d#viewer@user:a/e","label":"body"},` +
		`{"from":"rel:doc:d#viewer@user:a/e","to":"rel:doc:d#viewer@user:a/e.1","label":"arg"},` +
		`{"from":"rel:doc:d#viewer@user:a/e.1","to":"rel:folder:f#viewer@user:a","label":"target"},` +
		`{"from":"rel:doc:d#viewer@user:a/e.1","to":"tuple:doc:d#parent@folder:f","label":"tupleset"},` +
		`{"from":"rel:folder:f#viewer@user:a","to":"rel:folder:f#viewer@user:a/e","label":"body"},` +
		`{"from":"rel:folder:f#viewer@user:a/e","to":"tuple:folder:f#viewer@user:a","label":"tuple"}]}`
	if string(got) != want {
		t.Fatalf("witness export:\n got %s\nwant %s", got, want)
	}
}
