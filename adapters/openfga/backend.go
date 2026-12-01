package openfga

import (
	"context"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// backend is one running OpenFGA. Both modes speak the gRPC messages, so
// everything above this interface is shared. An error is either a gRPC status
// (the engine's answer) or a harness failure; engineStatus tells them apart.
type backend interface {
	CreateStore(context.Context, *openfgav1.CreateStoreRequest) (*openfgav1.CreateStoreResponse, error)
	WriteAuthorizationModel(context.Context, *openfgav1.WriteAuthorizationModelRequest) (*openfgav1.WriteAuthorizationModelResponse, error)
	Write(context.Context, *openfgav1.WriteRequest) (*openfgav1.WriteResponse, error)
	Check(context.Context, *openfgav1.CheckRequest) (*openfgav1.CheckResponse, error)
	BatchCheck(context.Context, *openfgav1.BatchCheckRequest) (*openfgav1.BatchCheckResponse, error)
	ListObjects(context.Context, *openfgav1.ListObjectsRequest) (*openfgav1.ListObjectsResponse, error)
	// StreamedListObjects calls yield for every streamed object until it
	// returns false or the stream ends.
	StreamedListObjects(ctx context.Context, req *openfgav1.StreamedListObjectsRequest, yield func(string) bool) error
	ListUsers(context.Context, *openfgav1.ListUsersRequest) (*openfgav1.ListUsersResponse, error)
	Expand(context.Context, *openfgav1.ExpandRequest) (*openfgav1.ExpandResponse, error)

	// start launches a fresh engine: empty datastore, cold caches, new planner.
	// On error nothing is left running.
	start(context.Context) error
	// close stops the engine. It may be started again, and closed twice.
	close() error
	version() string
	engineRef() ir.EngineRef
	coverage() (coverageSnapshot, bool)
}
