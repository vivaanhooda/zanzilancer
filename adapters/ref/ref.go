// Package ref is the reference-backed adapter: a contract.Adapter whose
// "engine" is core/semantics (the perfect engine). It exists so that the
// planner, executor, store and oracles can be tested end to end without a real
// engine: every oracle must stay silent on it.
//
// The contract's engine enum has no "ref". The adapter is therefore named
// "toy" and distinguished from the seeded-fault engine by its version,
// "ref-<tool commit>". It is allowed in dev and validation campaigns only;
// runner/manifest rejects it in blind and replay campaigns.
//
// Choices where the contract leaves the state model open (they match the state
// model of core/oracles):
//   - Write of an existing key is a no-op (first write wins), Touch replaces it,
//     Delete of a missing key is a no-op.
//   - Every Write, Delete, Touch and LoadModel makes a new revision. Tokens are
//     "r<n>". at_exact_snapshot reads that revision; every other mode reads the
//     latest one, which satisfies at_least_as_fresh.
package ref

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed" // ref.profile.json
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
)

//go:embed ref.profile.json
var profileJSON []byte

// VersionPrefix marks the versions of this adapter.
const VersionPrefix = "ref-"

// axisMode selects how the evaluator is reused. All values answer alike.
const axisMode = "evaluator.mode"

type adapter struct {
	prof    ir.Profile
	version string
}

// New returns the adapter for the commit this binary was built from.
func New() contract.Adapter {
	commit := "unstamped" // e.g. a test binary
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				commit = s.Value
			}
		}
	}
	return NewAt(commit)
}

// NewAt returns the adapter for a given tool commit.
func NewAt(toolCommit string) contract.Adapter {
	p, err := ProfileTyped()
	if err != nil {
		panic(err) // the embedded profile is tested
	}
	return &adapter{prof: p, version: VersionPrefix + toolCommit}
}

// ProfileTyped returns the embedded capability profile.
func ProfileTyped() (ir.Profile, error) {
	var p ir.Profile
	err := ir.UnmarshalStrict(profileJSON, &p)
	return p, err
}

// TranslateTyped is the identity: the engine's language is the IR.
func TranslateTyped(m ir.Module) (native string, roundTrip ir.Module, equal bool, err error) {
	b, err := ir.CanonicalModuleJSON(m)
	if err != nil {
		return "", ir.Module{}, false, err
	}
	if err := ir.UnmarshalStrict(b, &roundTrip); err != nil {
		return string(b), ir.Module{}, false, err
	}
	b2, err := ir.CanonicalModuleJSON(roundTrip)
	return string(b), roundTrip, err == nil && bytes.Equal(b, b2), err
}

func (a *adapter) Name() string    { return "toy" }
func (a *adapter) Version() string { return a.version }
func (a *adapter) Modes() []string { return []string{"inproc"} }

func (a *adapter) Profile() contract.Profile {
	var p contract.Profile
	if err := json.Unmarshal(profileJSON, &p); err != nil {
		panic(err)
	}
	return p
}

func (a *adapter) ConfigAxes() []contract.Axis {
	var out []contract.Axis
	for _, x := range a.prof.Axes {
		out = append(out, contract.Axis{ID: x.ID, Values: x.Values, Default: x.Default, EquivalenceClass: x.EquivalenceClass,
			Preserving: contract.Preservation(x.Preserving), Condition: x.Condition,
			InprocSettable: x.InprocSettable != nil && *x.InprocSettable})
	}
	return out
}

func (a *adapter) Start(_ context.Context, mode string, cfg contract.Config) (contract.Instance, error) {
	if mode != "inproc" {
		return nil, fmt.Errorf("ref: unsupported mode %q", mode)
	}
	in := &instance{mode: "fresh", clock: &clock{now: epoch}}
	for k, v := range cfg {
		s, ok := v.(string)
		if k != axisMode || !ok || (s != "fresh" && s != "shared" && s != "shared_nowitness") {
			return nil, fmt.Errorf("ref: unknown axis or value %s=%v", k, v)
		}
		in.mode = s
	}
	in.reset()
	return in, nil
}

