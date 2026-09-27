package ir

import (
	"fmt"
	"sort"
)

// Mode selects how IR rule 2 is checked (contracts/v3/README.md §IR, D8).
type Mode uint8

const (
	// Strict is the portable tier: an extended feature is a violation.
	Strict Mode = iota
	// Extended accepts the extended features and reports them.
	Extended
)

// Violation is one well-formedness failure.
type Violation struct {
	Rule string // "version", "1", "2", "2-portable", "3", "4", "shape", "allowed", "tuple", "unit"
	Path string // e.g. "types[document].relations[viewer].expr.args[1]"
	Msg  string
}

func (v Violation) String() string { return fmt.Sprintf("rule %s at %s: %s", v.Rule, v.Path, v.Msg) }

// Index gives name lookups into a module. It is built by NewIndex and is not
// meant to survive mutation of the module.
type Index struct {
	Types map[string]*TypeDef
	Rels  map[RelKey]*RelDef
	Conds map[string]bool
}

// NewIndex indexes m. On duplicate names the first definition wins.
func NewIndex(m *Module) *Index {
	ix := &Index{Types: map[string]*TypeDef{}, Rels: map[RelKey]*RelDef{}, Conds: map[string]bool{}}
	for i := range m.Types {
		t := &m.Types[i]
		if _, ok := ix.Types[t.Name]; !ok {
			ix.Types[t.Name] = t
		}
		for j := range t.Relations {
			k := RelKey{t.Name, t.Relations[j].Name}
			if _, ok := ix.Rels[k]; !ok {
				ix.Rels[k] = &t.Relations[j]
			}
		}
	}
	for _, c := range m.Conditions {
		ix.Conds[c.Name] = true
	}
	return ix
}

// ContainsThis reports whether e contains a `this` node at any depth.
func ContainsThis(e *Expr) bool {
	if e == nil {
		return false
	}
	switch e.Op {
	case OpThis:
		return true
	case OpUnion, OpIntersect:
		for i := range e.Args {
			if ContainsThis(&e.Args[i]) {
				return true
			}
		}
	case OpExclude:
		return ContainsThis(e.Base) || ContainsThis(e.Subtract)
	}
	return false
}

// ArrowFeatures returns the extended features that arrow(ts, r') on type
// typ uses, given the index. It returns nil for a portable arrow, and nil
// also when ts does not exist (that is a rule-2 violation, reported elsewhere).
// A wildcard entry in ts.allowed is not a feature but a violation (see
// TuplesetHasWildcard).
func (ix *Index) ArrowFeatures(typ, ts, target string) []ExtendedFeature {
	tsDef := ix.Rels[RelKey{typ, ts}]
	if tsDef == nil {
		return nil
	}
	var fs []ExtendedFeature
	seen := map[ExtendedFeature]bool{}
	add := func(f ExtendedFeature) {
		if !seen[f] {
			seen[f] = true
			fs = append(fs, f)
		}
	}
	for _, a := range tsDef.Allowed {
		if a.Wildcard != nil && *a.Wildcard {
			continue // ill-formed in v3; reported by Typecheck
		}
		if a.Relation != "" {
			add(FeatArrowTuplesetUserset)
		}
		// The target is T:id for a plain entry and, with the relation
		// dropped (v3), for a userset entry T#rel too.
		if _, ok := ix.Rels[RelKey{a.Type, target}]; !ok {
			add(FeatArrowTargetPartial)
		}
	}
	return fs
}

