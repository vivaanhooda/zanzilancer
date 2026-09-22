package ir

// Typed mirrors of the v3 record contracts shared by the adapters, executor,
// oracles and generator: observation.schema.json, discrepancy.schema.json,
// manifest.schema.json and profile.schema.json (D17). Keeping them here gives
// those packages one definition. The JSON schemas are normative. These types round-trip every
// contracts/v3 example (conformance_test.go).
//
// Nullable schema fields ("type": [X, "null"]) are pointers without omitempty:
// they always encode, as null when nil. A decoded document that omitted such a
// key re-encodes it as null, which the schemas accept.

// Version strings of the v3 record contracts.
const (
	ManifestVersion = "zl-manifest/3"
	ProfileVersion  = "zl-profile/3"
)

// Observation mirrors observation.schema.json (zl-obs/3).
type Observation struct {
	Example        *bool    `json:"_example,omitempty"`
	ObsID          string   `json:"obs_id"`
	CampaignID     string   `json:"campaign_id"`
	UnitID         string   `json:"unit_id"`
	EngineBuildID  string   `json:"engine_build_id"`
	ConfigID       string   `json:"config_id"`
	QueryIndex     int      `json:"query_index"`
	QuerySource    string   `json:"query_source,omitempty"` // "final" (default) | "opseq"
	BatchItemIndex *int     `json:"batch_item_index,omitempty"`
	RepeatIndex    int      `json:"repeat_index"`
	OpCursor       int      `json:"op_cursor"`
	RevisionToken  *string  `json:"revision_token"`
	ClockNS        *int64   `json:"clock_ns"`
	Decision       Decision `json:"decision"`
	LatencyUS      int64    `json:"latency_us"`
}

// Signature mirrors discrepancy.signature (the dedup key).
type Signature struct {
	Family         string `json:"family"`
	Invariant      string `json:"invariant"`
	CanonShapeSHA  string `json:"canon_shape_sha"`
	RulePath       string `json:"rule_path"`
	ConfigAxisPair string `json:"config_axis_pair"`
	API            string `json:"api"`
	Direction      string `json:"direction"`
}

// Discrepancy mirrors discrepancy.schema.json (zl-disc/3).
type Discrepancy struct {
	Example          *bool     `json:"_example,omitempty"`
	DiscID           string    `json:"disc_id"`
	CampaignID       string    `json:"campaign_id"`
	UnitID           string    `json:"unit_id"`
	Family           string    `json:"family"`
	InvariantID      string    `json:"invariant_id"`
	ObservationIDs   []string  `json:"observation_ids"`
	RelatedUnitIDs   []string  `json:"related_unit_ids,omitempty"`
	ReferenceVerdict *string   `json:"reference_verdict,omitempty"`
	Direction        string    `json:"direction"`
	ResolvedBy       string    `json:"resolved_by"`
	FaultClass       string    `json:"fault_class"`
	Signature        Signature `json:"signature"`
	SignatureSHA     string    `json:"signature_sha"`
	MinimizedUnitID  *string   `json:"minimized_unit_id"`
	RunMode          string    `json:"run_mode"`
	CreatedAt        string    `json:"created_at,omitempty"`
}

// EngineRef mirrors manifest.engines[].
type EngineRef struct {
	Name           string `json:"name"`
	Version        string `json:"version"`
	Mode           string `json:"mode"`   // "inproc" | "container"
	Source         string `json:"source"` // go:<mod>@<ver> | image@sha256:<d> | build:<repo>@<commit>
	BuildRecipeSHA string `json:"build_recipe_sha,omitempty"`
	Arch           string `json:"arch,omitempty"`
	Emulated       *bool  `json:"emulated,omitempty"`
	Backend        string `json:"backend,omitempty"`
	BackendVersion string `json:"backend_version,omitempty"`
}

// Budget mirrors manifest.budget (at least one field set).
type Budget struct {
	WallSeconds *int64 `json:"wall_seconds,omitempty"`
	Units       *int64 `json:"units,omitempty"`
	Decisions   *int64 `json:"decisions,omitempty"`
}

// CorpusInput mirrors manifest.corpus_inputs[].
type CorpusInput struct {
	Path           string `json:"path"`
	SHA256         string `json:"sha256"`
	DerivedFromBug bool   `json:"derived_from_bug"`
}

