package ir

import (
	"bytes"
	"encoding/json"
	"errors"
)

// Contract version constants.
const (
	IRVersion   = "zl-ir/3"
	UnitVersion = "zl-unit/3"
)

// UnmarshalStrict decodes one JSON document into v and rejects unknown object
// keys and trailing data.
func UnmarshalStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("ir: trailing data after JSON document")
	}
	return nil
}

// ---------------------------------------------------------------------------
// ir.schema.json
// ---------------------------------------------------------------------------

// Module mirrors #/$defs/Module.
type Module struct {
	IRVersion  string    `json:"ir_version"`
	Example    *bool     `json:"_example,omitempty"`
	Types      []TypeDef `json:"types"`
	Conditions []CondDef `json:"conditions,omitzero"`
}

// TypeDef mirrors #/$defs/TypeDef.
type TypeDef struct {
	Name      string   `json:"name"`
	Relations []RelDef `json:"relations"`
}

// RelDef mirrors #/$defs/RelDef.
type RelDef struct {
	Name    string    `json:"name"`
	Allowed []SubjRef `json:"allowed"`
	Expr    Expr      `json:"expr"`
}

// SubjRef mirrors #/$defs/SubjRef: T, T#r, T:* and optionally "with condition".
type SubjRef struct {
	Type      string `json:"type"`
	Relation  string `json:"relation,omitempty"`
	Wildcard  *bool  `json:"wildcard,omitempty"`
	Condition string `json:"condition,omitempty"`
}

// CondDef mirrors #/$defs/CondDef.
type CondDef struct {
	Name   string      `json:"name"`
	Params []CondParam `json:"params"`
	Body   BoolExpr    `json:"body"`
}

// CondParam is one typed condition parameter.
type CondParam struct {
	Name string `json:"name"`
	Type string `json:"type"` // bool|int|string|duration|timestamp|list_int|list_string
}

// BoolExpr mirrors #/$defs/BoolExpr (restricted CEL subset). It is a union of
// four forms: {lit,kind?} | {param} | {op,args} | {list}. Exactly one group of
// fields is set. This type does not check that; the typechecker does.
type BoolExpr struct {
	Lit   json.RawMessage `json:"lit,omitempty"`
	Kind  string          `json:"kind,omitempty"`
	Param string          `json:"param,omitempty"`
	Op    string          `json:"op,omitempty"`
	Args  []BoolExpr      `json:"args,omitzero"`
	List  []BoolExpr      `json:"list,omitzero"`
}

// ObjectRef mirrors #/$defs/ObjectRef.
type ObjectRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Context mirrors #/$defs/Context: param name -> arbitrary JSON value.
type Context map[string]json.RawMessage

// Tuple mirrors #/$defs/Tuple.
type Tuple struct {
	Object    ObjectRef       `json:"object"`
	Relation  string          `json:"relation"`
	Subject   Subject         `json:"subject"`
	Condition *TupleCondition `json:"condition,omitempty"`
	Origin    string          `json:"origin,omitempty"` // witness|near_miss|noise|handwritten
}

// TupleCondition is the condition attached to a tuple.
type TupleCondition struct {
	Name    string  `json:"name"`
	Context Context `json:"context,omitzero"`
}

// ---------------------------------------------------------------------------
// unit.schema.json
// ---------------------------------------------------------------------------

// Unit mirrors the zl-unit/3 document.
type Unit struct {
	UnitVersion        string     `json:"unit_version"`
	Example            *bool      `json:"_example,omitempty"`
	UnitID             string     `json:"unit_id"`
	Seed               uint64     `json:"seed"`
	Module             Module     `json:"module"`
	Tuples             []Tuple    `json:"tuples"`
	Opseq              []Op       `json:"opseq"`
	Queries            []Query    `json:"queries"`
	AdmittedStratified bool       `json:"admitted_stratified"`
	Provenance         Provenance `json:"provenance"`
	IRTier             IRTier     `json:"ir_tier"`
}

// IRTier mirrors unit.ir_tier (D8, README §IR rule 2).
type IRTier string

