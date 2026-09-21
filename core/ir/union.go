package ir

import (
	"encoding/json"
	"fmt"
)

// ---------------------------------------------------------------------------
// Expr: #/$defs/Expr = this | computed | arrow | union/intersect | exclude | nil
// ---------------------------------------------------------------------------

// ExprOp is the discriminator of Expr.
type ExprOp string

// Expr operators (ir.schema.json #/$defs/Expr).
const (
	OpThis      ExprOp = "this"
	OpComputed  ExprOp = "computed"
	OpArrow     ExprOp = "arrow"
	OpUnion     ExprOp = "union"
	OpIntersect ExprOp = "intersect"
	OpExclude   ExprOp = "exclude"
	OpNil       ExprOp = "nil"
)

// Expr is a userset rewrite expression. Which fields are used depends on Op:
//
//	this, nil          : none
//	computed           : Relation
//	arrow              : Tupleset, Relation
//	union, intersect   : Args (order preserved as written)
//	exclude            : Base, Subtract
type Expr struct {
	Op       ExprOp
	Relation string
	Tupleset string
	Args     []Expr
	Base     *Expr
	Subtract *Expr
}

type exprField uint8

const (
	fRelation exprField = 1 << iota
	fTupleset
	fArgs
	fBase
	fSubtract
)

var exprShape = map[ExprOp]exprField{
	OpThis:      0,
	OpNil:       0,
	OpComputed:  fRelation,
	OpArrow:     fTupleset | fRelation,
	OpUnion:     fArgs,
	OpIntersect: fArgs,
	OpExclude:   fBase | fSubtract,
}

type exprWire struct {
	Op       *ExprOp `json:"op,omitempty"`
	Relation *string `json:"relation,omitempty"`
	Tupleset *string `json:"tupleset,omitempty"`
	Args     *[]Expr `json:"args,omitempty"`
	Base     *Expr   `json:"base,omitempty"`
	Subtract *Expr   `json:"subtract,omitempty"`
}

func (w *exprWire) present() exprField {
	var f exprField
	if w.Relation != nil {
		f |= fRelation
	}
	if w.Tupleset != nil {
		f |= fTupleset
	}
	if w.Args != nil {
		f |= fArgs
	}
	if w.Base != nil {
		f |= fBase
	}
	if w.Subtract != nil {
		f |= fSubtract
	}
	return f
}

func (e *Expr) set() exprField {
	var f exprField
	if e.Relation != "" {
		f |= fRelation
	}
	if e.Tupleset != "" {
		f |= fTupleset
	}
	if e.Args != nil {
		f |= fArgs
	}
	if e.Base != nil {
		f |= fBase
	}
	if e.Subtract != nil {
		f |= fSubtract
	}
	return f
}

// UnmarshalJSON decodes one Expr variant and rejects keys that do not belong to it.
func (e *Expr) UnmarshalJSON(b []byte) error {
	var w exprWire
	if err := UnmarshalStrict(b, &w); err != nil {
		return fmt.Errorf("ir: Expr: %w", err)
	}
	if w.Op == nil {
		return fmt.Errorf("ir: Expr: missing \"op\"")
	}
	want, ok := exprShape[*w.Op]
	if !ok {
		return fmt.Errorf("ir: Expr: unknown op %q", *w.Op)
	}
	if got := w.present(); got != want {
		return fmt.Errorf("ir: Expr: op %q has wrong field set (got %05b, want %05b; bits=relation,tupleset,args,base,subtract)", *w.Op, got, want)
	}
	out := Expr{Op: *w.Op, Base: w.Base, Subtract: w.Subtract}
	if w.Relation != nil {
		out.Relation = *w.Relation
	}
	if w.Tupleset != nil {
		out.Tupleset = *w.Tupleset
	}
	if w.Args != nil {
		out.Args = *w.Args
	}
	*e = out
	return nil
}

// MarshalJSON emits exactly the keys of e's variant.
func (e Expr) MarshalJSON() ([]byte, error) {
	want, ok := exprShape[e.Op]
	if !ok {
		return nil, fmt.Errorf("ir: Expr: unknown op %q", e.Op)
	}
	if extra := e.set() &^ want; extra != 0 {
		return nil, fmt.Errorf("ir: Expr: op %q has fields that do not belong to it (%05b)", e.Op, extra)
	}
	op := e.Op
	w := exprWire{Op: &op}
	if want&fRelation != 0 {
		w.Relation = &e.Relation
	}
	if want&fTupleset != 0 {
		w.Tupleset = &e.Tupleset
	}
	if want&fArgs != 0 {
		args := e.Args
		if args == nil {
			args = []Expr{}
		}
		w.Args = &args
	}
	if want&fBase != 0 {
		if e.Base == nil || e.Subtract == nil {
			return nil, fmt.Errorf("ir: Expr: exclude needs both base and subtract")
		}
		w.Base, w.Subtract = e.Base, e.Subtract
	}
	return json.Marshal(w)
}

// ---------------------------------------------------------------------------
// Subject: #/$defs/Subject = {type,id,relation?} | {type,wildcard:true}
// ---------------------------------------------------------------------------

// Subject is either a concrete subject (Type, ID, optional userset Relation)
// or a wildcard T:* (Wildcard=true; ID and Relation empty).
type Subject struct {
	Type     string
	ID       string
	Relation string
	Wildcard bool
}

type subjectWire struct {
	Type     *string `json:"type,omitempty"`
	ID       *string `json:"id,omitempty"`
	Relation *string `json:"relation,omitempty"`
	Wildcard *bool   `json:"wildcard,omitempty"`
}

// UnmarshalJSON decodes either Subject variant and rejects mixtures.
func (s *Subject) UnmarshalJSON(b []byte) error {
	var w subjectWire
	if err := UnmarshalStrict(b, &w); err != nil {
		return fmt.Errorf("ir: Subject: %w", err)
	}
	if w.Type == nil {
		return fmt.Errorf("ir: Subject: missing \"type\"")
	}
	if w.Wildcard != nil {
		if !*w.Wildcard {
			return fmt.Errorf("ir: Subject: wildcard must be true when present")
		}
		if w.ID != nil || w.Relation != nil {
			return fmt.Errorf("ir: Subject: wildcard subject must not have id or relation")
		}
		*s = Subject{Type: *w.Type, Wildcard: true}
		return nil
	}
	if w.ID == nil {
		return fmt.Errorf("ir: Subject: missing \"id\"")
	}
	out := Subject{Type: *w.Type, ID: *w.ID}
	if w.Relation != nil {
		out.Relation = *w.Relation
	}
	*s = out
	return nil
}

// MarshalJSON emits the keys of s's variant.
func (s Subject) MarshalJSON() ([]byte, error) {
	t := s.Type
	w := subjectWire{Type: &t}
	if s.Wildcard {
		if s.ID != "" || s.Relation != "" {
			return nil, fmt.Errorf("ir: Subject: wildcard subject must not have id or relation")
		}
		yes := true
		w.Wildcard = &yes
		return json.Marshal(w)
	}
	id := s.ID
	w.ID = &id
	if s.Relation != "" {
		r := s.Relation
		w.Relation = &r
	}
	return json.Marshal(w)
}
