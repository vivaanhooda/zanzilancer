package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner"
	"github.com/VivaanHooda/zanzilancer/runner/manifest"
	"github.com/VivaanHooda/zanzilancer/runner/store"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

// tool reads the VCS stamp of this binary.
func tool() manifest.Tool {
	var t manifest.Tool
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				t.Commit, t.Known = s.Value, true
			case "vcs.modified":
				t.Dirty = s.Value == "true"
			}
		}
	}
	return t
}

// repeated is a flag that may be given several times.
type repeated []string

func (r *repeated) String() string     { return strings.Join(*r, ",") }
func (r *repeated) Set(s string) error { *r = append(*r, s); return nil }

// common are the flags of the commands that start workers.
type common struct {
	fs      *flag.FlagSet
	store   string
	root    string
	workers int
	log     string
	exes    repeated
}

func newCommon(name string) *common {
	c := &common{fs: flag.NewFlagSet(name, flag.ContinueOnError)}
	c.fs.StringVar(&c.store, "store", "", "result store (SQLite file)")
	c.fs.StringVar(&c.root, "root", ".", "repository root: corpus paths and bench/ are relative to it")
	c.fs.IntVar(&c.workers, "workers", 0, "concurrent worker processes (default: one per CPU)")
	c.fs.StringVar(&c.log, "worker-log", "", "append worker and engine messages to this local file (default: discard)")
	c.fs.Var(&c.exes, "worker", "engine=path of a worker binary (repeatable)")
	return c
}

// pool makes the worker pool; close releases the log.
func (c *common) pool() (p *worker.Pool, closeLog func(), err error) {
	closeLog = func() {}
	if p, err = worker.NewPool(c.workers); err != nil {
		return nil, nil, err
	}
	p.Executables = map[string]string{}
	for _, x := range c.exes {
		name, path, ok := strings.Cut(x, "=")
		if !ok {
			return nil, nil, fmt.Errorf("-worker %q: want engine=path", x)
		}
		p.Executables[name] = path
	}
	if c.log != "" {
		f, err := os.OpenFile(c.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, nil, err
		}
		p.Stderr, closeLog = f, func() { _ = f.Close() }
	}
	return p, closeLog, nil
}

// options opens the store and makes the campaign options.
func (c *common) options(ctx context.Context) (runner.Options, func(), error) {
	if c.store == "" {
		return runner.Options{}, nil, errors.New("-store is required")
	}
	p, closeLog, err := c.pool()
	if err != nil {
		return runner.Options{}, nil, err
	}
	s, err := store.OpenStore(ctx, c.store)
	if err != nil {
		closeLog()
		return runner.Options{}, nil, err
	}
	return runner.Options{Store: s, Pool: p, Root: c.root, Tool: tool()}, func() { _ = s.Close(); closeLog() }, nil
}

func campaignRun(ctx context.Context, args []string) error {
	c := newCommon("campaign run")
	path := c.fs.String("manifest", "", "campaign manifest")
	if err := c.fs.Parse(args); err != nil {
		return err
	}
	raw, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	return c.execute(ctx, raw)
}

func (c *common) execute(ctx context.Context, raw []byte) error {
	opts, done, err := c.options(ctx)
	if err != nil {
		return err
	}
	defer done()
	camp, err := runner.Open(ctx, opts, raw)
	if err != nil {
		return err
	}
	status, sum, err := camp.Execute(ctx)
	if err != nil {
		return fmt.Errorf("campaign %s: %w", status, err)
	}
	fmt.Printf("campaign %s: %d units, %d observations, %d discrepancies\n", status, sum.Plan.BaseUnits+sum.Plan.DerivedUnits,
		sum.Plan.Observations, sum.Discrepancies)
	return nil
}

func oraclesCmd(ctx context.Context, args []string) error {
	c := newCommon("oracles")
	if err := c.fs.Parse(args); err != nil {
		return err
	}
	if _, err := os.Stat(c.store); err != nil {
		return err
	}
	opts, done, err := c.options(ctx)
	if err != nil {
		return err
	}
	defer done()
	cs, err := opts.Store.Campaigns(ctx)
	if err != nil {
		return err
	}
	for _, sc := range cs {
		if sc.Rejected != "" {
			continue
		}
		sum, err := runner.Reevaluate(ctx, opts, sc)
		if err != nil {
			return fmt.Errorf("%s: %w", sc.ID, err)
		}
		fmt.Printf("%s: %d new discrepancies\n", sc.ID, sum.Discrepancies)
		printMeasurements(sum.Measurements)
	}
	return nil
}

func printMeasurements(ms []runner.Measurement) {
	for _, m := range ms {
		fmt.Printf("  measured   %-3s %-32s %d\n", m.Family, m.Kind, m.Count)
	}
}

