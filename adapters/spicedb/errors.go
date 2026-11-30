package spicedb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// EngineError is returned by LoadModel, Write, Delete and Touch when the
// engine rejected the request. Those calls have no Decision to carry an engine
// answer in, so a rejection travels as a typed Go error; any other error type
// from this package is a harness failure. Use errors.As to tell them apart.
type EngineError struct {
	ir.DecisionError
	Message string // engine text, for local diagnosis only; never stored
}

// EngineRefusal marks e as the engine's refusal for the runner (worker.Refusal):
// the unit is not accepted by this engine, which is not a harness failure.
func (e *EngineError) EngineRefusal() ir.DecisionError { return e.DecisionError }

func (e *EngineError) Error() string {
	return fmt.Sprintf("spicedb: engine rejected the request (%s, %s): %s", e.Class, e.EngineCode, e.Message)
}

// ErrNoTranslation marks IR that has no SpiceDB form (contextual tuples).
var ErrNoTranslation = errors.New("spicedb: no translation")

// engineCode is "<gRPC code>" or "<gRPC code>:<ERROR_REASON_...>" when the
// engine attached a reason.
func engineCode(st *status.Status) string {
	code := st.Code().String()
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetReason() != "" {
			return code + ":" + info.GetReason()
		}
	}
	return code
}

// classify maps a status through the profile's error_map. An entry is
// "<code>:<reason or message substring>" or "<code>". The qualified entries
// are tried first, in profile order; an unmapped code is "internal".
func classify(m []ir.ErrorMapEntry, st *status.Status) ir.DecisionError {
	code := engineCode(st)
	sum := sha256.Sum256([]byte(st.Message()))
	d := ir.DecisionError{Class: "internal", EngineCode: code, MessageSHA256: hex.EncodeToString(sum[:])}
	base := st.Code().String()
	plain := ""
	for _, e := range m {
		c, qual, qualified := strings.Cut(e.EngineCode, ":")
		if c != base {
			continue
		}
		if !qualified {
			plain = e.Class
			continue
		}
		if code == e.EngineCode || strings.Contains(st.Message(), qual) {
			d.Class = e.Class
			return d
		}
	}
	if plain != "" {
		d.Class = plain
	}
	return d
}

// answerError splits an RPC error. A nil Go error means the engine answered
// with an error (data). A non-nil one is a harness failure: the caller
// cancelled, or the engine is unreachable.
func (i *instance) answerError(ctx context.Context, err error) (*ir.DecisionError, *status.Status, error) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, nil, ctx.Err()
	}
	st, ok := status.FromError(err)
	if !ok {
		if st = status.FromContextError(err); st.Code() == codes.Unknown {
			return nil, nil, err
		}
	}
	if st.Code() == codes.Unavailable || st.Code() == codes.Unauthenticated {
		return nil, nil, fmt.Errorf("spicedb: engine unreachable: %w", err)
	}
	d := classify(i.profile.ErrorMap, st)
	return &d, st, nil
}

// writeError is answerError for calls without a Decision.
func (i *instance) writeError(ctx context.Context, err error) error {
	d, st, herr := i.answerError(ctx, err)
	if herr != nil {
		return herr
	}
	return &EngineError{DecisionError: *d, Message: st.Message()}
}
