package toy

import (
	"context"
	_ "embed" // toy.profile.json
	"encoding/json"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

//go:embed toy.profile.json
var profileJSON []byte

// faultPrefix marks the Config keys that switch on a seeded fault. They are
// not axes: they never appear in the profile and are never paired by O2.
const faultPrefix = "fault."

type adapter struct{ prof ir.Profile }

// New returns the toy adapter.
func New() contract.Adapter {
	p, err := ProfileTyped()
	if err != nil {
		panic(err) // the embedded profile is tested
	}
	return &adapter{p}
}

// ProfileTyped returns the embedded capability profile.
func ProfileTyped() (ir.Profile, error) {
	var p ir.Profile
	err := ir.UnmarshalStrict(profileJSON, &p)
	return p, err
}

// TranslateTyped renders m in the engine's schema language, parses it with the
// engine's parser and translates the result back.
func TranslateTyped(m ir.Module) (native string, roundTrip ir.Module, equal bool, err error) {
	if native, err = nativeSchema(m); err != nil {
		return "", ir.Module{}, false, err
	}
	parsed, err := parseSchema(native)
	if err != nil {
		return native, ir.Module{}, false, err
	}
	roundTrip = parsed.exportModule()
	a, err := ir.CanonicalModuleJSON(m)
	if err != nil {
		return native, roundTrip, false, err
	}
	b, err := ir.CanonicalModuleJSON(roundTrip)
	return native, roundTrip, err == nil && string(a) == string(b), err
}

func (a *adapter) Name() string { return "toy" }

// VersionPrefix starts the version of the seeded-fault engine, as opposed to
// the reference-backed "toy" adapter ("ref-...").
const VersionPrefix = "seeded-"

// Version is "seeded-<tool commit>".
func (a *adapter) Version() string { return VersionPrefix + buildCommit() }

// Resolve returns the adapter if e names this build of the seeded-fault
// engine. Another commit's version, or an unstamped build, does not resolve.
func Resolve(e ir.EngineRef) (contract.Adapter, bool) {
	a := New()
	if e.Name != a.Name() || e.Version != a.Version() {
		return nil, false
	}
	return a, true
}

// buildCommit is the VCS stamp of the binary, the source cmd/zl takes the tool
// commit from. `go build` stamps inside the repository; `go test` does not.
func buildCommit() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
	}
	return "unstamped"
}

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
		out = append(out, contract.Axis{
			ID: x.ID, Values: x.Values, Default: x.Default, EquivalenceClass: x.EquivalenceClass,
			Preserving: contract.Preservation(x.Preserving), Condition: x.Condition,
			InprocSettable: x.InprocSettable != nil && *x.InprocSettable,
		})
	}
	return out
}

func (a *adapter) Modes() []string { return []string{"inproc"} }

func (a *adapter) Start(_ context.Context, mode string, cfg contract.Config) (contract.Instance, error) {
	if mode != "inproc" {
		return nil, fmt.Errorf("toy: unsupported mode %q", mode)
	}
	ec, faults, err := a.parseConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &instance{eng: newEngine(ec, faults)}, nil
}

// parseConfig applies cfg to the profile defaults. Unknown axes, values
// outside the profile and unknown faults are errors.
func (a *adapter) parseConfig(cfg contract.Config) (engineConfig, faultSet, error) {
	values := map[string]any{}
	for _, x := range a.prof.Axes {
		values[x.ID] = x.Default
	}
	faults := faultSet{}
	for k, v := range cfg {
		if id, ok := strings.CutPrefix(k, faultPrefix); ok {
			on, isBool := v.(bool)
			if !isBool || !knownFault(FaultID(id)) {
				return engineConfig{}, nil, fmt.Errorf("toy: bad fault setting %s=%v", k, v)
			}
			if on {
				faults[FaultID(id)] = true
			}
			continue
		}
		allowed, err := a.axisValue(k, v)
		if err != nil {
			return engineConfig{}, nil, err
		}
		values[k] = allowed
	}
	integer := func(id string) int { return int(values[id].(float64)) }
	return engineConfig{
		cache:        values["cache.enabled"].(bool),
		strategy:     values["planner.strategy"].(string),
		dedupe:       values["batch.dedupe"].(bool),
		pageSize:     integer("list.page_size"),
		streaming:    values["list.streaming"].(bool),
		resolveLimit: integer("resolve_limit"),
	}, faults, nil
}

// axisValue returns the profile's own value equal to v. Numbers compare by
// their JSON text, so int, float64 and json.Number are all accepted.
func (a *adapter) axisValue(id string, v any) (any, error) {
	want, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("toy: axis %s: %w", id, err)
	}
	for _, x := range a.prof.Axes {
		if x.ID != id {
			continue
		}
		for _, candidate := range x.Values {
			if got, err := json.Marshal(candidate); err == nil && string(got) == string(want) {
				return candidate, nil
			}
		}
		return nil, fmt.Errorf("toy: axis %s has no value %s", id, want)
	}
	return nil, fmt.Errorf("toy: unknown axis %q", id)
}

func knownFault(id FaultID) bool {
	for _, f := range allFaults {
		if f == id {
			return true
		}
	}
	return false
}

// instance adapts engine to contract.Instance.
type instance struct {
	mu  sync.Mutex
	eng *engine
}

