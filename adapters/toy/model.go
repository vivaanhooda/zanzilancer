package toy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// relKey names a relation of a type.
type relKey struct{ typ, rel string }

// node is one subproblem: relation rel on object typ:id.
type node struct{ typ, id, rel string }

func (n node) key() relKey { return relKey{n.typ, n.rel} }

// rewrite is the compiled form of a relation's expression.
type rewrite struct {
	op       ir.ExprOp
	rel      string     // computed, arrow
	tupleset string     // arrow
	args     []*rewrite // union, intersect; exclude: [base, subtract]
}

// relation is one compiled relation.
type relation struct {
	key     relKey
	allowed []ir.SubjRef
	body    *rewrite
	// hidden relations are pipeline stages of a root-level exclusion
	// (stageName). They cannot be queried.
	hidden bool
}

// entrypoint says: an object that has relation `via` (directly, through a
// computed userset or through an arrow) is a candidate for relation `target`.
type entrypoint struct {
	target relKey
	// kind is OpThis (a tuple on target), OpComputed or OpArrow.
	kind     ir.ExprOp
	via      string // computed: the relation; arrow: r' on the tupleset's target
	tupleset string // arrow only
	// verify: reaching the entrypoint is not enough (it sits below an
	// intersection or an exclusion), so the candidate needs a Check.
	verify bool
}

// model is a compiled, immutable model.
type model struct {
	id    string
	src   ir.Module
	rels  map[relKey]*relation
	types map[string]bool
	conds map[string]*ir.CondDef
	// Entry points, in declaration order: thisEP by target relation,
	// computedEP by (type, via), arrowEP by r' name.
	thisEP     map[relKey][]entrypoint
	computedEP map[relKey][]entrypoint
	arrowEP    map[string][]entrypoint
}

// Hidden pipeline-stage relations of `r: base but not subtract`. "!" cannot
// occur in an IR identifier.
func baseStage(rel string) string     { return rel + "!base" }
func subtractStage(rel string) string { return rel + "!subtract" }

// parseSchema is the engine's own parser. The toy engine's native schema
// language is IR JSON; the engine only ever works on the compiled form.
func parseSchema(native string) (*model, error) {
	var src ir.Module
	if err := ir.UnmarshalStrict([]byte(native), &src); err != nil {
		return nil, fmt.Errorf("toy: schema: %w", err)
	}
	if vs, _ := ir.Typecheck(src, ir.Extended); len(vs) > 0 {
		return nil, fmt.Errorf("toy: schema rejected: %s", vs[0])
	}
	sum := sha256.Sum256([]byte(native))
	m := &model{
		id:         "m_" + hex.EncodeToString(sum[:8]),
		src:        src,
		rels:       map[relKey]*relation{},
		types:      map[string]bool{},
		conds:      map[string]*ir.CondDef{},
		thisEP:     map[relKey][]entrypoint{},
		computedEP: map[relKey][]entrypoint{},
		arrowEP:    map[string][]entrypoint{},
	}
	for i := range src.Conditions {
		m.conds[src.Conditions[i].Name] = &src.Conditions[i]
	}
	for _, t := range src.Types {
		m.types[t.Name] = true
		for _, r := range t.Relations {
			k := relKey{t.Name, r.Name}
			rel := &relation{key: k, allowed: r.Allowed, body: compile(&r.Expr)}
			m.rels[k] = rel
			m.addEntrypoints(k, rel.body, false)
			if rel.body.op == ir.OpExclude {
				for stage, body := range map[string]*rewrite{
					baseStage(r.Name): rel.body.args[0], subtractStage(r.Name): rel.body.args[1],
				} {
					sk := relKey{t.Name, stage}
					m.rels[sk] = &relation{key: sk, allowed: r.Allowed, body: body, hidden: true}
				}
			}
		}
	}
	return m, nil
}

func compile(e *ir.Expr) *rewrite {
	w := &rewrite{op: e.Op, rel: e.Relation, tupleset: e.Tupleset}
	for i := range e.Args {
		w.args = append(w.args, compile(&e.Args[i]))
	}
	if e.Op == ir.OpExclude {
		w.args = []*rewrite{compile(e.Base), compile(e.Subtract)}
	}
	return w
}

