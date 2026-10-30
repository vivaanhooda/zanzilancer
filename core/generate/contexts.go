package generate

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Context shapes: how the two request contexts of a pair differ. One shape is
// drawn uniformly per unit that carries a context pair.
//
// Where the condition types allow it, the condition separates the two contexts
// (one ALLOW, one DENY). The shapes absent_empty, key_order and half of
// json_type differ only in an undeclared key, which the condition cannot see:
// their two correct answers are equal.
const (
	shapeDelimiter   = "delimiter"    // same keys, a delimiter moved between the values
	shapeKeyCount    = "key_count"    // one key fewer, its text embedded in another value
	shapeAbsentEmpty = "absent_empty" // a key absent vs present with ""
	shapeKeyOrder    = "key_order"    // the same nested map, keys in the other order
	shapeJSONType    = "json_type"    // the same text as different JSON types
	shapeNestedList  = "nested_list"  // list elements split at a different place
)

// ContextShapes lists the context shapes in reporting order.
func ContextShapes() []string {
	return []string{shapeDelimiter, shapeKeyCount, shapeAbsentEmpty, shapeKeyOrder, shapeJSONType, shapeNestedList}
}

// Provenance rules of the knob. A style rule is followed by the style itself.
const (
	ruleContextShape = "knob:context_shape:"
	ruleContextStyle = "knob:context_style:"
)

// contextDelims are the separators injected into context values: characters a
// cache-key builder might use to join keys and values.
var contextDelims = []string{",", ":", "|", "#", "@", "/", "=", ";", "&", " ", "\n", "\"", "'", "%3A", "{", "\\"}

// style is one way to print a map entry. Entries are joined by sep; a mark
// may precede or enclose the key, the value, or both.
type style struct {
	sep, kv        string
	mark           string
	markDescriptor string // where the mark goes, for String
	onKey, onValue bool
	enclose        bool // the mark also closes what it opens (quoting)
	trailingSep    bool // the embedded entry ends with a separator
}

// styles is the grammar, as the full cross product of its alternatives:
//
//	entry = mark? key mark? kv mark? value mark?
//	text  = entry (sep entry)* sep?
//
// The alternatives are the ones of widely used text formats, and they are
// combined freely and drawn uniformly. JSON (`"`, `:`, `,`), query strings
// (`&`, `=`), logfmt (space, `=`), delimiter-joined text and the map printing
// of common languages (Go: space and `:`; Python: `'`, `: `, `, `; Ruby: `=>`)
// are all members. No member is weighted.
var styles = buildStyles()

func buildStyles() []style {
	marks := []style{{markDescriptor: "none"}}
	for _, mk := range []string{`"`, "'", "`", "@", "$"} {
		for _, m := range []style{
			{onKey: true}, {onValue: true}, {onKey: true, onValue: true},
			{onKey: true, enclose: true}, {onValue: true, enclose: true}, {onKey: true, onValue: true, enclose: true},
		} {
			m.mark = mk
			m.markDescriptor = "prefix"
			if m.enclose {
				m.markDescriptor = "quote"
			}
			if m.onKey {
				m.markDescriptor += "_key"
			}
			if m.onValue {
				m.markDescriptor += "_value"
			}
			marks = append(marks, m)
		}
	}
	var out []style
	for _, sep := range []string{",", ", ", ";", "&", " ", "|", "\n", "\t", "/"} {
		for _, kv := range []string{"=", ":", ": ", "=>", "|", ","} {
			for _, m := range marks {
				for _, trailing := range []bool{false, true} {
					m.sep, m.kv, m.trailingSep = sep, kv, trailing
					out = append(out, m)
				}
			}
		}
	}
	return out
}

// ContextStyles is the number of styles in the grammar.
func ContextStyles() int { return len(styles) }

func (s style) String() string {
	return fmt.Sprintf("sep=%q kv=%q mark=%q %s trailing=%t", s.sep, s.kv, s.mark, s.markDescriptor, s.trailingSep)
}

