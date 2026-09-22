package ir

import (
	"encoding/json"
	"fmt"
)

// DecisionVersion is the decision contract version (decision.schema.json).
const DecisionVersion = "zl-decision/3"

// Decision mirrors decision.schema.json (zl-decision/3).
//
// verdict and error may be absent or null in a document. A decoded Decision
// remembers which, so a round trip is lossless. A Decision built in code
// emits "verdict": null when Verdict is nil (the reference's convention) and
// omits "error" when Error is nil.
type Decision struct {
	API        string
	Verdict    *string // "ALLOW" | "COND" | "DENY"; nil = null/absent
	Residual   string
	Error      *DecisionError
	Enum       *Enum
	ExpandTree *UsersetTree
	RawSHA256  string
	Example    *bool

	verdictAbsent bool // decoded without a "verdict" key
	errorNull     bool // decoded with "error": null
}

// DecisionError mirrors decision.error (non-null form).
type DecisionError struct {
	Class         string `json:"class"`
	EngineCode    string `json:"engine_code,omitempty"`
	MessageSHA256 string `json:"message_sha256,omitempty"`
}

// Enum mirrors decision.enum.
type Enum struct {
	Items            []Subject      `json:"items"`
	Duplicates       *int           `json:"duplicates,omitempty"`
	Partiality       string         `json:"partiality"`
	ItemVerdicts     []string       `json:"item_verdicts,omitzero"`
	Pages            int            `json:"pages"`
	StreamErrorAfter *int           `json:"stream_error_after,omitempty"`
	Excluded         []EnumExcluded `json:"excluded,omitzero"`
}

// EnumExcluded mirrors an item of decision.enum.excluded (v3, D15): the
// concrete subjects excluded from the wildcard item Items[WildcardIndex].
type EnumExcluded struct {
	WildcardIndex int       `json:"wildcard_index"`
	Subjects      []Subject `json:"subjects"`
}

// UsersetTree mirrors decision.schema.json #/$defs/UsersetTree.
type UsersetTree struct {
	Kind     string        `json:"kind"`
	Object   *ObjectRef    `json:"object,omitempty"`
	Relation string        `json:"relation,omitempty"`
	Subjects []Subject     `json:"subjects,omitzero"`
	Children []UsersetTree `json:"children,omitzero"`
}

type decisionWire struct {
	API        string          `json:"api"`
	Verdict    json.RawMessage `json:"verdict,omitempty"`
	Residual   string          `json:"residual,omitempty"`
	Error      json.RawMessage `json:"error,omitempty"`
	Enum       *Enum           `json:"enum,omitempty"`
	ExpandTree *UsersetTree    `json:"expand_tree,omitempty"`
	RawSHA256  string          `json:"raw_sha256"`
	Example    *bool           `json:"_example,omitempty"`
}

var null = json.RawMessage("null")

// MarshalJSON emits exactly the schema's keys.
func (d Decision) MarshalJSON() ([]byte, error) {
	w := decisionWire{API: d.API, Residual: d.Residual, Enum: d.Enum, ExpandTree: d.ExpandTree, RawSHA256: d.RawSHA256, Example: d.Example}
	switch {
	case d.Verdict != nil:
		b, err := json.Marshal(*d.Verdict)
		if err != nil {
			return nil, err
		}
		w.Verdict = b
	case !d.verdictAbsent:
		w.Verdict = null
	}
	switch {
	case d.Error != nil:
		b, err := json.Marshal(d.Error)
		if err != nil {
			return nil, err
		}
		w.Error = b
	case d.errorNull:
		w.Error = null
	}
	return json.Marshal(w)
}

// UnmarshalJSON decodes strictly (unknown keys are rejected).
func (d *Decision) UnmarshalJSON(b []byte) error {
	var w decisionWire
	if err := UnmarshalStrict(b, &w); err != nil {
		return fmt.Errorf("ir: Decision: %w", err)
	}
	out := Decision{API: w.API, Residual: w.Residual, Enum: w.Enum, ExpandTree: w.ExpandTree, RawSHA256: w.RawSHA256, Example: w.Example}
	switch {
	case w.Verdict == nil:
		out.verdictAbsent = true
	case string(w.Verdict) != "null":
		var v string
		if err := json.Unmarshal(w.Verdict, &v); err != nil {
			return fmt.Errorf("ir: Decision.verdict: %w", err)
		}
		out.Verdict = &v
	}
	switch {
	case w.Error == nil:
	case string(w.Error) == "null":
		out.errorNull = true
	default:
		var e DecisionError
		if err := UnmarshalStrict(w.Error, &e); err != nil {
			return fmt.Errorf("ir: Decision.error: %w", err)
		}
		out.Error = &e
	}
	*d = out
	return nil
}
