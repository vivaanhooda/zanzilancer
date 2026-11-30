package spicedb

import (
	"context"
	"errors"
	"fmt"
	"io"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// request is a decoded query with everything the RPC needs.
type request struct {
	q    ir.Query
	s    snapshot
	cons *v1.Consistency
}

func (i *instance) request(ctx context.Context, qm contract.Query, c contract.Consistency, tok contract.Token, kind string) (context.Context, request, error) {
	var r request
	if err := fromMap(qm, &r.q); err != nil {
		return ctx, r, err
	}
	if r.q.Kind != kind {
		return ctx, r, fmt.Errorf("spicedb: query kind %q passed to %s", r.q.Kind, kind)
	}
	if len(r.q.ContextualTuples) > 0 {
		return ctx, r, fmt.Errorf("%w: contextual tuples", ErrNoTranslation)
	}
	ctx, s, err := i.snap(ctx)
	if err != nil {
		return ctx, r, err
	}
	r.s = s
	r.cons, err = i.consistency(c, tok, s.last)
	return ctx, r, err
}

// failed turns an RPC error into an error decision, or a harness error.
func (i *instance) failed(ctx context.Context, d *ir.Decision, raw *rawHash, err error) (contract.Decision, error) {
	de, st, herr := i.answerError(ctx, err)
	if herr != nil {
		return nil, herr
	}
	raw.add(st.Proto())
	d.Error, d.Verdict = de, nil
	return finish(d, raw)
}

func finish(d *ir.Decision, raw *rawHash) (contract.Decision, error) {
	d.RawSHA256 = raw.sum()
	return toMap(d)
}

func (i *instance) Check(ctx context.Context, qm contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	ctx, r, err := i.request(ctx, qm, c, tok, "check")
	if err != nil {
		return nil, err
	}
	it, err := checkItem(r.q)
	if err != nil {
		return nil, err
	}
	d, raw := &ir.Decision{API: "check"}, newRawHash()
	var md metadata.MD
	resp, err := r.s.perms.CheckPermission(ctx, &v1.CheckPermissionRequest{Consistency: r.cons, Resource: it.Resource,
		Permission: it.Permission, Subject: it.Subject, Context: it.Context}, grpc.Trailer(&md))
	i.noteDispatch(md)
	if err != nil {
		return i.failed(ctx, d, raw, err)
	}
	raw.add(resp)
	if err := setVerdict(d, resp.GetPermissionship(), resp.GetPartialCaveatInfo()); err != nil {
		return nil, err
	}
	return finish(d, raw)
}

// BatchCheck maps to CheckBulkPermissions. Answers are taken by position, as a
// client would; a request-level error becomes the same error on every item.
func (i *instance) BatchCheck(ctx context.Context, qm contract.Query, c contract.Consistency, tok contract.Token) ([]contract.Decision, error) {
	ctx, r, err := i.request(ctx, qm, c, tok, "batch_check")
	if err != nil {
		return nil, err
	}
	if len(r.q.Items) == 0 {
		return nil, errors.New("spicedb: batch_check without items")
	}
	items := make([]*v1.CheckBulkPermissionsRequestItem, len(r.q.Items))
	for k, q := range r.q.Items {
		if len(q.ContextualTuples) > 0 {
			return nil, fmt.Errorf("%w: contextual tuples", ErrNoTranslation)
		}
		if q.Context == nil {
			q.Context = r.q.Context // a batch-level context applies to items without their own
		}
		if items[k], err = checkItem(q); err != nil {
			return nil, err
		}
	}
	out := make([]contract.Decision, len(items))
	var md metadata.MD
	resp, err := r.s.perms.CheckBulkPermissions(ctx, &v1.CheckBulkPermissionsRequest{Consistency: r.cons, Items: items}, grpc.Trailer(&md))
	i.noteDispatch(md)
	if err == nil && len(resp.GetPairs()) != len(items) {
		return nil, fmt.Errorf("spicedb: %d bulk answers for %d items", len(resp.GetPairs()), len(items))
	}
	for k := range items {
		d, raw := &ir.Decision{API: "batch_check_item"}, newRawHash()
		if err != nil {
			if out[k], err = i.failedItem(ctx, d, raw, err); out[k] == nil {
				return nil, err
			}
			continue
		}
		p := resp.GetPairs()[k]
		raw.add(p)
		if e := p.GetError(); e != nil {
			de := classify(i.profile.ErrorMap, statusFromProto(e))
			d.Error = &de
		} else if verr := setVerdict(d, p.GetItem().GetPermissionship(), p.GetItem().GetPartialCaveatInfo()); verr != nil {
			return nil, verr
		}
		m, ferr := finish(d, raw)
		if ferr != nil {
			return nil, ferr
		}
		out[k] = m
	}
	return out, nil
}

// failedItem keeps the request error alive for the remaining items.
func (i *instance) failedItem(ctx context.Context, d *ir.Decision, raw *rawHash, err error) (contract.Decision, error) {
	m, herr := i.failed(ctx, d, raw, err)
	if herr != nil {
		return nil, herr
	}
	return m, err
}

// ListObjects maps to LookupResources. With a page size it follows the cursor
// of the last result until a page comes back short; without one it reads the
// single unbounded stream. Reading goes one item past the limit, to tell
// "limited" from "complete".
func (i *instance) ListObjects(ctx context.Context, qm contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	ctx, r, err := i.request(ctx, qm, c, tok, "list_objects")
	if err != nil {
		return nil, err
	}
	p = effectivePage(p, r.q)
	if r.q.Subject == nil {
		return nil, errors.New("spicedb: list_objects without a subject")
	}
	sub, err := subject(*r.q.Subject)
	if err != nil {
		return nil, err
	}
	typ, err := encName(r.q.ObjectType)
	if err != nil {
		return nil, err
	}
	perm, err := encName(r.q.Relation)
	if err != nil {
		return nil, err
	}
	cav, err := caveatContext(r.q.Context)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx) // ends a stream that is abandoned at the limit
	defer cancel()
	before := i.lookupCounts()
	e, raw := newEnumBuilder(p.Limit), newRawHash()
	var cursor *v1.Cursor
	for {
		req := &v1.LookupResourcesRequest{Consistency: r.cons, ResourceObjectType: typ, Permission: perm, Subject: sub,
			Context: cav, OptionalLimit: uint32(p.PageSize), OptionalCursor: cursor}
		n, next, stop, err := i.lookupPage(ctx, r.s.perms, req, r.q.ObjectType, e, raw)
		if next != nil {
			cursor = next
		}
		if err != nil {
			return i.failedEnum(ctx, "list_objects", e, raw, err)
		}
		if stop || p.PageSize == 0 || n < p.PageSize {
			break
		}
		if next == nil { // a full page without a cursor: the rest is out of reach
			e.pending = true
			break
		}
	}
	i.noteLookupPath(cursor, len(e.items), before)
	return e.finish("list_objects", raw)
}