func summarize(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("store summarize", flag.ContinueOnError)
	path := f.String("store", "", "result store (SQLite file)")
	countsOnly := f.Bool("counts-only", false, "print units, queries, observations and refusals only: no findings, "+
		"measurements or answers (for campaigns on current releases)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if _, err := os.Stat(*path); err != nil {
		return err
	}
	s, err := store.OpenStore(ctx, *path)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	cs, err := s.Campaigns(ctx)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if c.Rejected != "" {
			fmt.Printf("%s (%s): REJECTED: %s\n", c.ID, c.RunMode, c.Rejected)
			continue
		}
		n, err := s.CountsOf(ctx, c.ID)
		if err != nil {
			return err
		}
		status := c.Status
		if status == "" {
			status = "not ended"
		}
		fmt.Printf("%s (%s): %s\n", c.ID, c.RunMode, status)
		if *countsOnly {
			fmt.Printf("  stored     units %d, configs %d, engine builds %d, issued queries %d, observations %d\n",
				n.Units, n.Configs, n.Builds, n.Issued, n.Observations)
		} else {
			fmt.Printf("  stored     units %d, configs %d, engine builds %d, issued queries %d, observations %d, discrepancies %d\n",
				n.Units, n.Configs, n.Builds, n.Issued, n.Observations, n.Discrepancies)
		}
		if len(c.Summary) > 0 {
			var sum runner.Summary
			if err := json.Unmarshal(c.Summary, &sum); err != nil {
				return err
			}
			p := sum.Plan
			fmt.Printf("  planned    units %d (%d base + %d derived), issued queries %d, observations %d (base: %d, %d)\n",
				p.BaseUnits+p.DerivedUnits, p.BaseUnits, p.DerivedUnits, p.Issued, p.Observations, p.BaseIssued, p.BaseObservations)
			r := sum.Refused
			fmt.Printf("  refused    unit×config runs %d (issued queries %d, observations %d not run)\n", r.UnitConfigs, r.Issued, r.Observations)
			match := "MATCH"
			if p.BaseUnits+p.DerivedUnits != n.Units || p.Issued-r.Issued != n.Issued || p.Observations-r.Observations != n.Observations {
				match = "MISMATCH"
			}
			fmt.Printf("  plan - refused vs store: %s\n", match)
			for _, b := range sum.OutsideRange {
				fmt.Printf("  OUTSIDE PROFILE RANGE (dev only): %s\n", b)
			}
			if *countsOnly {
				continue
			}
			for _, o := range sum.Omissions {
				fmt.Printf("  not varied %s %s (%s): %d units\n", o.Engine, o.Axis, o.Reason, o.Units)
			}
			if sum.Unsupported > 0 {
				fmt.Printf("  skipped    %d unit-engine pairs (unsupported extended features)\n", sum.Unsupported)
			}
			printMeasurements(sum.Measurements)
		}
		if *countsOnly {
			continue
		}
		for _, k := range n.ByAPI {
			fmt.Printf("  api        %-20s %d\n", k.Key, k.N)
		}
		for _, k := range n.ByAnswer {
			fmt.Printf("  answer     %-20s %d\n", k.Key, k.N)
		}
		for _, k := range n.ByFamily {
			fmt.Printf("  found      %-20s %d\n", k.Key, k.N)
		}
	}
	return nil
}

// engineFlags describe one engine of a new manifest.
type engineFlags struct {
	name, version, mode, source, backend, recipe *string
	axes                                         *string
	singletons                                   *bool
	baseline                                     *repeated
}

// defaultBaselines are written into new manifests unless overridden
// (generator_policy.planner.<engine>.baseline).
var defaultBaselines = map[string]map[string]any{
	// D20: under the default minimize_latency, SpiceDB reads may be
	// legitimately stale and the oracles skip them.
	"spicedb": {"request.consistency": "fully_consistent"},
}

func addEngineFlags(f *flag.FlagSet) engineFlags {
	b := &repeated{}
	f.Var(b, "baseline", "axis=value: the value the engine's default config and flips start from (repeatable; JSON values)")
	return engineFlags{
		f.String("engine", "toy", "engine name"),
		f.String("engine-version", "ref", `engine version ("ref" is the reference engine at the tool commit)`),
		f.String("mode", "inproc", "inproc | container"),
		f.String("source", "", "go:<module>@<version> | image@sha256:<digest> | build:<repo>@<commit>"),
		f.String("backend", "memory", "engine datastore"),
		f.String("build-recipe-sha", "", "required for build: sources"),
		f.String("axes", "", "comma-separated axes to vary (default: all the profile allows)"),
		f.Bool("singletons", false, "only the default config and its single-axis flips, no pairs"),
		b,
	}
}

