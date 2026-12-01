package openfga

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"time"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// storeName satisfies OpenFGA's store name pattern (at least 3 characters).
const storeName = "zanzilancer"

// instance implements contract.Instance over either backend.
type instance struct {
	settings *settings
	backend  backend
	baseline coverageSnapshot

	storeID, modelID string
}

func newInstance(ctx context.Context, s *settings, b backend) (*instance, error) {
	in := &instance{settings: s, backend: b}
	if err := in.start(ctx); err != nil {
		return nil, err
	}
	return in, nil
}

func (in *instance) start(ctx context.Context) error {
	in.storeID, in.modelID = "", ""
	if err := in.backend.start(ctx); err != nil {
		return err
	}
	in.baseline, _ = in.backend.coverage()
	r, err := in.backend.CreateStore(ctx, &openfgav1.CreateStoreRequest{Name: storeName})
	if err != nil {
		return errors.Join(fmt.Errorf("openfga: create store: %w", err), in.backend.close())
	}
	in.storeID = r.GetId()
	return nil
}

// Reset replaces the whole engine: the caches and the planner have no reset of
// their own. The model must be loaded again.
func (in *instance) Reset(ctx context.Context) error {
	if err := in.backend.close(); err != nil {
		return err
	}
	return in.start(ctx)
}

func (in *instance) Close() error { return in.backend.close() }

// Clock: the embedded engine reads time.Now directly, so no clock is injected.
func (in *instance) Clock() (contract.ClockControl, bool) { return nil, false }

// ---------------------------------------------------------------------------
// Model and tuples
// ---------------------------------------------------------------------------

func (in *instance) Translate(m contract.Module) (contract.Translation, error) {
	mod, err := fromMap[ir.Module](m)
	if err != nil {
		return contract.Translation{}, err
	}
	return translate(mod)
}

// LoadModel returns a *Rejection if the engine refuses the model.
func (in *instance) LoadModel(ctx context.Context, m contract.Module) (string, error) {
	mod, err := fromMap[ir.Module](m)
	if err != nil {
		return "", err
	}
	am, err := toModel(mod)
	if err != nil {
		return "", err
	}
	r, err := in.backend.WriteAuthorizationModel(ctx, &openfgav1.WriteAuthorizationModelRequest{
		StoreId: in.storeID, SchemaVersion: am.GetSchemaVersion(), TypeDefinitions: am.GetTypeDefinitions(), Conditions: am.GetConditions()})
	if err != nil {
		st, herr := engineStatus(ctx, err)
		if herr != nil {
			return "", herr
		}
		return "", newRejection("write_authorization_model", codeName(uint32(st.Code())), st.Message())
	}
	in.modelID = r.GetAuthorizationModelId()
	return in.modelID, nil
}

// Write issues one engine Write per tuple, in order: tuple order is semantics
// (D15) and OpenFGA refuses a request that holds the same key twice. A
// refused tuple does not stop the rest; see WriteError. OpenFGA has no
// revision tokens, so the Token is always empty.
func (in *instance) Write(ctx context.Context, tuples []contract.Tuple) (contract.Token, error) {
	return in.mutate(ctx, "write", tuples, func(t ir.Tuple) (*openfgav1.WriteRequest, error) {
		k, err := tupleKey(t)
		return &openfgav1.WriteRequest{Writes: &openfgav1.WriteRequestWrites{TupleKeys: []*openfgav1.TupleKey{k}}}, err
	})
}

// Touch is Write with on_duplicate=ignore. OpenFGA has no upsert: the same key
// with another condition stays as it was and is reported as refused.
func (in *instance) Touch(ctx context.Context, tuples []contract.Tuple) (contract.Token, error) {
	return in.mutate(ctx, "touch", tuples, func(t ir.Tuple) (*openfgav1.WriteRequest, error) {
		k, err := tupleKey(t)
		return &openfgav1.WriteRequest{Writes: &openfgav1.WriteRequestWrites{TupleKeys: []*openfgav1.TupleKey{k}, OnDuplicate: "ignore"}}, err
	})
}

// Delete removes by key; a condition on the tuple plays no part.
func (in *instance) Delete(ctx context.Context, tuples []contract.Tuple) (contract.Token, error) {
	return in.mutate(ctx, "delete", tuples, func(t ir.Tuple) (*openfgav1.WriteRequest, error) {
		k := &openfgav1.TupleKeyWithoutCondition{Object: objectString(t.Object), Relation: t.Relation, User: ir.SubjectString(t.Subject)}
		return &openfgav1.WriteRequest{Deletes: &openfgav1.WriteRequestDeletes{TupleKeys: []*openfgav1.TupleKeyWithoutCondition{k}}}, nil
	})
}