// Host mirrors manifest.host.
type Host struct {
	OS    string  `json:"os"`
	Arch  string  `json:"arch"`
	CPUs  int     `json:"cpus"`
	MemGB float64 `json:"mem_gb"`
	Label string  `json:"label,omitempty"`
}

// Manifest mirrors manifest.schema.json (zl-manifest/3).
type Manifest struct {
	ManifestVersion    string           `json:"manifest_version"`
	Example            *bool            `json:"_example,omitempty"`
	CampaignID         string           `json:"campaign_id"`
	RunMode            string           `json:"run_mode"` // replay | blind | validation | dev
	ToolCommit         string           `json:"tool_commit"`
	ToolDirty          bool             `json:"tool_dirty"`
	Engines            []EngineRef      `json:"engines"`
	Seeds              []int64          `json:"seeds"`
	Budget             Budget           `json:"budget"`
	GeneratorPolicy    map[string]any   `json:"generator_policy"`
	PolicySHA          string           `json:"policy_sha"`
	OracleSet          []string         `json:"oracle_set"`
	KRepeats           *int             `json:"k_repeats,omitempty"`
	ConfigMatrix       []map[string]any `json:"config_matrix"`
	ConfigMatrixSHA    string           `json:"config_matrix_sha"`
	CorpusInputs       []CorpusInput    `json:"corpus_inputs"`
	ClockMode          string           `json:"clock_mode"` // injected | wall
	BenchSubject       string           `json:"bench_subject,omitempty"`
	SeededFaultSet     []string         `json:"seeded_fault_set,omitempty"`
	AnalysisPlanCommit *string          `json:"analysis_plan_commit"`
	CleanRoomSHA       string           `json:"clean_room_sha"`
	Host               Host             `json:"host"`
	StartedAt          string           `json:"started_at"`
}

// Support mirrors profile.schema.json #/$defs/Support.
type Support struct {
	Level    string   `json:"level"` // supported | unsupported | relaxed
	Note     string   `json:"note,omitempty"`
	Evidence []string `json:"evidence,omitempty"`
}

// Relaxation mirrors profile.relaxations[].
type Relaxation struct {
	ID          string   `json:"id"`
	API         string   `json:"api"`
	Description string   `json:"description"`
	Weakening   string   `json:"weakening"`
	Evidence    []string `json:"evidence"`
}

// ProfileAxis mirrors profile.axes[]. Preserving is one of preserving,
// not_preserving, conditional, preserving_modulo_errors (D8).
type ProfileAxis struct {
	ID               string   `json:"id"`
	Values           []any    `json:"values"`
	Default          any      `json:"default"`
	EquivalenceClass string   `json:"equivalence_class"`
	Preserving       string   `json:"preserving"`
	Condition        string   `json:"condition,omitempty"`
	InprocSettable   *bool    `json:"inproc_settable,omitempty"`
	Evidence         []string `json:"evidence"`
	VerifiedBy       string   `json:"verified_by"`
}

// ConsistencyMode mirrors profile.consistency_modes[].
type ConsistencyMode struct {
	Mode       string   `json:"mode"`
	NativeName string   `json:"native_name,omitempty"`
	Promise    string   `json:"promise"`
	Evidence   []string `json:"evidence"`
}

// ErrorMapEntry mirrors profile.error_map[].
type ErrorMapEntry struct {
	EngineCode string `json:"engine_code"`
	Class      string `json:"class"`
}

// Profile mirrors profile.schema.json (zl-profile/3).
type Profile struct {
	ProfileVersion   string             `json:"profile_version"`
	Example          *bool              `json:"_example,omitempty"`
	Engine           string             `json:"engine"`
	VersionRange     string             `json:"version_range"`
	PinnedCommit     string             `json:"pinned_commit"`
	Features         map[string]Support `json:"features"`
	Relaxations      []Relaxation       `json:"relaxations"`
	Axes             []ProfileAxis      `json:"axes"`
	ConsistencyModes []ConsistencyMode  `json:"consistency_modes"`
	Limits           map[string]any     `json:"limits,omitempty"`
	ErrorMap         []ErrorMapEntry    `json:"error_map"`
}
