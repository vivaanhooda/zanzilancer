// Command zl-worker is the worker binary of the SpiceDB adapter. zl runs it
// for every unit (-worker spicedb=<path>); it is never run by hand. It lives in
// the adapter's Go module, so that the root module never depends on SpiceDB.
//
// Build it from the same commit as zl: a stamped worker refuses jobs of a
// campaign whose tool commit differs.
//
//	go build -C adapters/spicedb -o "$PWD/bin/zl-worker-spicedb" ./cmd/zl-worker
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/adapters/spicedb"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

func main() {
	worker.MaybeChildCleanup(registry, spicedb.RemoveLeftovers)
	fmt.Fprintln(os.Stderr, "zl-worker: run by zl only (zl campaign run -worker spicedb=<this binary> ...)")
	os.Exit(2)
}

// registry resolves a manifest engine entry. In-process mode runs the pinned
// release only. Container mode runs the image the entry names by digest:
// the manifest form is image@sha256:<digest> (manifest.schema.json), and
// SpiceDB's images are all in one repository. A build: source needs its local
// image, which the manifest does not name, so it is not resolved here.
const repository = "authzed/spicedb"

func registry(e ir.EngineRef) (contract.Adapter, bool) {
	if e.Name != spicedb.EngineName {
		return nil, false
	}
	switch e.Mode {
	case spicedb.ModeInproc:
		return spicedb.New(), e.Version == spicedb.EngineVersion && e.Source == "go:github.com/authzed/spicedb@"+spicedb.EngineVersion
	case spicedb.ModeContainer:
		digest, ok := strings.CutPrefix(e.Source, "image@")
		if !ok {
			return nil, false
		}
		_, pinnedDigest, _ := strings.Cut(spicedb.DefaultImage.Source, "@")
		if e.Version == spicedb.DefaultImage.Version && digest == pinnedDigest {
			return spicedb.New(), true
		}
		return spicedb.NewContainer(spicedb.Image{Version: e.Version, Source: repository + "@" + digest}), true
	}
	return nil, false
}