// IR tiers.
const (
	TierPortable IRTier = "portable" // strict rule 2; translatable to every P0 engine
	TierExtended IRTier = "extended" // engine-specific shapes; see Provenance.ExtendedFeatures
)

// ExtendedFeature mirrors an item of provenance.extended_features.
type ExtendedFeature string

// Extended IR features (unit.schema.json provenance.extended_features).
const (
	FeatArrowTuplesetUserset ExtendedFeature = "arrow_tupleset_userset"
	FeatArrowTargetPartial   ExtendedFeature = "arrow_target_partial"
	// arrow_tupleset_wildcard was removed in v3 (D15): a wildcard in an
	// arrow tupleset's allowed list is ill-formed in every tier.
)

// Provenance mirrors unit.provenance.
type Provenance struct {
	Generator      string         `json:"generator"`
	GeneratorRules []string       `json:"generator_rules"`
	ShapeVector    ShapeVector    `json:"shape_vector"`
	WitnessTarget  *WitnessTarget `json:"witness_target,omitempty"`
	NearMissOf     string         `json:"near_miss_of,omitempty"`
	NearMissKind   string         `json:"near_miss_kind,omitempty"`
	MinimizedFrom  string         `json:"minimized_from,omitempty"`
	DerivedFromBug bool           `json:"derived_from_bug"`

	ExtendedFeatures []ExtendedFeature `json:"extended_features,omitzero"`
}

// WitnessTarget mirrors provenance.witness_target.
type WitnessTarget struct {
	QueryIndex int    `json:"query_index"`
	Verdict    string `json:"verdict"` // ALLOW|COND|DENY
}

// ShapeVector mirrors #/$defs/ShapeVector.
type ShapeVector struct {
	Operators          map[string]int `json:"operators"`
	MaxDepth           int            `json:"max_depth"`
	ArrowOverExclude   *bool          `json:"arrow_over_exclude,omitempty"`
	ArrowOverIntersect *bool          `json:"arrow_over_intersect,omitempty"`
	Recursion          string         `json:"recursion"`
	Wildcard           string         `json:"wildcard"`
	Condition          string         `json:"condition"`
	Fanout             string         `json:"fanout"`
	QueryClass         []string       `json:"query_class"`
	ConsistencyModes   []string       `json:"consistency_modes,omitzero"`
}

// Consistency mirrors #/$defs/Consistency.
type Consistency struct {
	Mode     string `json:"mode"`
	TokenRef string `json:"token_ref,omitempty"` // "op:<n>"
}

// Query mirrors #/$defs/Query. It is a flat struct over the five kinds
// (check, batch_check, list_objects, list_subjects, expand). Kind decides
// which fields are meaningful. The skeleton does not check combinations.
type Query struct {
	Kind            string     `json:"kind"`
	Subject         *Subject   `json:"subject,omitempty"`
	Relation        string     `json:"relation,omitempty"`
	Object          *ObjectRef `json:"object,omitempty"`
	ObjectType      string     `json:"object_type,omitempty"`
	SubjectType     string     `json:"subject_type,omitempty"`
	SubjectRelation string     `json:"subject_relation,omitempty"`
	Items           []Query    `json:"items,omitzero"`
	Limit           *int       `json:"limit,omitempty"`
	PageSize        *int       `json:"page_size,omitempty"`
	Streaming       *bool      `json:"streaming,omitempty"`

	Context          Context      `json:"context,omitzero"`
	ContextualTuples []Tuple      `json:"contextual_tuples,omitzero"`
	Consistency      *Consistency `json:"consistency,omitempty"`
}

// Op mirrors #/$defs/Op. It is a flat struct over write|delete|touch,
// update_model, barrier, advance_clock and query.
type Op struct {
	Op        string  `json:"op"`
	Tuples    []Tuple `json:"tuples,omitzero"`
	Module    *Module `json:"module,omitempty"`
	TokenRef  string  `json:"token_ref,omitempty"`
	AdvanceNs *int64  `json:"advance_ns,omitempty"`
	Query     *Query  `json:"query,omitempty"`
}