// revision is one immutable state. ev is the shared evaluator, built on first use.
type revision struct {
	mod    ir.Module
	tuples []ir.Tuple
	ev     *semantics.Evaluator
}

type instance struct {
	mu    sync.Mutex
	mode  string
	revs  []*revision // revs[n] is token "r<n>"
	clock *clock
}

// epoch is the fixed start of the injected clock.
var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (in *instance) reset() {
	in.revs = []*revision{{mod: ir.Module{IRVersion: ir.IRVersion}}}
}

// decode converts a contract map into its typed record.
func decode(v, out any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return ir.UnmarshalStrict(b, out)
}

func encode(d ir.Decision) (contract.Decision, error) {
	b, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	var out contract.Decision
	err = json.Unmarshal(b, &out)
	return out, err
}

func (in *instance) latest() *revision { return in.revs[len(in.revs)-1] }

func (in *instance) push(m ir.Module, ts []ir.Tuple) contract.Token {
	in.revs = append(in.revs, &revision{mod: m, tuples: ts})
	return contract.Token("r" + strconv.Itoa(len(in.revs)-1))
}

func (in *instance) Translate(m contract.Module) (contract.Translation, error) {
	var typed ir.Module
	if err := decode(m, &typed); err != nil {
		return contract.Translation{}, err
	}
	native, rt, equal, err := TranslateTyped(typed)
	if err != nil {
		return contract.Translation{}, err
	}
	out := contract.Translation{Native: native, Equal: equal}
	b, err := json.Marshal(rt)
	if err != nil {
		return contract.Translation{}, err
	}
	err = json.Unmarshal(b, &out.RoundTrip)
	return out, err
}

func (in *instance) LoadModel(_ context.Context, m contract.Module) (string, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	var typed ir.Module
	if err := decode(m, &typed); err != nil {
		return "", err
	}
	if vs, _ := ir.Typecheck(typed, ir.Extended); len(vs) > 0 {
		return "", fmt.Errorf("ref: ill-formed model: %s", vs[0])
	}
	return string(in.push(typed, in.latest().tuples)), nil
}

// update applies f to a copy of the latest tuples, for each tuple in order.
func (in *instance) update(ts []contract.Tuple, f func(have []ir.Tuple, at int, t ir.Tuple) []ir.Tuple) (contract.Token, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	cur := in.latest()
	have := append([]ir.Tuple(nil), cur.tuples...)
	for _, m := range ts {
		var t ir.Tuple
		if err := decode(m, &t); err != nil {
			return "", err
		}
		if vs := ir.CheckTuples(cur.mod, []ir.Tuple{t}); len(vs) > 0 {
			return "", fmt.Errorf("ref: ill-formed tuple: %s", vs[0])
		}
		at, key := -1, ir.TupleString(t)
		for i := range have {
			if ir.TupleString(have[i]) == key {
				at = i
				break
			}
		}
		have = f(have, at, t)
	}
	return in.push(cur.mod, have), nil
}

func (in *instance) Write(_ context.Context, ts []contract.Tuple) (contract.Token, error) {
	return in.update(ts, func(have []ir.Tuple, at int, t ir.Tuple) []ir.Tuple {
		if at >= 0 {
			return have
		}
		return append(have, t)
	})
}

func (in *instance) Touch(_ context.Context, ts []contract.Tuple) (contract.Token, error) {
	return in.update(ts, func(have []ir.Tuple, at int, t ir.Tuple) []ir.Tuple {
		if at >= 0 {
			have[at] = t
			return have
		}
		return append(have, t)
	})
}

func (in *instance) Delete(_ context.Context, ts []contract.Tuple) (contract.Token, error) {
	return in.update(ts, func(have []ir.Tuple, at int, _ ir.Tuple) []ir.Tuple {
		if at < 0 {
			return have
		}
		return append(have[:at], have[at+1:]...)
	})
}

// at picks the revision a request reads.
func (in *instance) at(c contract.Consistency, tok contract.Token) (*revision, error) {
	if c["mode"] != "at_exact_snapshot" || tok == "" {
		return in.latest(), nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(string(tok), "r"))
	if err != nil || n < 0 || n >= len(in.revs) {
		return nil, fmt.Errorf("unknown revision token")
	}
	return in.revs[n], nil
}

