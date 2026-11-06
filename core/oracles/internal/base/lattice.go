package base

import (
	"sort"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

// Outcome is a decision normalised for comparison.
type Outcome struct {
	Dec     ir.Decision
	Err     *ir.DecisionError
	V       semantics.Verdict // point decisions
	IsPoint bool
	Partial bool // enumeration: items ⊆ truth only
}

// OutcomeOf normalises an observation's decision.
func OutcomeOf(rx Relax, o ir.Observation) Outcome {
	d := o.Decision
	out := Outcome{Dec: d}
	if d.Enum != nil {
		e := d.Enum
		out.Partial = e.Partiality != semantics.PartialityComplete || e.StreamErrorAfter != nil || d.Error != nil
		if rx.MayUnderfill && ((rx.DefaultListLimit > 0 && len(e.Items) >= rx.DefaultListLimit) ||
			(rx.DeadlineUS > 0 && o.LatencyUS >= rx.DeadlineUS*9/10)) {
			out.Partial = true
		}
		// An error after some items leaves a usable subset of the truth.
		if d.Error != nil && len(e.Items) == 0 {
			out.Err = d.Error
		}
		return out
	}
	if d.Error != nil {
		out.Err = d.Error
		return out
	}
	if d.Verdict != nil {
		out.IsPoint = true
		out.V, _ = semantics.Decision{Decision: d}.VerdictOf()
	}
	return out
}

// Error classes of decision.schema.json.
const (
	ClassInvalid     = "invalid_input"
	ClassUnsupported = "unsupported_feature"
	ClassExhausted   = "resource_exhausted"
	ClassTimeout     = "timeout"
	ClassInternal    = "internal"
	ClassHarness     = "harness"
)

// Rejected: the engine refused the request rather than failing on it.
func Rejected(e *ir.DecisionError) bool {
	return e != nil && (e.Class == ClassInvalid || e.Class == ClassUnsupported)
}

// LimitError: the engine gave up at a limit (or on a cycle).
func LimitError(e *ir.DecisionError) bool {
	return e != nil && (e.Class == ClassExhausted || e.Class == ClassTimeout)
}

// RelaxesLimit reports whether the profile allows e in place of an answer.
func (r Relax) RelaxesLimit(e *ir.DecisionError) bool {
	if e == nil {
		return false
	}
	switch e.Class {
	case ClassExhausted:
		return r.CycleIsError || r.DepthLimit
	case ClassTimeout:
		return r.CycleIsError // P-3: time exhaustion on cyclic data
	}
	return false
}

// Rel is the result of comparing two outcomes of the same query.
type Rel int

// Comparison results. ErrVsAnswer is never a violation, it is measured.
const (
	RelEqual Rel = iota
	RelDiff
	RelErrVsAnswer
	RelIncomparable
)

// Tri is three-valued membership.
type Tri int

// Membership values.
const (
	No Tri = iota
	Yes
	Unknown
)

// FreshSubjectID is an id no generated unit uses.
const freshID = "zlfreshprobe"

// FreshSubject returns a concrete subject of type typ that occurs nowhere in
// the state, so only a wildcard can contain it.
func FreshSubject(st *State, typ string) ir.Subject {
	id := freshID
	for used := true; used; {
		used = false
		for _, t := range st.Tuples {
			if t.Subject.ID == id || t.Object.ID == id {
				used, id = true, id+"x"
				break
			}
		}
	}
	return ir.Subject{Type: typ, ID: id}
}

func subjIn(xs []ir.Subject, s ir.Subject) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Member reports whether the enumeration outcome contains s. For
// list_objects s is the object as a plain subject. The wildcard itself is
// represented by the fresh subject, see compareEnum.
func Member(rx Relax, q ir.Query, o Outcome, s ir.Subject) Tri {
	e := o.Dec.Enum
	if subjIn(e.Items, s) {
		return Yes
	}
	if q.Kind == "list_subjects" && s.Relation == "" && !s.Wildcard {
		for i, it := range e.Items {
			if !it.Wildcard || it.Type != s.Type {
				continue
			}
			for _, x := range e.Excluded {
				if x.WildcardIndex == i && subjIn(x.Subjects, s) {
					return No
				}
			}
			switch {
			case o.Partial:
				return Unknown // the exclusion list may be cut too
			case rx.ExcludedNotListed && len(s.ID) >= len(freshID) && s.ID[:len(freshID)] == freshID:
				return Yes
			case rx.ExcludedNotListed:
				return Unknown
			}
			return Yes
		}
	}
	if o.Partial {
		return Unknown
	}
	if rx.WildcardNotListed && q.Kind == "list_subjects" && s.Relation == "" {
		// Whether s is covered by an unreported wildcard cannot be seen.
		return Unknown
	}
	return No
}

// Candidates returns the subjects (or objects, as subjects) over which two
// enumeration answers of q are compared.
func Candidates(st *State, q ir.Query, outs ...Outcome) []ir.Subject {
	set := map[ir.Subject]bool{}
	for _, o := range outs {
		if o.Dec.Enum == nil {
			continue
		}
		for _, it := range o.Dec.Enum.Items {
			if !it.Wildcard {
				set[it] = true
			}
		}
		for _, x := range o.Dec.Enum.Excluded {
			for _, s := range x.Subjects {
				set[s] = true
			}
		}
	}
	if q.Kind == "list_subjects" {
		for _, ts := range [][]ir.Tuple{st.Tuples, q.ContextualTuples} {
			for _, t := range ts {
				if s := t.Subject; !s.Wildcard && s.Type == q.SubjectType && s.Relation == q.SubjectRelation {
					set[s] = true
				}
			}
		}
		if q.SubjectRelation == "" {
			set[FreshSubject(st, q.SubjectType)] = true
		}
	}
	out := make([]ir.Subject, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return ir.SubjectString(out[i]) < ir.SubjectString(out[j]) })
	return out
}

