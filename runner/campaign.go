package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/core/oracles"
	"github.com/VivaanHooda/zanzilancer/core/semantics"
	"github.com/VivaanHooda/zanzilancer/runner/ids"
	"github.com/VivaanHooda/zanzilancer/runner/manifest"
	"github.com/VivaanHooda/zanzilancer/runner/store"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

// Executor runs plans.
type Executor interface {
	// Run executes the plan in child worker processes, appends the
	// observations to the store and returns them (base and derived units, all
	// configs).
	Run(ctx context.Context, m ir.Manifest, p Plan) ([]ir.Observation, error)
}

// Options configure a campaign.
type Options struct {
	Store    *store.Store
	Pool     *worker.Pool
	Root     string           // directory that corpus paths and bench/ are relative to
	Tool     manifest.Tool    // commit of the running binary
	Families []oracles.Family // default: oracles.Registry()
}

// Campaign is an admitted campaign. It implements Executor.
type Campaign struct {
	opts    Options
	l       manifest.Loaded
	limits  worker.Limits
	units   []manifest.CorpusUnit
	raw     map[string][]byte // corpus documents as written, by unit_id
	fams    []oracles.Family
	engines []*engine
	matrix  map[string]contract.Config

	mu     sync.Mutex
	claims map[claimKey]claim
	sum    Summary
	meas   map[[2]string]int
	stored int // observations appended
}

type engine struct {
	ref     ir.EngineRef
	build   string
	prof    ir.Profile
	tool    worker.Stamp // of the engine's worker binary
	planner *AxisPlanner
}

type claimKey struct{ build, unit string }

// claim marks a unit that is executed or being executed.
type claim struct {
	done chan struct{} // closed when the owner has stored the unit
	form string        // sha256 of the unit as written
}

// Measurement is one aggregated oracle measurement (no per-unit detail).
type Measurement struct {
	Family string `json:"family"`
	Kind   string `json:"kind"`
	Count  int    `json:"count"`
}

// AxisOmission counts the units for which an axis stayed at its default.
type AxisOmission struct {
	Engine string `json:"engine"`
	Axis   string `json:"axis"`
	Reason string `json:"reason"`
	Units  int    `json:"units"`
}

// Refused counts what the engines did not accept (a refused model or write,
// D24): unit × config runs, and the slots they would have answered. None of
// it is stored as an observation or seen by an oracle.
type Refused struct {
	UnitConfigs  int `json:"unit_configs"`
	Issued       int `json:"issued"`
	Observations int `json:"observations"`
}

// Summary is campaign_end.summary_json.
type Summary struct {
	Plan    Counts  `json:"plan"`
	Refused Refused `json:"refused"`
	// OutsideRange lists engine builds whose version is outside their
	// profile's version_range; only dev campaigns run them (D26).
	OutsideRange  []string       `json:"outside_profile_range,omitempty"`
	Unsupported   int            `json:"unsupported_unit_engine_pairs"`
	Shared        int            `json:"units_already_run"` // derived units another plan had run
	SharedCoLoc   int            `json:"co_located_units_already_run"`
	Discrepancies int            `json:"discrepancies"`
	Omissions     []AxisOmission `json:"axis_omissions"`
	Measurements  []Measurement  `json:"measurements"`
}

// prepare loads what Open and Reevaluate share.
func prepare(ctx context.Context, opts Options, l manifest.Loaded) (*Campaign, error) {
	lim, err := manifest.LimitsOf(l.M)
	if err != nil {
		return nil, err
	}
	c := &Campaign{opts: opts, l: l, limits: worker.Limits(lim), claims: map[claimKey]claim{}, raw: map[string][]byte{}, meas: map[[2]string]int{}}
	all := opts.Families
	if all == nil {
		all = oracles.Registry()
	}
	if c.fams, err = FamiliesOf(all, l.M.OracleSet); err != nil {
		return nil, err
	}
	if c.matrix, err = manifest.InMatrix(l.M); err != nil {
		return nil, err
	}
	for _, e := range l.M.Engines {
		d, err := describe(ctx, opts.Pool, l.M, e, c.limits)
		if err != nil {
			return nil, err
		}
		pl, err := newPlanner(e, l.M)
		if err != nil {
			return nil, err
		}
		c.engines = append(c.engines, &engine{ref: e, build: ids.EngineBuild(e), prof: d.Profile, tool: d.Tool, planner: pl})
	}
	return c, nil
}

