package coverage

import (
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Factor is one shape feature with its finite set of levels.
type Factor struct {
	Name   string
	Levels []string
}

// Factor indices into Factors.
const (
	FUnion = iota
	FIntersect
	FExclude
	FArrow
	FComputed
	FDepth
	FArrowOver
	FRecursion
	FWildcard
	FCondition
	FFanout
	FQueryClass
	NumFactors
)

// Levels of the operator factors.
const (
	No = iota
	Yes
)

// Levels of FDepth.
const (
	Depth1 = iota
	Depth2
	Depth3
	Depth4Plus
)

// Levels of FArrowOver: which operators occur in the body of some arrow target.
const (
	OverNone = iota
	OverExclude
	OverIntersect
	OverBoth
)

// Levels of FRecursion.
const (
	RecNone = iota
	RecSelfUserset
	RecHierarchy1
	RecHierarchy2Plus
)

// Levels of FWildcard.
const (
	WildNone = iota
	WildPlain
	WildConditioned
	WildMixed
)

// Levels of FCondition.
const (
	CondNone = iota
	CondDirect
	CondWildcard
	CondArrowed
	CondMulti
)

// Levels of FFanout.
const (
	Fan1 = iota
	Fan2to4
	Fan5to16
	Fan17Plus
)

// Levels of FQueryClass. A unit can realise several.
const (
	QPoint = iota
	QBatch
	QEnumerate
	QExpand
)

// Factors is the covering domain, indexed by the F* constants. Level names of
// the last five factors are the unit.schema.json enum values.
var Factors = []Factor{
	{"op_union", []string{"no", "yes"}},
	{"op_intersect", []string{"no", "yes"}},
	{"op_exclude", []string{"no", "yes"}},
	{"op_arrow", []string{"no", "yes"}},
	{"op_computed", []string{"no", "yes"}},
	{"depth", []string{"d1", "d2", "d3", "d4_plus"}},
	{"arrow_over", []string{"none", "exclude", "intersect", "both"}},
	{"recursion", []string{"none", "self_userset", "hierarchy_cycle_1", "hierarchy_cycle_2_plus"}},
	{"wildcard", []string{"none", "plain", "conditioned", "mixed"}},
	{"condition", []string{"none", "on_direct", "on_wildcard", "on_arrowed", "multi_caveated_branches"}},
	{"fanout", []string{"f1", "f2_4", "f5_16", "f17_plus"}},
	{"query_class", []string{"point", "batch", "enumerate", "expand"}},
}

// Row assigns one level to every factor; Unset marks a free factor.
type Row [NumFactors]int

// Unset is the value of an unassigned factor in a Row.
const Unset = -1

// EmptyRow returns a Row with every factor Unset.
func EmptyRow() Row {
	var r Row
	for i := range r {
		r[i] = Unset
	}
	return r
}

// rule forbids every row whose listed factors all have one of the listed levels.
type rule struct {
	name string
	when map[int][]int
}

// universalRules hold for every Typecheck-clean unit by definition of the
// factors (generate.ShapeVector), so the combinations they forbid can never be
// realised by any generator and are left out of the coverage denominator.
// TestNoUnitRealisesInfeasible checks this against the units of every arm.
var universalRules = []rule{
	{"arrow_over needs arrow", map[int][]int{FArrow: {No}, FArrowOver: {OverExclude, OverIntersect, OverBoth}}},
	{"hierarchy recursion needs arrow", map[int][]int{FArrow: {No}, FRecursion: {RecHierarchy1, RecHierarchy2Plus}}},
	{"on_arrowed needs arrow", map[int][]int{FArrow: {No}, FCondition: {CondArrowed}}},
	{"arrow over exclude needs exclude", map[int][]int{FExclude: {No}, FArrowOver: {OverExclude, OverBoth}}},
	{"arrow over intersect needs intersect", map[int][]int{FIntersect: {No}, FArrowOver: {OverIntersect, OverBoth}}},
	{"union needs depth 2", map[int][]int{FUnion: {Yes}, FDepth: {Depth1}}},
	{"intersect needs depth 2", map[int][]int{FIntersect: {Yes}, FDepth: {Depth1}}},
	{"exclude needs depth 2", map[int][]int{FExclude: {Yes}, FDepth: {Depth1}}},
	{"depth 2 needs an operator", map[int][]int{FUnion: {No}, FIntersect: {No}, FExclude: {No}, FDepth: {Depth2, Depth3, Depth4Plus}}},
	{"conditioned wildcard is a condition", map[int][]int{FWildcard: {WildConditioned, WildMixed}, FCondition: {CondNone, CondDirect}}},
	{"on_wildcard needs a conditioned wildcard", map[int][]int{FWildcard: {WildNone, WildPlain}, FCondition: {CondWildcard}}},
	{"multi needs an operator", map[int][]int{FCondition: {CondMulti}, FDepth: {Depth1}}},
}

// buildRules are extra restrictions on the rows a generator can build under
// the P0 profiles, where `this` occurs once per relation: without computed and
// arrow an operator would have only one possible leaf. They restrict planning
// only. No pair is lost through them (TestBuildablePairsEqualFeasiblePairs).
var buildRules = []rule{
	{"operators need a leaf other than this", map[int][]int{FArrow: {No}, FComputed: {No}, FDepth: {Depth2, Depth3, Depth4Plus}}},
}

func (r rule) violatedBy(row Row) bool {
	for f, levels := range r.when {
		if row[f] == Unset || !slices.Contains(levels, row[f]) {
			return false
		}
	}
	return true
}

// Feasible reports whether the partial row can be completed without breaking
// a universal rule.
func Feasible(row Row) bool { return completable(row, 0, universalRules) }

// Buildable is Feasible plus the generator's own build rules.
func Buildable(row Row) bool { return completable(row, 0, allRules) }

var allRules = slices.Concat(universalRules, buildRules)

func completable(row Row, f int, rules []rule) bool {
	for _, r := range rules {
		if r.violatedBy(row) {
			return false
		}
	}
	for f < NumFactors && row[f] != Unset {
		f++
	}
	// Fan-out and query class occur in no rule, so any level completes them.
	if f >= FFanout {
		return true
	}
	for l := range Factors[f].Levels {
		row[f] = l
		if completable(row, f+1, rules) {
			return true
		}
	}
	return false
}

// Realisation lists, per factor, the levels a unit realises: exactly one for
// every factor except query_class.
type Realisation [NumFactors][]int

// Realise reads the factor levels back from a shape vector.
func Realise(sv ir.ShapeVector) Realisation {
	var out Realisation
	op := func(f int, name string) {
		out[f] = []int{No}
		if sv.Operators[name] > 0 {
			out[f] = []int{Yes}
		}
	}
	op(FUnion, "union")
	op(FIntersect, "intersect")
	op(FExclude, "exclude")
	op(FArrow, "arrow")
	op(FComputed, "computed")
	out[FDepth] = []int{min(max(sv.MaxDepth, 1), 4) - 1}
	over := OverNone
	if sv.ArrowOverExclude != nil && *sv.ArrowOverExclude {
		over |= OverExclude
	}
	if sv.ArrowOverIntersect != nil && *sv.ArrowOverIntersect {
		over |= OverIntersect
	}
	out[FArrowOver] = []int{over}
	switch n, isCycle := strings.CutPrefix(sv.Recursion, "hierarchy_cycle_"); {
	case isCycle && n == "1":
		out[FRecursion] = []int{RecHierarchy1}
	case isCycle:
		out[FRecursion] = []int{RecHierarchy2Plus}
	default:
		out[FRecursion] = []int{max(0, slices.Index(Factors[FRecursion].Levels, sv.Recursion))}
	}
	named := func(f int, level string) { out[f] = []int{max(0, slices.Index(Factors[f].Levels, level))} }
	named(FWildcard, sv.Wildcard)
	named(FCondition, sv.Condition)
	named(FFanout, sv.Fanout)
	for l, name := range Factors[FQueryClass].Levels {
		if slices.Contains(sv.QueryClass, name) {
			out[FQueryClass] = append(out[FQueryClass], l)
		}
	}
	return out
}

// Has reports whether the realisation contains combination c.
func (r Realisation) Has(c Combo) bool {
	for i, f := range c.Factors {
		if !slices.Contains(r[f], c.Levels[i]) {
			return false
		}
	}
	return true
}

// Combo is one t-way combination: Levels[i] is the level of factor Factors[i].
type Combo struct {
	Factors []int
	Levels  []int
}

// Row returns the partial row that fixes exactly c.
func (c Combo) Row() Row {
	r := EmptyRow()
	for i, f := range c.Factors {
		r[f] = c.Levels[i]
	}
	return r
}

func (c Combo) String() string {
	parts := make([]string, len(c.Factors))
	for i, f := range c.Factors {
		parts[i] = Factors[f].Name + "=" + Factors[f].Levels[c.Levels[i]]
	}
	return strings.Join(parts, " ")
}

func (c Combo) key() string {
	var b strings.Builder
	for i, f := range c.Factors {
		b.WriteString(strconv.Itoa(f))
		b.WriteByte(':')
		b.WriteString(strconv.Itoa(c.Levels[i]))
		b.WriteByte(' ')
	}
	return b.String()
}

// Combos lists every t-way combination over the given factors, in a fixed
// order, split into feasible and infeasible ones.
func Combos(factors []int, t int) (feasible, infeasible []Combo) {
	var pick func(start int, chosen []int)
	var levels func(chosen, ls []int)
	levels = func(chosen, ls []int) {
		if len(ls) == len(chosen) {
			c := Combo{Factors: slices.Clone(chosen), Levels: slices.Clone(ls)}
			if Feasible(c.Row()) {
				feasible = append(feasible, c)
			} else {
				infeasible = append(infeasible, c)
			}
			return
		}
		for l := range Factors[chosen[len(ls)]].Levels {
			levels(chosen, append(ls, l))
		}
	}
	pick = func(start int, chosen []int) {
		if len(chosen) == t {
			levels(chosen, nil)
			return
		}
		for i := start; i < len(factors); i++ {
			pick(i+1, append(slices.Clone(chosen), factors[i]))
		}
	}
	pick(0, nil)
	return feasible, infeasible
}

// AllFactors returns 0..NumFactors-1.
func AllFactors() []int {
	out := make([]int, NumFactors)
	for i := range out {
		out[i] = i
	}
	return out
}

// T3Factors is the subset on which coverage escalates to t=3: the structural
// features whose interactions the reachability probe tied to the optimised resolvers.
func T3Factors() []int {
	return []int{FExclude, FIntersect, FArrowOver, FRecursion, FWildcard}
}

var pairsOnce = sync.OnceValue(func() []Combo { f, _ := Combos(AllFactors(), 2); return f })

var triplesOnce = sync.OnceValue(func() []Combo { f, _ := Combos(T3Factors(), 3); return f })

// Tracker counts how often each feasible t-way combination is realised.
type Tracker struct {
	T       int
	Domain  []Combo // feasible combinations, fixed order
	Counts  []int   // parallel to Domain
	covered int
	index   map[string]int
	// Infeasible collects realised combinations the rules call infeasible.
	// It must stay empty; a non-empty list means a universal rule is wrong.
	Infeasible []Combo
	factors    []int
}

// NewPairTracker tracks t=2 over all factors.
func NewPairTracker() *Tracker { return newTracker(2, AllFactors(), pairsOnce()) }

// NewTripleTracker tracks t=3 over T3Factors.
func NewTripleTracker() *Tracker { return newTracker(3, T3Factors(), triplesOnce()) }

func newTracker(t int, factors []int, domain []Combo) *Tracker {
	tr := &Tracker{T: t, Domain: domain, Counts: make([]int, len(domain)), index: make(map[string]int, len(domain)), factors: factors}
	for i, c := range domain {
		tr.index[c.key()] = i
	}
	return tr
}

// Add records a realisation.
func (tr *Tracker) Add(r Realisation) {
	var rec func(start int, c Combo)
	rec = func(start int, c Combo) {
		if len(c.Factors) == tr.T {
			i, ok := tr.index[c.key()]
			if !ok {
				tr.Infeasible = append(tr.Infeasible, Combo{slices.Clone(c.Factors), slices.Clone(c.Levels)})
				return
			}
			if tr.Counts[i] == 0 {
				tr.covered++
			}
			tr.Counts[i]++
			return
		}
		for i := start; i < len(tr.factors); i++ {
			f := tr.factors[i]
			for _, l := range r[f] {
				rec(i+1, Combo{append(slices.Clone(c.Factors), f), append(slices.Clone(c.Levels), l)})
			}
		}
	}
	rec(0, Combo{})
}

// Count returns how often c was realised (0 for an infeasible c).
func (tr *Tracker) Count(c Combo) int {
	if i, ok := tr.index[c.key()]; ok {
		return tr.Counts[i]
	}
	return 0
}

// Covered returns the number of combinations realised at least once, and the
// size of the feasible domain.
func (tr *Tracker) Covered() (covered, total int) { return tr.covered, len(tr.Domain) }

// Uncovered lists the combinations not realised yet, in domain order.
func (tr *Tracker) Uncovered() []Combo {
	var out []Combo
	for i, n := range tr.Counts {
		if n == 0 {
			out = append(out, tr.Domain[i])
		}
	}
	return out
}