// lookupPage reads one LookupResources stream and returns the cursor of its
// last result. stop reports that the limit was reached; the rest of the stream
// is abandoned.
func (i *instance) lookupPage(ctx context.Context, pc v1.PermissionsServiceClient, req *v1.LookupResourcesRequest, typ string,
	e *enumBuilder, raw *rawHash) (n int, next *v1.Cursor, stop bool, err error) {
	st, err := pc.LookupResources(ctx, req)
	if err != nil {
		return 0, nil, false, err
	}
	e.pages++
	for {
		m, err := st.Recv()
		if errors.Is(err, io.EOF) {
			i.noteDispatch(st.Trailer())
			return n, next, false, nil
		}
		if err != nil {
			return n, next, false, err
		}
		raw.add(m)
		n++
		next = m.GetAfterResultCursor()
		v, err := lookupVerdict(m.GetPermissionship())
		if err != nil {
			return n, next, false, err
		}
		if !e.add(ir.Subject{Type: typ, ID: decID(m.GetResourceObjectId())}, v) {
			return n, next, true, nil
		}
	}
}

// ListSubjects maps to LookupSubjects, which has neither cursor nor server-side
// limit at this version; the limit is applied while reading the stream.
func (i *instance) ListSubjects(ctx context.Context, qm contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	ctx, r, err := i.request(ctx, qm, c, tok, "list_subjects")
	if err != nil {
		return nil, err
	}
	p = effectivePage(p, r.q)
	if r.q.Object == nil {
		return nil, errors.New("spicedb: list_subjects without an object")
	}
	req := &v1.LookupSubjectsRequest{Consistency: r.cons}
	if req.Resource, err = object(*r.q.Object); err != nil {
		return nil, err
	}
	if req.Permission, err = encName(r.q.Relation); err != nil {
		return nil, err
	}
	if req.SubjectObjectType, err = encName(r.q.SubjectType); err != nil {
		return nil, err
	}
	if r.q.SubjectRelation != "" {
		if req.OptionalSubjectRelation, err = encName(r.q.SubjectRelation); err != nil {
			return nil, err
		}
	}
	if req.Context, err = caveatContext(r.q.Context); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e, raw := newEnumBuilder(p.Limit), newRawHash()
	st, err := r.s.perms.LookupSubjects(ctx, req)
	if err != nil {
		return i.failedEnum(ctx, "list_subjects", e, raw, err)
	}
	e.pages = 1
	for {
		m, err := st.Recv()
		if errors.Is(err, io.EOF) {
			i.noteDispatch(st.Trailer())
			break
		}
		if err != nil {
			return i.failedEnum(ctx, "list_subjects", e, raw, err)
		}
		raw.add(m)
		more, err := e.addSubject(m, r.q.SubjectType, r.q.SubjectRelation)
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
	}
	return e.finish("list_subjects", raw)
}