// describe asks the engine's worker binary for its adapter and checks that it
// is the manifest's engine.
func describe(ctx context.Context, p *worker.Pool, m ir.Manifest, e ir.EngineRef, lim worker.Limits) (worker.Description, error) {
	d, err := p.Describe(ctx, e, m.ToolCommit, lim)
	if err != nil {
		return d, err
	}
	if d.Name != e.Name || d.Version != e.Version || d.Profile.Engine != e.Name || !slices.Contains(d.Modes, e.Mode) {
		return d, fmt.Errorf("runner: manifest engine %s@%s (%s), but the adapter is %s@%s %v", e.Name, e.Version, e.Mode, d.Name, d.Version, d.Modes)
	}
	return d, nil
}

func newPlanner(e ir.EngineRef, m ir.Manifest) (*AxisPlanner, error) {
	o, err := manifest.PlannerOf(m, e.Name)
	if err != nil {
		return nil, err
	}
	p := &AxisPlanner{Engine: e, Seed: m.Seeds[0], KRepeats: manifest.KRepeats(m), Matrix: o}
	if e.Name == "toy" {
		p.Faults = m.SeededFaultSet
	}
	return p, nil
}

// startupReasons are the reasons to refuse a campaign that need the engines'
// worker binaries: their build and their profiles.
func (c *Campaign) startupReasons() []string {
	var out []string
	mode := c.l.M.RunMode
	for _, e := range c.engines {
		if err := oracles.ValidateProfile(e.prof); err != nil {
			out = append(out, err.Error())
		}
		// A separate worker binary is a separate build: it must be the
		// campaign's tool too. (The engines of zl itself are checked by Admit.)
		if c.opts.Pool.Executables[e.ref.Name] != "" {
			switch t := e.tool; {
			case t.Known && t.Commit != c.l.M.ToolCommit:
				out = append(out, fmt.Sprintf("the %s worker binary is from commit %s, not the tool commit", e.ref.Name, t.Commit))
			case manifest.Reported(mode) && (!t.Known || t.Dirty):
				out = append(out, fmt.Sprintf("%s campaigns need a clean, stamped %s worker binary", mode, e.ref.Name))
			}
		}
		// D26: a profile speaks only for its version_range. The two "toy"
		// engines are versioned by tool commit and have no semver.
		if e.ref.Name == "toy" {
			continue
		}
		// A version that cannot be compared is not known to be in range.
		in, err := manifest.InVersionRange(e.ref.Version, e.prof.VersionRange)
		why := ""
		if err != nil {
			why = " (" + err.Error() + ")"
		}
		switch {
		case !in && manifest.Reported(mode):
			out = append(out, fmt.Sprintf("engine %s@%s is outside its profile's version_range %q%s; a %s campaign needs a profile for that version",
				e.ref.Name, e.ref.Version, e.prof.VersionRange, why, mode))
		case !in:
			c.sum.OutsideRange = append(c.sum.OutsideRange, e.build)
		}
	}
	return out
}

