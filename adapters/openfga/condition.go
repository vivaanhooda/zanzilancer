package openfga

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// IR operators and the CEL function each one parses to.
var (
	celBinary = map[string]string{
		"==": operators.Equals, "!=": operators.NotEquals,
		"<": operators.Less, "<=": operators.LessEquals,
		">": operators.Greater, ">=": operators.GreaterEquals,
		"in": operators.In, "&&": operators.LogicalAnd, "||": operators.LogicalOr,
	}
	celMember = map[string]string{"starts_with": "startsWith", "ends_with": "endsWith"}

	irBinary = invert(celBinary)
	irMember = invert(celMember)
)

func invert(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[v] = k
	}
	return out
}

// printCEL renders e as CEL source. Every binary operation is parenthesised,
// so the parsed tree has exactly e's shape.
func printCEL(e ir.BoolExpr) (string, error) {
	switch {
	case e.Lit != nil:
		return printLit(e)
	case e.Param != "":
		return e.Param, nil
	case e.List != nil:
		parts, err := printAll(e.List)
		return "[" + strings.Join(parts, ", ") + "]", err
	}
	args, err := printAll(e.Args)
	if err != nil {
		return "", err
	}
	switch {
	case e.Op == "!" && len(args) == 1:
		return "!(" + args[0] + ")", nil
	case celMember[e.Op] != "" && len(args) == 2:
		return args[0] + "." + celMember[e.Op] + "(" + args[1] + ")", nil
	case celBinary[e.Op] != "" && len(args) == 2:
		return "(" + args[0] + " " + e.Op + " " + args[1] + ")", nil
	}
	return "", fmt.Errorf("openfga: condition operator %q with %d arguments has no CEL form", e.Op, len(args))
}

func printAll(es []ir.BoolExpr) ([]string, error) {
	out := make([]string, len(es))
	for i, e := range es {
		s, err := printCEL(e)
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

func printLit(e ir.BoolExpr) (string, error) {
	var s string
	if err := json.Unmarshal(e.Lit, &s); err == nil {
		// strconv.Quote's escapes are a subset of CEL's. A JSON literal is
		// not: CEL rejects the surrogate pairs JSON allows.
		q := strconv.Quote(s)
		if e.Kind == "duration" || e.Kind == "timestamp" {
			return e.Kind + "(" + q + ")", nil
		}
		return q, nil
	}
	return string(e.Lit), nil // true, false or an integer
}

// parseCEL parses src with cel-go, the parser OpenFGA compiles conditions
// with, and maps the AST back to IR.
func parseCEL(src string) (ir.BoolExpr, error) {
	env, err := cel.NewEnv()
	if err != nil {
		return ir.BoolExpr{}, fmt.Errorf("openfga: CEL environment: %w", err)
	}
	tree, issues := env.Parse(src)
	if issues.Err() != nil {
		return ir.BoolExpr{}, fmt.Errorf("openfga: condition %q: %w", src, issues.Err())
	}
	return fromCEL(tree.NativeRep().Expr())
}

func fromCEL(e ast.Expr) (ir.BoolExpr, error) {
	switch e.Kind() {
	case ast.IdentKind:
		return ir.BoolExpr{Param: e.AsIdent()}, nil
	case ast.ListKind:
		xs, err := fromCELAll(e.AsList().Elements())
		return ir.BoolExpr{List: xs}, err
	case ast.LiteralKind:
		switch v := e.AsLiteral().(type) {
		case types.Bool:
			return ir.BoolExpr{Lit: json.RawMessage(strconv.FormatBool(bool(v)))}, nil
		case types.Int:
			return ir.BoolExpr{Lit: json.RawMessage(strconv.FormatInt(int64(v), 10))}, nil
		case types.String:
			b, err := marshalNoEscape(string(v))
			return ir.BoolExpr{Lit: b}, err
		}
		return ir.BoolExpr{}, fmt.Errorf("openfga: CEL literal of type %v has no IR form", e.AsLiteral().Type())
	case ast.CallKind:
		return fromCELCall(e.AsCall())
	}
	return ir.BoolExpr{}, fmt.Errorf("openfga: CEL node kind %v has no IR form", e.Kind())
}

func fromCELCall(c ast.CallExpr) (ir.BoolExpr, error) {
	fn, nodes := c.FunctionName(), c.Args()
	if c.IsMemberFunction() {
		nodes = append([]ast.Expr{c.Target()}, nodes...)
	}
	args, err := fromCELAll(nodes)
	if err != nil {
		return ir.BoolExpr{}, err
	}
	switch {
	case c.IsMemberFunction() && irMember[fn] != "" && len(args) == 2:
		return ir.BoolExpr{Op: irMember[fn], Args: args}, nil
	case c.IsMemberFunction():
	case fn == operators.LogicalNot && len(args) == 1:
		return ir.BoolExpr{Op: "!", Args: args}, nil
	case irBinary[fn] != "" && len(args) == 2:
		return ir.BoolExpr{Op: irBinary[fn], Args: args}, nil
	case (fn == "duration" || fn == "timestamp") && len(args) == 1 && args[0].Lit != nil:
		return ir.BoolExpr{Lit: args[0].Lit, Kind: fn}, nil
	}
	return ir.BoolExpr{}, fmt.Errorf("openfga: CEL call %q has no IR form", fn)
}

func fromCELAll(es []ast.Expr) ([]ir.BoolExpr, error) {
	out := make([]ir.BoolExpr, len(es))
	for i, e := range es {
		x, err := fromCEL(e)
		if err != nil {
			return nil, err
		}
		out[i] = x
	}
	return out, nil
}