// Typecheck checks the well-formedness rules of contracts/v3/README.md §IR
// (rules 1-4 plus expression shape) and returns every violation found, in a
// deterministic order, together with the sorted set of extended features the
// module uses. In Strict mode every used feature is also a violation
// (rule "2-portable"). Tuples are checked separately by CheckTuples.
func Typecheck(m Module, mode Mode) ([]Violation, []ExtendedFeature) {
	var vs []Violation
	add := func(rule, path, format string, a ...any) {
		vs = append(vs, Violation{rule, path, fmt.Sprintf(format, a...)})
	}
	if m.IRVersion != IRVersion {
		add("version", "ir_version", "got %q, want %q", m.IRVersion, IRVersion)
	}
	ix := NewIndex(&m)
	feats := map[ExtendedFeature]bool{}

	seenT := map[string]bool{}
	for _, t := range m.Types {
		tp := "types[" + t.Name + "]"
		if t.Name == "" {
			add("shape", tp, "empty type name")
		}
		if seenT[t.Name] {
			add("1", tp, "duplicate type %q", t.Name)
		}
		seenT[t.Name] = true
		seenR := map[string]bool{}
		for _, r := range t.Relations {
			rp := tp + ".relations[" + r.Name + "]"
			if r.Name == "" {
				add("shape", rp, "empty relation name")
			}
			if seenR[r.Name] {
				add("1", rp, "duplicate relation %q on type %q", r.Name, t.Name)
			}
			seenR[r.Name] = true

			hasThis := ContainsThis(&r.Expr)
			if hasThis && len(r.Allowed) == 0 {
				add("3", rp, "expr contains this but allowed is empty")
			}
			if !hasThis && len(r.Allowed) > 0 {
				add("3", rp, "allowed is non-empty but expr does not contain this")
			}
			for i, a := range r.Allowed {
				ap := fmt.Sprintf("%s.allowed[%d]", rp, i)
				wild := a.Wildcard != nil && *a.Wildcard
				if a.Wildcard != nil && !*a.Wildcard {
					add("allowed", ap, "wildcard must be true when present")
				}
				if ix.Types[a.Type] == nil {
					add("allowed", ap, "unknown type %q", a.Type)
				}
				if wild && a.Relation != "" {
					add("allowed", ap, "entry is both a wildcard and a userset")
				}
				if a.Relation != "" && ix.Types[a.Type] != nil && ix.Rels[RelKey{a.Type, a.Relation}] == nil {
					add("allowed", ap, "userset %s#%s: relation does not exist", a.Type, a.Relation)
				}
				if a.Condition != "" && !ix.Conds[a.Condition] {
					add("4", ap, "unknown condition %q", a.Condition)
				}
			}
			checkExpr(&r.Expr, rp+".expr", t.Name, ix, mode, feats, add)
		}
	}
	seenC := map[string]bool{}
	for _, c := range m.Conditions {
		if seenC[c.Name] {
			add("1", "conditions["+c.Name+"]", "duplicate condition %q", c.Name)
		}
		seenC[c.Name] = true
	}
	return vs, sortedFeatures(feats)
}