// export is the inverse of compile.
func (w *rewrite) export() ir.Expr {
	e := ir.Expr{Op: w.op, Relation: w.rel, Tupleset: w.tupleset}
	switch w.op {
	case ir.OpUnion, ir.OpIntersect:
		for _, a := range w.args {
			e.Args = append(e.Args, a.export())
		}
	case ir.OpExclude:
		b, s := w.args[0].export(), w.args[1].export()
		e.Base, e.Subtract = &b, &s
	}
	return e
}

// addEntrypoints collects the positive leaves of w. Only the first operand of
// an intersection and the base of an exclusion are followed: every object in
// the result must also be in those.
func (m *model) addEntrypoints(target relKey, w *rewrite, verify bool) {
	switch w.op {
	case ir.OpThis:
		m.thisEP[target] = append(m.thisEP[target], entrypoint{target: target, kind: w.op, verify: verify})
	case ir.OpComputed:
		k := relKey{target.typ, w.rel}
		m.computedEP[k] = append(m.computedEP[k], entrypoint{target: target, kind: w.op, via: w.rel, verify: verify})
	case ir.OpArrow:
		m.arrowEP[w.rel] = append(m.arrowEP[w.rel],
			entrypoint{target: target, kind: w.op, via: w.rel, tupleset: w.tupleset, verify: verify})
	case ir.OpUnion:
		for _, a := range w.args {
			m.addEntrypoints(target, a, verify)
		}
	case ir.OpIntersect, ir.OpExclude:
		m.addEntrypoints(target, w.args[0], true)
	}
}

// exportModule translates the compiled model back to IR (Translate).
func (m *model) exportModule() ir.Module {
	out := ir.Module{IRVersion: m.src.IRVersion, Example: m.src.Example, Conditions: m.src.Conditions}
	out.Types = []ir.TypeDef{}
	for _, t := range m.src.Types {
		td := ir.TypeDef{Name: t.Name, Relations: []ir.RelDef{}}
		for _, r := range t.Relations {
			rel := m.rels[relKey{t.Name, r.Name}]
			td.Relations = append(td.Relations, ir.RelDef{Name: r.Name, Allowed: rel.allowed, Expr: rel.body.export()})
		}
		out.Types = append(out.Types, td)
	}
	return out
}

// nativeSchema renders m in the native schema language.
func nativeSchema(m ir.Module) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return "", err
	}
	return b.String(), nil
}

// relationOf resolves a queryable relation.
func (m *model) relationOf(typ, rel string) (*relation, *engineError) {
	if !m.types[typ] {
		return nil, &engineError{codeInvalidQuery, "unknown type " + typ}
	}
	r := m.rels[relKey{typ, rel}]
	if r == nil || r.hidden {
		return nil, &engineError{codeInvalidQuery, "unknown relation " + typ + "#" + rel}
	}
	return r, nil
}

// admits reports whether r's type restrictions admit a tuple with this
// subject and condition name ("" = unconditioned).
func (r *relation) admits(s ir.Subject, condition string) bool {
	for _, a := range r.allowed {
		if a.Type != s.Type || a.Condition != condition {
			continue
		}
		wild := a.Wildcard != nil && *a.Wildcard
		if wild == s.Wildcard && a.Relation == s.Relation {
			return true
		}
	}
	return false
}

// admitsWildcard reports whether r admits typ:* under any condition.
func (r *relation) admitsWildcard(typ string) bool {
	for _, a := range r.allowed {
		if a.Type == typ && a.Wildcard != nil && *a.Wildcard {
			return true
		}
	}
	return false
}

// directOnly: r's body is `this` and r admits no usersets, so membership is a
// plain tuple lookup (planner fast path).
func (r *relation) directOnly() bool {
	if r.body.op != ir.OpThis {
		return false
	}
	for _, a := range r.allowed {
		if a.Relation != "" {
			return false
		}
	}
	return true
}
