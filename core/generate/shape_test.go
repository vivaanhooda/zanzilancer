package generate

import (
	"slices"
	"testing"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

func mod(types ...ir.TypeDef) ir.Module {
	return ir.Module{IRVersion: ir.IRVersion, Types: append([]ir.TypeDef{{Name: "user", Relations: []ir.RelDef{}}}, types...)}
}

func td(name string, rels ...ir.RelDef) ir.TypeDef { return ir.TypeDef{Name: name, Relations: rels} }

func rd(name string, e ir.Expr, allowed ...ir.SubjRef) ir.RelDef {
	if allowed == nil {
		allowed = []ir.SubjRef{}
	}
	return ir.RelDef{Name: name, Allowed: allowed, Expr: e}
}

var (
	userRef   = ir.SubjRef{Type: "user"}
	folderRef = ir.SubjRef{Type: "folder"}
	memberRef = ir.SubjRef{Type: "group", Relation: "member"}
	union     = func(a ...ir.Expr) ir.Expr { return eNary(ir.OpUnion, a...) }
)

// TestConstraintRules has one minimal module per rule, and checks which engine
// rejects it.
func TestConstraintRules(t *testing.T) {
	openfga, spicedb, merged := p0(t)
	direct := rd("viewer", eThis(), userRef)
	cases := []struct {
		rule             string
		m                ir.Module
		openfga, spicedb bool
	}{
		{"nil", mod(td("doc", rd("none", union(eThis(), ir.Expr{Op: ir.OpNil}), userRef))), true, false},
		{"this_once_first", mod(td("doc", direct, rd("can", union(eComputed("viewer"), eThis()), userRef))), true, false},
		{"tupleset_direct", mod(td("folder", direct), td("doc", rd("parent", union(eThis(), eComputed("other")), folderRef),
			rd("other", eThis(), folderRef), rd("can", eArrow("parent", "viewer")))), true, true},
		{"arrow_target", mod(td("folder", direct), td("doc", rd("parent", eThis(), folderRef), direct,
			rd("can", union(eComputed("viewer"), eArrow("parent", "absent"))))), true, false},
		{"no_entrypoint", mod(td("group", rd("member", eThis(), memberRef))), true, false},
		{"invalid_rewrite", mod(td("doc", rd("can", union(eThis(), eComputed("can")), userRef))), true, false},
		{"computed_cycle", mod(td("doc", rd("aaa", union(eThis(), eComputed("bbb")), userRef), rd("bbb", union(eThis(), eComputed("aaa")), userRef))), true, false},
		{"permission_cycle", mod(td("doc", rd("aaa", eComputed("bbb")), rd("bbb", eComputed("aaa")))), false, true},
		{"wildcard_via_userset", mod(td("group", rd("member", eThis(), userRef, wildcardRef("user", ""))), td("doc", rd("viewer", eThis(), memberRef))), false, true},
		{"duplicate_allowed", mod(td("doc", rd("viewer", eThis(), userRef, userRef))), false, true},
		{"ident", mod(td("doc", rd("v", eThis(), userRef))), false, true},
	}
	for _, c := range cases {
		has := func(cs Constraints) bool {
			return slices.ContainsFunc(cs.Check(c.m), func(r Rejection) bool { return r.Rule == c.rule })
		}
		if has(openfga) != c.openfga || has(spicedb) != c.spicedb {
			t.Errorf("%s: openfga %v (want %v), spicedb %v (want %v)", c.rule, openfga.Check(c.m), c.openfga, spicedb.Check(c.m), c.spicedb)
		}
		if !has(merged) {
			t.Errorf("%s: merged constraints accept it", c.rule)
		}
	}
	// Recursion with an entry point is accepted by both.
	ok := mod(td("group", rd("member", eThis(), userRef, memberRef)),
		td("folder", rd("parent", eThis(), folderRef), rd("viewer", union(eThis(), eArrow("parent", "viewer")), userRef, memberRef)))
	if rs := merged.Check(ok); len(rs) > 0 {
		t.Errorf("recursive model rejected: %v", rs)
	}
}

func TestProfileKeyOverridesStage0Default(t *testing.T) {
	p := loadProfile(t, "spicedb")
	if !FromProfile(p).NoWildcardUserset {
		t.Fatal("P-1 default missing")
	}
	p.Features["wildcard_via_userset"] = ir.Support{Level: "supported"}
	if FromProfile(p).NoWildcardUserset {
		t.Error("a key in the profile must win over the Stage-0 default")
	}
}

func TestFromProfileP0(t *testing.T) {
	openfga, spicedb, merged := p0(t)
	if openfga.NoCyclicData || !spicedb.NoCyclicData || merged.NoCyclicData {
		t.Error("cyclic data: SpiceDB only, and never merged into a hard rule")
	}
	if !slices.Equal(openfga.Extended, []ir.ExtendedFeature{ir.FeatArrowTargetPartial}) || len(spicedb.Extended) != 2 || len(merged.Extended) != 2 {
		t.Errorf("extended: %v %v %v", openfga.Extended, spicedb.Extended, merged.Extended)
	}
	if merged.MaxBatchItems != 50 || merged.MinIdentLen != 3 || len(merged.ConsistencyModes) != 4 {
		t.Errorf("merged: %+v", merged)
	}
}

func TestHasDataCycle(t *testing.T) {
	m := mod(td("group", rd("member", eThis(), userRef, memberRef)),
		td("folder", rd("parent", eThis(), folderRef), rd("viewer", union(eThis(), eArrow("parent", "viewer")), userRef)),
		td("doc", rd("owner", union(eThis(), eComputed("boss")), userRef), rd("boss", union(eThis(), eComputed("owner")), userRef)))
	group := func(a, b string) ir.Tuple {
		return makeTuple(ir.ObjectRef{Type: "group", ID: a}, "member", memberRef, b, originNoise)
	}
	folder := func(a, b string) ir.Tuple {
		return makeTuple(ir.ObjectRef{Type: "folder", ID: a}, "parent", folderRef, b, originNoise)
	}
	doc := makeTuple(ir.ObjectRef{Type: "doc", ID: "x"}, "owner", userRef, "u", originNoise)
	for name, c := range map[string]struct {
		g    []ir.Tuple
		want bool
	}{
		"chain":          {[]ir.Tuple{group("a", "b"), group("b", "c"), folder("a", "b")}, false},
		"diamond":        {[]ir.Tuple{group("a", "b"), group("a", "c"), group("b", "d"), group("c", "d")}, false},
		"group cycle":    {[]ir.Tuple{group("a", "b"), group("b", "c"), group("c", "a")}, true},
		"self loop":      {[]ir.Tuple{group("a", "a")}, true},
		"folder cycle":   {[]ir.Tuple{folder("a", "b"), folder("b", "a")}, true},
		"computed cycle": {[]ir.Tuple{doc}, false},
	} {
		if got := HasDataCycle(m, c.g); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestShapeVectorClasses(t *testing.T) {
	cond := func(m ir.Module) ir.Module {
		m.Conditions = []ir.CondDef{{Name: condFlag}}
		return m
	}
	condUser := ir.SubjRef{Type: "user", Condition: condFlag}
	viewer := rd("viewer", eThis(), userRef)
	for name, c := range map[string]struct {
		m                          ir.Module
		recursion, wild, condition string
		depth                      int
		overEx, overIn             bool
	}{
		"plain":        {mod(td("doc", viewer)), "none", "none", "none", 1, false, false},
		"self userset": {mod(td("group", rd("member", eThis(), userRef, memberRef))), "self_userset", "none", "none", 1, false, false},
		"hierarchy 1":  {mod(td("folder", rd("parent", eThis(), folderRef), rd("viewer", union(eThis(), eArrow("parent", "viewer")), userRef))), "hierarchy_cycle_1", "none", "none", 2, false, false},
		"hierarchy 2": {mod(td("folder", rd("parent", eThis(), folderRef), rd("viewer", union(eThis(), eArrow("parent", "grant")), userRef),
			rd("grant", eArrow("parent", "viewer")))), "hierarchy_cycle_2", "none", "none", 2, false, false},
		"computed cycle": {mod(td("doc", rd("aaa", union(eThis(), eComputed("bbb")), userRef), rd("bbb", eComputed("aaa")))), "none", "none", "none", 2, false, false},
		"arrow over exclude": {mod(td("folder", viewer, rd("bad", eThis(), userRef), rd("can", eExclude(eComputed("viewer"), eComputed("bad")))),
			td("doc", rd("parent", eThis(), folderRef), rd("can", eArrow("parent", "can")))), "none", "none", "none", 2, true, false},
		"arrow over intersect": {mod(td("folder", viewer, rd("can", eNary(ir.OpIntersect, eThis(), eComputed("viewer")), userRef)),
			td("doc", rd("parent", eThis(), folderRef), rd("can", eArrow("parent", "can")))), "none", "none", "none", 2, false, true},
		"mixed wildcard": {cond(mod(td("doc", rd("viewer", eThis(), wildcardRef("user", ""), wildcardRef("user", condFlag))))), "none", "mixed", "on_wildcard", 1, false, false},
		"direct":         {cond(mod(td("doc", rd("viewer", eThis(), condUser)))), "none", "none", "on_direct", 1, false, false},
		"arrowed": {cond(mod(td("folder", viewer), td("doc", rd("parent", eThis(), ir.SubjRef{Type: "folder", Condition: condFlag}),
			rd("can", eArrow("parent", "viewer"))))), "none", "none", "on_arrowed", 1, false, false},
		"multi": {cond(mod(td("doc", rd("aaa", eThis(), condUser), rd("bbb", eThis(), condUser), rd("can", union(eComputed("aaa"), eComputed("bbb")))))),
			"none", "none", "multi_caveated_branches", 2, false, false},
	} {
		sv := ShapeVector(ir.Unit{Module: c.m})
		if sv.Recursion != c.recursion || sv.Wildcard != c.wild || sv.Condition != c.condition || sv.MaxDepth != c.depth ||
			*sv.ArrowOverExclude != c.overEx || *sv.ArrowOverIntersect != c.overIn {
			t.Errorf("%s: %+v", name, sv)
		}
	}
}