// planner is generator_policy.planner for the engine, or nil if there is
// nothing to record.
func (e engineFlags) planner() (map[string]any, error) {
	base := map[string]any{}
	for k, v := range defaultBaselines[*e.name] {
		base[k] = v
	}
	for _, kv := range *e.baseline {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("-baseline %q: want axis=value", kv)
		}
		var x any
		if json.Unmarshal([]byte(v), &x) != nil {
			x = v // a bare string
		}
		base[k] = x
	}
	p := map[string]any{}
	if len(base) > 0 {
		p["baseline"] = base
	}
	if *e.axes != "" {
		p["axes"] = strings.Split(*e.axes, ",")
	}
	if *e.singletons {
		p["singletons_only"] = true
	}
	if len(p) == 0 {
		return nil, nil
	}
	return map[string]any{*e.name: p}, nil
}

func (e engineFlags) ref(t manifest.Tool) ir.EngineRef {
	r := ir.EngineRef{Name: *e.name, Version: *e.version, Mode: *e.mode, Source: *e.source, Backend: *e.backend, BuildRecipeSHA: *e.recipe, Arch: runtime.GOARCH}
	if r.Name == "toy" && (r.Version == "ref" || r.Version == "seeded") {
		r.Version += "-" + t.Commit
		if r.Source == "" {
			r.Source = "go:github.com/VivaanHooda/zanzilancer@" + t.Commit
		}
	}
	return r
}

// policyFlags are the campaign parameters of a new manifest.
type policyFlags struct {
	k         *int
	seeds     *string
	oracles   *string
	clock     *string
	wall, rss *int
	label     *string
}

func addPolicyFlags(f *flag.FlagSet) policyFlags {
	return policyFlags{f.Int("k", 3, "repeats per query"), f.String("seeds", "1", "comma-separated seeds; the first one drives the planner"),
		f.String("oracles", "O1,O2,O3,O4,O5,O6", "oracle families"), f.String("clock", "", "injected | wall (default: injected for the toy engines, wall otherwise: the real adapters have no injected clock)"),
		f.Int("wall-ms", manifest.NewWallMS, "wall-clock limit per worker"), f.Int("rss-mib", manifest.NewRSSMiB, "memory limit per worker"),
		f.String("host-label", "", "host label")}
}

// build makes a sealed manifest over a corpus.
func build(ctx context.Context, p *worker.Pool, root string, m ir.Manifest, e engineFlags, pf policyFlags) (manifest.Loaded, error) {
	t := tool()
	if !t.Known {
		// Without a VCS stamp the binary cannot say what it was built from:
		// take the checkout's commit and call it dirty.
		out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "HEAD").Output()
		if err != nil {
			return manifest.Loaded{}, errors.New("cannot determine the tool commit: build zl inside the repository")
		}
		t = manifest.Tool{Commit: strings.TrimSpace(string(out)), Dirty: true}
	}
	m.ToolCommit, m.ToolDirty = t.Commit, t.Dirty
	m.Engines = []ir.EngineRef{e.ref(t)}
	for _, s := range strings.Split(*pf.seeds, ",") {
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return manifest.Loaded{}, fmt.Errorf("-seeds: %w", err)
		}
		m.Seeds = append(m.Seeds, n)
	}
	m.KRepeats, m.OracleSet, m.ClockMode = pf.k, strings.Split(*pf.oracles, ","), *pf.clock
	if m.ClockMode == "" {
		m.ClockMode = "wall"
		if m.Engines[0].Name == "toy" {
			m.ClockMode = "injected"
		}
	}
	if m.GeneratorPolicy == nil {
		m.GeneratorPolicy = map[string]any{}
	}
	// float64, as after decoding: LimitsOf reads the decoded form.
	m.GeneratorPolicy["executor"] = map[string]any{"wall_ms": float64(*pf.wall), "rss_mib": float64(*pf.rss)}
	pl, err := e.planner()
	if err != nil {
		return manifest.Loaded{}, err
	}
	if pl != nil {
		// Through JSON, so that the manifest holds what a reader decodes.
		b, err := json.Marshal(pl)
		if err != nil {
			return manifest.Loaded{}, err
		}
		var g any
		if err := json.Unmarshal(b, &g); err != nil {
			return manifest.Loaded{}, err
		}
		m.GeneratorPolicy["planner"] = g
	}
	mem, err := memGB()
	if err != nil {
		return manifest.Loaded{}, err
	}
	m.Host = ir.Host{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), MemGB: mem, Label: *pf.label}
	m.StartedAt = time.Now().UTC().Format(time.RFC3339)
	var units []manifest.CorpusUnit
	for i, c := range m.CorpusInputs {
		f, err := manifest.ReadCorpus(root, c.Path)
		if err != nil {
			return manifest.Loaded{}, err
		}
		m.CorpusInputs[i].SHA256 = f.SHA
		for _, u := range f.Units {
			// What the units say is authoritative, so a corpus cannot be
			// declared cleaner than it is.
			m.CorpusInputs[i].DerivedFromBug = m.CorpusInputs[i].DerivedFromBug || u.Unit.Provenance.DerivedFromBug
		}
		units = append(units, f.Units...)
	}
	if m.Budget.Units == nil {
		n := int64(max(len(units), 1))
		m.Budget.Units = &n
	}
	if m.ConfigMatrix, err = runner.Matrix(ctx, p, m, units); err != nil {
		return manifest.Loaded{}, err
	}
	l, err := manifest.Seal(m)
	if err != nil {
		return manifest.Loaded{}, err
	}
	if bad := l.Validate(); len(bad) > 0 {
		return l, fmt.Errorf("invalid manifest: %s", strings.Join(bad, "; "))
	}
	return l, nil
}

