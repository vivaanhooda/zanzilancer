package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// MaybeChild turns the process into a worker if it was started as one, and
// does not return in that case.
func MaybeChild(reg Registry) { MaybeChildCleanup(reg, nil) }

// Cleanup removes what killed workers of this binary left behind, such as
// engine containers. It must leave the resources of live workers alone.
type Cleanup func(context.Context) error

// MaybeChildCleanup is MaybeChild for a binary whose engines leave resources
// behind when their worker is killed. The pool runs cleanup in a fresh
// worker after every killed or crashed container-mode worker.
func MaybeChildCleanup(reg Registry, cleanup Cleanup) {
	if os.Getenv(EnvChild) != "1" {
		return
	}
	if err := child(reg, cleanup); err != nil {
		fmt.Fprintln(os.Stderr, "worker:", err)
		os.Exit(2)
	}
	os.Exit(0)
}

func child(reg Registry, cleanup Cleanup) error {
	syscall.CloseOnExec(3) // a helper process must not keep the reply pipe open
	out := os.NewFile(3, "reply")
	dec := json.NewDecoder(os.Stdin)
	var j Job
	if err := dec.Decode(&j); err != nil {
		return err
	}
	// The parent keeps stdin open for as long as it wants the answer, so end
	// of input means that the parent is gone.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(3)
	}()
	self := SelfStamp()
	if j.ToolCommit != "" && self.Known && self.Commit != j.ToolCommit {
		return fmt.Errorf("worker built at %s, campaign at %s", self.Commit, j.ToolCommit)
	}
	var rep reply
	if j.Cleanup {
		if cleanup != nil {
			if err := cleanup(context.Background()); err != nil {
				return fmt.Errorf("cleanup: %w", err)
			}
		}
		return json.NewEncoder(out).Encode(rep)
	}
	a, ok := reg(j.Engine)
	if !ok {
		return fmt.Errorf("no adapter for engine %s@%s (%s) in this binary", j.Engine.Name, j.Engine.Version, j.Engine.Source)
	}
	if j.Describe {
		d := Description{Name: a.Name(), Version: a.Version(), Modes: a.Modes(), Tool: self}
		if err := convert(a.Profile(), &d.Profile); err != nil {
			return err
		}
		rep.Description = &d
	} else {
		rep.Units = run(a, j)
	}
	return json.NewEncoder(out).Encode(rep)
}

// convert copies between typed records and the contract's map types. Numbers
// keep their text.
func convert(in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(out)
}

func toMap(v any) (map[string]any, error) {
	var m map[string]any
	err := convert(v, &m)
	return m, err
}

func toMaps(ts []ir.Tuple) ([]contract.Tuple, error) {
	out := make([]contract.Tuple, len(ts))
	for i := range ts {
		m, err := toMap(ts[i])
		if err != nil {
			return nil, err
		}
		out[i] = m
	}
	return out, nil
}

// session is one engine instance and the state of the operation sequence.
type session struct {
	ctx    context.Context
	in     contract.Instance
	k      int
	clock  contract.ClockControl // nil in wall-clock mode
	tokens []string              // per opseq entry
	latest string                // token in effect
	broken error                 // set when the engine state is no longer known
	// refused is set when the engine refused the model or a write. The unit
	// stops there: OpenFGA applies the other tuples of a refused write, so
	// nothing after it is the state the unit describes.
	refused *ir.DecisionError
}

// run executes a job. It never fails: an answer the harness could not get is
// a HarnessAnswer, and a unit the engine refused has a refusal instead of
// answers. Co-located units share the refused state, so they are refused too.
func run(a contract.Adapter, j Job) []UnitResult {
	s := &session{ctx: context.Background(), k: j.K}
	in, err := a.Start(s.ctx, j.Engine.Mode, j.Config)
	if err != nil {
		s.fail(err)
	} else {
		s.in = in
		defer func() { _ = in.Close() }()
		if j.ClockMode == "injected" {
			c, ok := in.Clock()
			if !ok {
				s.fail(fmt.Errorf("clock_mode is injected, but the instance has no clock"))
			}
			s.clock = c
		}
	}
	out := []UnitResult{{Answers: s.base(j.Base)}}
	for _, u := range j.CoLocated {
		out = append(out, UnitResult{Answers: s.finals(u, nil)})
	}
	if s.refused != nil {
		for i := range out {
			out[i] = UnitResult{Answers: []Answer{}, Refused: s.refused}
		}
	}
	return out
}

// refuseOrFail records err from a model load or a write: a refusal if the
// engine refused, otherwise a harness failure.
func (s *session) refuseOrFail(err error) {
	var r Refusal
	if s.broken == nil && errors.As(err, &r) {
		d := r.EngineRefusal()
		s.refused = &d
	}
	s.fail(err)
}

func (s *session) fail(err error) {
	if s.broken == nil {
		s.broken = err
		fmt.Fprintln(os.Stderr, "worker:", err)
	}
}

func (s *session) base(u ir.Unit) []Answer {
	out := []Answer{}
	if s.broken == nil {
		s.load(u.Module)
	}
	if s.broken == nil && len(u.Tuples) > 0 {
		s.mutate(s.in.Write, u.Tuples)
	}
	for i, op := range u.Opseq {
		s.tokens = append(s.tokens, "")
		if op.Op == "query" && op.Query != nil {
			out = s.query(out, *op.Query, "opseq", i, i)
			continue
		}
		if s.broken == nil {
			s.apply(i, op)
		}
	}
	return s.finals(u, out)
}

func (s *session) finals(u ir.Unit, out []Answer) []Answer {
	for i, q := range u.Queries {
		out = s.query(out, q, "final", i, len(u.Opseq))
	}
	return out
}

