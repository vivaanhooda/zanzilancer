package spicedb

// SpiceDB compiled schema -> IR, and the round-trip check.

import (
	"fmt"
	"slices"
	"strings"

	"github.com/authzed/spicedb/pkg/caveats"
	caveattypes "github.com/authzed/spicedb/pkg/caveats/types"
	core "github.com/authzed/spicedb/pkg/proto/core/v1"
	"github.com/authzed/spicedb/pkg/schemadsl/compiler"
	"github.com/authzed/spicedb/pkg/schemadsl/input"
	"github.com/authzed/spicedb/pkg/tuple"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// TranslateTyped renders m as SpiceDB schema text, compiles it with SpiceDB's
// own compiler and maps the compiled form back to IR. equal compares the two
// canonical modules. A non-nil error means no translation exists (a name that
// cannot be encoded, or text SpiceDB's compiler rejects).
func TranslateTyped(m ir.Module) (native string, roundTrip ir.Module, equal bool, err error) {
	native, roundTrip, a, b, err := translate(m)
	return native, roundTrip, err == nil && a == b, err
}

func translate(m ir.Module) (native string, rt ir.Module, want, got string, err error) {
	if native, err = emitSchema(m); err != nil {
		return native, rt, "", "", err
	}
	cs, err := compiler.Compile(compiler.InputSchema{Source: input.Source("zl"), SchemaString: native}, compiler.AllowUnprefixedObjectType())
	if err != nil {
		return native, rt, "", "", fmt.Errorf("spicedb: compile: %w", err)
	}
	if rt, err = schemaToIR(cs); err != nil {
		return native, rt, "", "", err
	}
	alignUnobservable(m, &rt)
	w, err := ir.CanonicalModuleJSON(m)
	if err != nil {
		return native, rt, "", "", err
	}
	g, err := ir.CanonicalModuleJSON(rt)
	return native, rt, string(w), string(g), err
}

func translation(m ir.Module) (contract.Translation, error) {
	native, rt, want, got, err := translate(m)
	if err != nil {
		return contract.Translation{Native: native}, err
	}
	t := contract.Translation{Native: native, Equal: want == got}
	if !t.Equal {
		t.Diff = canonDiff(want, got)
	}
	rtm, err := toMap(rt)
	t.RoundTrip = rtm
	return t, err
}

// canonDiff shows the first difference between two canonical documents.
func canonDiff(want, got string) string {
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	cut := func(s string) string { return s[max(0, min(i-60, len(s))):min(len(s), i+120)] }
	return fmt.Sprintf("first difference at byte %d\n want: ...%s\n got:  ...%s", i, cut(want), cut(got))
}

// alignUnobservable copies from in to out what SpiceDB's compiled form cannot
// represent because it carries no meaning: caveat parameters are a map (order
// lost), the redundant "kind" of a plain literal, and an explicitly empty
// condition list. Content is never copied: a missing or extra parameter, or a
// different literal, stays a difference.
func alignUnobservable(in ir.Module, out *ir.Module) {
	out.Example = in.Example
	if len(out.Conditions) == 0 {
		out.Conditions = nil
		if in.Conditions != nil {
			out.Conditions = []ir.CondDef{}
		}
	}
	for i := range out.Conditions {
		oc := &out.Conditions[i]
		j := slices.IndexFunc(in.Conditions, func(c ir.CondDef) bool { return c.Name == oc.Name })
		if j < 0 {
			continue
		}
		rank := map[string]int{}
		for k, p := range in.Conditions[j].Params {
			rank[p.Name] = k
		}
		slices.SortStableFunc(oc.Params, func(a, b ir.CondParam) int { return rank[a.Name] - rank[b.Name] })
		alignKind(&in.Conditions[j].Body, &oc.Body)
	}
}

func alignKind(in, out *ir.BoolExpr) {
	switch {
	case out.Lit != nil && in.Lit != nil:
		plain := in.Kind == "bool" || in.Kind == "int" || in.Kind == "string"
		if out.Kind == "" && plain && in.Kind == litKind(out.Lit) {
			out.Kind = in.Kind
		}
	case len(in.Args) == len(out.Args) && len(in.List) == len(out.List):
		for i := range in.Args {
			alignKind(&in.Args[i], &out.Args[i])
		}
		for i := range in.List {
			alignKind(&in.List[i], &out.List[i])
		}
	}
}

func litKind(lit []byte) string {
	switch {
	case len(lit) > 0 && lit[0] == '"':
		return "string"
	case string(lit) == "true" || string(lit) == "false":
		return "bool"
	}
	return "int"
}

func schemaToIR(cs *compiler.CompiledSchema) (ir.Module, error) {
	m := ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{}}
	for _, cd := range cs.CaveatDefinitions {
		c, err := caveatToIR(cd)
		if err != nil {
			return m, fmt.Errorf("spicedb: caveat %s: %w", cd.GetName(), err)
		}
		m.Conditions = append(m.Conditions, c)
	}
	for _, ns := range cs.ObjectDefinitions {
		t, err := definitionToIR(ns)
		if err != nil {
			return m, fmt.Errorf("spicedb: definition %s: %w", ns.GetName(), err)
		}
		m.Types = append(m.Types, t)
	}
	return m, nil
}