// Open admits a campaign and writes its manifest to the store. A refused
// campaign is recorded with the reasons and returned as *RejectedError.
// Problems of the environment (an engine that is not installed) are plain
// errors and leave no row: the same manifest can be tried again.
func Open(ctx context.Context, opts Options, raw []byte) (*Campaign, error) {
	l, err := manifest.Load(raw)
	if err != nil {
		return nil, err
	}
	reject := func(reasons []string) error {
		rej := &manifest.RejectedError{Reasons: reasons}
		if err := opts.Store.AddCampaign(ctx, l.M, l.Raw, l.SHA, rej.Error()); err != nil {
			return fmt.Errorf("%w (and the rejection could not be recorded: %w)", rej, err)
		}
		return rej
	}
	units, reasons := manifest.Admit(l, opts.Tool, opts.Root)
	if len(reasons) > 0 {
		return nil, reject(reasons)
	}
	c, err := prepare(ctx, opts, l)
	if err != nil {
		return nil, err
	}
	c.setUnits(units)
	if reasons := c.startupReasons(); len(reasons) > 0 {
		return nil, reject(reasons)
	}
	if err := opts.Store.AddCampaign(ctx, l.M, l.Raw, l.SHA, ""); err != nil {
		return nil, err
	}
	for _, e := range c.engines {
		if err := opts.Store.AddEngineBuild(ctx, e.build, e.ref); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *Campaign) setUnits(units []manifest.CorpusUnit) {
	c.units = units
	for _, u := range units {
		c.raw[u.Unit.UnitID] = u.Raw
	}
}

func (c *Campaign) engineOf(p Plan) (*engine, error) {
	for _, e := range c.engines {
		if e.ref.Name == p.Engine && e.ref.Mode == p.Mode {
			return e, nil
		}
	}
	return nil, fmt.Errorf("runner: engine %s (%s) is not in the manifest", p.Engine, p.Mode)
}

// claimed is a plan with the part of it this caller must execute.
type claimed struct {
	plan Plan
	e    *engine
	own  []group
	mine []chan struct{}            // closed by run
	wait map[string]<-chan struct{} // unit id -> done, for units run by another plan
}

// claim reserves the plan's units. A unit that another plan already reserved
// is not run twice (its obs_ids would collide). Calls must come in plan order
// for the result to be deterministic.
func (c *Campaign) claim(e *engine, p Plan) (claimed, error) {
	out := claimed{plan: p, e: e, wait: map[string]<-chan struct{}{}}
	// A unit_id hashes the canonical form. Two written forms under one id would
	// silently run as one, so that is an error.
	forms := map[string]string{}
	for _, u := range append([]oracles.Derivation{{Unit: p.Unit}}, p.Derived...) {
		form, err := ids.SHA(u.Unit)
		if err != nil {
			return out, err
		}
		id := u.Unit.UnitID
		if have, ok := forms[id]; ok && have != form {
			return out, fmt.Errorf("runner: unit %s has two different written forms", id)
		}
		forms[id] = form
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, form := range forms {
		if cl, ok := c.claims[claimKey{e.build, id}]; ok && cl.form != form {
			return out, fmt.Errorf("runner: unit %s has two different written forms", id)
		}
	}
	take := func(id string) bool {
		k := claimKey{e.build, id}
		if cl, taken := c.claims[k]; taken {
			out.wait[id] = cl.done
			return false
		}
		ch := make(chan struct{})
		c.claims[k] = claim{ch, forms[id]}
		out.mine = append(out.mine, ch)
		return true
	}
	for i, g := range p.groups() {
		if !take(g.base.UnitID) {
			c.sum.Shared++
			if i == 0 {
				// The base unit ran as another unit's derivation. Its co-located
				// units still need its cache lifetime, which is gone.
				c.sum.SharedCoLoc += len(g.coLocated)
			}
			continue
		}
		own := group{base: g.base}
		for _, u := range g.coLocated {
			if take(u.UnitID) {
				own.coLocated = append(own.coLocated, u)
			} else {
				c.sum.SharedCoLoc++
			}
		}
		out.own = append(out.own, own)
		c.sum.Plan.addGroup(own, len(p.Configs), p.K, i == 0)
	}
	return out, nil
}

// Run implements Executor.
func (c *Campaign) Run(ctx context.Context, m ir.Manifest, p Plan) ([]ir.Observation, error) {
	if m.CampaignID != c.l.M.CampaignID {
		return nil, fmt.Errorf("runner: plan for campaign %s, running %s", m.CampaignID, c.l.M.CampaignID)
	}
	e, err := c.engineOf(p)
	if err != nil {
		return nil, err
	}
	cl, err := c.claim(e, p)
	if err != nil {
		return nil, err
	}
	return c.run(ctx, cl)
}

func (c *Campaign) run(ctx context.Context, cl claimed) ([]ir.Observation, error) {
	defer func() {
		for _, ch := range cl.mine {
			close(ch)
		}
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	campaign := c.l.M.CampaignID
	var units []store.UnitDoc
	for _, g := range cl.own {
		for _, u := range append([]ir.Unit{g.base}, g.coLocated...) {
			units = append(units, store.UnitDoc{Unit: u, Raw: c.raw[u.UnitID]})
		}
	}
	if err := c.opts.Store.AddUnits(ctx, campaign, units); err != nil {
		return nil, err
	}
	type jobKey struct {
		cfg contract.Config
		id  string
		g   group
	}
	var jobs []jobKey
	for _, cfg := range cl.plan.Configs {
		id, err := ids.Config(cfg)
		if err != nil {
			return nil, err
		}
		if _, ok := c.matrix[id]; !ok {
			return nil, fmt.Errorf("runner: config %s of unit %s is not in the manifest's config_matrix", id, cl.plan.Unit.UnitID)
		}
		if err := c.opts.Store.AddConfig(ctx, id, cl.e.ref.Name, cfg); err != nil {
			return nil, err
		}
		for _, g := range cl.own {
			jobs = append(jobs, jobKey{cfg, id, g})
		}
	}
	results := make([][]ir.Observation, len(jobs))
	errs := make([]error, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = c.job(ctx, cl, j.g, j.cfg, j.id)
			if errs[i] != nil {
				cancel()
			}
		}()
	}
	wg.Wait()
	if err := firstError(errs); err != nil {
		return nil, err
	}
	var out []ir.Observation
	for _, r := range results {
		out = append(out, r...)
	}
	if len(cl.wait) > 0 {
		var shared []string
		for id, ch := range cl.wait {
			select {
			case <-ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			shared = append(shared, id)
		}
		obs, err := c.observations(ctx, cl, shared)
		if err != nil {
			return nil, err
		}
		out = append(out, obs...)
	}
	return out, nil
}

// observations reads stored observations under the plan's configs.
func (c *Campaign) observations(ctx context.Context, cl claimed, units []string) ([]ir.Observation, error) {
	cfgs, err := configIDs(cl.plan.Configs)
	if err != nil {
		return nil, err
	}
	obs, err := c.opts.Store.Observations(ctx, c.l.M.CampaignID, cl.e.build, units)
	return slices.DeleteFunc(obs, func(o ir.Observation) bool { return cfgs[o.ConfigID] == nil }), err
}

// firstError prefers a real error over the cancellations it caused.
func firstError(errs []error) error {
	var cancelled error
	for _, err := range errs {
		if err == nil {
			continue
		}
		if !errors.Is(err, context.Canceled) {
			return err
		}
		cancelled = err
	}
	return cancelled
}

// job runs one worker process and stores its observations.
func (c *Campaign) job(ctx context.Context, cl claimed, g group, cfg contract.Config, cfgID string) ([]ir.Observation, error) {
	j := worker.Job{Engine: cl.e.ref, Config: cfg, K: cl.plan.K, ClockMode: c.l.M.ClockMode, Base: g.base, CoLocated: g.coLocated,
		ToolCommit: c.l.M.ToolCommit}
	results, _, err := c.opts.Pool.Run(ctx, j, c.limits)
	if err != nil {
		return nil, err
	}
	var out []ir.Observation
	for i, u := range j.Units() {
		if results[i].Refused != nil {
			c.refused(u, j.K, i > 0)
			continue
		}
		for _, a := range results[i].Answers {
			o := ir.Observation{CampaignID: c.l.M.CampaignID, UnitID: u.UnitID, EngineBuildID: cl.e.build, ConfigID: cfgID,
				QueryIndex: a.Query, QuerySource: a.Source, RepeatIndex: a.Repeat, OpCursor: a.OpCursor,
				RevisionToken: a.Token, ClockNS: a.ClockNS, Decision: a.Decision, LatencyUS: a.LatencyUS}
			if a.Item >= 0 {
				o.BatchItemIndex = &a.Item
			}
			if o.ObsID, err = ids.Observation(o); err != nil {
				return nil, err
			}
			out = append(out, o)
		}
	}
	if err := c.opts.Store.AddObservations(ctx, out); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.stored += len(out)
	c.mu.Unlock()
	return out, nil
}

// refused counts a unit the engine did not accept under one config.
func (c *Campaign) refused(u ir.Unit, k int, coLocated bool) {
	slots := worker.Slots(u, k, coLocated)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sum.Refused.UnitConfigs++
	c.sum.Refused.Observations += len(slots)
	for _, s := range slots {
		if s.Item <= 0 {
			c.sum.Refused.Issued++
		}
	}
}

func configIDs(cfgs []contract.Config) (map[string]contract.Config, error) {
	out := map[string]contract.Config{}
	for _, cfg := range cfgs {
		id, err := ids.Config(cfg)
		if err != nil {
			return nil, err
		}
		out[id] = cfg
	}
	return out, nil
}

// reference is core/semantics as an oracles.Reference.
type reference struct{}

func (reference) Evaluate(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.Decision, semantics.Witness, error) {
	return semantics.Evaluate(m, g, q)
}

func (reference) EvaluateWF(m ir.Module, g []ir.Tuple, q ir.Query) (semantics.WFDecision, error) {
	return semantics.EvaluateWF(m, g, q)
}

// evaluate runs the oracle families on one unit's observations. Harness errors
// say nothing about the engine and are never an oracle input (D19).
func (c *Campaign) evaluate(ctx context.Context, e *engine, p Plan, obs []ir.Observation) error {
	cfgs, err := configIDs(p.Configs)
	if err != nil {
		return err
	}
	in := oracles.Input{Ctx: oracles.Context{Manifest: c.l.M, Profile: e.prof}, Unit: p.Unit, Derived: p.Derived, Configs: cfgs}
	for _, o := range obs {
		if o.Decision.Error == nil || o.Decision.Error.Class != "harness" {
			in.Obs = append(in.Obs, o)
		}
	}
	// A total order, so that the result does not depend on scheduling.
	slices.SortFunc(in.Obs, func(a, b ir.Observation) int { return cmp.Compare(a.ObsID, b.ObsID) })
	if p.Unit.AdmittedStratified {
		in.Ref = reference{}
	} else {
		in.RefWF = reference{}
	}
	for _, f := range c.fams {
		r, err := f.Evaluate(in)
		if err != nil {
			return fmt.Errorf("runner: %s on unit %s: %w", f.ID(), p.Unit.UnitID, err)
		}
		n, err := c.opts.Store.AddDiscrepancies(ctx, r.Discrepancies)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.sum.Discrepancies += n
		for _, m := range r.Measurements {
			c.meas[[2]string{m.Family, m.Kind}] += m.Count
		}
		c.mu.Unlock()
	}
	return nil
}

// Campaign end states.
const (
	StatusCompleted = "completed"
	StatusBudget    = "budget_exhausted"
	StatusAborted   = "aborted"
	StatusCrashed   = "crashed"
)

// Execute runs the whole campaign and writes its campaign_end row.
func (c *Campaign) Execute(ctx context.Context) (string, Summary, error) {
	status, err := c.execute(ctx)
	if err != nil {
		status = StatusCrashed
		if ctx.Err() != nil {
			status = StatusAborted
		}
	}
	sum := c.summary()
	// The end row is written even if ctx is gone.
	endErr := c.opts.Store.EndCampaign(context.WithoutCancel(ctx), c.l.M.CampaignID, status, sum)
	return status, sum, errors.Join(err, endErr)
}

func (c *Campaign) overBudget(dispatched int, start time.Time) bool {
	b := c.l.M.Budget
	c.mu.Lock()
	defer c.mu.Unlock()
	return (b.Units != nil && int64(dispatched) >= *b.Units) ||
		(b.WallSeconds != nil && time.Since(start) >= time.Duration(*b.WallSeconds)*time.Second) ||
		(b.Decisions != nil && int64(c.stored) >= *b.Decisions)
}

// execute dispatches the units in order. Planning and claiming happen here,
// sequentially; workers and oracles run concurrently. The wall and decision
// budgets stop dispatching, they do not cut a unit short.
func (c *Campaign) execute(ctx context.Context) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	start := time.Now()
	status := StatusCompleted
	sem := make(chan struct{}, c.opts.Pool.Size())
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		errs = append(errs, err)
		cancel()
	}
dispatch:
	for n, cu := range c.units {
		u := cu.Unit
		if c.overBudget(n, start) {
			status = StatusBudget
			break
		}
		for _, e := range c.engines {
			p, err := e.planner.Plan(u, e.prof, c.fams, 0)
			if errors.Is(err, ErrUnsupported) {
				c.mu.Lock()
				c.sum.Unsupported++
				c.mu.Unlock()
				continue
			}
			if err != nil {
				fail(err)
				break dispatch
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				break dispatch
			}
			cl, err := c.claim(e, p)
			if err != nil {
				<-sem
				fail(err)
				break dispatch
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				obs, err := c.run(ctx, cl)
				if err == nil {
					err = c.evaluate(ctx, e, p, obs)
				}
				if err != nil {
					fail(err)
				}
			}()
		}
	}
	wg.Wait()
	if err := firstError(errs); err != nil {
		return "", err
	}
	return status, ctx.Err()
}

func (c *Campaign) summary() Summary {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sum
	s.Omissions, s.Measurements = []AxisOmission{}, []Measurement{}
	for _, e := range c.engines {
		for o, n := range e.planner.Omissions {
			s.Omissions = append(s.Omissions, AxisOmission{e.ref.Name, o.Axis, o.Reason, n})
		}
	}
	slices.SortFunc(s.Omissions, func(a, b AxisOmission) int {
		return cmp.Or(cmp.Compare(a.Engine, b.Engine), cmp.Compare(a.Axis, b.Axis), cmp.Compare(a.Reason, b.Reason))
	})
	for k, n := range c.meas {
		s.Measurements = append(s.Measurements, Measurement{k[0], k[1], n})
	}
	slices.SortFunc(s.Measurements, func(a, b Measurement) int {
		return cmp.Or(cmp.Compare(a.Family, b.Family), cmp.Compare(a.Kind, b.Kind))
	})
	return s
}

// Reevaluate runs the oracles again over the stored observations of a
// campaign, adds discrepancies that are not in the store yet, and returns the
// measurements. campaign_end is append-only and keeps those of the original
// run. Units and plans are rebuilt from the manifest, which determines them.
func Reevaluate(ctx context.Context, opts Options, sc store.Campaign) (Summary, error) {
	l, err := manifest.Load(sc.Manifest)
	if err != nil {
		return Summary{}, err
	}
	c, err := prepare(ctx, opts, l)
	if err != nil {
		return Summary{}, err
	}
	seen := map[string]bool{}
	for _, in := range l.M.CorpusInputs {
		f, err := manifest.ReadCorpus(opts.Root, in.Path)
		if err != nil {
			return Summary{}, err
		}
		if f.SHA != in.SHA256 {
			return Summary{}, fmt.Errorf("runner: corpus %s: sha256 differs from the manifest", in.Path)
		}
		for _, u := range f.Units {
			if !seen[u.Unit.UnitID] {
				seen[u.Unit.UnitID] = true
				c.units = append(c.units, u)
			}
		}
	}
	for _, e := range c.engines {
		if err := oracles.ValidateProfile(e.prof); err != nil {
			return Summary{}, err
		}
		for _, cu := range c.units {
			p, err := e.planner.Plan(cu.Unit, e.prof, c.fams, 0)
			if errors.Is(err, ErrUnsupported) {
				continue
			}
			if err != nil {
				return Summary{}, err
			}
			cl, err := c.claim(e, p)
			if err != nil {
				return Summary{}, err
			}
			unitIDs := map[string]bool{}
			for _, g := range p.groups() {
				for _, x := range append([]ir.Unit{g.base}, g.coLocated...) {
					unitIDs[x.UnitID] = true
				}
			}
			var list []string
			for id := range unitIDs {
				list = append(list, id)
			}
			obs, err := c.observations(ctx, cl, list)
			if err != nil {
				return Summary{}, err
			}
			if len(obs) == 0 {
				continue // not executed (budget, abort)
			}
			if err := c.evaluate(ctx, e, p, obs); err != nil {
				return Summary{}, err
			}
		}
	}
	return c.summary(), nil
}

// Matrix returns the union of the configurations that the units of a manifest
// will run under, in first-use order. It is what manifest.config_matrix holds.
func Matrix(ctx context.Context, pool *worker.Pool, m ir.Manifest, units []manifest.CorpusUnit) ([]map[string]any, error) {
	lim, err := manifest.LimitsOf(m)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []map[string]any
	for _, e := range m.Engines {
		d, err := describe(ctx, pool, m, e, worker.Limits(lim))
		if err != nil {
			return nil, err
		}
		pl, err := newPlanner(e, m)
		if err != nil {
			return nil, err
		}
		for _, u := range units {
			p, err := pl.Plan(u.Unit, d.Profile, nil, 0)
			if errors.Is(err, ErrUnsupported) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, cfg := range p.Configs {
				id, err := ids.Config(cfg)
				if err != nil {
					return nil, err
				}
				if !seen[id] {
					seen[id] = true
					out = append(out, cfg)
				}
			}
		}
	}
	return out, nil
}

var _ Executor = (*Campaign)(nil)
var _ Planner = (*AxisPlanner)(nil)
