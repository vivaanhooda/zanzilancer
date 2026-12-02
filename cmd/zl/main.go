// Command zl runs ZanziLancer campaigns. See `zl help`.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/adapters/ref"
	"github.com/VivaanHooda/zanzilancer/adapters/toy"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

// registry holds the adapters linked into this binary. Engines with their own
// Go module (openfga, spicedb) have their own worker binary
// (adapters/<engine>/cmd/zl-worker); pass it with -worker <engine>=<path>.
func registry(e ir.EngineRef) (contract.Adapter, bool) {
	if e.Name == "toy" && len(e.Version) > len(ref.VersionPrefix) && e.Version[:len(ref.VersionPrefix)] == ref.VersionPrefix {
		return ref.NewAt(e.Version[len(ref.VersionPrefix):]), true
	}
	return toy.Resolve(e) // seeded-fault engine
}

const usage = `usage:
  zl generate -engine E -out FILE ...  write a corpus of generated units for an engine
  zl manifest -out FILE ...            write a campaign manifest for a corpus
  zl campaign run -manifest FILE -store FILE
  zl replay -store FILE [...] SUBJECT  replay an AuthzBugBench subject
  zl oracles -store FILE               evaluate the oracles on stored observations again
  zl store summarize -store FILE       exact counts per campaign
  zl serve -store FILE | -bundle DIR   serve the read API (read-only)
  zl demo [-dir demo-data]             serve the recorded bundles offline; refuses fixtures
  zl bundle seal -dir DIR              pin a bundle's stores and files by sha256
  zl triage publish -store FILE ...    mark demo discrepancies public (disclosure review only)
Run a command with -h for its flags.
`

func main() {
	worker.MaybeChild(registry)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "zl:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	cmd := ""
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	sub := ""
	if cmd == "campaign" || cmd == "store" || cmd == "bundle" || cmd == "triage" {
		if len(args) > 0 {
			sub, args = args[0], args[1:]
		}
	}
	switch cmd + " " + sub {
	case "manifest ":
		return manifestCmd(ctx, args)
	case "generate ":
		return generateCmd(ctx, args)
	case "campaign run":
		return campaignRun(ctx, args)
	case "replay ":
		return replay(ctx, args)
	case "oracles ":
		return oraclesCmd(ctx, args)
	case "store summarize":
		return summarize(ctx, args)
	case "serve ":
		return serveCmd(ctx, args)
	case "demo ":
		return demoCmd(ctx, args)
	case "bundle seal":
		return bundleSeal(ctx, args)
	case "triage publish":
		return triagePublish(ctx, args)
	case "help ":
		fmt.Print(usage)
		return nil
	}
	fmt.Fprint(os.Stderr, usage)
	return errors.New("unknown command")
}
