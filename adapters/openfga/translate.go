package openfga

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/openfga/language/pkg/go/transformer"
	"github.com/openfga/openfga/pkg/typesystem"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

const schemaVersion = "1.1"

var paramTypes = map[string]openfgav1.ConditionParamTypeRef_TypeName{
	"bool":      openfgav1.ConditionParamTypeRef_TYPE_NAME_BOOL,
	"int":       openfgav1.ConditionParamTypeRef_TYPE_NAME_INT,
	"string":    openfgav1.ConditionParamTypeRef_TYPE_NAME_STRING,
	"duration":  openfgav1.ConditionParamTypeRef_TYPE_NAME_DURATION,
	"timestamp": openfgav1.ConditionParamTypeRef_TYPE_NAME_TIMESTAMP,
}

// ---------------------------------------------------------------------------
// IR -> authorization model
// ---------------------------------------------------------------------------

// toModel builds the authorization model for m directly as protobuf. The DSL
// cannot express a nested or repeated `this` (P-4); the model can.
func toModel(m ir.Module) (*openfgav1.AuthorizationModel, error) {
	am := &openfgav1.AuthorizationModel{SchemaVersion: schemaVersion}
	for _, t := range m.Types {
		td, err := toTypeDef(t)
		if err != nil {
			return nil, err
		}
		am.TypeDefinitions = append(am.TypeDefinitions, td)
	}
	for _, c := range m.Conditions {
		pc, err := toCondition(c)
		if err != nil {
			return nil, err
		}
		if am.Conditions == nil {
			am.Conditions = map[string]*openfgav1.Condition{}
		}
		am.Conditions[c.Name] = pc
	}
	return am, nil
}

func toTypeDef(t ir.TypeDef) (*openfgav1.TypeDefinition, error) {
	td := &openfgav1.TypeDefinition{Type: t.Name}
	if len(t.Relations) == 0 {
		return td, nil
	}
	td.Relations = map[string]*openfgav1.Userset{}
	meta := map[string]*openfgav1.RelationMetadata{}
	for _, r := range t.Relations {
		u, err := toUserset(r.Expr)
		if err != nil {
			return nil, fmt.Errorf("%s#%s: %w", t.Name, r.Name, err)
		}
		td.Relations[r.Name] = u
		meta[r.Name] = &openfgav1.RelationMetadata{}
		for _, a := range r.Allowed {
			meta[r.Name].DirectlyRelatedUserTypes = append(meta[r.Name].DirectlyRelatedUserTypes, toRelationRef(a))
		}
	}
	td.Metadata = &openfgav1.Metadata{Relations: meta}
	return td, nil
}

func toRelationRef(a ir.SubjRef) *openfgav1.RelationReference {
	ref := &openfgav1.RelationReference{Type: a.Type, Condition: a.Condition}
	switch {
	case a.Wildcard != nil && *a.Wildcard:
		ref.RelationOrWildcard = &openfgav1.RelationReference_Wildcard{Wildcard: &openfgav1.Wildcard{}}
	case a.Relation != "":
		ref.RelationOrWildcard = &openfgav1.RelationReference_Relation{Relation: a.Relation}
	}
	return ref
}

func toUserset(e ir.Expr) (*openfgav1.Userset, error) {
	switch e.Op {
	case ir.OpThis:
		return typesystem.This(), nil
	case ir.OpComputed:
		return typesystem.ComputedUserset(e.Relation), nil
	case ir.OpArrow:
		return typesystem.TupleToUserset(e.Tupleset, e.Relation), nil
	case ir.OpUnion, ir.OpIntersect:
		kids := make([]*openfgav1.Userset, len(e.Args))
		for i, a := range e.Args {
			k, err := toUserset(a)
			if err != nil {
				return nil, err
			}
			kids[i] = k
		}
		if e.Op == ir.OpUnion {
			return typesystem.Union(kids...), nil
		}
		return typesystem.Intersection(kids...), nil
	case ir.OpExclude:
		b, err := toUserset(*e.Base)
		if err != nil {
			return nil, err
		}
		s, err := toUserset(*e.Subtract)
		if err != nil {
			return nil, err
		}
		return typesystem.Difference(b, s), nil
	case ir.OpNil:
		return nil, &Rejection{Op: "translate", DecisionError: ir.DecisionError{
			Class: classUnsupported, EngineCode: "adapter:nil"}, Message: "OpenFGA has no empty userset (profile features.nil)"}
	}
	return nil, fmt.Errorf("openfga: unknown expression op %q", e.Op)
}

