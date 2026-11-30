package spicedb

// SpiceDB API messages <-> contract records.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"math"
	"slices"
	"strconv"
	"strings"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	rpcstatus "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

func statusFromProto(p *rpcstatus.Status) *status.Status { return status.FromProto(p) }

// rawHash hashes the engine's response messages (length-prefixed, deterministic
// protobuf encoding), in arrival order.
type rawHash struct{ h hash.Hash }

func newRawHash() *rawHash { return &rawHash{sha256.New()} }

func (r *rawHash) add(m proto.Message) {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil {
		panic(err) // messages that just came off the wire re-encode
	}
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(b)))
	r.h.Write(n[:])
	r.h.Write(b)
}

func (r *rawHash) sum() string { return hex.EncodeToString(r.h.Sum(nil)) }

func object(o ir.ObjectRef) (*v1.ObjectReference, error) {
	t, err := encName(o.Type)
	return &v1.ObjectReference{ObjectType: t, ObjectId: encID(o.ID)}, err
}

func subject(s ir.Subject) (*v1.SubjectReference, error) {
	o, err := object(ir.ObjectRef{Type: s.Type, ID: s.ID})
	if err != nil {
		return nil, err
	}
	r := &v1.SubjectReference{Object: o}
	switch {
	case s.Wildcard:
		o.ObjectId = "*"
	case s.Relation != "":
		r.OptionalRelation, err = encName(s.Relation)
	}
	return r, err
}

func subjectToIR(s *v1.SubjectReference) ir.Subject {
	out := ir.Subject{Type: decName(s.GetObject().GetObjectType())}
	if s.GetObject().GetObjectId() == "*" {
		out.Wildcard = true
		return out
	}
	out.ID = decID(s.GetObject().GetObjectId())
	out.Relation, _ = decRel(s.GetOptionalRelation())
	return out
}

// caveatContext encodes a context. Parameter names are mapped like every other
// name. JSON integers that a double cannot hold exactly are sent as strings,
// which SpiceDB's int parameters accept.
func caveatContext(c ir.Context) (*structpb.Struct, error) {
	if c == nil {
		return nil, nil
	}
	m := make(map[string]any, len(c))
	for k, raw := range c {
		n, err := encName(k)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("spicedb: context %q: %w", k, err)
		}
		if m[n], err = structValue(v); err != nil {
			return nil, fmt.Errorf("spicedb: context %q: %w", k, err)
		}
	}
	return structpb.NewStruct(m)
}

