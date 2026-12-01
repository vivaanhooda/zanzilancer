package openfga

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Error classes of decision.schema.json that the adapter itself assigns.
const (
	classUnsupported = "unsupported_feature"
	classInternal    = "internal"
)

// Rejection is an engine answer to a request that has no Decision in the
// contract: a refused model, or a refused write. It is returned as a Go error
// (the contract's only channel there) and carries the same classification a
// Decision would. Use errors.As to tell it from a harness failure.
type Rejection struct {
	Op string // "translate" | "write_authorization_model" | "write" | "delete" | "touch"
	ir.DecisionError
	Message string
}

// EngineRefusal marks r as the engine's refusal for the runner (worker.Refusal):
// the unit is not accepted by this engine, which is not a harness failure.
func (r *Rejection) EngineRefusal() ir.DecisionError { return r.DecisionError }

func (r *Rejection) Error() string {
	return fmt.Sprintf("openfga: %s rejected (%s, %s): %s", r.Op, r.Class, r.EngineCode, r.Message)
}

// TupleRejection is the Rejection of one tuple of a Write, Delete or Touch.
type TupleRejection struct {
	Index int // position in the call's tuple slice
	*Rejection
}

// WriteError lists the tuples of a Write, Delete or Touch the engine refused.
// Every other tuple of the call was applied.
type WriteError struct {
	Rejected []TupleRejection
}

func (e *WriteError) Error() string {
	first := e.Rejected[0]
	return fmt.Sprintf("%d tuple(s) rejected; first: tuple %d: %v", len(e.Rejected), first.Index, first.Rejection)
}

// Unwrap exposes the individual rejections to errors.As.
func (e *WriteError) Unwrap() []error {
	out := make([]error, len(e.Rejected))
	for i, r := range e.Rejected {
		out[i] = r.Rejection
	}
	return out
}

func newRejection(op, code, msg string) *Rejection {
	return &Rejection{Op: op, DecisionError: decisionError(code, msg), Message: msg}
}

// codeName renders a status code as gRPC does: a name for the standard codes,
// "Code(N)" for OpenFGA's own (2000…5004). Batch-check items carry the numeric
// code, so a per-item error and a whole-request error get the same name.
func codeName(c uint32) string { return codes.Code(c).String() }

// decisionError classifies an engine error through the profile's error_map.
func decisionError(code, msg string) ir.DecisionError {
	class, engineCode := engineProfile.classify(code, msg)
	sum := sha256.Sum256([]byte(msg))
	return ir.DecisionError{Class: class, EngineCode: engineCode, MessageSHA256: hex.EncodeToString(sum[:])}
}

// classify returns the class and engine code of an error. An error_map entry
// is "<code>" or "<code>:<message substring>"; the longest matching entry
// wins. An unmapped code is internal, under its own name.
func (p *loadedProfile) classify(code, msg string) (class, engineCode string) {
	class, engineCode = classInternal, code
	best := -1
	for _, e := range p.typed.ErrorMap {
		c, sub, _ := strings.Cut(e.EngineCode, ":")
		if c == code && strings.Contains(msg, sub) && len(e.EngineCode) > best {
			class, engineCode, best = e.Class, e.EngineCode, len(e.EngineCode)
		}
	}
	return class, engineCode
}

// engineStatus splits an error returned by a backend into the engine's answer
// (st, nil) and a harness failure (nil, err). A caller's cancelled or expired
// context, and a lost connection, are never the engine's answer.
func engineStatus(ctx context.Context, err error) (*status.Status, error) {
	if ctx.Err() != nil {
		return nil, fmt.Errorf("openfga: %w", ctx.Err())
	}
	// The engine's own request timeout surfaces as a bare context error when
	// it fires inside an in-process call. The gRPC server of the binary
	// converts it the same way.
	if errors.Is(err, context.DeadlineExceeded) {
		if _, ok := status.FromError(err); !ok {
			return status.New(codes.DeadlineExceeded, err.Error()), nil
		}
	}
	st, ok := status.FromError(err)
	if !ok || st.Code() == codes.Unavailable {
		return nil, fmt.Errorf("openfga: backend failure: %w", err)
	}
	return st, nil
}