func toCondition(c ir.CondDef) (*openfgav1.Condition, error) {
	src, err := printCEL(c.Body)
	if err != nil {
		return nil, fmt.Errorf("condition %s: %w", c.Name, err)
	}
	pc := &openfgav1.Condition{Name: c.Name, Expression: src, Parameters: map[string]*openfgav1.ConditionParamTypeRef{}}
	for _, p := range c.Params {
		ref, err := toParamType(p.Type)
		if err != nil {
			return nil, fmt.Errorf("condition %s, parameter %s: %w", c.Name, p.Name, err)
		}
		pc.Parameters[p.Name] = ref
	}
	return pc, nil
}

func toParamType(t string) (*openfgav1.ConditionParamTypeRef, error) {
	if n, ok := paramTypes[t]; ok {
		return &openfgav1.ConditionParamTypeRef{TypeName: n}, nil
	}
	if elem, ok := listElem(t); ok {
		return &openfgav1.ConditionParamTypeRef{
			TypeName:     openfgav1.ConditionParamTypeRef_TYPE_NAME_LIST,
			GenericTypes: []*openfgav1.ConditionParamTypeRef{{TypeName: paramTypes[elem]}},
		}, nil
	}
	return nil, fmt.Errorf("openfga: unknown parameter type %q", t)
}

func listElem(t string) (string, bool) {
	switch t {
	case "list_int":
		return "int", true
	case "list_string":
		return "string", true
	}
	return "", false
}

// ---------------------------------------------------------------------------
// authorization model -> IR
// ---------------------------------------------------------------------------

// fromModel maps a parsed model back to IR. OpenFGA keeps relations,
// conditions and parameters in maps, so those come back sorted by name.
func fromModel(am *openfgav1.AuthorizationModel) (ir.Module, error) {
	m := ir.Module{IRVersion: ir.IRVersion, Types: []ir.TypeDef{}}
	for _, td := range am.GetTypeDefinitions() {
		t := ir.TypeDef{Name: td.GetType(), Relations: []ir.RelDef{}}
		for _, name := range sortedKeys(td.GetRelations()) {
			e, err := fromUserset(td.GetRelations()[name])
			if err != nil {
				return m, fmt.Errorf("%s#%s: %w", t.Name, name, err)
			}
			r := ir.RelDef{Name: name, Allowed: []ir.SubjRef{}, Expr: e}
			for _, ref := range td.GetMetadata().GetRelations()[name].GetDirectlyRelatedUserTypes() {
				r.Allowed = append(r.Allowed, fromRelationRef(ref))
			}
			t.Relations = append(t.Relations, r)
		}
		m.Types = append(m.Types, t)
	}
	for _, name := range sortedKeys(am.GetConditions()) {
		c, err := fromCondition(name, am.GetConditions()[name])
		if err != nil {
			return m, err
		}
		m.Conditions = append(m.Conditions, c)
	}
	return m, nil
}

func fromRelationRef(ref *openfgav1.RelationReference) ir.SubjRef {
	s := ir.SubjRef{Type: ref.GetType(), Relation: ref.GetRelation(), Condition: ref.GetCondition()}
	if ref.GetWildcard() != nil {
		yes := true
		s.Wildcard = &yes
	}
	return s
}

