package generate

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Arms are the RQ4 ablation switches. All off is the naive random baseline.
type Arms struct {
	ShapeCovering bool `json:"shape_covering"`
	Witness       bool `json:"witness"`
	StateSeq      bool `json:"state_seq"`
}

// Naive reports whether every arm is off.
func (a Arms) Naive() bool { return !a.ShapeCovering && !a.Witness && !a.StateSeq }

// TargetMix weighs the target verdicts of witness synthesis. The weights need
// not sum to 1. COND is used only when the module can produce it; otherwise
// its weight goes to ALLOW.
type TargetMix struct {
	Allow float64 `json:"allow"`
	Cond  float64 `json:"cond"`
	Deny  float64 `json:"deny"`
}

// Bounds limit the size of a unit.
type Bounds struct {
	MaxTypes     int `json:"max_types"`
	MaxRelations int `json:"max_relations"` // per module
	MaxExprDepth int `json:"max_expr_depth"`
	MaxTuples    int `json:"max_tuples"` // initial graph
	MaxOps       int `json:"max_ops"`
	MaxQueries   int `json:"max_queries"`
}

// Policy is everything that shapes the distribution of units. It is plain data
// and encodes to JSON, so it can be stored as manifest.generator_policy.
// Fields named *Share are probabilities in [0,1].
type Policy struct {
	Arms   Arms   `json:"arms"`
	T      int    `json:"t"` // covering strength of the shape-covering arm: 2, or 3 to escalate on coverage.T3Factors
	Bounds Bounds `json:"bounds"`

	// Constraints the units must satisfy: Merge of the target engines'
	// constraints, so that one unit runs on all of them.
	Constraints Constraints `json:"constraints"`

	Target TargetMix `json:"target"`

	// NearMissShare of witness units are followed by near-miss units,
	// NearMissPerBase at most. NearMissKeepShare of the near-misses keep the
	// verdict (a boundary edit the engine must ignore); the rest flip it.
	NearMissShare     float64 `json:"near_miss_share"`
	NearMissPerBase   int     `json:"near_miss_per_base"`
	NearMissKeepShare float64 `json:"near_miss_keep_share"`

	// HistoryKnobs switches the knobs that Stage-0 notes on historical faults
	// inspired, as one group: ContextPairShare (every context shape),
	// DeepChainShare, SubtractShare and DeepOnlyShare. When it is off, those
	// shares count as 0 whatever their value, and no emitted rule satisfies
	// IsHistoryRule. Nothing else depends on it.
	HistoryKnobs bool `json:"history_knobs"`

	// Mandatory Stage-0 knobs. The first four shares are the HistoryKnobs group.
	ContextPairShare   float64 `json:"context_pair_share"`   // of modules with conditions; the context shape is uniform
	DeepChainShare     float64 `json:"deep_chain_share"`     // of witness units on recursive modules
	ChainMargin        int     `json:"chain_margin"`         // levels beyond the engine's resolve limit
	SubtractShare      float64 `json:"subtract_share"`       // of exclusions on the witness path that get a populated subtract side
	DeepOnlyShare      float64 `json:"deep_only_share"`      // of modules with usersets
	CyclicData         bool    `json:"cyclic_data"`          // off: no unit ever contains cyclic data
	CyclicShare        float64 `json:"cyclic_share"`         // of recursive units, when CyclicData is on
	ExtendedShare      float64 `json:"extended_share"`       // of units that may use extended features
	NaiveFilter        bool    `json:"naive_filter"`         // naive arm: reject modules that break Constraints
	NonStratifiedShare float64 `json:"non_stratified_share"` // naive arm: share of non-stratified modules kept

	// StateSeqShare of the units of the state-sequence arm carry ops.
	StateSeqShare float64 `json:"state_seq_share"`

	// TokenShare of state-sequence units use revision tokens
	// (at_least_as_fresh, at_exact_snapshot) next to fully_consistent reads.
	TokenShare float64 `json:"token_share"`

	// ExtraQueryClassShare is the chance of adding each query class that the
	// covering row did not ask for.
	ExtraQueryClassShare float64 `json:"extra_query_class_share"`
}