// decode converts a contract map into its typed record.
func decode(in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return ir.UnmarshalStrict(b, out)
}

func decodeTuples(ts []contract.Tuple) ([]ir.Tuple, error) {
	out := make([]ir.Tuple, len(ts))
	for i := range ts {
		if err := decode(ts[i], &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// encode converts a typed decision into its contract map.
func encode(d ir.Decision) (contract.Decision, error) {
	b, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	var out contract.Decision
	err = json.Unmarshal(b, &out)
	return out, err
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
	if err := json.Unmarshal(b, &out.RoundTrip); err != nil {
		return contract.Translation{}, err
	}
	if !equal {
		out.Diff = "round trip differs from the input:\n" + string(b)
	}
	return out, nil
}

func (in *instance) LoadModel(_ context.Context, m contract.Module) (string, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	var typed ir.Module
	if err := decode(m, &typed); err != nil {
		return "", err
	}
	return in.eng.loadModel(typed)
}

func (in *instance) Write(_ context.Context, tuples []contract.Tuple) (contract.Token, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	ts, err := decodeTuples(tuples)
	if err != nil {
		return "", err
	}
	if err := in.eng.checkWritable(ts); err != nil {
		return "", err
	}
	return contract.Token(tokenFor(in.eng.store.write(ts, in.eng.clock.now))), nil
}

// Touch is Write: both replace a stored tuple with the same key.
func (in *instance) Touch(ctx context.Context, tuples []contract.Tuple) (contract.Token, error) {
	return in.Write(ctx, tuples)
}

func (in *instance) Delete(_ context.Context, tuples []contract.Tuple) (contract.Token, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	ts, err := decodeTuples(tuples)
	if err != nil {
		return "", err
	}
	return contract.Token(tokenFor(in.eng.store.remove(ts, in.eng.clock.now))), nil
}

// prepare decodes a query and picks its revision. c wins over the query's own
// consistency. A revision error is an engine answer, returned as engErr.
func (in *instance) prepare(q contract.Query, c contract.Consistency, tok contract.Token) (typed ir.Query, rev int64, engErr, err error) {
	if err = decode(q, &typed); err != nil {
		return
	}
	var cons ir.Consistency
	if len(c) > 0 {
		if err = decode(c, &cons); err != nil {
			return
		}
	} else if typed.Consistency != nil {
		cons = *typed.Consistency
	}
	rev, engErr = in.eng.revisionFor(cons.Mode, string(tok))
	return
}

// query runs one single-decision API.
func (in *instance) query(api string, q contract.Query, c contract.Consistency, tok contract.Token,
	run func(q ir.Query, rev int64) ir.Decision) (contract.Decision, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	typed, rev, engErr, err := in.prepare(q, c, tok)
	if err != nil {
		return nil, err
	}
	if engErr != nil {
		return encode(errorDecision(api, engErr))
	}
	return encode(run(typed, rev))
}

func (in *instance) Check(_ context.Context, q contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	return in.query("check", q, c, tok, func(q ir.Query, rev int64) ir.Decision {
		return in.eng.check(q, rev, "check", false)
	})
}

func (in *instance) BatchCheck(_ context.Context, q contract.Query, c contract.Consistency, tok contract.Token) ([]contract.Decision, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	typed, rev, engErr, err := in.prepare(q, c, tok)
	if err != nil {
		return nil, err
	}
	var ds []ir.Decision
	if engErr != nil {
		for range typed.Items {
			ds = append(ds, errorDecision("batch_check_item", engErr))
		}
	} else {
		ds = in.eng.batchCheck(typed, rev)
	}
	out := make([]contract.Decision, len(ds))
	for i, d := range ds {
		if out[i], err = encode(d); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// options combines the Page with the query's own fields and the axes.
func (e *engine) options(q ir.Query, p contract.Page) listOptions {
	o := listOptions{limit: p.Limit, pageSize: p.PageSize, streaming: p.Streaming || e.cfg.streaming}
	if o.limit == 0 && q.Limit != nil {
		o.limit = *q.Limit
	}
	if o.pageSize == 0 && q.PageSize != nil {
		o.pageSize = *q.PageSize
	}
	if o.pageSize == 0 {
		o.pageSize = e.cfg.pageSize
	}
	if q.Streaming != nil && *q.Streaming {
		o.streaming = true
	}
	return o
}

func (in *instance) ListObjects(_ context.Context, q contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	return in.query("list_objects", q, c, tok, func(q ir.Query, rev int64) ir.Decision {
		return in.eng.listObjects(q, rev, in.eng.options(q, p))
	})
}

func (in *instance) ListSubjects(_ context.Context, q contract.Query, p contract.Page, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	return in.query("list_subjects", q, c, tok, func(q ir.Query, rev int64) ir.Decision {
		return in.eng.listSubjects(q, rev, in.eng.options(q, p))
	})
}

func (in *instance) Expand(_ context.Context, q contract.Query, c contract.Consistency, tok contract.Token) (contract.Decision, error) {
	return in.query("expand", q, c, tok, in.eng.expand)
}

func (in *instance) Reset(context.Context) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.eng.reset()
	return nil
}

func (in *instance) Close() error { return nil }

func (in *instance) Clock() (contract.ClockControl, bool) { return in.eng.clock, true }

func (in *instance) Coverage() (contract.CoverageSample, bool) {
	return contract.CoverageSample{}, false
}
