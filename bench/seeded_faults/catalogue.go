// Package seededfaults is the catalogue of the toy engine's seeded faults
// (seeded-fault validation).
//
// VALIDATION MATERIAL ONLY. Every trigger unit is derived from a known bug
// (derived_from_bug=true). Generators and blind runs must never read this
// directory; the only intended users are the seeded-fault validation runner
// (run_mode=validation) and the tests here.
package seededfaults

import (
	"embed"
	"fmt"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

//go:embed catalogue.json triggers/*.json
var files embed.FS

// Catalogue is catalogue.json.
type Catalogue struct {
	Engine string `json:"engine"`
	// ConfigKeyPrefix + Fault.ID is the Config key that switches a fault on.
	ConfigKeyPrefix string  `json:"config_key_prefix"`
	RunMode         string  `json:"run_mode"`
	Faults          []Fault `json:"faults"`
}

// Fault is one catalogue entry. ID, Mechanism, ModelledOn and
// ExpectedFamilies are the columns of the store's seeded_faults table.
type Fault struct {
	ID        string `json:"id"`
	Number    string `json:"number"`
	Mechanism string `json:"mechanism"`
	// ModelledOn is an advisory id, or "none" for a class that has no
	// advisory in the Stage-0 set (Fidelity "class").
	ModelledOn string `json:"modelled_on"`
	// Fidelity says how closely: direct (the advisory's mechanism), variant
	// (same site, another key or condition), analogue (same class, another
	// site), class (no advisory).
	Fidelity string `json:"fidelity"`
	// Site is file:function of the one changed place.
	Site string `json:"site"`
	// ExpectedFamilies are predictions, made before any oracle ran. The
	// seeded-fault validation's detection matrix measures them.
	ExpectedFamilies []string `json:"expected_families"`
	Trigger          Trigger  `json:"trigger"`
}

// Trigger is a hand-written unit and the probe that shows the fault.
type Trigger struct {
	Unit string `json:"unit"`
	// Config holds the axes that differ from the profile defaults.
	Config map[string]any `json:"config"`
	// ProbeQuery indexes unit.queries; ProbeItem the batch item.
	ProbeQuery int    `json:"probe_query"`
	ProbeItem  int    `json:"probe_item"`
	FaultOff   string `json:"fault_off"`
	FaultOn    string `json:"fault_on"`
}

// Load returns the embedded catalogue.
func Load() (Catalogue, error) {
	b, err := files.ReadFile("catalogue.json")
	if err != nil {
		return Catalogue{}, err
	}
	var c Catalogue
	err = ir.UnmarshalStrict(b, &c)
	return c, err
}

// TriggerUnit returns a fault's trigger unit.
func (f Fault) TriggerUnit() (ir.Unit, error) {
	b, err := files.ReadFile(f.Trigger.Unit)
	if err != nil {
		return ir.Unit{}, err
	}
	var u ir.Unit
	if err := ir.UnmarshalStrict(b, &u); err != nil {
		return ir.Unit{}, fmt.Errorf("%s: %w", f.Trigger.Unit, err)
	}
	return u, nil
}

// Config is the fault's trigger configuration with the fault on or off.
func (c Catalogue) Config(f Fault, on bool) map[string]any {
	cfg := map[string]any{}
	for k, v := range f.Trigger.Config {
		cfg[k] = v
	}
	if on {
		cfg[c.ConfigKeyPrefix+f.ID] = true
	}
	return cfg
}