func fromUserset(u *openfgav1.Userset) (ir.Expr, error) {
	// Switch on the oneof wrapper, not on the getters: OpenFGA's DSL parser
	// produces &Userset_This{} with a nil This, so GetThis() is nil for a
	// direct relation.
	switch x := u.GetUserset().(type) {
	case *openfgav1.Userset_This:
		return ir.Expr{Op: ir.OpThis}, nil
	case *openfgav1.Userset_ComputedUserset:
		return ir.Expr{Op: ir.OpComputed, Relation: x.ComputedUserset.GetRelation()}, nil
	case *openfgav1.Userset_TupleToUserset:
		return ir.Expr{Op: ir.OpArrow, Tupleset: x.TupleToUserset.GetTupleset().GetRelation(),
			Relation: x.TupleToUserset.GetComputedUserset().GetRelation()}, nil
	case *openfgav1.Userset_Union:
		return fromChildren(ir.OpUnion, x.Union.GetChild())
	case *openfgav1.Userset_Intersection:
		return fromChildren(ir.OpIntersect, x.Intersection.GetChild())
	case *openfgav1.Userset_Difference:
		b, err := fromUserset(x.Difference.GetBase())
		if err != nil {
			return ir.Expr{}, err
		}
		s, err := fromUserset(x.Difference.GetSubtract())
		if err != nil {
			return ir.Expr{}, err
		}
		return ir.Expr{Op: ir.OpExclude, Base: &b, Subtract: &s}, nil
	}
	return ir.Expr{}, fmt.Errorf("openfga: userset of type %T has no IR form", u.GetUserset())
}

func fromChildren(op ir.ExprOp, kids []*openfgav1.Userset) (ir.Expr, error) {
	args := make([]ir.Expr, len(kids))
	for i, k := range kids {
		a, err := fromUserset(k)
		if err != nil {
			return ir.Expr{}, err
		}
		args[i] = a
	}
	return ir.Expr{Op: op, Args: args}, nil
}

func fromCondition(name string, c *openfgav1.Condition) (ir.CondDef, error) {
	body, err := parseCEL(c.GetExpression())
	if err != nil {
		return ir.CondDef{}, fmt.Errorf("condition %s: %w", name, err)
	}
	cd := ir.CondDef{Name: name, Params: []ir.CondParam{}, Body: body}
	for _, p := range sortedKeys(c.GetParameters()) {
		t, err := fromParamType(c.GetParameters()[p])
		if err != nil {
			return cd, fmt.Errorf("condition %s, parameter %s: %w", name, p, err)
		}
		cd.Params = append(cd.Params, ir.CondParam{Name: p, Type: t})
	}
	return cd, nil
}

func fromParamType(ref *openfgav1.ConditionParamTypeRef) (string, error) {
	name := func(n openfgav1.ConditionParamTypeRef_TypeName) string {
		for k, v := range paramTypes {
			if v == n {
				return k
			}
		}
		return ""
	}
	t := name(ref.GetTypeName())
	if ref.GetTypeName() == openfgav1.ConditionParamTypeRef_TYPE_NAME_LIST && len(ref.GetGenericTypes()) == 1 {
		t = "list_" + name(ref.GetGenericTypes()[0].GetTypeName())
		if _, ok := listElem(t); !ok {
			t = ""
		}
	}
	if t == "" {
		return "", fmt.Errorf("openfga: parameter type %v has no IR form", ref)
	}
	return t, nil
}

// ---------------------------------------------------------------------------
// Round trip
// ---------------------------------------------------------------------------

// TranslateTyped emits m as an authorization model, parses it back with
// OpenFGA's own JSON model parser, and runs OpenFGA's own typesystem
// validation (the check WriteAuthorizationModel makes).
//
// A model the parser accepts and the typesystem refuses returns a complete
// result together with a *Rejection, so callers can tell a translation defect
// (equal == false) from an unsupported model (equal == true, err set).
func TranslateTyped(m ir.Module) (native string, roundTrip ir.Module, equal bool, err error) {
	native, roundTrip, err = roundTripModel(m)
	if err != nil {
		return native, roundTrip, false, err
	}
	want, got, err := canonicalPair(m, roundTrip)
	if err != nil {
		return native, roundTrip, false, err
	}
	return native, roundTrip, want == got, validateModel(native)
}

func roundTripModel(m ir.Module) (native string, back ir.Module, err error) {
	am, err := toModel(m)
	if err != nil {
		return "", back, err
	}
	// protojson puts arbitrary spaces in its output. Compact makes the native
	// form deterministic; HTML escaping never happens on this path.
	b, err := protojson.Marshal(am)
	if err != nil {
		return "", back, fmt.Errorf("openfga: encode model: %w", err)
	}
	if b, err = compactJSON(b); err != nil {
		return "", back, err
	}
	parsed, err := transformer.LoadJSONStringToProto(string(b))
	if err != nil {
		return string(b), back, fmt.Errorf("openfga: OpenFGA's parser rejected the emitted model: %w", err)
	}
	back, err = fromModel(parsed)
	return string(b), back, err
}