// open and end are the marks around a key (or value).
func (s style) open(on bool) string {
	if on {
		return s.mark
	}
	return ""
}

func (s style) end(on bool) string {
	if s.enclose {
		return s.open(on)
	}
	return ""
}

// embed returns a value that starts with first and goes on like the entry
// key/value would, printed in this style. The last value is left unterminated,
// because the printer of the outer value terminates it, unless the style has a
// trailing separator.
func (s style) embed(first, key, value string) string {
	t := first + s.end(s.onValue) + s.sep +
		s.open(s.onKey) + key + s.end(s.onKey) + s.kv + s.open(s.onValue) + value
	if s.trailingSep {
		t += s.end(s.onValue) + s.sep
	}
	return t
}

// contextCase is one drawn context pair.
type contextCase struct {
	rules   []string
	params  []ir.CondParam
	body    ir.BoolExpr
	stored  ir.Context    // context of the conditioned tuple
	request [2]ir.Context // the two request contexts
}

// jsonContext builds a context from alternating keys and values.
func jsonContext(kv ...any) ir.Context {
	c := ir.Context{}
	for i := 0; i < len(kv); i += 2 {
		b, err := json.Marshal(kv[i+1])
		if err != nil {
			panic(err) // only strings, ints, bools, lists and valid RawMessages are passed
		}
		c[kv[i].(string)] = b
	}
	return c
}

func eq(a, b string) ir.BoolExpr {
	return ir.BoolExpr{Op: "==", Args: []ir.BoolExpr{{Param: a}, {Param: b}}}
}

func nonEmpty(p string) ir.BoolExpr {
	return ir.BoolExpr{Op: "!=", Args: []ir.BoolExpr{{Param: p}, {Lit: json.RawMessage(`""`)}}}
}

func both(a, b ir.BoolExpr) ir.BoolExpr {
	return ir.BoolExpr{Op: "&&", Args: []ir.BoolExpr{a, b}}
}

func param(name, typ string) ir.CondParam { return ir.CondParam{Name: name, Type: typ} }

// drawContextCase draws a context pair of a uniformly chosen shape.
//
// Every declared parameter is bound under both contexts, so the condition can
// always be evaluated. A key that only one context has is therefore never a
// declared parameter: an unbound parameter is COND (contracts/v3 rule 9).
func drawContextCase(r *rand.Rand) contextCase {
	return contextCaseOf(r, pick(r, ContextShapes()))
}