func caveatToIR(cd *core.CaveatDefinition) (ir.CondDef, error) {
	c := ir.CondDef{Name: decName(cd.GetName()), Params: []ir.CondParam{}}
	vt, err := caveattypes.DecodeParameterTypes(caveattypes.Default.TypeSet, cd.GetParameterTypes())
	if err != nil {
		return c, err
	}
	cc, err := caveats.DeserializeCaveatWithDefaultTypeSet(cd.GetSerializedExpression(), vt)
	if err != nil {
		return c, err
	}
	src, err := cc.ExprString()
	if err != nil {
		return c, err
	}
	if c.Body, err = celParse(src); err != nil {
		return c, err
	}
	for name, pt := range cd.GetParameterTypes() {
		ty := pt.GetTypeName()
		if ty == "list" && len(pt.GetChildTypes()) == 1 {
			ty = "list_" + pt.GetChildTypes()[0].GetTypeName()
		}
		c.Params = append(c.Params, ir.CondParam{Name: decName(name), Type: ty})
	}
	slices.SortFunc(c.Params, func(a, b ir.CondParam) int { return strings.Compare(a.Name, b.Name) })
	return c, nil
}

func definitionToIR(ns *core.NamespaceDefinition) (ir.TypeDef, error) {
	t := ir.TypeDef{Name: decName(ns.GetName()), Relations: []ir.RelDef{}}
	stored := map[string][]ir.SubjRef{} // IR relation -> allowed of its split half
	for _, r := range ns.GetRelation() {
		name, split := decRel(r.GetName())
		if r.GetUsersetRewrite() == nil {
			al, err := allowedToIR(r)
			if err != nil {
				return t, err
			}
			if split {
				stored[name] = al
			} else {
				t.Relations = append(t.Relations, ir.RelDef{Name: name, Allowed: al, Expr: ir.Expr{Op: ir.OpThis}})
			}
			continue
		}
		e, err := rewriteToIR(r.GetUsersetRewrite(), r.GetName())
		if err != nil {
			return t, fmt.Errorf("%s: %w", r.GetName(), err)
		}
		t.Relations = append(t.Relations, ir.RelDef{Name: name, Allowed: []ir.SubjRef{}, Expr: e})
	}
	for i := range t.Relations { // fold the split back
		if al, ok := stored[t.Relations[i].Name]; ok {
			t.Relations[i].Allowed = al
			delete(stored, t.Relations[i].Name)
		}
	}
	if len(stored) > 0 {
		return t, fmt.Errorf("stored relations without a permission: %v", stored)
	}
	return t, nil
}

func allowedToIR(r *core.Relation) ([]ir.SubjRef, error) {
	al := []ir.SubjRef{}
	for _, a := range r.GetTypeInformation().GetAllowedDirectRelations() {
		s := ir.SubjRef{Type: decName(a.GetNamespace())}
		if a.GetPublicWildcard() != nil {
			yes := true
			s.Wildcard = &yes
		} else if rel := a.GetRelation(); rel != tuple.Ellipsis {
			s.Relation = decName(rel)
		}
		if a.GetRequiredCaveat() != nil {
			s.Condition = decName(a.GetRequiredCaveat().GetCaveatName())
		}
		if a.GetRequiredExpiration() != nil {
			return nil, fmt.Errorf("%s: expiration has no IR form", r.GetName())
		}
		al = append(al, s)
	}
	return al, nil
}

// rewriteToIR maps a permission body. owner is the permission's SpiceDB name:
// a reference to its own stored half is `this`; a reference to another
// relation's stored half is only legal as an arrow tupleset.
func rewriteToIR(rw *core.UsersetRewrite, owner string) (ir.Expr, error) {
	var op ir.ExprOp
	var kids []*core.SetOperation_Child
	switch {
	case rw.GetUnion() != nil:
		op, kids = ir.OpUnion, rw.GetUnion().GetChild()
	case rw.GetIntersection() != nil:
		op, kids = ir.OpIntersect, rw.GetIntersection().GetChild()
	case rw.GetExclusion() != nil:
		op, kids = ir.OpExclude, rw.GetExclusion().GetChild()
	}
	if len(kids) == 0 {
		return ir.Expr{}, fmt.Errorf("empty rewrite")
	}
	args := make([]ir.Expr, len(kids))
	for i, k := range kids {
		a, err := childToIR(k, owner)
		if err != nil {
			return ir.Expr{}, err
		}
		args[i] = a
	}
	if len(args) == 1 { // `permission p = r` compiles to a one-child union
		return args[0], nil
	}
	if op == ir.OpExclude { // a - b - c is left-associative
		acc := args[0]
		for _, s := range args[1:] {
			base, sub := acc, s
			acc = ir.Expr{Op: ir.OpExclude, Base: &base, Subtract: &sub}
		}
		return acc, nil
	}
	return ir.Expr{Op: op, Args: args}, nil
}

func childToIR(c *core.SetOperation_Child, owner string) (ir.Expr, error) {
	// The compiler sets the `nil` variant without a message, so the getter
	// returns nil; only the oneof wrapper's type tells.
	if _, ok := c.GetChildType().(*core.SetOperation_Child_XNil); ok {
		return ir.Expr{Op: ir.OpNil}, nil
	}
	switch {
	case c.GetComputedUserset() != nil:
		n := c.GetComputedUserset().GetRelation()
		rel, split := decRel(n)
		if !split {
			return ir.Expr{Op: ir.OpComputed, Relation: rel}, nil
		}
		if n != splitPrefix+owner {
			return ir.Expr{}, fmt.Errorf("stored relation %s referenced outside its permission", n)
		}
		return ir.Expr{Op: ir.OpThis}, nil
	case c.GetTupleToUserset() != nil:
		t := c.GetTupleToUserset()
		ts, _ := decRel(t.GetTupleset().GetRelation())
		return ir.Expr{Op: ir.OpArrow, Tupleset: ts, Relation: decName(t.GetComputedUserset().GetRelation())}, nil
	case c.GetUsersetRewrite() != nil:
		return rewriteToIR(c.GetUsersetRewrite(), owner)
	}
	return ir.Expr{}, fmt.Errorf("child %T has no IR form", c.GetChildType())
}
