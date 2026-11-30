package spicedb

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// The embedded engine. go.mod pins the module version; Commit is the peeled
// tag the profile's evidence refers to.
const (
	EngineName    = "spicedb"
	EngineVersion = "v1.57.1"
	EngineCommit  = "7074da7242e5aedfeb4586d93a403eca45388ada"

	ModeInproc    = "inproc"
	ModeContainer = "container"
)

// spicedb.profile.json is a byte-identical copy of
// docs/profiles/spicedb.profile.json (go:embed cannot reach outside the
// module); TestProfileCopyIsVerbatim enforces it.
//
//go:embed spicedb.profile.json
var profileJSON []byte

// ProfileTyped returns the capability profile, strictly decoded.
func ProfileTyped() (ir.Profile, error) {
	var p ir.Profile
	if err := ir.UnmarshalStrict(profileJSON, &p); err != nil {
		return p, fmt.Errorf("spicedb: profile: %w", err)
	}
	return p, nil
}

// adapter implements contract.Adapter.
type adapter struct {
	profile ir.Profile
	image   Image // container mode
	modes   []string
}

// New returns the adapter for the pinned release: in-process, or in a
// container running the pinned image of the same version.
func New() contract.Adapter {
	return newAdapter(DefaultImage, ModeInproc, ModeContainer)
}

// NewContainer returns a container-only adapter for another SpiceDB version
// (AuthzBugBench replay). The profile is still the one of the pinned release.
func NewContainer(img Image) contract.Adapter { return newAdapter(img, ModeContainer) }

func newAdapter(img Image, modes ...string) contract.Adapter {
	p, err := ProfileTyped()
	if err != nil {
		panic(err) // the embedded profile is covered by tests
	}
	return &adapter{profile: p, image: img, modes: modes}
}

func (a *adapter) Name() string { return EngineName }

// Version is the engine version: the pinned release, or the image's version
// for a container-only adapter.
func (a *adapter) Version() string { return a.image.Version }

func (a *adapter) Modes() []string { return append([]string(nil), a.modes...) }

func (a *adapter) Profile() contract.Profile {
	var m map[string]any
	if err := json.Unmarshal(profileJSON, &m); err != nil {
		panic(err)
	}
	return m
}

func (a *adapter) ConfigAxes() []contract.Axis {
	out := make([]contract.Axis, len(a.profile.Axes))
	for i, x := range a.profile.Axes {
		out[i] = contract.Axis{ID: x.ID, Values: x.Values, Default: x.Default, EquivalenceClass: x.EquivalenceClass,
			Preserving: contract.Preservation(x.Preserving), Condition: x.Condition,
			InprocSettable: x.InprocSettable != nil && *x.InprocSettable}
	}
	return out
}

// Start launches one engine. ctx bounds the start-up only; the instance lives
// until Close.
func (a *adapter) Start(ctx context.Context, mode string, cfg contract.Config) (contract.Instance, error) {
	s, err := parseConfig(a.profile, cfg)
	if err != nil {
		return nil, err
	}
	ok := false
	for _, m := range a.modes {
		ok = ok || m == mode
	}
	if !ok {
		return nil, fmt.Errorf("spicedb: mode %q not supported by this adapter (have %v)", mode, a.modes)
	}
	var b backend
	if mode == ModeInproc {
		b = &inprocBackend{cfg: s}
	} else {
		b = &containerBackend{cfg: s, image: a.image}
	}
	if err := b.start(ctx); err != nil {
		return nil, err
	}
	return newInstance(a.profile, s, mode, b), nil
}

// toMap converts a typed contract document to the map form of the interface.
// Numbers are json.Number: a float64 would round large condition integers.
func toMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var m map[string]any
	err = dec.Decode(&m)
	return m, err
}

// fromMap strictly decodes the map form into a typed contract document.
func fromMap(m any, v any) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return ir.UnmarshalStrict(b, v)
}
