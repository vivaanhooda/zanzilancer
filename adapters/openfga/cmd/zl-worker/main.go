// Command zl-worker is the worker binary of the OpenFGA adapter. zl runs it
// for every unit (-worker openfga=<path>); it is never run by hand. It lives in
// the adapter's Go module, so that the root module never depends on OpenFGA.
//
// Build it from the same commit as zl: a stamped worker refuses jobs of a
// campaign whose tool commit differs.
//
//	go build -C adapters/openfga -o "$PWD/bin/zl-worker-openfga" ./cmd/zl-worker
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/VivaanHooda/zanzilancer/adapters/openfga"
	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

func main() {
	worker.MaybeChildCleanup(registry, openfga.RemoveLeftovers)
	fmt.Fprintln(os.Stderr, "zl-worker: run by zl only (zl campaign run -worker openfga=<this binary> ...)")
	os.Exit(2)
}

// registry resolves a manifest engine entry. In-process mode runs the pinned
// release only. Container mode runs the image the entry names by digest:
// the manifest form is image@sha256:<digest> (manifest.schema.json), and
// OpenFGA's images are all in one repository. A build: source needs its local
// image id, which the manifest does not carry, so it is not resolved here.
const repository = "openfga/openfga"

func registry(e ir.EngineRef) (contract.Adapter, bool) {
	if e.Name != openfga.Name {
		return nil, false
	}
	pinned := openfga.New()
	switch e.Mode {
	case "inproc":
		v := pinned.Version()
		return pinned, e.Version == v && e.Source == "go:github.com/openfga/openfga@"+v
	case "container":
		digest, ok := strings.CutPrefix(e.Source, "image@")
		if !ok {
			return nil, false
		}
		_, pinnedDigest, _ := strings.Cut(openfga.DefaultImage.Source, "@")
		if e.Version == openfga.DefaultImage.Version && digest == pinnedDigest {
			return pinned, true
		}
		img := openfga.Image{Version: e.Version, Source: repository + "@" + digest}
		return versioned{openfga.NewContainer(img), e.Version}, true
	}
	return nil, false
}

// versioned reports the bare version: a container-only OpenFGA adapter names
// its image in Version too, which the manifest keeps in source.
type versioned struct {
	contract.Adapter
	version string
}

func (v versioned) Version() string { return v.version }
