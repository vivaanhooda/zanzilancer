package spicedb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"google.golang.org/grpc/metadata"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

var errClosed = errors.New("spicedb: instance is closed")

// instance implements contract.Instance over the engine's gRPC API.
type instance struct {
	profile ir.Profile
	cfg     settings
	mode    string

	mu      sync.Mutex
	backend backend
	closed  bool
	index   *ir.Index      // current module: split lookup
	last    contract.Token // newest token this instance handed out
	stats   queryStats
}

func newInstance(p ir.Profile, s settings, mode string, b backend) *instance {
	return &instance{profile: p, cfg: s, mode: mode, backend: b, stats: newQueryStats()}
}

// EngineRef reports the manifest entry of a running instance (source digest or
// build commit, architecture, backend).
func EngineRef(inst contract.Instance) (ir.EngineRef, bool) {
	i, ok := inst.(*instance)
	if !ok {
		return ir.EngineRef{}, false
	}
	return i.backend.engineRef(), true
}

// snapshot is the instance state one call works on.
type snapshot struct {
	perms  v1.PermissionsServiceClient
	schema v1.SchemaServiceClient
	index  *ir.Index
	last   contract.Token
}

func (i *instance) snap(ctx context.Context) (context.Context, snapshot, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed || i.backend.conn() == nil {
		return ctx, snapshot{}, errClosed
	}
	cc := i.backend.conn()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+presharedKey)
	return ctx, snapshot{v1.NewPermissionsServiceClient(cc), v1.NewSchemaServiceClient(cc), i.index, i.last}, nil
}

func (i *instance) noteToken(t contract.Token) {
	i.mu.Lock()
	i.last = t
	i.mu.Unlock()
}

func (i *instance) Translate(m contract.Module) (contract.Translation, error) {
	var mod ir.Module
	if err := fromMap(m, &mod); err != nil {
		return contract.Translation{}, err
	}
	return translation(mod)
}

// LoadModel writes the schema. The model id is derived from the schema text
// (SpiceDB has no schema identifier).
func (i *instance) LoadModel(ctx context.Context, m contract.Module) (string, error) {
	var mod ir.Module
	if err := fromMap(m, &mod); err != nil {
		return "", err
	}
	text, err := emitSchema(mod)
	if err != nil {
		return "", err
	}
	ctx, s, err := i.snap(ctx)
	if err != nil {
		return "", err
	}
	r, err := s.schema.WriteSchema(ctx, &v1.WriteSchemaRequest{Schema: text})
	if err != nil {
		return "", i.writeError(ctx, err)
	}
	i.mu.Lock()
	i.index = ir.NewIndex(&mod)
	i.last = contract.Token(r.GetWrittenAt().GetToken())
	i.mu.Unlock()
	sum := sha256.Sum256([]byte(text))
	return "schema:" + hex.EncodeToString(sum[:8]), nil
}

// Write creates relationships (OPERATION_CREATE: an existing one is an error),
// Touch upserts them, Delete removes them (a missing one is not an error).
func (i *instance) Write(ctx context.Context, ts []contract.Tuple) (contract.Token, error) {
	return i.update(ctx, v1.RelationshipUpdate_OPERATION_CREATE, ts)
}

func (i *instance) Touch(ctx context.Context, ts []contract.Tuple) (contract.Token, error) {
	return i.update(ctx, v1.RelationshipUpdate_OPERATION_TOUCH, ts)
}

func (i *instance) Delete(ctx context.Context, ts []contract.Tuple) (contract.Token, error) {
	return i.update(ctx, v1.RelationshipUpdate_OPERATION_DELETE, ts)
}

// maxUpdates is SpiceDB's default --write-relationships-max-updates-per-call.
const maxUpdates = 1000

