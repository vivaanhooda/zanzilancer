package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/spicedb"
	"github.com/VivaanHooda/zanzilancer/core/ir"
	"github.com/VivaanHooda/zanzilancer/runner/worker"
)

// The test binary is its own worker, with the real registry and cleanup.
func TestMain(m *testing.M) {
	worker.MaybeChildCleanup(registry, spicedb.RemoveLeftovers)
	os.Exit(m.Run())
}

const (
	adapterLabel = "zl.engine=spicedb" // container.go
	ownerLabel   = "zl.owner.pid"
)

const unitJSON = `{"unit_version":"zl-unit/3","unit_id":"u_0000000000000001","seed":1,
"module":{"ir_version":"zl-ir/3","types":[{"name":"user","relations":[]},{"name":"doc","relations":[{"name":"viewer","allowed":[{"type":"user"}],"expr":{"op":"this"}}]}]},
"tuples":[{"object":{"type":"doc","id":"d1"},"relation":"viewer","subject":{"type":"user","id":"alice"}}],
"opseq":[],"queries":[{"kind":"check","subject":{"type":"user","id":"alice"},"relation":"viewer","object":{"type":"doc","id":"d1"}}],
"admitted_stratified":true,"provenance":{"generator":"handwritten","generator_rules":[],"shape_vector":{"operators":{},"max_depth":1,"recursion":"none","wildcard":"none","condition":"none","fanout":"f1","query_class":["point"]},"derived_from_bug":false},"ir_tier":"portable"}`

// ourContainers lists this adapter's containers (any state) by owner pid.
func ourContainers(t *testing.T) map[int]string {
	t.Helper()
	out, err := exec.Command("docker", "ps", "--all", "--filter", "label="+adapterLabel, "--format", `{{.ID}} {{.Label "`+ownerLabel+`"}}`).Output()
	if err != nil {
		t.Fatal(err)
	}
	m := map[int]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		id, owner, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if parts := strings.Split(owner, "/"); len(parts) == 3 { // host/pid/start
			owner = parts[1]
		}
		if pid, err := strconv.Atoi(owner); err == nil {
			m[pid] = id
		}
	}
	return m
}

// A container-mode worker killed while its engine runs leaves no container:
// the pool runs this binary's cleanup after the kill (opt-in: ZL_CONTAINER=1).
func TestKilledWorkerLeavesNoContainer(t *testing.T) {
	if os.Getenv("ZL_CONTAINER") != "1" {
		t.Skip("container test; set ZL_CONTAINER=1")
	}
	var u ir.Unit
	if err := json.Unmarshal([]byte(unitJSON), &u); err != nil {
		t.Fatal(err)
	}
	_, digest, _ := strings.Cut(spicedb.DefaultImage.Source, "@")
	e := ir.EngineRef{Name: "spicedb", Version: spicedb.DefaultImage.Version, Mode: "container", Source: "image@" + digest}
	if _, ok := registry(e); !ok {
		t.Fatal("registry does not resolve the pinned image")
	}
	p, err := worker.NewPool(1)
	if err != nil {
		t.Fatal(err)
	}
	before := ourContainers(t)
	// Many repeats keep the worker busy long enough to be killed.
	j := worker.Job{Engine: e, K: 200000, ClockMode: "wall", Base: u}
	type result struct {
		rs   []worker.UnitResult
		fail worker.Failure
		err  error
	}
	done := make(chan result, 1)
	go func() {
		rs, fail, err := p.Run(context.Background(), j, worker.Limits{Wall: 10 * time.Minute, RSSMiB: 1024})
		done <- result{rs, fail, err}
	}()
	victim := 0
	for deadline := time.Now().Add(3 * time.Minute); victim == 0; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no container appeared")
		}
		for pid := range ourContainers(t) {
			if _, old := before[pid]; !old {
				victim = pid
			}
		}
	}
	time.Sleep(2 * time.Second) // let the engine take requests
	if err := syscall.Kill(victim, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.fail != worker.FailCrash {
		t.Fatalf("fail %q, err %v", r.fail, r.err)
	}
	if id, left := ourContainers(t)[victim]; left {
		_ = exec.Command("docker", "rm", "--force", id).Run()
		t.Fatalf("container %s of the killed worker %d is still there", id, victim)
	}
}
