package toy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// A condition value is bool, int64, string, time.Duration, time.Time or
// []any of int64 / string. (CEL subset of ir.schema.json BoolExpr.)

// evalCondition is ν of contract rule 9: COND unless every parameter is bound
// by the merged context (the tuple's context wins), otherwise ALLOW or DENY.
func evalCondition(def *ir.CondDef, tupleCtx, requestCtx ir.Context) (verdict, error) {
	env := make(map[string]any, len(def.Params))
	for _, p := range def.Params {
		raw, ok := tupleCtx[p.Name]
		if !ok {
			raw, ok = requestCtx[p.Name]
		}
		if !ok {
			return cond, nil
		}
		v, err := bindParam(raw, p.Type)
		if err != nil {
			return deny, fmt.Errorf("parameter %s: %w", p.Name, err)
		}
		env[p.Name] = v
	}
	v, err := evalBool(&def.Body, env)
	if err != nil {
		return deny, err
	}
	b, ok := v.(bool)
	if !ok {
		return deny, fmt.Errorf("condition %s is not boolean", def.Name)
	}
	if b {
		return allow, nil
	}
	return deny, nil
}

func decodeJSON(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

func bindParam(raw json.RawMessage, typ string) (any, error) {
	v, err := decodeJSON(raw)
	if err != nil {
		return nil, err
	}
	if elem, isList := strings.CutPrefix(typ, "list_"); isList {
		xs, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("not a list")
		}
		out := make([]any, len(xs))
		for i, x := range xs {
			if out[i], err = scalar(x, elem); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return scalar(v, typ)
}

func scalar(v any, typ string) (any, error) {
	switch x := v.(type) {
	case bool:
		if typ == "bool" {
			return x, nil
		}
	case json.Number:
		if typ == "int" {
			return strconv.ParseInt(x.String(), 10, 64)
		}
	case string:
		switch typ {
		case "string":
			return x, nil
		case "duration":
			return time.ParseDuration(x)
		case "timestamp":
			return time.Parse(time.RFC3339Nano, x)
		}
	}
	return nil, fmt.Errorf("value is not of type %s", typ)
}

func evalBool(e *ir.BoolExpr, env map[string]any) (any, error) {
	switch {
	case e.Param != "":
		v, ok := env[e.Param]
		if !ok {
			return nil, fmt.Errorf("undeclared parameter %s", e.Param)
		}
		return v, nil
	case e.Op != "":
		return evalOp(e, env)
	case e.Lit != nil:
		v, err := decodeJSON(e.Lit)
		if err != nil {
			return nil, err
		}
		kind := e.Kind
		if kind == "" {
			switch v.(type) {
			case bool:
				kind = "bool"
			case json.Number:
				kind = "int"
			default:
				kind = "string"
			}
		}
		return scalar(v, kind)
	default:
		out := make([]any, len(e.List))
		for i := range e.List {
			v, err := evalBool(&e.List[i], env)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	}
}

func evalOp(e *ir.BoolExpr, env map[string]any) (any, error) {
	want := 2
	if e.Op == "!" {
		want = 1
	}
	if len(e.Args) != want {
		return nil, fmt.Errorf("operator %s needs %d operand(s)", e.Op, want)
	}
	x, err := evalBool(&e.Args[0], env)
	if err != nil {
		return nil, err
	}
	if e.Op == "!" || e.Op == "&&" || e.Op == "||" {
		b, ok := x.(bool)
		if !ok {
			return nil, fmt.Errorf("operator %s needs booleans", e.Op)
		}
		switch {
		case e.Op == "!":
			return !b, nil
		case e.Op == "&&" && !b, e.Op == "||" && b:
			return b, nil
		}
		y, err := evalBool(&e.Args[1], env)
		if err != nil {
			return nil, err
		}
		if _, ok := y.(bool); !ok {
			return nil, fmt.Errorf("operator %s needs booleans", e.Op)
		}
		return y, nil
	}
	y, err := evalBool(&e.Args[1], env)
	if err != nil {
		return nil, err
	}
	switch e.Op {
	case "in":
		xs, ok := y.([]any)
		if !ok {
			return nil, fmt.Errorf("operator in needs a list")
		}
		for _, v := range xs {
			if c, err := compare(x, v); err != nil {
				return nil, err
			} else if c == 0 {
				return true, nil
			}
		}
		return false, nil
	case "starts_with", "ends_with":
		a, ok1 := x.(string)
		b, ok2 := y.(string)
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("operator %s needs strings", e.Op)
		}
		if e.Op == "starts_with" {
			return strings.HasPrefix(a, b), nil
		}
		return strings.HasSuffix(a, b), nil
	}
	c, err := compare(x, y)
	if err != nil {
		return nil, err
	}
	switch e.Op {
	case "==":
		return c == 0, nil
	case "!=":
		return c != 0, nil
	case "<":
		return c < 0, nil
	case "<=":
		return c <= 0, nil
	case ">":
		return c > 0, nil
	case ">=":
		return c >= 0, nil
	}
	return nil, fmt.Errorf("unknown operator %s", e.Op)
}

// compare orders two values of the same type. Lists compare element by
// element, then by length.
func compare(x, y any) (int, error) {
	switch a := x.(type) {
	case bool:
		if b, ok := y.(bool); ok {
			switch {
			case a == b:
				return 0, nil
			case b:
				return -1, nil
			}
			return 1, nil
		}
	case int64:
		if b, ok := y.(int64); ok {
			switch {
			case a < b:
				return -1, nil
			case a > b:
				return 1, nil
			}
			return 0, nil
		}
	case string:
		if b, ok := y.(string); ok {
			return strings.Compare(a, b), nil
		}
	case time.Duration:
		if b, ok := y.(time.Duration); ok {
			return compare(int64(a), int64(b))
		}
	case time.Time:
		if b, ok := y.(time.Time); ok {
			return a.Compare(b), nil
		}
	case []any:
		if b, ok := y.([]any); ok {
			for i := 0; i < len(a) && i < len(b); i++ {
				if c, err := compare(a[i], b[i]); c != 0 || err != nil {
					return c, err
				}
			}
			return len(a) - len(b), nil
		}
	}
	return 0, fmt.Errorf("cannot compare %T with %T", x, y)
}