func (in *instance) evaluator(r *revision) (*semantics.Evaluator, error) {
	if in.mode == "fresh" {
		return semantics.NewEvaluator(r.mod, r.tuples, semantics.Options{})
	}
	if r.ev == nil {
		ev, err := semantics.NewEvaluator(r.mod, r.tuples, semantics.Options{NoWitness: in.mode == "shared_nowitness"})
		if err != nil {
			return nil, err
		}
		r.ev = ev
	}
	return r.ev, nil
}

func engineError(api, class, code string) ir.Decision {
	sum := sha256.Sum256([]byte(code))
	h := hex.EncodeToString(sum[:])
	return ir.Decision{API: api, RawSHA256: h, Error: &ir.DecisionError{Class: class, EngineCode: code, MessageSHA256: h}}
}

// answer evaluates q. The result has one decision, or one per batch item.
func (in *instance) answer(q contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) ([]ir.Decision, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	var typed ir.Query
	if err := decode(q, &typed); err != nil {
		return nil, err
	}
	if p.Limit > 0 {
		typed.Limit = &p.Limit
	}
	if p.PageSize > 0 {
		typed.PageSize = &p.PageSize
	}
	fail := func(class, code string) []ir.Decision {
		if typed.Kind != "batch_check" {
			return []ir.Decision{engineError(typed.Kind, class, code)}
		}
		var out []ir.Decision
		for range typed.Items {
			out = append(out, engineError("batch_check_item", class, code))
		}
		return out
	}
	// Contextual tuples of a batch apply to every item.
	if typed.Kind == "batch_check" {
		items := append([]ir.Query(nil), typed.Items...)
		for i := range items {
			items[i].ContextualTuples = append(append([]ir.Tuple(nil), typed.ContextualTuples...), items[i].ContextualTuples...)
		}
		typed.Items, typed.ContextualTuples = items, nil
	}
	r, err := in.at(c, tok)
	if err != nil {
		return fail("invalid_input", "bad_token"), nil
	}
	ev, err := in.evaluator(r)
	if err != nil {
		return nil, err
	}
	d, _, err := ev.Evaluate(typed)
	switch {
	case errors.Is(err, ir.ErrNotStratified):
		return fail("unsupported_feature", "not_stratified"), nil
	case errors.Is(err, semantics.ErrIllFormed):
		return fail("invalid_input", "ill_formed_contextual_tuple"), nil
	case err != nil:
		return nil, err
	}
	var out []ir.Decision
	for _, x := range d.Documents() {
		out = append(out, x.Decision)
	}
	return out, nil
}

func (in *instance) one(q contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	ds, err := in.answer(q, p, c, tok)
	if err != nil {
		return nil, err
	}
	if len(ds) != 1 {
		return nil, fmt.Errorf("ref: %d decisions for one query", len(ds))
	}
	return encode(ds[0])
}

func (in *instance) Check(_ context.Context, q contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	return in.one(q, contract.Page{}, c, tok)
}

func (in *instance) BatchCheck(_ context.Context, q contract.Query, c contract.Consistency, tok contract.Token) ([]contract.Decision, error) {
	ds, err := in.answer(q, contract.Page{}, c, tok)
	if err != nil {
		return nil, err
	}
	out := make([]contract.Decision, len(ds))
	for i := range ds {
		if out[i], err = encode(ds[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (in *instance) ListObjects(_ context.Context, q contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	return in.one(q, p, c, tok)
}

func (in *instance) ListSubjects(_ context.Context, q contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	return in.one(q, p, c, tok)
}

func (in *instance) Expand(_ context.Context, q contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	return in.one(q, contract.Page{}, c, tok)
}

func (in *instance) Reset(context.Context) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.reset()
	return nil
}

func (in *instance) Close() error                         { return nil }
func (in *instance) Clock() (contract.ClockControl, bool) { return in.clock, true }
func (in *instance) Coverage() (contract.CoverageSample, bool) {
	return contract.CoverageSample{}, false
}