// failedEnum reports an error during an enumeration, keeping what was received.
func (i *instance) failedEnum(ctx context.Context, api string, e *enumBuilder, raw *rawHash, err error) (contract.Decision, error) {
	d := &ir.Decision{API: api}
	if n := len(e.items); n > 0 {
		d.Enum = e.build()
		d.Enum.Partiality = "continuation_pending"
		d.Enum.StreamErrorAfter = &n
	}
	return i.failed(ctx, d, raw, err)
}

func (i *instance) Expand(ctx context.Context, qm contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	ctx, r, err := i.request(ctx, qm, c, tok, "expand")
	if err != nil {
		return nil, err
	}
	if r.q.Object == nil {
		return nil, errors.New("spicedb: expand without an object")
	}
	req := &v1.ExpandPermissionTreeRequest{Consistency: r.cons}
	if req.Resource, err = object(*r.q.Object); err != nil {
		return nil, err
	}
	if req.Permission, err = encName(r.q.Relation); err != nil {
		return nil, err
	}
	d, raw := &ir.Decision{API: "expand"}, newRawHash()
	var md metadata.MD
	resp, err := r.s.perms.ExpandPermissionTree(ctx, req, grpc.Trailer(&md))
	i.noteDispatch(md)
	if err != nil {
		return i.failed(ctx, d, raw, err)
	}
	raw.add(resp)
	t, err := expandTree(resp.GetTreeRoot())
	if err != nil {
		return nil, err
	}
	d.ExpandTree = &t
	return finish(d, raw)
}

// effectivePage fills the page from the query when the caller left it open.
// LookupResources and LookupSubjects always stream; Streaming needs no mapping.
func effectivePage(p contract.Page, q ir.Query) contract.Page {
	if p.Limit == 0 && q.Limit != nil {
		p.Limit = *q.Limit
	}
	if p.PageSize == 0 && q.PageSize != nil {
		p.PageSize = *q.PageSize
	}
	return p
}
