package semantics

// SetMutant switches the evaluator to seeded mutant m (0 = correct semantics)
// and returns a function that restores the previous value. Test-only.
func SetMutant(m int) (restore func()) {
	old := mutant
	mutant = m
	return func() { mutant = old }
}

// NumMutants is the number of seeded mutants (1..NumMutants-1).
const NumMutants = numMutants

// MutantNames names the seeded mutants, indexed by mutant id.
var MutantNames = [...]string{
	"none", "exclude_ignores_subtract", "intersect_is_union", "no_userset_expansion",
	"wildcard_matches_userset", "partial_target_contributes", "one_round_fixpoint",
	"subtract_over_cycle_is_empty(CVE-2024-31452)", "userset_tupleset_expands_userset",
}

// SetWFMutant switches EvaluateWF to seeded mutant m (0 = correct). Test-only.
func SetWFMutant(m int) (restore func()) {
	old := wfMutant
	wfMutant = m
	return func() { wfMutant = old }
}

// NumWFMutants is the number of seeded mutants of EvaluateWF (1..NumWFMutants-1).
const NumWFMutants = numWFMutants

// WFMutantNames names them, indexed by mutant id.
var WFMutantNames = [...]string{
	"none", "undefined_is_deny", "undefined_is_allow", "one_alternation_round", "subtract_reads_same_bound",
	"nested_subtract_is_positive", "base_counts_as_negative", "userset_tuples_add_no_edge", "only_self_loops_are_cycles",
	"userset_tupleset_skipped", "partial_target_contributes_allow",
}