// DefaultPolicy is the full generator under the given constraints:
// ALLOW-biased (random graphs give about 7% ALLOW on the reference evaluator), CyclicData off.
func DefaultPolicy(c Constraints) Policy {
	return Policy{
		Arms:        Arms{ShapeCovering: true, Witness: true, StateSeq: true},
		T:           3,
		Bounds:      Bounds{MaxTypes: 8, MaxRelations: 40, MaxExprDepth: 5, MaxTuples: 110, MaxOps: 16, MaxQueries: 32},
		Constraints: c,

		Target:            TargetMix{Allow: 0.60, Cond: 0.10, Deny: 0.30},
		NearMissShare:     0.50,
		NearMissPerBase:   1,
		NearMissKeepShare: 0.15,

		HistoryKnobs:         true,
		ContextPairShare:     0.40,
		DeepChainShare:       0.20,
		ChainMargin:          2,
		SubtractShare:        0.60,
		DeepOnlyShare:        0.15,
		CyclicShare:          0.50,
		ExtendedShare:        0.10,
		NonStratifiedShare:   0.05,
		StateSeqShare:        0.70,
		TokenShare:           0.60,
		ExtraQueryClassShare: 0.40,
	}
}

// effective applies HistoryKnobs.
func (p Policy) effective() Policy {
	if !p.HistoryKnobs {
		p.ContextPairShare, p.DeepChainShare, p.SubtractShare, p.DeepOnlyShare = 0, 0, 0, 0
	}
	return p
}

// historyRules are the rule prefixes of the HistoryKnobs group.
var historyRules = []string{"knob:context_", "knob:deep_chain:", "knob:subtract_side", "knob:deep_only_subject"}

// IsHistoryRule reports whether a provenance rule belongs to the HistoryKnobs group.
func IsHistoryRule(rule string) bool {
	return slices.ContainsFunc(historyRules, func(s string) bool { return strings.HasPrefix(rule, s) })
}

// Validate reports the first inconsistent field.
func (p Policy) Validate() error {
	shares := []struct {
		name string
		v    float64
	}{
		{"near_miss_share", p.NearMissShare}, {"near_miss_keep_share", p.NearMissKeepShare},
		{"context_pair_share", p.ContextPairShare}, {"deep_chain_share", p.DeepChainShare},
		{"subtract_share", p.SubtractShare}, {"deep_only_share", p.DeepOnlyShare},
		{"cyclic_share", p.CyclicShare}, {"extended_share", p.ExtendedShare},
		{"non_stratified_share", p.NonStratifiedShare}, {"token_share", p.TokenShare}, {"state_seq_share", p.StateSeqShare},
		{"extra_query_class_share", p.ExtraQueryClassShare},
	}
	for _, s := range shares {
		if s.v < 0 || s.v > 1 {
			return fmt.Errorf("generate: %s = %v is not in [0,1]", s.name, s.v)
		}
	}
	if p.T != 2 && p.T != 3 {
		return fmt.Errorf("generate: t = %d, want 2 or 3", p.T)
	}
	if p.Target.Allow < 0 || p.Target.Cond < 0 || p.Target.Deny < 0 || p.Target.Allow+p.Target.Cond+p.Target.Deny <= 0 {
		return errors.New("generate: target mix needs non-negative weights with a positive sum")
	}
	// The smallest bounds under which every covering row can still be built:
	// fan-out 17+ needs a wide tuple set, and depth 4+ needs depth 4.
	b := p.Bounds
	if b.MaxTypes < 7 || b.MaxRelations < 30 || b.MaxExprDepth < 4 || b.MaxTuples < 40 || b.MaxOps < 8 || b.MaxQueries < 16 {
		return fmt.Errorf("generate: bounds %+v are below the minimum (types 7, relations 30, depth 4, tuples 40, ops 8, queries 16)", b)
	}
	return nil
}
