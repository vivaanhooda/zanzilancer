package openfga

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/openfga/openfga/pkg/server"
	"github.com/openfga/openfga/pkg/storage/memory"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// inproc calls an embedded server directly. It stands in for two pieces of the
// binary's gRPC middleware that can change an answer: the request timeout and
// the panic handler.
type inproc struct {
	settings *settings
	srv      *server.Server
}

func (b *inproc) start(context.Context) error {
	c := b.settings.engine
	ds := memory.New(
		memory.WithMaxTuplesPerWrite(c.MaxTuplesPerWrite),
		memory.WithMaxTypesPerAuthorizationModel(c.MaxTypesPerAuthorizationModel),
	)
	srv, err := server.NewServerWithOpts(append(b.settings.serverOptions(), server.WithDatastore(ds))...)
	if err != nil {
		ds.Close()
		return fmt.Errorf("openfga: start in-process server: %w", err)
	}
	b.srv = srv
	return nil
}

func (b *inproc) close() error {
	if b.srv != nil {
		b.srv.Close() // closes the datastore too
		b.srv = nil
	}
	return nil
}

func (b *inproc) version() string { return inprocVersion }

func (b *inproc) engineRef() ir.EngineRef {
	return ir.EngineRef{Name: Name, Version: inprocVersion, Mode: modeInproc, Source: inprocSource, Arch: runtime.GOARCH, Backend: "memory"}
}

// call runs one unary method the way the binary's middleware would.
func call[Req, Resp any](ctx context.Context, b *inproc, f func(context.Context, Req) (Resp, error), req Req) (resp Resp, err error) {
	ctx, cancel := context.WithTimeout(ctx, b.settings.engine.RequestTimeout)
	defer cancel()
	defer recoverPanic(&err)
	return f(ctx, req)
}

// recoverPanic mirrors the binary's recovery middleware: a panicking handler
// answers Internal. Panics on engine goroutines still kill the process, as
// they do in the binary.
func recoverPanic(err *error) {
	if r := recover(); r != nil {
		*err = status.Errorf(codes.Internal, "panic: %v", r)
	}
}

func (b *inproc) CreateStore(ctx context.Context, r *openfgav1.CreateStoreRequest) (*openfgav1.CreateStoreResponse, error) {
	return call(ctx, b, b.srv.CreateStore, r)
}

func (b *inproc) WriteAuthorizationModel(ctx context.Context, r *openfgav1.WriteAuthorizationModelRequest) (*openfgav1.WriteAuthorizationModelResponse, error) {
	return call(ctx, b, b.srv.WriteAuthorizationModel, r)
}

func (b *inproc) Write(ctx context.Context, r *openfgav1.WriteRequest) (*openfgav1.WriteResponse, error) {
	return call(ctx, b, b.srv.Write, r)
}

func (b *inproc) Check(ctx context.Context, r *openfgav1.CheckRequest) (*openfgav1.CheckResponse, error) {
	return call(ctx, b, b.srv.Check, r)
}

func (b *inproc) BatchCheck(ctx context.Context, r *openfgav1.BatchCheckRequest) (*openfgav1.BatchCheckResponse, error) {
	return call(ctx, b, b.srv.BatchCheck, r)
}

func (b *inproc) ListObjects(ctx context.Context, r *openfgav1.ListObjectsRequest) (*openfgav1.ListObjectsResponse, error) {
	return call(ctx, b, b.srv.ListObjects, r)
}

func (b *inproc) ListUsers(ctx context.Context, r *openfgav1.ListUsersRequest) (*openfgav1.ListUsersResponse, error) {
	return call(ctx, b, b.srv.ListUsers, r)
}

func (b *inproc) Expand(ctx context.Context, r *openfgav1.ExpandRequest) (*openfgav1.ExpandResponse, error) {
	return call(ctx, b, b.srv.Expand, r)
}

func (b *inproc) StreamedListObjects(ctx context.Context, r *openfgav1.StreamedListObjectsRequest, yield func(string) bool) error {
	ctx, cancel := context.WithTimeout(ctx, b.settings.engine.RequestTimeout)
	defer cancel()
	st := &objectStream{ctx: ctx, yield: yield}
	var err error
	func() {
		defer recoverPanic(&err)
		err = b.srv.StreamedListObjects(r, st)
	}()
	if st.stopped {
		return nil // we ended the stream; whatever the server made of that is not an answer
	}
	return err
}

// errStopped ends a stream whose consumer has seen enough.
var errStopped = errors.New("openfga: stream consumer stopped")

// objectStream is the server side of an in-process StreamedListObjects.
type objectStream struct {
	grpc.ServerStream // only Context and Send are used
	ctx               context.Context
	yield             func(string) bool
	stopped           bool
}

func (s *objectStream) Context() context.Context { return s.ctx }

func (s *objectStream) Send(r *openfgav1.StreamedListObjectsResponse) error {
	if s.stopped || !s.yield(r.GetObject()) {
		s.stopped = true
		return errStopped
	}
	return nil
}
