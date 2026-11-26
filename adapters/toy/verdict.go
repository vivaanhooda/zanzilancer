package toy

// verdict is the three-valued lattice DENY ⊏ COND ⊏ ALLOW (contract rule 6).
type verdict uint8

const (
	deny verdict = iota
	cond
	allow
)

func (v verdict) String() string { return [...]string{"DENY", "COND", "ALLOW"}[v] }

// not is ¬: it swaps ALLOW and DENY and keeps COND.
func (v verdict) not() verdict {
	switch v {
	case allow:
		return deny
	case deny:
		return allow
	}
	return cond
}

// engineError is an error the engine answers with. The adapter turns it into
// a Decision (it is data, not a harness failure).
type engineError struct{ code, msg string }

func (e *engineError) Error() string { return e.code + ": " + e.msg }

// Engine error codes; toy.profile.json error_map lists the same codes.
const (
	codeDepth         = "DEPTH"
	codeNegationCycle = "NEGATION_CYCLE"
	codeCondEval      = "CONDITION_EVAL"
	codeInvalidQuery  = "INVALID_QUERY"
	codeInvalidToken  = "INVALID_TOKEN"
)

var errorClass = map[string]string{
	codeDepth:         "resource_exhausted",
	codeNegationCycle: "unsupported_feature",
	codeCondEval:      "invalid_input",
	codeInvalidQuery:  "invalid_input",
	codeInvalidToken:  "invalid_input",
}