func structValue(v any) (any, error) {
	switch x := v.(type) {
	case json.Number:
		if n, err := strconv.ParseInt(x.String(), 10, 64); err == nil {
			if n > -(1<<53) && n < 1<<53 {
				return float64(n), nil
			}
			return x.String(), nil
		}
		f, err := x.Float64()
		if err != nil || math.IsInf(f, 0) {
			return nil, fmt.Errorf("number %s out of range", x)
		}
		return f, nil
	case []any:
		out := make([]any, len(x))
		for i := range x {
			y, err := structValue(x[i])
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k := range x {
			y, err := structValue(x[k])
			if err != nil {
				return nil, err
			}
			out[k] = y
		}
		return out, nil
	}
	return v, nil
}

func checkItem(q ir.Query) (*v1.CheckBulkPermissionsRequestItem, error) {
	if q.Object == nil || q.Subject == nil {
		return nil, errors.New("spicedb: check without object or subject")
	}
	it := &v1.CheckBulkPermissionsRequestItem{}
	var err error
	if it.Resource, err = object(*q.Object); err != nil {
		return nil, err
	}
	if it.Permission, err = encName(q.Relation); err != nil {
		return nil, err
	}
	if it.Subject, err = subject(*q.Subject); err != nil {
		return nil, err
	}
	it.Context, err = caveatContext(q.Context)
	return it, err
}

func setVerdict(d *ir.Decision, p v1.CheckPermissionResponse_Permissionship, partial *v1.PartialCaveatInfo) error {
	var v string
	switch p {
	case v1.CheckPermissionResponse_PERMISSIONSHIP_HAS_PERMISSION:
		v = "ALLOW"
	case v1.CheckPermissionResponse_PERMISSIONSHIP_NO_PERMISSION:
		v = "DENY"
	case v1.CheckPermissionResponse_PERMISSIONSHIP_CONDITIONAL_PERMISSION:
		v = "COND"
		var miss []string
		for _, n := range partial.GetMissingRequiredContext() {
			miss = append(miss, decName(n))
		}
		slices.Sort(miss)
		d.Residual = "missing:" + strings.Join(slices.Compact(miss), ",")
	default:
		return fmt.Errorf("spicedb: unknown permissionship %v", p)
	}
	d.Verdict = &v
	return nil
}

func lookupVerdict(p v1.LookupPermissionship) (string, error) {
	switch p {
	case v1.LookupPermissionship_LOOKUP_PERMISSIONSHIP_HAS_PERMISSION:
		return "ALLOW", nil
	case v1.LookupPermissionship_LOOKUP_PERMISSIONSHIP_CONDITIONAL_PERMISSION:
		return "COND", nil
	}
	return "", fmt.Errorf("spicedb: unknown lookup permissionship %v", p)
}

// enumBuilder collects one enumeration.
type enumBuilder struct {
	limit    int // 0 = none
	pages    int
	limited  bool
	pending  bool // the engine stopped without giving a way to continue
	items    []enumItem
	excluded map[ir.Subject][]ir.Subject // wildcard item -> excluded subjects
	maybe    []ir.Subject                // conditionally excluded subjects
}

type enumItem struct {
	s ir.Subject
	v string
}

func newEnumBuilder(limit int) *enumBuilder {
	return &enumBuilder{limit: limit, excluded: map[ir.Subject][]ir.Subject{}}
}

// add reports false when the item is beyond the limit (and is dropped).
func (e *enumBuilder) add(s ir.Subject, v string) bool {
	if e.limit > 0 && len(e.items) >= e.limit {
		e.limited = true
		return false
	}
	e.items = append(e.items, enumItem{s, v})
	return true
}

// addSubject adds a LookupSubjects result. A subject excluded from a wildcard
// unconditionally goes to enum.excluded (verdict DENY). One excluded under an
// unresolved caveat has verdict COND, so it is an item, not an exclusion.
func (e *enumBuilder) addSubject(m *v1.LookupSubjectsResponse, typ, rel string) (bool, error) {
	mk := func(id string) ir.Subject {
		if id == "*" {
			return ir.Subject{Type: typ, Wildcard: true}
		}
		return ir.Subject{Type: typ, ID: decID(id), Relation: rel}
	}
	v, err := lookupVerdict(m.GetSubject().GetPermissionship())
	if err != nil {
		return false, err
	}
	s := mk(m.GetSubject().GetSubjectObjectId())
	if !e.add(s, v) {
		return false, nil
	}
	for _, x := range m.GetExcludedSubjects() {
		xv, err := lookupVerdict(x.GetPermissionship())
		if err != nil {
			return false, err
		}
		if xs := mk(x.GetSubjectObjectId()); xv == "ALLOW" {
			e.excluded[s] = append(e.excluded[s], xs)
		} else {
			e.maybe = append(e.maybe, xs)
		}
	}
	return true, nil
}

func subjectCmp(a, b ir.Subject) int {
	if c := strings.Compare(a.Type, b.Type); c != 0 {
		return c
	}
	if c := strings.Compare(a.ID, b.ID); c != 0 { // a wildcard has no id: first
		return c
	}
	return strings.Compare(a.Relation, b.Relation)
}

func (e *enumBuilder) build() *ir.Enum {
	items := slices.Clone(e.items)
	have := map[ir.Subject]bool{}
	for _, it := range items {
		have[it.s] = true
	}
	for _, s := range e.maybe {
		if !have[s] && (e.limit == 0 || len(items) < e.limit) {
			have[s] = true
			items = append(items, enumItem{s, "COND"})
		}
	}
	slices.SortStableFunc(items, func(a, b enumItem) int {
		if c := subjectCmp(a.s, b.s); c != 0 {
			return c
		}
		return strings.Compare(a.v, b.v)
	})
	en := &ir.Enum{Items: []ir.Subject{}, Partiality: "complete", Pages: e.pages}
	switch {
	case e.limited:
		en.Partiality = "limited"
	case e.pending:
		en.Partiality = "continuation_pending"
	}
	dups, cond := 0, false
	var vs []string
	for k, it := range items {
		if k > 0 && items[k-1].s == it.s {
			dups++
		}
		cond = cond || it.v == "COND"
		en.Items = append(en.Items, it.s)
		vs = append(vs, it.v)
	}
	en.Duplicates = &dups
	if cond {
		en.ItemVerdicts = vs
	}
	for k, s := range en.Items {
		xs := e.excluded[s]
		if len(xs) == 0 || (k > 0 && en.Items[k-1] == s) {
			continue
		}
		slices.SortFunc(xs, subjectCmp)
		en.Excluded = append(en.Excluded, ir.EnumExcluded{WildcardIndex: k, Subjects: slices.Compact(xs)})
	}
	return en
}

func (e *enumBuilder) finish(api string, raw *rawHash) (contract.Decision, error) {
	return finish(&ir.Decision{API: api, Enum: e.build()}, raw)
}

// expandTree maps SpiceDB's tree. Leaves hold subjects; the stored half of a
// split relation is reported under its IR name.
func expandTree(t *v1.PermissionRelationshipTree) (ir.UsersetTree, error) {
	out := ir.UsersetTree{}
	if o := t.GetExpandedObject(); o != nil {
		out.Object = &ir.ObjectRef{Type: decName(o.GetObjectType()), ID: decID(o.GetObjectId())}
		out.Relation, _ = decRel(t.GetExpandedRelation())
	}
	if l := t.GetLeaf(); l != nil {
		out.Kind = "leaf_subjects"
		out.Subjects = []ir.Subject{}
		for _, s := range l.GetSubjects() {
			out.Subjects = append(out.Subjects, subjectToIR(s))
		}
		slices.SortFunc(out.Subjects, subjectCmp)
		return out, nil
	}
	switch op := t.GetIntermediate().GetOperation(); op {
	case v1.AlgebraicSubjectSet_OPERATION_UNION:
		out.Kind = "union"
	case v1.AlgebraicSubjectSet_OPERATION_INTERSECTION:
		out.Kind = "intersect"
	case v1.AlgebraicSubjectSet_OPERATION_EXCLUSION:
		out.Kind = "exclude"
	default:
		return out, fmt.Errorf("spicedb: expand node with operation %v", op)
	}
	out.Children = []ir.UsersetTree{}
	for _, c := range t.GetIntermediate().GetChildren() {
		k, err := expandTree(c)
		if err != nil {
			return out, err
		}
		out.Children = append(out.Children, k)
	}
	return out, nil
}
