package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"

	"github.com/VivaanHooda/zanzilancer/core/generate"
	"github.com/VivaanHooda/zanzilancer/runner/manifest"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

// generateCmd writes a corpus of generated units for one engine: the
// generator's constraints come from the engine's own profile, as its worker
// binary reports it. Units are written as the generator emits them.
func generateCmd(ctx context.Context, args []string) error {
	c := newCommon("generate")
	e := addEngineFlags(c.fs)
	arm := c.fs.String("arm", "full", "generator arm")
	n := c.fs.Int("n", 20, "units")
	seed := c.fs.Uint64("seed", 1, "generator seed")
	out := c.fs.String("out", "", "corpus file to write (.jsonl)")
	if err := c.fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || *n < 1 {
		return errors.New("-out and a positive -n are required")
	}
	p, closeLog, err := c.pool()
	if err != nil {
		return err
	}
	defer closeLog()
	t := tool()
	ref := e.ref(t)
	d, err := p.Describe(ctx, ref, t.Commit, worker.Limits{Wall: manifest.NewWallMS * 1e6, RSSMiB: manifest.NewRSSMiB})
	if err != nil {
		return err
	}
	pol, err := generate.ArmPolicy(*arm, generate.FromProfile(d.Profile))
	if err != nil {
		return err
	}
	g, rng := generate.New(), rand.New(rand.NewPCG(*seed, 1))
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	seen := map[string]bool{}
	for kept := 0; kept < *n; {
		u, err := g.Next(rng, pol)
		if err != nil {
			return err
		}
		if seen[u.UnitID] {
			continue
		}
		seen[u.UnitID] = true
		if err := enc.Encode(u); err != nil {
			return err
		}
		kept++
	}
	if err := os.WriteFile(*out, b.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("%d units (%s, seed %d, %s constraints, %s)\n", *n, *arm, *seed, d.Profile.Engine, runtime.Version())
	return nil
}
