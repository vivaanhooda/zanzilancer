package toy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// engineConfig is the typed form of the configuration axes.
type engineConfig struct {
	cache        bool
	strategy     string
	dedupe       bool
	pageSize     int
	streaming    bool
	resolveLimit int
}

// manualClock is the injected clock.
type manualClock struct{ now time.Time }

// Now returns the injected time.
func (c *manualClock) Now() time.Time { return c.now }

// Advance moves the injected time forward.
func (c *manualClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// engine is the toy engine itself, behind typed requests. Instance (adapter.go)
// is the contract wrapper.
type engine struct {
	cfg     engineConfig
	fault   faultSet
	model   *model
	store   *store
	cache   *decisionCache
	planner *planner
	clock   *manualClock
}

func newEngine(cfg engineConfig, faults faultSet) *engine {
	e := &engine{cfg: cfg, fault: faults, clock: &manualClock{}}
	e.reset()
	return e
}

// reset empties the store, drops the model and cools every cache. The clock
// object survives, because a ClockControl may have been handed out.
func (e *engine) reset() {
	e.model = nil
	e.store = newStore()
	e.cache = newDecisionCache()
	e.planner = newPlanner()
	e.clock.now = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
}

func (e *engine) loadModel(m ir.Module) (string, error) {
	native, err := nativeSchema(m)
	if err != nil {
		return "", err
	}
	parsed, err := parseSchema(native)
	if err != nil {
		return "", err
	}
	e.model = parsed
	return parsed.id, nil
}

// checkWritable rejects tuples the current model does not admit.
func (e *engine) checkWritable(ts []ir.Tuple) error {
	if e.model == nil {
		return fmt.Errorf("toy: no model loaded")
	}
	for _, t := range ts {
		r, err := e.model.relationOf(t.Object.Type, t.Relation)
		if err != nil {
			return fmt.Errorf("toy: write %s: %w", ir.TupleString(t), err)
		}
		if !r.admits(t.Subject, conditionName(t)) {
			return fmt.Errorf("toy: write %s: not admitted by the type restrictions", ir.TupleString(t))
		}
	}
	return nil
}

func tokenFor(rev int64) string { return "toy:" + strconv.FormatInt(rev, 10) }

func (e *engine) parseToken(tok string) (int64, error) {
	digits, ok := strings.CutPrefix(tok, "toy:")
	rev, err := strconv.ParseInt(digits, 10, 64)
	if !ok || err != nil || rev < 0 || rev > e.store.head {
		return 0, &engineError{codeInvalidToken, "unknown revision token"}
	}
	return rev, nil
}

// revisionFor picks the revision a read runs at. Everything except
// at_exact_snapshot reads the head. An at_least_as_fresh read may be served by
// a replica, but only after the replica has caught up.
func (e *engine) revisionFor(mode, tok string) (int64, error) {
	switch mode {
	case "at_exact_snapshot":
		rev, err := e.parseToken(tok)
		if err != nil {
			return 0, err
		}
		if e.fault.on(FaultSnapshotReadsHead) {
			return e.store.head, nil
		}
		return rev, nil
	case "at_least_as_fresh":
		if tok != "" {
			if _, err := e.parseToken(tok); err != nil {
				return 0, err
			}
		}
		if e.fault.on(FaultTokenIgnored) {
			// The replica answers without waiting for the token.
			return e.store.replicaRevision(e.clock.now), nil
		}
	}
	return e.store.head, nil
}

// newRequest validates the parts every query shares.
func (e *engine) newRequest(q ir.Query, rev int64, bulk bool) (*request, error) {
	if e.model == nil {
		return nil, &engineError{codeInvalidQuery, "no model loaded"}
	}
	for _, t := range q.ContextualTuples {
		r, err := e.model.relationOf(t.Object.Type, t.Relation)
		if err != nil {
			return nil, err
		}
		if !r.admits(t.Subject, conditionName(t)) {
			return nil, &engineError{codeInvalidQuery, "contextual tuple not admitted by the type restrictions"}
		}
	}
	return &request{
		eng: e, m: e.model, fault: e.fault, bulk: bulk,
		snap: snapshot{e.store, rev, e.fault},
		ctx:  q.Context, extra: q.ContextualTuples,
	}, nil
}

// setSubject validates and installs the query subject.
func (q *request) setSubject(s *ir.Subject) error {
	switch {
	case s == nil:
		return &engineError{codeInvalidQuery, "missing subject"}
	case !q.m.types[s.Type]:
		return &engineError{codeInvalidQuery, "unknown subject type " + s.Type}
	case !s.Wildcard && s.ID == "":
		return &engineError{codeInvalidQuery, "subject without id"}
	case s.Relation != "":
		if _, err := q.m.relationOf(s.Type, s.Relation); err != nil {
			return err
		}
	}
	q.subject = *s
	return nil
}

// rootNode validates the queried object and relation.
func (q *request) rootNode(o *ir.ObjectRef, rel string) (node, error) {
	if o == nil || o.ID == "" {
		return node{}, &engineError{codeInvalidQuery, "missing object"}
	}
	if _, err := q.m.relationOf(o.Type, rel); err != nil {
		return node{}, err
	}
	return node{o.Type, o.ID, rel}, nil
}

func (e *engine) check(q ir.Query, rev int64, api string, bulk bool) ir.Decision {
	v, err := func() (verdict, error) {
		req, err := e.newRequest(q, rev, bulk)
		if err != nil {
			return deny, err
		}
		n, err := req.rootNode(q.Object, q.Relation)
		if err != nil {
			return deny, err
		}
		if err := req.setSubject(q.Subject); err != nil {
			return deny, err
		}
		return req.decide(n)
	}()
	if err != nil {
		return errorDecision(api, err)
	}
	return pointDecision(api, v)
}

// listOptions are the effective paging parameters of one enumeration.
type listOptions struct {
	limit, pageSize int
	streaming       bool
}

func (e *engine) listObjects(q ir.Query, rev int64, o listOptions) ir.Decision {
	const api = "list_objects"
	req, err := e.newRequest(q, rev, true)
	if err != nil {
		return errorDecision(api, err)
	}
	r, rerr := e.model.relationOf(q.ObjectType, q.Relation)
	if rerr != nil {
		return errorDecision(api, rerr)
	}
	if err := req.setSubject(q.Subject); err != nil {
		return errorDecision(api, err)
	}
	en, err := req.listObjects(r.key, o.limit, o.pageSize, o.streaming)
	if err != nil && !o.streaming {
		return errorDecision(api, err)
	}
	d := enumDecision(api, en)
	if err != nil {
		// A stream that fails has already delivered its items.
		received := len(en.items)
		d = errorDecision(api, err)
		partial := enumDecision(api, en)
		d.Enum = partial.Enum
		d.Enum.Partiality = "continuation_pending"
		d.Enum.StreamErrorAfter = &received
	}
	return seal(d)
}

func (e *engine) listSubjects(q ir.Query, rev int64, o listOptions) ir.Decision {
	const api = "list_subjects"
	req, err := e.newRequest(q, rev, true)
	if err != nil {
		return errorDecision(api, err)
	}
	n, err := req.rootNode(q.Object, q.Relation)
	if err != nil {
		return errorDecision(api, err)
	}
	if !e.model.types[q.SubjectType] {
		return errorDecision(api, &engineError{codeInvalidQuery, "unknown subject type " + q.SubjectType})
	}
	if q.SubjectRelation != "" {
		if _, err := e.model.relationOf(q.SubjectType, q.SubjectRelation); err != nil {
			return errorDecision(api, err)
		}
	}
	en, err := req.listSubjects(n, q.SubjectType, q.SubjectRelation, o.limit)
	if err != nil {
		return errorDecision(api, err)
	}
	return enumDecision(api, en)
}

func (e *engine) expand(q ir.Query, rev int64) ir.Decision {
	const api = "expand"
	req, err := e.newRequest(q, rev, false)
	if err != nil {
		return errorDecision(api, err)
	}
	n, err := req.rootNode(q.Object, q.Relation)
	if err != nil {
		return errorDecision(api, err)
	}
	tree := req.expand(n, e.model.rels[n.key()].body)
	return seal(ir.Decision{API: api, ExpandTree: &tree})
}

// --- decisions ----------------------------------------------------------------

func pointDecision(api string, v verdict) ir.Decision {
	s := v.String()
	return seal(ir.Decision{API: api, Verdict: &s})
}

func errorDecision(api string, err error) ir.Decision {
	ee, ok := err.(*engineError)
	if !ok {
		// Unreachable: the engine only returns engineErrors.
		ee = &engineError{"INTERNAL", err.Error()}
	}
	class := errorClass[ee.code]
	if class == "" {
		class = "internal"
	}
	sum := sha256.Sum256([]byte(ee.Error()))
	return seal(ir.Decision{API: api, Error: &ir.DecisionError{
		Class: class, EngineCode: ee.code, MessageSHA256: hex.EncodeToString(sum[:]),
	}})
}

func enumDecision(api string, en *enumeration) ir.Decision {
	enum := &ir.Enum{Items: en.items, Partiality: "complete", ItemVerdicts: en.verdicts, Pages: en.pages}
	if enum.Items == nil {
		enum.Items, enum.ItemVerdicts = []ir.Subject{}, []string{}
	}
	zero := 0
	enum.Duplicates = &zero
	if en.limited {
		enum.Partiality = "limited"
	}
	if len(en.excluded) > 0 {
		// The wildcard item has an empty id, so it is items[0].
		enum.Excluded = []ir.EnumExcluded{{WildcardIndex: 0, Subjects: en.excluded}}
	}
	return seal(ir.Decision{API: api, Enum: enum})
}

// seal sets raw_sha256. The toy engine's raw response is its decision JSON.
func seal(d ir.Decision) ir.Decision {
	d.RawSHA256 = ""
	b, err := json.Marshal(d)
	if err != nil {
		panic(err) // decisions hold JSON-safe values only
	}
	sum := sha256.Sum256(b)
	d.RawSHA256 = hex.EncodeToString(sum[:])
	return d
}