func (in *instance) mutate(ctx context.Context, op string, tuples []contract.Tuple, req func(ir.Tuple) (*openfgav1.WriteRequest, error)) (contract.Token, error) {
	if err := in.ready(); err != nil {
		return "", err
	}
	var refused []TupleRejection
	for i, m := range tuples {
		t, err := fromMap[ir.Tuple](m)
		if err != nil {
			return "", fmt.Errorf("openfga: tuple %d: %w", i, err)
		}
		r, err := req(t)
		if err != nil {
			return "", fmt.Errorf("openfga: tuple %d: %w", i, err)
		}
		r.StoreId, r.AuthorizationModelId = in.storeID, in.modelID
		if _, err := in.backend.Write(ctx, r); err != nil {
			st, herr := engineStatus(ctx, err)
			if herr != nil {
				return "", herr
			}
			refused = append(refused, TupleRejection{Index: i, Rejection: newRejection(op, codeName(uint32(st.Code())), st.Message())})
		}
	}
	if len(refused) > 0 {
		return "", &WriteError{Rejected: refused}
	}
	return "", nil
}

func (in *instance) ready() error {
	if in.modelID == "" {
		return errors.New("openfga: no model loaded")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Queries
// ---------------------------------------------------------------------------

// query is a decoded query with everything the requests share.
type query struct {
	ir.Query
	context     *structpb.Struct
	contextual  []*openfgav1.TupleKey
	consistency openfgav1.ConsistencyPreference
}

func (q *query) contextualKeys() *openfgav1.ContextualTupleKeys {
	if len(q.contextual) == 0 {
		return nil
	}
	return &openfgav1.ContextualTupleKeys{TupleKeys: q.contextual}
}

// prepare decodes and checks a query of the given kind. A non-nil refusal is
// the answer to a query OpenFGA has no request for.
func (in *instance) prepare(kind, api string, m contract.Query, c contract.Consistency, tok contract.Token) (*query, *ir.Decision, error) {
	if err := in.ready(); err != nil {
		return nil, nil, err
	}
	raw, err := fromMap[ir.Query](m)
	if err != nil {
		return nil, nil, fmt.Errorf("openfga: query: %w", err)
	}
	if raw.Kind != kind {
		return nil, nil, fmt.Errorf("openfga: %s called with a %q query", kind, raw.Kind)
	}
	q := &query{Query: raw, consistency: in.settings.consistency}
	if q.context, err = toStruct(raw.Context); err != nil {
		return nil, nil, err
	}
	if q.contextual, err = tupleKeys(raw.ContextualTuples); err != nil {
		return nil, nil, err
	}

	mode := raw.Consistency
	if len(c) > 0 {
		x, err := fromMap[ir.Consistency](c)
		if err != nil {
			return nil, nil, fmt.Errorf("openfga: consistency: %w", err)
		}
		mode = &x
	}
	if mode == nil || mode.Mode == "" {
		return q, nil, nil
	}
	switch mode.Mode {
	case "minimize_latency":
		q.consistency = openfgav1.ConsistencyPreference_MINIMIZE_LATENCY
	case "fully_consistent":
		if versionLess(in.backend.version(), consistencySince) {
			d := refusal(api, "consistency", "consistency mode not honoured before "+consistencySince)
			return nil, &d, nil
		}
		// Skips the check-query and iterator caches.
		q.consistency = openfgav1.ConsistencyPreference_HIGHER_CONSISTENCY
	default:
		// No revision tokens: at_least_as_fresh and at_exact_snapshot cannot be
		// asked for, whatever tok holds.
		d := refusal(api, "consistency", fmt.Sprintf("consistency mode %s (token %q) has no OpenFGA form", mode.Mode, tok))
		return nil, &d, nil
	}
	return q, nil, nil
}

func (in *instance) Check(ctx context.Context, m contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	q, refused, err := in.prepare("check", apiCheck, m, c, tok)
	if err != nil || refused != nil {
		return encode(refused, err)
	}
	k, err := checkKey(q.Query)
	if err != nil {
		return nil, err
	}
	r, err := in.backend.Check(ctx, &openfgav1.CheckRequest{StoreId: in.storeID, AuthorizationModelId: in.modelID, TupleKey: k,
		ContextualTuples: q.contextualKeys(), Context: q.context, Consistency: q.consistency})
	if err != nil {
		return engineError(ctx, apiCheck, err)
	}
	d, err := pointDecision(apiCheck, r.GetAllowed(), r)
	return encode(&d, err)
}

// BatchCheck sends the whole batch as one request, over the engine's item
// limit too: splitting it would bypass the engine's batch deduplication. A
// whole-request error is every item's answer.
func (in *instance) BatchCheck(ctx context.Context, m contract.Query, c contract.Consistency, tok contract.Token) ([]contract.Decision, error) {
	q, refused, err := in.prepare("batch_check", apiBatchItem, m, c, tok)
	if err != nil {
		return nil, err
	}
	if refused != nil {
		return repeat(refused, itemCount(m))
	}
	req := &openfgav1.BatchCheckRequest{StoreId: in.storeID, AuthorizationModelId: in.modelID, Consistency: q.consistency}
	for i, it := range q.Items {
		item, err := in.batchItem(i, it, q)
		if err != nil {
			return nil, fmt.Errorf("openfga: batch item %d: %w", i, err)
		}
		req.Checks = append(req.Checks, item)
	}
	r, err := in.backend.BatchCheck(ctx, req)
	if err != nil {
		st, herr := engineStatus(ctx, err)
		if herr != nil {
			return nil, herr
		}
		d, err := errorDecision(apiBatchItem, st)
		if err != nil {
			return nil, err
		}
		return repeat(&d, len(q.Items))
	}
	out := make([]contract.Decision, len(q.Items))
	for i := range q.Items {
		res, ok := r.GetResult()[correlationID(i)]
		if !ok {
			return nil, fmt.Errorf("openfga: batch response has no result for item %d", i)
		}
		d, err := batchItemDecision(res)
		if err != nil {
			return nil, err
		}
		if out[i], err = toMap(d); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// batchItem builds item i. Context and contextual tuples set on the batch
// itself apply to every item that has none of its own.
func (in *instance) batchItem(i int, it ir.Query, batch *query) (*openfgav1.BatchCheckItem, error) {
	k, err := checkKey(it)
	if err != nil {
		return nil, err
	}
	cx, ctuples := batch.context, batch.contextual
	if it.Context != nil {
		if cx, err = toStruct(it.Context); err != nil {
			return nil, err
		}
	}
	if len(it.ContextualTuples) > 0 {
		if ctuples, err = tupleKeys(it.ContextualTuples); err != nil {
			return nil, err
		}
	}
	item := &query{contextual: ctuples}
	return &openfgav1.BatchCheckItem{TupleKey: k, Context: cx, ContextualTuples: item.contextualKeys(), CorrelationId: correlationID(i)}, nil
}

func correlationID(i int) string { return "item-" + strconv.Itoa(i) }

// ListObjects has no paging in OpenFGA: the engine returns at most its own
// result cap, silently less at its deadline. Page.PageSize is ignored.
func (in *instance) ListObjects(ctx context.Context, m contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	q, refused, err := in.prepare("list_objects", apiListObjects, m, c, tok)
	if err != nil || refused != nil {
		return encode(refused, err)
	}
	if q.Subject == nil {
		return nil, errors.New("openfga: list_objects without a subject")
	}
	if p.Streaming || q.Streaming != nil && *q.Streaming {
		return in.streamObjects(ctx, q, pageLimit(p, q.Query))
	}
	began := time.Now()
	r, err := in.backend.ListObjects(ctx, &openfgav1.ListObjectsRequest{StoreId: in.storeID, AuthorizationModelId: in.modelID,
		Type: q.ObjectType, Relation: q.Relation, User: ir.SubjectString(*q.Subject),
		ContextualTuples: q.contextualKeys(), Context: q.context, Consistency: q.consistency})
	if err != nil {
		return engineError(ctx, apiListObjects, err)
	}
	items, err := objectItems(r.GetObjects())
	if err != nil {
		return nil, err
	}
	e := in.settings.engine
	en := enumeration(items, pageLimit(p, q.Query), mayUnderfill(len(items), e.ListObjectsMaxResults, time.Since(began), e.ListObjectsDeadline))
	sum, err := rawSHA(r)
	return encode(&ir.Decision{API: apiListObjects, Enum: en, RawSHA256: sum}, err)
}

func (in *instance) streamObjects(ctx context.Context, q *query, limit int) (contract.Decision, error) {
	var objects []string
	began := time.Now()
	// Reading one item past the limit tells a full result from a cut one.
	err := in.backend.StreamedListObjects(ctx, &openfgav1.StreamedListObjectsRequest{StoreId: in.storeID, AuthorizationModelId: in.modelID,
		Type: q.ObjectType, Relation: q.Relation, User: ir.SubjectString(*q.Subject),
		ContextualTuples: q.contextualKeys(), Context: q.context, Consistency: q.consistency},
		func(o string) bool {
			objects = append(objects, o)
			return limit == 0 || len(objects) <= limit
		})
	elapsed := time.Since(began)
	items, perr := objectItems(objects)
	if perr != nil {
		return nil, perr
	}
	// Streaming ignores the result cap (commands/list_objects.go:705).
	en := enumeration(items, limit, mayUnderfill(len(items), 0, elapsed, in.settings.engine.ListObjectsDeadline))
	if err == nil {
		msgs := make([]proto.Message, len(objects))
		for i, o := range objects {
			msgs[i] = &openfgav1.StreamedListObjectsResponse{Object: o}
		}
		sum, err := rawSHA(msgs...)
		return encode(&ir.Decision{API: apiListObjects, Enum: en, RawSHA256: sum}, err)
	}
	st, herr := engineStatus(ctx, err)
	if herr != nil {
		return nil, herr
	}
	d, err := errorDecision(apiListObjects, st)
	if len(objects) > 0 {
		n := len(objects)
		en.StreamErrorAfter, en.Partiality = &n, partialityLimited
		d.Enum = en
	}
	return encode(&d, err)
}

// ListSubjects is OpenFGA's ListUsers. A wildcard item comes without the
// subjects excluded from it (profile relaxation excluded_not_listed).
func (in *instance) ListSubjects(ctx context.Context, m contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	q, refused, err := in.prepare("list_subjects", apiListSubjects, m, c, tok)
	if err != nil || refused != nil {
		return encode(refused, err)
	}
	if q.Object == nil {
		return nil, errors.New("openfga: list_subjects without an object")
	}
	began := time.Now()
	r, err := in.backend.ListUsers(ctx, &openfgav1.ListUsersRequest{StoreId: in.storeID, AuthorizationModelId: in.modelID,
		Object: &openfgav1.Object{Type: q.Object.Type, Id: q.Object.ID}, Relation: q.Relation,
		UserFilters:      []*openfgav1.UserTypeFilter{{Type: q.SubjectType, Relation: q.SubjectRelation}},
		ContextualTuples: q.contextual, Context: q.context, Consistency: q.consistency})
	if err != nil {
		return engineError(ctx, apiListSubjects, err)
	}
	items := make([]ir.Subject, len(r.GetUsers()))
	for i, u := range r.GetUsers() {
		if items[i], err = userSubject(u); err != nil {
			return nil, err
		}
	}
	e := in.settings.engine
	en := enumeration(items, pageLimit(p, q.Query), mayUnderfill(len(items), e.ListUsersMaxResults, time.Since(began), e.ListUsersDeadline))
	sum, err := rawSHA(r)
	return encode(&ir.Decision{API: apiListSubjects, Enum: en, RawSHA256: sum}, err)
}

// Expand returns one level of the rewrite. It evaluates no conditions, so the
// request has no context field and a query context has no effect.
func (in *instance) Expand(ctx context.Context, m contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	q, refused, err := in.prepare("expand", apiExpand, m, c, tok)
	if err != nil || refused != nil {
		return encode(refused, err)
	}
	if q.Object == nil {
		return nil, errors.New("openfga: expand without an object")
	}
	r, err := in.backend.Expand(ctx, &openfgav1.ExpandRequest{StoreId: in.storeID, AuthorizationModelId: in.modelID,
		TupleKey:    &openfgav1.ExpandRequestTupleKey{Relation: q.Relation, Object: objectString(*q.Object)},
		Consistency: q.consistency, ContextualTuples: q.contextualKeys()})
	if err != nil {
		return engineError(ctx, apiExpand, err)
	}
	t, err := expandTree(r.GetTree().GetRoot())
	if err != nil {
		return nil, err
	}
	sum, err := rawSHA(r)
	return encode(&ir.Decision{API: apiExpand, ExpandTree: &t, RawSHA256: sum}, err)
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// encode turns a typed decision into the contract form. It passes err through.
func encode(d *ir.Decision, err error) (contract.Decision, error) {
	if err != nil {
		return nil, err
	}
	return toMap(d)
}

func engineError(ctx context.Context, api string, err error) (contract.Decision, error) {
	st, herr := engineStatus(ctx, err)
	if herr != nil {
		return nil, herr
	}
	d, err := errorDecision(api, st)
	return encode(&d, err)
}

func repeat(d *ir.Decision, n int) ([]contract.Decision, error) {
	out := make([]contract.Decision, n)
	for i := range out {
		m, err := toMap(d)
		if err != nil {
			return nil, err
		}
		out[i] = m
	}
	return out, nil
}

func itemCount(m contract.Query) int {
	items, _ := m["items"].([]any)
	return len(items)
}

func pageLimit(p contract.Page, q ir.Query) int {
	if p.Limit > 0 {
		return p.Limit
	}
	if q.Limit != nil {
		return *q.Limit
	}
	return 0
}

// mayUnderfill: the engine gives no sign when it stops at its result cap or
// its deadline. A result that reached the cap, or took at least 90% of the
// deadline, is therefore reported as limited.
func mayUnderfill(n int, resultCap uint32, took, deadline time.Duration) bool {
	return resultCap > 0 && n >= int(resultCap) || deadline > 0 && took >= deadline*9/10
}

func objectItems(objects []string) ([]ir.Subject, error) {
	out := make([]ir.Subject, len(objects))
	for i, s := range objects {
		o, err := parseObject(s)
		if err != nil {
			return nil, err
		}
		out[i] = ir.Subject{Type: o.Type, ID: o.ID}
	}
	return out, nil
}

func checkKey(q ir.Query) (*openfgav1.CheckRequestTupleKey, error) {
	if q.Subject == nil || q.Object == nil {
		return nil, errors.New("openfga: check without a subject or object")
	}
	return &openfgav1.CheckRequestTupleKey{User: ir.SubjectString(*q.Subject), Relation: q.Relation, Object: objectString(*q.Object)}, nil
}

func tupleKey(t ir.Tuple) (*openfgav1.TupleKey, error) {
	k := &openfgav1.TupleKey{Object: objectString(t.Object), Relation: t.Relation, User: ir.SubjectString(t.Subject)}
	if t.Condition != nil {
		cx, err := toStruct(t.Condition.Context)
		if err != nil {
			return nil, err
		}
		k.Condition = &openfgav1.RelationshipCondition{Name: t.Condition.Name, Context: cx}
	}
	return k, nil
}

func tupleKeys(ts []ir.Tuple) ([]*openfgav1.TupleKey, error) {
	var out []*openfgav1.TupleKey
	for i, t := range ts {
		k, err := tupleKey(t)
		if err != nil {
			return nil, fmt.Errorf("openfga: contextual tuple %d: %w", i, err)
		}
		out = append(out, k)
	}
	return out, nil
}

// toStruct converts a context. OpenFGA carries numbers as doubles; one that a
// double cannot hold would reach the engine as a different value, so it is an
// error here.
func toStruct(c ir.Context) (*structpb.Struct, error) {
	if c == nil {
		return nil, nil
	}
	m := map[string]any{}
	for k, raw := range c {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("openfga: context %s: %w", k, err)
		}
		if err := checkNumbers(raw); err != nil {
			return nil, fmt.Errorf("openfga: context %s: %w", k, err)
		}
		m[k] = v
	}
	return structpb.NewStruct(m)
}

func checkNumbers(raw json.RawMessage) error {
	var walk func(any) error
	walk = func(v any) error {
		switch x := v.(type) {
		case json.Number:
			exact, ok := new(big.Rat).SetString(x.String())
			f, err := x.Float64()
			if i, isInt := new(big.Int).SetString(x.String(), 10); isInt {
				if ok && err == nil && new(big.Rat).SetFloat64(f).Cmp(exact) == 0 {
					return nil
				}
				return fmt.Errorf("integer %s is not representable as a double", i)
			}
			return err // a fraction is rounded by every JSON consumer alike
		case []any:
			for _, e := range x {
				if err := walk(e); err != nil {
					return err
				}
			}
		case map[string]any:
			for _, e := range x {
				if err := walk(e); err != nil {
					return err
				}
			}
		}
		return nil
	}
	v, err := decodeNumbers(raw)
	if err != nil {
		return err
	}
	return walk(v)
}
