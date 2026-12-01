package openfga

import (
	"context"
	"fmt"
	"slices"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Name is the engine name in profiles, manifests and the store.
const Name = "openfga"

// The embedded engine.
const (
	inprocVersion = "v1.23.0"
	inprocSource  = "go:github.com/openfga/openfga@" + inprocVersion
)

// Execution modes of the contract.
const (
	modeInproc    = "inproc"
	modeContainer = "container"
)

// adapter implements contract.Adapter. It is immutable and may be shared.
type adapter struct {
	image Image // what container mode runs
	modes []string
}

// New returns the adapter for the pinned release: embedded in-process, or in a
// container running the pinned image of the same version.
func New() contract.Adapter {
	return &adapter{image: DefaultImage, modes: []string{modeInproc, modeContainer}}
}

// NewContainer returns a container-only adapter for another OpenFGA build
// (AuthzBugBench replay). The contract's Config holds engine axes only, so the
// image belongs to the adapter. The profile is the pinned release's; see
// Profile for what an image outside its version_range loses.
func NewContainer(img Image) contract.Adapter {
	return &adapter{image: img, modes: []string{modeContainer}}
}

// Name implements contract.Adapter.
func (a *adapter) Name() string { return Name }

// Version implements contract.Adapter. For a container-only adapter it names
// the pinned image as well. An Instance's EngineRef has the architecture.
func (a *adapter) Version() string {
	if slices.Contains(a.modes, modeInproc) {
		return inprocVersion
	}
	return a.image.Version + " (" + a.image.Source + ")"
}

// EngineRef returns the manifest entry (engines[]) of an Instance started by
// this package, and false for any other Instance.
func EngineRef(i contract.Instance) (ir.EngineRef, bool) {
	in, ok := i.(*instance)
	if !ok {
		return ir.EngineRef{}, false
	}
	return in.backend.engineRef(), true
}

// Profile implements contract.Adapter. The result is the caller's to keep.
//
// A profile speaks only for its version_range. An image outside it is served
// without negative_cycle: that feature is a promise read in the pinned
// release's code, and O1 would hold the older engine to it. The remaining
// entries are not reviewed for such an image either; they are kept so that a
// test can run it, and version_range says that they do not cover it.
func (a *adapter) Profile() contract.Profile {
	p, err := toMap(engineProfile.typed)
	if err != nil {
		panic(err) // encoded once already at package initialisation
	}
	if !inVersionRange(a.image.Version) {
		delete(p["features"].(map[string]any), "negative_cycle")
	}
	return p
}

// ConfigAxes implements contract.Adapter.
func (a *adapter) ConfigAxes() []contract.Axis {
	out := make([]contract.Axis, len(engineProfile.typed.Axes))
	for i, x := range engineProfile.typed.Axes {
		out[i] = contract.Axis{ID: x.ID, Values: slices.Clone(x.Values), Default: x.Default, EquivalenceClass: x.EquivalenceClass,
			Preserving: contract.Preservation(x.Preserving), Condition: x.Condition, InprocSettable: x.InprocSettable != nil && *x.InprocSettable}
	}
	return out
}

// Modes implements contract.Adapter.
func (a *adapter) Modes() []string { return slices.Clone(a.modes) }

// Start implements contract.Adapter.
func (a *adapter) Start(ctx context.Context, mode string, cfg contract.Config) (contract.Instance, error) {
	if !slices.Contains(a.modes, mode) {
		return nil, fmt.Errorf("openfga: mode %q is not one of %v", mode, a.modes)
	}
	s, err := resolve(cfg)
	if err != nil {
		return nil, err
	}
	var b backend = &inproc{settings: s}
	if mode == modeContainer {
		b = &container{settings: s, image: a.image}
	}
	in, err := newInstance(ctx, s, b)
	if err != nil {
		return nil, err // not `return newInstance(…)`: a nil *instance is a non-nil Instance
	}
	return in, nil
}
