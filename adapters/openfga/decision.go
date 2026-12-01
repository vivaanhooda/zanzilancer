package openfga

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Decision API names (decision.schema.json).
const (
	apiCheck        = "check"
	apiBatchItem    = "batch_check_item"
	apiListObjects  = "list_objects"
	apiListSubjects = "list_subjects"
	apiExpand       = "expand"
)

const (
	partialityComplete = "complete"
	partialityLimited  = "limited"
)

// rawSHA hashes the engine's response message(s) in deterministic encoding.
func rawSHA(msgs ...proto.Message) (string, error) {
	h := sha256.New()
	for _, m := range msgs {
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
		if err != nil {
			return "", fmt.Errorf("openfga: encode response: %w", err)
		}
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func errorDecision(api string, st *status.Status) (ir.Decision, error) {
	sum, err := rawSHA(st.Proto())
	e := decisionError(codeName(uint32(st.Code())), st.Message())
	return ir.Decision{API: api, Error: &e, RawSHA256: sum}, err
}

// refusal is the Decision for a request the adapter cannot express. The engine
// was not asked.
func refusal(api, code, msg string) ir.Decision {
	sum := sha256.Sum256([]byte(msg))
	s := hex.EncodeToString(sum[:])
	return ir.Decision{API: api, Error: &ir.DecisionError{Class: classUnsupported, EngineCode: "adapter:" + code, MessageSHA256: s}, RawSHA256: s}
}

func pointDecision(api string, allowed bool, resp proto.Message) (ir.Decision, error) {
	v := "DENY"
	if allowed {
		v = "ALLOW"
	}
	sum, err := rawSHA(resp)
	return ir.Decision{API: api, Verdict: &v, RawSHA256: sum}, err
}

func batchItemDecision(r *openfgav1.BatchCheckSingleResult) (ir.Decision, error) {
	e := r.GetError()
	if e == nil {
		return pointDecision(apiBatchItem, r.GetAllowed(), r)
	}
	code := uint32(e.GetInputError())
	if code == 0 {
		code = uint32(e.GetInternalError())
	}
	de := decisionError(codeName(code), e.GetMessage())
	sum, err := rawSHA(r)
	return ir.Decision{API: apiBatchItem, Error: &de, RawSHA256: sum}, err
}

// enumeration builds decision.enum. OpenFGA has no continuation tokens and
// does not say whether it stopped early, so underfilled (the caller's view of
// the result cap and the deadline) makes the result limited. limit truncates
// the sorted items.
func enumeration(items []ir.Subject, limit int, underfilled bool) *ir.Enum {
	sort.Slice(items, func(i, j int) bool { return subjectLess(items[i], items[j]) })
	dups := 0
	for i := 1; i < len(items); i++ {
		if items[i] == items[i-1] {
			dups++
		}
	}
	en := &ir.Enum{Items: items, Duplicates: &dups, Partiality: partialityComplete, Pages: 1}
	if underfilled {
		en.Partiality = partialityLimited
	}
	if limit > 0 && len(items) > limit {
		en.Items, en.Partiality = items[:limit], partialityLimited
	}
	if en.Items == nil {
		en.Items = []ir.Subject{}
	}
	return en
}

func subjectLess(a, b ir.Subject) bool {
	if a.Type != b.Type {
		return a.Type < b.Type
	}
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	return a.Relation < b.Relation
}

// ---------------------------------------------------------------------------
// Names: "type:id", "type:id#relation", "type:*"
// ---------------------------------------------------------------------------

func objectString(o ir.ObjectRef) string { return o.Type + ":" + o.ID }

func parseObject(s string) (ir.ObjectRef, error) {
	typ, id, ok := strings.Cut(s, ":")
	if !ok || typ == "" || id == "" {
		return ir.ObjectRef{}, fmt.Errorf("openfga: malformed object %q in response", s)
	}
	return ir.ObjectRef{Type: typ, ID: id}, nil
}

func parseSubject(s string) (ir.Subject, error) {
	obj, rel, _ := strings.Cut(s, "#")
	o, err := parseObject(obj)
	if err != nil {
		return ir.Subject{}, err
	}
	if o.ID == "*" && rel == "" {
		return ir.Subject{Type: o.Type, Wildcard: true}, nil
	}
	return ir.Subject{Type: o.Type, ID: o.ID, Relation: rel}, nil
}

func userSubject(u *openfgav1.User) (ir.Subject, error) {
	switch x := u.GetUser().(type) {
	case *openfgav1.User_Object:
		return ir.Subject{Type: x.Object.GetType(), ID: x.Object.GetId()}, nil
	case *openfgav1.User_Wildcard:
		return ir.Subject{Type: x.Wildcard.GetType(), Wildcard: true}, nil
	case *openfgav1.User_Userset:
		return ir.Subject{Type: x.Userset.GetType(), ID: x.Userset.GetId(), Relation: x.Userset.GetRelation()}, nil
	}
	return ir.Subject{}, fmt.Errorf("openfga: unknown user %T in response", u.GetUser())
}

// ---------------------------------------------------------------------------
// Expand trees
// ---------------------------------------------------------------------------

func expandTree(n *openfgav1.UsersetTree_Node) (ir.UsersetTree, error) {
	switch x := n.GetValue().(type) {
	case *openfgav1.UsersetTree_Node_Leaf:
		return expandLeaf(n.GetName(), x.Leaf)
	case *openfgav1.UsersetTree_Node_Union:
		return expandNodes("union", x.Union.GetNodes())
	case *openfgav1.UsersetTree_Node_Intersection:
		return expandNodes("intersect", x.Intersection.GetNodes())
	case *openfgav1.UsersetTree_Node_Difference:
		return expandNodes("exclude", []*openfgav1.UsersetTree_Node{x.Difference.GetBase(), x.Difference.GetSubtract()})
	}
	return ir.UsersetTree{}, fmt.Errorf("openfga: unknown expand node %T", n.GetValue())
}

func expandNodes(kind string, nodes []*openfgav1.UsersetTree_Node) (ir.UsersetTree, error) {
	t := ir.UsersetTree{Kind: kind, Children: []ir.UsersetTree{}}
	for _, n := range nodes {
		c, err := expandTree(n)
		if err != nil {
			return t, err
		}
		t.Children = append(t.Children, c)
	}
	return t, nil
}

func expandLeaf(name string, l *openfgav1.UsersetTree_Leaf) (ir.UsersetTree, error) {
	switch x := l.GetValue().(type) {
	case *openfgav1.UsersetTree_Leaf_Users:
		t, err := usersetNode("leaf_subjects", name)
		if err != nil {
			return t, err
		}
		t.Subjects = []ir.Subject{}
		for _, u := range x.Users.GetUsers() {
			s, err := parseSubject(u)
			if err != nil {
				return t, err
			}
			t.Subjects = append(t.Subjects, s)
		}
		sort.Slice(t.Subjects, func(i, j int) bool { return subjectLess(t.Subjects[i], t.Subjects[j]) })
		return t, nil
	case *openfgav1.UsersetTree_Leaf_Computed:
		return usersetNode("leaf_computed", x.Computed.GetUserset())
	case *openfgav1.UsersetTree_Leaf_TupleToUserset:
		t, err := usersetNode("leaf_tupleset", x.TupleToUserset.GetTupleset())
		if err != nil {
			return t, err
		}
		t.Children = []ir.UsersetTree{}
		for _, c := range x.TupleToUserset.GetComputed() {
			k, err := usersetNode("leaf_computed", c.GetUserset())
			if err != nil {
				return t, err
			}
			t.Children = append(t.Children, k)
		}
		sort.Slice(t.Children, func(i, j int) bool { return objectString(*t.Children[i].Object) < objectString(*t.Children[j].Object) })
		return t, nil
	}
	return ir.UsersetTree{}, fmt.Errorf("openfga: unknown expand leaf %T", l.GetValue())
}

// usersetNode parses "type:id#relation" into a node of the given kind.
func usersetNode(kind, userset string) (ir.UsersetTree, error) {
	s, err := parseSubject(userset)
	if err != nil {
		return ir.UsersetTree{}, err
	}
	return ir.UsersetTree{Kind: kind, Object: &ir.ObjectRef{Type: s.Type, ID: s.ID}, Relation: s.Relation}, nil
}
