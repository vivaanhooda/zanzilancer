// Package manifest loads, builds and admits campaign manifests
// (zl-manifest/3), including the clean-room startup check.
package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner/ids"
)

// Run modes.
const (
	ModeReplay     = "replay"
	ModeBlind      = "blind"
	ModeValidation = "validation"
	ModeDev        = "dev"
)

// Loaded is a manifest with the exact bytes it was read from. The bytes are
// what the store keeps.
type Loaded struct {
	M   ir.Manifest
	Raw []byte
	SHA string // sha256 of Raw
}

// Load decodes a manifest document strictly.
func Load(raw []byte) (Loaded, error) {
	l := Loaded{Raw: raw, SHA: ids.Sum(raw)}
	if err := ir.UnmarshalStrict(raw, &l.M); err != nil {
		return l, fmt.Errorf("manifest: %w", err)
	}
	return l, nil
}

// Limits bound one worker process (D19).
type Limits struct {
	Wall   time.Duration
	RSSMiB int64
}

// Values zl writes into a new manifest. They are never applied implicitly.
const (
	NewWallMS = 30000
	NewRSSMiB = 1024
)

// LimitsOf reads generator_policy.executor. Both limits are required, in every
// run mode.
func LimitsOf(m ir.Manifest) (Limits, error) {
	x, ok := m.GeneratorPolicy["executor"].(map[string]any)
	if !ok {
		return Limits{}, errors.New("generator_policy.executor is missing")
	}
	get := func(k string) (int64, error) {
		f, ok := x[k].(float64)
		if !ok || f < 1 || f != math.Trunc(f) || f > 1e9 {
			return 0, fmt.Errorf("generator_policy.executor.%s must be a positive integer", k)
		}
		return int64(f), nil
	}
	if len(x) != 2 {
		return Limits{}, errors.New("generator_policy.executor must have exactly wall_ms and rss_mib")
	}
	wall, err := get("wall_ms")
	if err != nil {
		return Limits{}, err
	}
	rss, err := get("rss_mib")
	if err != nil {
		return Limits{}, err
	}
	return Limits{time.Duration(wall) * time.Millisecond, rss}, nil
}

// KRepeats is the manifest's k_repeats (schema default 3).
func KRepeats(m ir.Manifest) int {
	if m.KRepeats == nil {
		return 3
	}
	return *m.KRepeats
}

// CleanRoomSHA is sha256 over the sorted corpus sha256s followed by the
// policy sha, concatenated (all have fixed length).
func CleanRoomSHA(corpus []ir.CorpusInput, policySHA string) string {
	var xs []string
	for _, c := range corpus {
		xs = append(xs, c.SHA256)
	}
	slices.Sort(xs)
	s := ""
	for _, x := range xs {
		s += x
	}
	return ids.Sum([]byte(s + policySHA))
}

var (
	hex40     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	hex64     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sourceRE  = regexp.MustCompile(`^(go:[^@]+@.+|image@sha256:[0-9a-f]{64}|build:[^@]+@[0-9a-f]{40})$`)
	engines   = []string{"openfga", "spicedb", "permify", "keto", "topaz", "toy"}
	oracleIDs = []string{"O1", "O2", "O3", "O4", "O5", "O6"}
)