func (s *session) load(m ir.Module) {
	mm, err := toMap(m)
	if err == nil {
		_, err = s.in.LoadModel(s.ctx, mm)
	}
	if err != nil {
		s.refuseOrFail(fmt.Errorf("load model: %w", err))
	}
}

func (s *session) mutate(f func(context.Context, []contract.Tuple) (contract.Token, error), ts []ir.Tuple) {
	ms, err := toMaps(ts)
	var tok contract.Token
	if err == nil {
		tok, err = f(s.ctx, ms)
	}
	if err != nil {
		s.refuseOrFail(fmt.Errorf("mutation: %w", err))
		return
	}
	if tok != "" {
		s.latest = string(tok)
	}
}

// apply executes one operation other than a query.
func (s *session) apply(i int, op ir.Op) {
	switch op.Op {
	case "write", "delete", "touch":
		f := map[string]func(context.Context, []contract.Tuple) (contract.Token, error){
			"write": s.in.Write, "delete": s.in.Delete, "touch": s.in.Touch}[op.Op]
		s.latest = "" // a mutation without a token leaves no token in effect
		s.mutate(f, op.Tuples)
		s.tokens[i] = s.latest
	case "update_model":
		if op.Module == nil {
			s.fail(fmt.Errorf("opseq[%d]: update_model without module", i))
			return
		}
		s.load(*op.Module)
	case "barrier":
		// The contract has no engine call for a barrier: it makes the token of
		// an earlier op the token in effect.
		tok, err := s.resolve(op.TokenRef, i)
		if err != nil {
			s.fail(err)
			return
		}
		s.latest, s.tokens[i] = tok, tok
	case "advance_clock":
		if s.clock == nil || op.AdvanceNs == nil {
			s.fail(fmt.Errorf("opseq[%d]: advance_clock needs an injected clock", i))
			return
		}
		s.clock.Advance(time.Duration(*op.AdvanceNs))
	default:
		s.fail(fmt.Errorf("opseq[%d]: unknown op %q", i, op.Op))
	}
}

// resolve maps "op:<n>" to the token op n returned; only ops before cursor
// have one.
func (s *session) resolve(ref string, cursor int) (string, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(ref, "op:"))
	if err != nil || !strings.HasPrefix(ref, "op:") || n < 0 || n >= cursor || n >= len(s.tokens) {
		return "", fmt.Errorf("token_ref %q does not name an earlier op", ref)
	}
	return s.tokens[n], nil
}

// query issues q k times in a row and appends one answer per slot.
func (s *session) query(out []Answer, q ir.Query, source string, index, cursor int) []Answer {
	slots := querySlots(nil, q, source, index, s.k, cursor)
	per := len(slots) / s.k
	for r := 0; r < s.k; r++ {
		group := slots[r*per : (r+1)*per]
		answers, err := s.issue(q, group, cursor)
		if err != nil {
			fmt.Fprintln(os.Stderr, "worker: query:", err)
			answers = nil
			for _, sl := range group {
				answers = append(answers, HarnessAnswer(sl))
			}
		}
		out = append(out, answers...)
	}
	return out
}

func (s *session) issue(q ir.Query, group []Slot, cursor int) ([]Answer, error) {
	if s.broken != nil {
		return nil, s.broken
	}
	mq, err := toMap(q)
	if err != nil {
		return nil, err
	}
	var cons contract.Consistency
	var tok contract.Token
	inEffect := s.latest
	if q.Consistency != nil {
		if cons, err = toMap(q.Consistency); err != nil {
			return nil, err
		}
		if q.Consistency.TokenRef != "" {
			t, err := s.resolve(q.Consistency.TokenRef, cursor)
			if err != nil {
				return nil, err
			}
			tok, inEffect = contract.Token(t), t
		}
	}
	var page contract.Page
	if q.Limit != nil {
		page.Limit = *q.Limit
	}
	if q.PageSize != nil {
		page.PageSize = *q.PageSize
	}
	page.Streaming = q.Streaming != nil && *q.Streaming
	var clock *int64
	if s.clock != nil {
		n := s.clock.Now().UnixNano()
		clock = &n
	}
	one := func(d contract.Decision, err error) ([]contract.Decision, error) { return []contract.Decision{d}, err }
	var ds []contract.Decision
	start := time.Now()
	switch q.Kind {
	case "check":
		ds, err = one(s.in.Check(s.ctx, mq, cons, tok))
	case "batch_check":
		ds, err = s.in.BatchCheck(s.ctx, mq, cons, tok)
	case "list_objects":
		ds, err = one(s.in.ListObjects(s.ctx, mq, page, cons, tok))
	case "list_subjects":
		ds, err = one(s.in.ListSubjects(s.ctx, mq, page, cons, tok))
	case "expand":
		ds, err = one(s.in.Expand(s.ctx, mq, cons, tok))
	default:
		err = fmt.Errorf("unknown query kind %q", q.Kind)
	}
	took := time.Since(start).Microseconds()
	if err != nil {
		return nil, err
	}
	if len(ds) != len(group) {
		return nil, fmt.Errorf("%s: %d decisions for %d slots", q.Kind, len(ds), len(group))
	}
	out := make([]Answer, len(ds))
	for i, d := range ds {
		out[i] = Answer{Slot: group[i], ClockNS: clock, LatencyUS: took}
		if inEffect != "" {
			t := inEffect
			out[i].Token = &t
		}
		b, err := json.Marshal(d)
		if err != nil {
			return nil, err
		}
		if err := ir.UnmarshalStrict(b, &out[i].Decision); err != nil {
			return nil, err
		}
		if out[i].Decision.API != group[i].API {
			return nil, fmt.Errorf("decision for %s has api %s", group[i].API, out[i].Decision.API)
		}
	}
	return out, nil
}