func sortedFeatures(set map[ExtendedFeature]bool) []ExtendedFeature {
	out := make([]ExtendedFeature, 0, len(set))
	for f := range set {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func checkExpr(e *Expr, path, typ string, ix *Index, mode Mode, feats map[ExtendedFeature]bool,
	add func(rule, path, format string, a ...any)) {
	switch e.Op {
	case OpThis, OpNil:
	case OpComputed:
		if ix.Rels[RelKey{typ, e.Relation}] == nil {
			add("2", path, "computed(%s): no relation %q on type %q", e.Relation, e.Relation, typ)
		}
	case OpArrow:
		if ix.Rels[RelKey{typ, e.Tupleset}] == nil {
			add("2", path, "arrow(%s,%s): tupleset %q is not a relation of type %q", e.Tupleset, e.Relation, e.Tupleset, typ)
			return
		}
		for _, a := range ix.Rels[RelKey{typ, e.Tupleset}].Allowed {
			if a.Wildcard != nil && *a.Wildcard {
				add("2", path, "arrow(%s,%s): tupleset %q admits wildcard %s:* (removed in v3, ill-formed in every tier)",
					e.Tupleset, e.Relation, e.Tupleset, a.Type)
			}
		}
		for _, f := range ix.ArrowFeatures(typ, e.Tupleset, e.Relation) {
			feats[f] = true
			if mode == Strict {
				add("2-portable", path, "arrow(%s,%s) uses extended feature %s", e.Tupleset, e.Relation, f)
			}
		}
	case OpUnion, OpIntersect:
		if len(e.Args) < 2 {
			add("shape", path, "%s needs >=2 args, got %d", e.Op, len(e.Args))
		}
		for i := range e.Args {
			checkExpr(&e.Args[i], fmt.Sprintf("%s.args[%d]", path, i), typ, ix, mode, feats, add)
		}
	case OpExclude:
		if e.Base == nil || e.Subtract == nil {
			add("shape", path, "exclude needs base and subtract")
			return
		}
		checkExpr(e.Base, path+".base", typ, ix, mode, feats, add)
		checkExpr(e.Subtract, path+".subtract", typ, ix, mode, feats, add)
	default:
		add("shape", path, "unknown op %q", e.Op)
	}
}

// SubjectMatchesAllowed reports whether a tuple subject (with the tuple's
// condition name, possibly "") is admitted by the allowed entry a.
func SubjectMatchesAllowed(s Subject, cond string, a SubjRef) bool {
	if s.Type != a.Type || cond != a.Condition {
		return false
	}
	wild := a.Wildcard != nil && *a.Wildcard
	switch {
	case s.Wildcard:
		return wild
	case s.Relation != "":
		return !wild && a.Relation == s.Relation
	default:
		return !wild && a.Relation == ""
	}
}

// CheckTuples checks that every tuple names an existing object type and
// relation, is admitted by that relation's allowed list, and names declared
// conditions (README §IR rules 3-4, "tuples respect allowed").
func CheckTuples(m Module, ts []Tuple) []Violation {
	ix := NewIndex(&m)
	var vs []Violation
	for i, t := range ts {
		p := fmt.Sprintf("tuples[%d]", i)
		add := func(rule, format string, a ...any) {
			vs = append(vs, Violation{rule, p, fmt.Sprintf(format, a...)})
		}
		if t.Object.Type == "" || t.Object.ID == "" {
			add("tuple", "object needs type and id")
			continue
		}
		if !t.Subject.Wildcard && t.Subject.ID == "" {
			add("tuple", "subject needs an id")
			continue
		}
		rd := ix.Rels[RelKey{t.Object.Type, t.Relation}]
		if rd == nil {
			add("tuple", "no relation %s#%s", t.Object.Type, t.Relation)
			continue
		}
		cond := ""
		if t.Condition != nil {
			cond = t.Condition.Name
			if !ix.Conds[cond] {
				add("4", "unknown condition %q", cond)
			}
		}
		ok := false
		for _, a := range rd.Allowed {
			if SubjectMatchesAllowed(t.Subject, cond, a) {
				ok = true
				break
			}
		}
		if !ok {
			add("tuple", "subject %s (condition %q) not in allowed of %s#%s", SubjectString(t.Subject), cond, t.Object.Type, t.Relation)
		}
	}
	return vs
}

// TypecheckUnit checks a unit's module (Extended mode), tuples, opseq tuples
// and its tier bookkeeping: portable ⇒ no extended feature is used; extended
// ⇒ every used feature is listed in provenance.extended_features. It also
// checks that admitted_stratified agrees with Stratify.
func TypecheckUnit(u Unit) []Violation {
	vs, used := Typecheck(u.Module, Extended)
	vs = append(vs, CheckTuples(u.Module, u.Tuples)...)
	for i, op := range u.Opseq {
		for _, v := range CheckTuples(u.Module, op.Tuples) {
			v.Path = fmt.Sprintf("opseq[%d].%s", i, v.Path)
			vs = append(vs, v)
		}
	}
	listed := map[ExtendedFeature]bool{}
	for _, f := range u.Provenance.ExtendedFeatures {
		listed[f] = true
	}
	switch u.IRTier {
	case TierPortable:
		for _, f := range used {
			vs = append(vs, Violation{"unit", "ir_tier", "portable unit uses extended feature " + string(f)})
		}
		if len(listed) > 0 {
			vs = append(vs, Violation{"unit", "provenance.extended_features", "portable unit lists extended features"})
		}
	case TierExtended:
		for _, f := range used {
			if !listed[f] {
				vs = append(vs, Violation{"unit", "provenance.extended_features", "used feature not listed: " + string(f)})
			}
		}
	default:
		vs = append(vs, Violation{"unit", "ir_tier", fmt.Sprintf("unknown tier %q", u.IRTier)})
	}
	_, err := Stratify(u.Module)
	if (err == nil) != u.AdmittedStratified {
		vs = append(vs, Violation{"unit", "admitted_stratified", fmt.Sprintf("is %v but Stratify says %v", u.AdmittedStratified, err == nil)})
	}
	return vs
}

// SubjectString renders T:id, T:id#r or T:*.
func SubjectString(s Subject) string {
	if s.Wildcard {
		return s.Type + ":*"
	}
	if s.Relation != "" {
		return s.Type + ":" + s.ID + "#" + s.Relation
	}
	return s.Type + ":" + s.ID
}

// TupleString renders T:id#r@subject.
func TupleString(t Tuple) string {
	return t.Object.Type + ":" + t.Object.ID + "#" + t.Relation + "@" + SubjectString(t.Subject)
}