func itemVerdict(e *ir.Enum, s ir.Subject) string {
	if len(e.ItemVerdicts) != len(e.Items) {
		return ""
	}
	for i, it := range e.Items {
		if it == s {
			return e.ItemVerdicts[i]
		}
	}
	return ""
}

// Comparison is the result of Compare.
type Comparison struct {
	Rel  Rel
	Item *ir.Subject // enumeration: the disputed member
	AHas bool        // enumeration: a contains Item
}

// Compare compares two answers to the same query at the same state.
//
// moduloErrors relaxes every error-versus-answer pair (preserving_modulo_errors
// axes). Otherwise an error against an answer is relaxed only if the profile
// allows that error, or, when rejectOK is set, if the engine refused the
// request. Two errors are equal whatever their class or granularity.
// ALLOW versus DENY is never relaxed.
func Compare(rx Relax, st *State, q ir.Query, a, b Outcome, moduloErrors, rejectOK bool) Comparison {
	if a.Err != nil || b.Err != nil {
		if a.Err != nil && b.Err != nil {
			return Comparison{Rel: RelEqual}
		}
		e, other := a.Err, b
		if e == nil {
			e, other = b.Err, a
		}
		condErr := rx.CondAsError && e.Class == ClassInvalid && other.IsPoint && other.V == semantics.Cond
		if moduloErrors || rx.RelaxesLimit(e) || condErr || (rejectOK && Rejected(e)) {
			return Comparison{Rel: RelErrVsAnswer}
		}
		return Comparison{Rel: RelDiff}
	}
	if a.IsPoint != b.IsPoint {
		return Comparison{Rel: RelIncomparable}
	}
	if a.IsPoint {
		if a.V == b.V {
			return Comparison{Rel: RelEqual}
		}
		return Comparison{Rel: RelDiff}
	}
	if a.Dec.Enum == nil || b.Dec.Enum == nil {
		return Comparison{Rel: RelIncomparable} // expand trees are compared by O3 only
	}
	known := false
	for _, s := range Candidates(st, q, a, b) {
		ma, mb := Member(rx, q, a, s), Member(rx, q, b, s)
		if ma == Unknown || mb == Unknown {
			continue
		}
		known = true
		if ma != mb {
			return Comparison{Rel: RelDiff, Item: &s, AHas: ma == Yes}
		}
		va, vb := itemVerdict(a.Dec.Enum, s), itemVerdict(b.Dec.Enum, s)
		if ma == Yes && va != "" && vb != "" && va != vb {
			return Comparison{Rel: RelDiff, Item: &s, AHas: true}
		}
	}
	if !known && (a.Partial || b.Partial) {
		return Comparison{Rel: RelIncomparable}
	}
	return Comparison{Rel: RelEqual}
}

// LessEq reports whether a ⊑ b: the verdict may only rise, the set only grow.
// A violation names the disputed member for enumerations. ok is false when
// the pair decides nothing (errors, partial sides).
func LessEq(rx Relax, st *State, q ir.Query, a, b Outcome) (holds, ok bool, item *ir.Subject) {
	if a.Err != nil || b.Err != nil || a.IsPoint != b.IsPoint {
		return true, false, nil
	}
	if a.IsPoint {
		return a.V <= b.V, true, nil
	}
	if a.Dec.Enum == nil || b.Dec.Enum == nil {
		return true, false, nil
	}
	for _, s := range Candidates(st, q, a, b) {
		if Member(rx, q, a, s) == Yes && Member(rx, q, b, s) == No {
			return false, true, &s
		}
	}
	return true, true, nil
}