// memGB is the physical memory of the host.
func memGB() (float64, error) {
	var kb float64
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		if _, err := fmt.Sscanf(string(b), "MemTotal: %f kB", &kb); err != nil {
			return 0, err
		}
	} else {
		out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
		if err != nil {
			return 0, err
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
		if err != nil {
			return 0, err
		}
		kb = n / 1024
	}
	return math.Round(kb/(1<<20)*10) / 10, nil
}

func manifestCmd(ctx context.Context, args []string) error {
	c := newCommon("manifest")
	e, pf := addEngineFlags(c.fs), addPolicyFlags(c.fs)
	out := c.fs.String("out", "", "manifest file to write")
	mode := c.fs.String("run-mode", manifest.ModeDev, "dev | validation | blind (use `zl replay` for replay)")
	faults := c.fs.String("faults", "", "validation: comma-separated seeded faults")
	var corpus, bugCorpus repeated
	c.fs.Var(&corpus, "corpus", "corpus file (.json unit or .jsonl), repeatable")
	c.fs.Var(&bugCorpus, "bug-corpus", "corpus file derived from a known bug, repeatable")
	if err := c.fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("-out is required")
	}
	m := ir.Manifest{RunMode: *mode}
	if *faults != "" {
		m.SeededFaultSet = strings.Split(*faults, ",")
	}
	for _, p := range corpus {
		m.CorpusInputs = append(m.CorpusInputs, ir.CorpusInput{Path: p})
	}
	for _, p := range bugCorpus {
		m.CorpusInputs = append(m.CorpusInputs, ir.CorpusInput{Path: p, DerivedFromBug: true})
	}
	p, closeLog, err := c.pool()
	if err != nil {
		return err
	}
	defer closeLog()
	l, err := build(ctx, p, c.root, m, e, pf)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, l.Raw, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d configs\n", l.M.CampaignID, len(l.M.ConfigMatrix))
	return nil
}

// benchDirs are the places a subject directory is looked up in.
var benchDirs = []string{"bench/authzbugbench", "bench/authzbugbench/stage0"}

// replay runs the units of a bench subject (unit*.json in its directory) with
// run_mode replay. All of them count as derived from a bug.
func replay(ctx context.Context, args []string) error {
	c := newCommon("replay")
	e, pf := addEngineFlags(c.fs), addPolicyFlags(c.fs)
	if err := c.fs.Parse(args); err != nil {
		return err
	}
	if c.fs.NArg() != 1 || !filepath.IsLocal(c.fs.Arg(0)) {
		return errors.New("replay: exactly one bench subject is required, after the flags")
	}
	subject := c.fs.Arg(0)
	m := ir.Manifest{RunMode: manifest.ModeReplay, BenchSubject: subject}
	for _, d := range benchDirs {
		dir := filepath.Join(d, strings.ToLower(subject))
		es, err := os.ReadDir(filepath.Join(c.root, dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, x := range es {
			if ok, _ := filepath.Match("unit*.json", x.Name()); ok {
				m.CorpusInputs = append(m.CorpusInputs, ir.CorpusInput{Path: filepath.ToSlash(filepath.Join(dir, x.Name())), DerivedFromBug: true})
			}
		}
		break
	}
	if len(m.CorpusInputs) == 0 {
		return fmt.Errorf("replay: no units for subject %q below %s", subject, strings.Join(benchDirs, ", "))
	}
	slices.SortFunc(m.CorpusInputs, func(a, b ir.CorpusInput) int { return strings.Compare(a.Path, b.Path) })
	p, closeLog, err := c.pool()
	if err != nil {
		return err
	}
	l, err := build(ctx, p, c.root, m, e, pf)
	closeLog()
	if err != nil {
		return err
	}
	return c.execute(ctx, l.Raw)
}