func validateModel(native string) error {
	parsed, err := transformer.LoadJSONStringToProto(native)
	if err != nil {
		return err
	}
	if _, err := typesystem.NewAndValidate(context.Background(), parsed); err != nil {
		return modelRejection(err)
	}
	return nil
}

// modelRejection classifies a typesystem error exactly as the server reports
// it: code 2056, wrapped by WriteAuthorizationModel.
func modelRejection(cause error) *Rejection {
	const code = openfgav1.ErrorCode_invalid_authorization_model
	return newRejection("write_authorization_model", codeName(uint32(code)), cause.Error())
}

// canonicalPair returns the canonical JSON of both modules, after removing
// what OpenFGA cannot carry and what means nothing: the order of condition
// parameters (a map in the model) and a literal kind that repeats the JSON
// type of its literal.
func canonicalPair(a, b ir.Module) (string, string, error) {
	ca, err := ir.CanonicalModuleJSON(normalise(a))
	if err != nil {
		return "", "", err
	}
	cb, err := ir.CanonicalModuleJSON(normalise(b))
	return string(ca), string(cb), err
}

func normalise(m ir.Module) ir.Module {
	conds := make([]ir.CondDef, len(m.Conditions))
	for i, c := range m.Conditions {
		params := append([]ir.CondParam{}, c.Params...)
		sort.Slice(params, func(i, j int) bool { return params[i].Name < params[j].Name })
		conds[i] = ir.CondDef{Name: c.Name, Params: params, Body: normaliseBody(c.Body)}
	}
	m.Conditions = nil
	if len(conds) > 0 {
		m.Conditions = conds
	}
	m.Example = nil
	return m
}

func normaliseBody(e ir.BoolExpr) ir.BoolExpr {
	if e.Kind == "bool" || e.Kind == "int" || e.Kind == "string" {
		e.Kind = ""
	}
	if e.Lit != nil {
		var s string
		if json.Unmarshal(e.Lit, &s) == nil {
			if b, err := marshalNoEscape(s); err == nil {
				e.Lit = b
			}
		}
	}
	e.Args, e.List = normaliseBodies(e.Args), normaliseBodies(e.List)
	return e
}

func normaliseBodies(es []ir.BoolExpr) []ir.BoolExpr {
	if es == nil {
		return nil
	}
	out := make([]ir.BoolExpr, len(es))
	for i, e := range es {
		out[i] = normaliseBody(e)
	}
	return out
}

func translate(m ir.Module) (contract.Translation, error) {
	native, back, equal, err := TranslateTyped(m)
	var rej *Rejection
	if err != nil && (native == "" || !errors.As(err, &rej)) {
		return contract.Translation{Native: native}, err
	}
	out := contract.Translation{Native: native, Equal: equal}
	rt, encErr := toMap(back)
	if encErr != nil {
		return out, encErr
	}
	out.RoundTrip = rt
	if !equal {
		want, got, cErr := canonicalPair(m, back)
		if cErr != nil {
			return out, cErr
		}
		out.Diff = "want " + want + "\ngot  " + got
	}
	return out, err
}

// ---------------------------------------------------------------------------
// JSON helpers
// ---------------------------------------------------------------------------

// marshalNoEscape is json.Marshal without HTML escaping (contracts/v3).
func marshalNoEscape(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func compactJSON(b []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// fromMap decodes a contract map into its typed core/ir form.
func fromMap[T any](m map[string]any) (T, error) {
	var out T
	b, err := marshalNoEscape(m)
	if err != nil {
		return out, err
	}
	return out, ir.UnmarshalStrict(b, &out)
}

// toMap encodes a typed core/ir record as a contract map. Numbers stay
// json.Number so that nothing is rounded.
func toMap(v any) (map[string]any, error) {
	b, err := marshalNoEscape(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out map[string]any
	return out, dec.Decode(&out)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// decodeNumbers decodes a JSON value, keeping numbers as json.Number.
func decodeNumbers(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	return v, dec.Decode(&v)
}
