package spicedb

// IR BoolExpr <-> CEL text. Printing is ours; reading back uses the CEL parser
// that SpiceDB itself uses (authzed/cel-go), so the round trip does not depend
// on a parser of our own.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/authzed/cel-go/cel"
	"github.com/authzed/cel-go/common/ast"
	"github.com/authzed/cel-go/common/operators"
	"github.com/authzed/cel-go/common/types"
	"github.com/authzed/cel-go/common/types/ref"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

var celBinary = map[string]bool{"==": true, "!=": true, "<": true, "<=": true, ">": true, ">=": true, "in": true, "&&": true, "||": true}

var celMember = map[string]string{"starts_with": "startsWith", "ends_with": "endsWith"}

func celLit(e ir.BoolExpr) (string, error) {
	var s string
	if err := json.Unmarshal(e.Lit, &s); err == nil {
		q := strconv.QuoteToASCII(s)
		// CEL has no \xNN byte semantics for strings beyond code points; Go's
		// QuoteToASCII only emits \x for code points < 0x80, where both agree.
		if e.Kind == "duration" || e.Kind == "timestamp" {
			return e.Kind + "(" + q + ")", nil
		}
		return q, nil
	}
	t := strings.TrimSpace(string(e.Lit))
	if t == "true" || t == "false" {
		return t, nil
	}
	if _, err := strconv.ParseInt(t, 10, 64); err != nil {
		return "", fmt.Errorf("literal %s is not a bool, int or string", t)
	}
	return t, nil
}

func (em *emitter) cel(e ir.BoolExpr) (string, error) {
	many := func(xs []ir.BoolExpr) ([]string, error) {
		out := make([]string, len(xs))
		for i, x := range xs {
			s, err := em.cel(x)
			if err != nil {
				return nil, err
			}
			out[i] = s
		}
		return out, nil
	}
	switch {
	case e.Lit != nil:
		return celLit(e)
	case e.Param != "":
		return em.name(e.Param), nil
	case e.List != nil:
		xs, err := many(e.List)
		if err != nil {
			return "", err
		}
		return "[" + strings.Join(xs, ", ") + "]", nil
	}
	xs, err := many(e.Args)
	if err != nil {
		return "", err
	}
	switch {
	case e.Op == "!" && len(xs) == 1:
		return "!(" + xs[0] + ")", nil
	case celMember[e.Op] != "" && len(xs) == 2:
		return xs[0] + "." + celMember[e.Op] + "(" + xs[1] + ")", nil
	case celBinary[e.Op] && len(xs) == 2:
		return "(" + xs[0] + " " + e.Op + " " + xs[1] + ")", nil
	}
	return "", fmt.Errorf("cannot print operator %q with %d arguments", e.Op, len(xs))
}

var celOps = map[string]string{
	operators.Equals: "==", operators.NotEquals: "!=", operators.Less: "<", operators.LessEquals: "<=",
	operators.Greater: ">", operators.GreaterEquals: ">=", operators.In: "in", operators.LogicalAnd: "&&",
	operators.LogicalOr: "||", operators.LogicalNot: "!", "startsWith": "starts_with", "endsWith": "ends_with",
}

func celParse(src string) (ir.BoolExpr, error) {
	env, err := cel.NewEnv()
	if err != nil {
		return ir.BoolExpr{}, err
	}
	a, iss := env.Parse(src)
	if iss.Err() != nil {
		return ir.BoolExpr{}, fmt.Errorf("spicedb: cel %q: %w", src, iss.Err())
	}
	return celToIR(a.NativeRep().Expr())
}

func celLitToIR(v ref.Val) (ir.BoolExpr, error) {
	switch x := v.(type) {
	case types.Bool:
		return ir.BoolExpr{Lit: json.RawMessage(strconv.FormatBool(bool(x)))}, nil
	case types.Int:
		return ir.BoolExpr{Lit: json.RawMessage(strconv.FormatInt(int64(x), 10))}, nil
	case types.String:
		b, err := json.Marshal(string(x))
		return ir.BoolExpr{Lit: b}, err
	}
	return ir.BoolExpr{}, fmt.Errorf("spicedb: cel literal of type %s has no IR form", v.Type().TypeName())
}

func celToIR(e ast.Expr) (ir.BoolExpr, error) {
	switch e.Kind() {
	case ast.LiteralKind:
		return celLitToIR(e.AsLiteral())
	case ast.IdentKind:
		return ir.BoolExpr{Param: decName(e.AsIdent())}, nil
	case ast.ListKind:
		out := ir.BoolExpr{List: []ir.BoolExpr{}}
		for _, x := range e.AsList().Elements() {
			b, err := celToIR(x)
			if err != nil {
				return out, err
			}
			out.List = append(out.List, b)
		}
		return out, nil
	case ast.CallKind:
		c := e.AsCall()
		xs := c.Args()
		if c.IsMemberFunction() {
			xs = append([]ast.Expr{c.Target()}, xs...)
		}
		args := make([]ir.BoolExpr, len(xs))
		for i, x := range xs {
			b, err := celToIR(x)
			if err != nil {
				return b, err
			}
			args[i] = b
		}
		fn := c.FunctionName()
		if fn == operators.Negate && len(args) == 1 && args[0].Lit != nil { // -5 parses as -(5) in some forms
			return ir.BoolExpr{Lit: json.RawMessage("-" + string(args[0].Lit))}, nil
		}
		if (fn == "duration" || fn == "timestamp") && len(args) == 1 && args[0].Lit != nil {
			return ir.BoolExpr{Lit: args[0].Lit, Kind: fn}, nil
		}
		if op, ok := celOps[fn]; ok {
			return ir.BoolExpr{Op: op, Args: args}, nil
		}
		return ir.BoolExpr{}, fmt.Errorf("spicedb: cel function %q has no IR form", fn)
	}
	return ir.BoolExpr{}, fmt.Errorf("spicedb: cel expression kind %v has no IR form", e.Kind())
}
