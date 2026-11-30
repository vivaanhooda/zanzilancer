package spicedb

// IR -> SpiceDB schema text.
//
//	expr == this             relation r: <allowed>
//	expr without this        permission r = <expr>
//	expr mixing this         split: relation zlt_r: <allowed> and
//	                         permission r = <expr with this := zlt_r>;
//	                         tuples on r are stored on zlt_r
//	arrow(ts, r')            ts is read as stored tuples (README rule 8), so a
//	                         split ts is referenced as zlt_ts->r'
//	conditions               caveats

import (
	"fmt"
	"strings"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

type relKind uint8

const (
	kindRelation relKind = iota
	kindPermission
	kindSplit
)

func kindOf(r *ir.RelDef) relKind {
	switch {
	case r.Expr.Op == ir.OpThis:
		return kindRelation
	case !ir.ContainsThis(&r.Expr):
		return kindPermission
	}
	return kindSplit
}

// storedRelation is the SpiceDB relation holding the tuples of typ#rel. An
// unknown relation maps to its plain name, so the engine itself rejects it.
func storedRelation(ix *ir.Index, typ, rel string) (string, error) {
	if ix != nil {
		if rd := ix.Rels[ir.RelKey{Type: typ, Relation: rel}]; rd != nil && kindOf(rd) == kindSplit {
			return splitName(rel)
		}
	}
	return encName(rel)
}

type emitter struct {
	ix  *ir.Index
	err error
}

// name encodes n and remembers the first error, so emission code stays linear.
func (em *emitter) name(n string) string {
	e, err := encName(n)
	if err != nil && em.err == nil {
		em.err = err
	}
	return e
}

func (em *emitter) stored(typ, rel string) string {
	e, err := storedRelation(em.ix, typ, rel)
	if err != nil && em.err == nil {
		em.err = err
	}
	return e
}

func (em *emitter) ref(s ir.SubjRef) string {
	r := em.name(s.Type)
	switch {
	case s.Wildcard != nil && *s.Wildcard:
		r += ":*"
	case s.Relation != "":
		r += "#" + em.name(s.Relation)
	}
	if s.Condition != "" {
		r += " with " + em.name(s.Condition)
	}
	return r
}

// expr prints e on type typ. self is the stored relation that stands for
// `this`. Every nested operator is parenthesised: SpiceDB's operators have
// precedences of their own and the IR tree must survive unchanged.
func (em *emitter) expr(e *ir.Expr, typ, self string, top bool) string {
	var s string
	switch e.Op {
	case ir.OpThis:
		return self
	case ir.OpComputed:
		return em.name(e.Relation)
	case ir.OpArrow:
		return em.stored(typ, e.Tupleset) + "->" + em.name(e.Relation)
	case ir.OpNil:
		return "nil"
	case ir.OpUnion, ir.OpIntersect:
		sep := " + "
		if e.Op == ir.OpIntersect {
			sep = " & "
		}
		parts := make([]string, len(e.Args))
		for i := range e.Args {
			parts[i] = em.expr(&e.Args[i], typ, self, false)
		}
		s = strings.Join(parts, sep)
	case ir.OpExclude:
		s = em.expr(e.Base, typ, self, false) + " - " + em.expr(e.Subtract, typ, self, false)
	default:
		if em.err == nil {
			em.err = fmt.Errorf("spicedb: unknown op %q", e.Op)
		}
	}
	if top {
		return s
	}
	return "(" + s + ")"
}

var paramTypes = map[string]string{
	"bool": "bool", "int": "int", "string": "string", "duration": "duration",
	"timestamp": "timestamp", "list_int": "list<int>", "list_string": "list<string>",
}

// emitSchema renders m as SpiceDB schema text.
func emitSchema(m ir.Module) (string, error) {
	em := &emitter{ix: ir.NewIndex(&m)}
	var b strings.Builder
	for _, c := range m.Conditions {
		ps := make([]string, len(c.Params))
		for i, p := range c.Params {
			pt, ok := paramTypes[p.Type]
			if !ok {
				return "", fmt.Errorf("spicedb: condition %s: unknown parameter type %q", c.Name, p.Type)
			}
			ps[i] = em.name(p.Name) + " " + pt
		}
		body, err := em.cel(c.Body)
		if err != nil {
			return "", fmt.Errorf("spicedb: condition %s: %w", c.Name, err)
		}
		fmt.Fprintf(&b, "caveat %s(%s) {\n  %s\n}\n\n", em.name(c.Name), strings.Join(ps, ", "), body)
	}
	for _, t := range m.Types {
		fmt.Fprintf(&b, "definition %s {\n", em.name(t.Name))
		for i := range t.Relations {
			r := &t.Relations[i]
			refs := make([]string, len(r.Allowed))
			for j, a := range r.Allowed {
				refs[j] = em.ref(a)
			}
			allowed := strings.Join(refs, " | ")
			self := em.stored(t.Name, r.Name)
			switch kindOf(r) {
			case kindRelation:
				fmt.Fprintf(&b, "  relation %s: %s\n", em.name(r.Name), allowed)
			case kindPermission:
				fmt.Fprintf(&b, "  permission %s = %s\n", em.name(r.Name), em.expr(&r.Expr, t.Name, "", true))
			case kindSplit:
				fmt.Fprintf(&b, "  relation %s: %s\n", self, allowed)
				fmt.Fprintf(&b, "  permission %s = %s\n", em.name(r.Name), em.expr(&r.Expr, t.Name, self, true))
			}
		}
		b.WriteString("}\n\n")
	}
	return b.String(), em.err
}