// update sends the tuples in order. SpiceDB rejects a request that names the
// same relationship twice, so a new request starts at each repetition (and at
// the size limit): the write order is preserved, and without repetitions the
// whole call is one transaction. The returned token is the last request's.
func (i *instance) update(ctx context.Context, op v1.RelationshipUpdate_Operation, ts []contract.Tuple) (contract.Token, error) {
	if len(ts) == 0 {
		return "", errors.New("spicedb: no tuples to write")
	}
	ctx, s, err := i.snap(ctx)
	if err != nil {
		return "", err
	}
	var tok contract.Token
	var batch []*v1.RelationshipUpdate
	seen := map[string]bool{}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		r, err := s.perms.WriteRelationships(ctx, &v1.WriteRelationshipsRequest{Updates: batch})
		if err != nil {
			return i.writeError(ctx, err)
		}
		tok = contract.Token(r.GetWrittenAt().GetToken())
		i.noteToken(tok)
		batch, seen = nil, map[string]bool{}
		return nil
	}
	for _, tm := range ts {
		var t ir.Tuple
		if err := fromMap(tm, &t); err != nil {
			return "", err
		}
		rel, err := relationship(s.index, t)
		if err != nil {
			return "", err
		}
		key := ir.TupleString(t)
		if seen[key] || len(batch) == maxUpdates {
			if err := flush(); err != nil {
				return "", err
			}
		}
		seen[key] = true
		batch = append(batch, &v1.RelationshipUpdate{Operation: op, Relationship: rel})
	}
	return tok, flush()
}

func relationship(ix *ir.Index, t ir.Tuple) (*v1.Relationship, error) {
	res, err := object(t.Object)
	if err != nil {
		return nil, err
	}
	rel, err := storedRelation(ix, t.Object.Type, t.Relation)
	if err != nil {
		return nil, err
	}
	sub, err := subject(t.Subject)
	if err != nil {
		return nil, err
	}
	r := &v1.Relationship{Resource: res, Relation: rel, Subject: sub}
	if t.Condition != nil {
		name, err := encName(t.Condition.Name)
		if err != nil {
			return nil, err
		}
		c, err := caveatContext(t.Condition.Context)
		if err != nil {
			return nil, err
		}
		r.OptionalCaveat = &v1.ContextualizedCaveat{CaveatName: name, Context: c}
	}
	return r, nil
}

// consistency resolves the mode: the query's, else the request.consistency
// axis. The token modes use tok, else the newest token of this instance (a
// unit without an operation sequence has no token to name).
func (i *instance) consistency(c contract.Consistency, tok, last contract.Token) (*v1.Consistency, error) {
	mode := i.cfg.Consistency
	if len(c) > 0 {
		var cc ir.Consistency
		if err := fromMap(c, &cc); err != nil {
			return nil, err
		}
		mode = cc.Mode
		if cc.TokenRef != "" && tok == "" {
			return nil, fmt.Errorf("spicedb: consistency names %s but no token was passed", cc.TokenRef)
		}
	}
	if tok == "" {
		tok = last
	}
	zt := &v1.ZedToken{Token: string(tok)}
	if tok == "" && (mode == "at_least_as_fresh" || mode == "at_exact_snapshot") {
		return nil, fmt.Errorf("spicedb: consistency %s without a token", mode)
	}
	switch mode {
	case "minimize_latency":
		return &v1.Consistency{Requirement: &v1.Consistency_MinimizeLatency{MinimizeLatency: true}}, nil
	case "fully_consistent":
		return &v1.Consistency{Requirement: &v1.Consistency_FullyConsistent{FullyConsistent: true}}, nil
	case "at_least_as_fresh":
		return &v1.Consistency{Requirement: &v1.Consistency_AtLeastAsFresh{AtLeastAsFresh: zt}}, nil
	case "at_exact_snapshot":
		return &v1.Consistency{Requirement: &v1.Consistency_AtExactSnapshot{AtExactSnapshot: zt}}, nil
	}
	return nil, fmt.Errorf("spicedb: unknown consistency mode %q", mode)
}

// Reset replaces the engine by a fresh one: empty store, cold caches, fresh
// query-plan statistics. A new server is the only way to get all three.
func (i *instance) Reset(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return errClosed
	}
	if err := i.backend.stop(); err != nil {
		return err
	}
	i.index, i.last, i.stats = nil, "", newQueryStats()
	return i.backend.start(ctx)
}

// Close stops the engine. It is idempotent.
func (i *instance) Close() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		return nil
	}
	i.closed = true
	return i.backend.stop()
}

// Clock: SpiceDB's memory datastore reads the wall clock; there is no hook.
func (i *instance) Clock() (contract.ClockControl, bool) { return nil, false }