func contextCaseOf(r *rand.Rand, shape string) contextCase {
	words := shuffled(r, []string{"red", "blue", "green", "x1", "y2"})
	a, b, c := words[0], words[1], words[2]

	// The condition most shapes use: left equals the stored value, right is set.
	out := contextCase{
		rules:  []string{"knob:context_pair_both_orders", ruleContextShape + shape},
		params: []ir.CondParam{param("left", "string"), param("right", "string"), param("wanted", "string")},
		body:   both(eq("left", "wanted"), nonEmpty("right")),
		stored: jsonContext("wanted", a),
	}
	// Shapes whose contexts the condition cannot tell apart: both answers are
	// ALLOW or both are DENY.
	sameAnswer := func() {
		if chance(r, 0.5) {
			out.stored = jsonContext("wanted", b)
		}
	}
	switch shape {
	case shapeDelimiter:
		d := pick(r, contextDelims)
		out.request = [2]ir.Context{jsonContext("left", a, "right", b+d+c), jsonContext("left", a+d+b, "right", c)}
		out.rules = append(out.rules, "knob:context_delimiter")
	case shapeKeyCount:
		s := pick(r, styles)
		// The extra key follows its host in sorted order: left, mid, right, tail.
		host, other, extra := "left", "right", "mid"
		if chance(r, 0.5) {
			host, other, extra = "right", "left", "tail"
		}
		text := s.embed(a, extra, c)
		out.body = both(eq(host, "wanted"), nonEmpty(other))
		out.request = [2]ir.Context{jsonContext(host, a, other, b, extra, c), jsonContext(host, text, other, b)}
		if chance(r, 0.5) { // the context with fewer keys is the one that passes
			out.stored = jsonContext("wanted", text)
		}
		out.rules = append(out.rules, ruleContextStyle+s.String())
	case shapeAbsentEmpty:
		out.request = [2]ir.Context{jsonContext("left", a, "right", c), jsonContext("left", a, "right", c, "note", "")}
		sameAnswer()
	case shapeKeyOrder:
		// Top-level keys have no order in the IR (ir.Context is a map), and no
		// parameter type is a map, so the order lives in an undeclared value.
		out.request = [2]ir.Context{
			jsonContext("left", a, "right", c, "note", json.RawMessage(`{"one":1,"two":2}`)),
			jsonContext("left", a, "right", c, "note", json.RawMessage(`{"two":2,"one":1}`))}
		sameAnswer()
	case shapeJSONType:
		if chance(r, 0.5) {
			// The same text under the same, undeclared key.
			text := pick(r, []string{"5", "true", "null"})
			out.request = [2]ir.Context{
				jsonContext("left", a, "right", c, "note", text),
				jsonContext("left", a, "right", c, "note", json.RawMessage(text))}
			sameAnswer()
			break
		}
		// The same two texts, each once as a number and once as a string.
		out.params = []ir.CondParam{param("count", "int"), param("label", "string"), param("wanted", "int")}
		out.body = both(eq("count", "wanted"), nonEmpty("label"))
		out.stored = jsonContext("wanted", 5)
		out.request = [2]ir.Context{jsonContext("count", 5, "label", "7"), jsonContext("count", 7, "label", "5")}
	case shapeNestedList:
		d := pick(r, contextDelims)
		out.params = []ir.CondParam{param("items", "list_string"), param("wanted", "string")}
		out.body = ir.BoolExpr{Op: "in", Args: []ir.BoolExpr{{Param: "wanted"}, {Param: "items"}}}
		out.request = [2]ir.Context{jsonContext("items", []string{a, b + d + c}), jsonContext("items", []string{a + d + b, c})}
		if chance(r, 0.5) { // two elements vs one
			out.request = [2]ir.Context{jsonContext("items", []string{a, b}), jsonContext("items", []string{a + d + b})}
		}
	}
	return out
}

// addContextRelation adds document#gated, restricted by the case's condition.
// Nothing refers to it, so it cannot change a witness verdict.
func addContextRelation(m *ir.Module, c contextCase) {
	m.Conditions = append(m.Conditions, ir.CondDef{Name: condCtx, Params: c.params, Body: c.body})
	for i := range m.Types {
		if m.Types[i].Name == tDoc {
			m.Types[i].Relations = append(m.Types[i].Relations, ir.RelDef{Name: relGated,
				Allowed: []ir.SubjRef{{Type: tUser, Condition: condCtx}}, Expr: eThis()})
		}
	}
}

// contextPair returns the tuples and queries of a context pair. The pair is
// asked in both orders, on twin objects, and again inside batches, because
// whichever query runs first fills the cache.
func contextPair(c contextCase) ([]ir.Tuple, []ir.Query) {
	s := ir.Subject{Type: tUser, ID: "user_ctx"}
	objs := []ir.ObjectRef{{Type: tDoc, ID: "document_ctx1"}, {Type: tDoc, ID: "document_ctx2"}}
	var ts []ir.Tuple
	for _, o := range objs {
		t := makeTuple(o, relGated, ir.SubjRef{Type: tUser, Condition: condCtx}, s.ID, originNoise)
		t.Condition.Context = c.stored
		ts = append(ts, t)
	}
	ask := func(o, i int) ir.Query {
		q := checkQuery(s, relGated, objs[o])
		q.Context = c.request[i]
		return q
	}
	return ts, []ir.Query{
		ask(0, 0), ask(0, 1),
		ask(1, 1), ask(1, 0),
		{Kind: "batch_check", Items: []ir.Query{ask(0, 1), ask(0, 0)}},
		{Kind: "batch_check", Items: []ir.Query{ask(1, 0), ask(1, 1)}},
	}
}