// Validate checks the manifest against the rules of manifest.schema.json that
// decoding does not enforce, and checks every derived hash. It returns all
// problems found.
func (l Loaded) Validate() []string {
	var out []string
	bad := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	m := l.M
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(l.Raw, &keys); err != nil {
		return []string{err.Error()}
	}
	if m.ManifestVersion != ir.ManifestVersion {
		bad("manifest_version %q", m.ManifestVersion)
	}
	if want, err := ids.Campaign(l.Raw); err != nil || m.CampaignID != want {
		bad("campaign_id %q is not the hash of the manifest", m.CampaignID)
	}
	if !slices.Contains([]string{ModeReplay, ModeBlind, ModeValidation, ModeDev}, m.RunMode) {
		bad("run_mode %q", m.RunMode)
	}
	if !hex40.MatchString(m.ToolCommit) {
		bad("tool_commit is not a commit hash")
	}
	for _, k := range []string{"tool_dirty", "host", "corpus_inputs", "generator_policy", "budget"} {
		if _, ok := keys[k]; !ok {
			bad("%s is missing", k)
		}
	}
	if len(m.Engines) == 0 {
		bad("no engines")
	}
	for _, e := range m.Engines {
		if !slices.Contains(engines, e.Name) || e.Version == "" {
			bad("engine %q version %q", e.Name, e.Version)
		}
		if e.Mode != "inproc" && e.Mode != "container" {
			bad("engine %s: mode %q", e.Name, e.Mode)
		}
		if !sourceRE.MatchString(e.Source) {
			bad("engine %s: source %q", e.Name, e.Source)
		}
		if len(e.Source) > 6 && e.Source[:6] == "build:" && e.BuildRecipeSHA == "" {
			bad("engine %s: build source without build_recipe_sha", e.Name)
		}
	}
	if len(m.Seeds) == 0 {
		bad("no seeds")
	}
	for _, s := range m.Seeds {
		if s < 0 {
			bad("negative seed")
		}
	}
	nb := 0
	for _, b := range []*int64{m.Budget.Units, m.Budget.WallSeconds, m.Budget.Decisions} {
		if b != nil {
			nb++
			if *b < 1 {
				bad("budget below 1")
			}
		}
	}
	if nb == 0 {
		bad("empty budget")
	}
	if KRepeats(m) < 1 {
		bad("k_repeats below 1")
	}
	seen := map[string]bool{}
	for _, o := range m.OracleSet {
		if !slices.Contains(oracleIDs, o) || seen[o] {
			bad("oracle_set entry %q", o)
		}
		seen[o] = true
	}
	if len(m.OracleSet) == 0 {
		bad("empty oracle_set")
	}
	if len(m.ConfigMatrix) == 0 {
		bad("empty config_matrix")
	}
	if s, err := ids.SHA(m.GeneratorPolicy); err != nil || s != m.PolicySHA {
		bad("policy_sha does not match generator_policy")
	}
	if s, err := ids.SHA(m.ConfigMatrix); err != nil || s != m.ConfigMatrixSHA {
		bad("config_matrix_sha does not match config_matrix")
	}
	if CleanRoomSHA(m.CorpusInputs, m.PolicySHA) != m.CleanRoomSHA {
		bad("clean_room_sha does not match corpus_inputs and policy_sha")
	}
	for _, c := range m.CorpusInputs {
		if !hex64.MatchString(c.SHA256) {
			bad("corpus %s: sha256", c.Path)
		}
	}
	if m.ClockMode != "injected" && m.ClockMode != "wall" {
		bad("clock_mode %q", m.ClockMode)
	}
	if m.RunMode == ModeReplay && m.BenchSubject == "" {
		bad("replay without bench_subject")
	}
	if _, ok := keys["seeded_fault_set"]; m.RunMode == ModeValidation && !ok {
		bad("validation without seeded_fault_set")
	}
	if m.RunMode != ModeValidation && m.RunMode != ModeDev && len(m.SeededFaultSet) > 0 {
		bad("seeded faults in a %s campaign", m.RunMode)
	}
	if _, err := time.Parse(time.RFC3339, m.StartedAt); err != nil {
		bad("started_at is not RFC 3339")
	}
	if _, err := LimitsOf(m); err != nil {
		bad("%v", err)
	}
	if _, err := plannerPolicies(m); err != nil {
		bad("%v", err)
	}
	return out
}

// InMatrix reports whether a config id is one of the manifest's configs.
func InMatrix(m ir.Manifest) (map[string]contract.Config, error) {
	out := map[string]contract.Config{}
	for _, c := range m.ConfigMatrix {
		id, err := ids.Config(c)
		if err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, nil
}

// Seal fills the derived hashes and the campaign_id of m and encodes it.
func Seal(m ir.Manifest) (Loaded, error) {
	var err error
	m.ManifestVersion = ir.ManifestVersion
	if m.CorpusInputs == nil {
		m.CorpusInputs = []ir.CorpusInput{}
	}
	if m.PolicySHA, err = ids.SHA(m.GeneratorPolicy); err != nil {
		return Loaded{}, err
	}
	if m.ConfigMatrixSHA, err = ids.SHA(m.ConfigMatrix); err != nil {
		return Loaded{}, err
	}
	m.CleanRoomSHA = CleanRoomSHA(m.CorpusInputs, m.PolicySHA)
	b, err := json.Marshal(m)
	if err != nil {
		return Loaded{}, err
	}
	var g map[string]any
	if err := json.Unmarshal(b, &g); err != nil {
		return Loaded{}, err
	}
	// The record type drops an empty seeded_fault_set, which the schema
	// requires to be present in validation mode (a fault-free control run).
	if m.RunMode == ModeValidation && len(m.SeededFaultSet) == 0 {
		g["seeded_fault_set"] = []string{}
	}
	raw, err := ids.Canonical(g)
	if err != nil {
		return Loaded{}, err
	}
	id, err := ids.Campaign(raw)
	if err != nil {
		return Loaded{}, err
	}
	g["campaign_id"] = id
	raw, err = ids.Canonical(g)
	if err != nil {
		return Loaded{}, err
	}
	return Load(append(raw, '\n'))
}
