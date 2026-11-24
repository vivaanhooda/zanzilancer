// Package worker runs units in child processes.
//
// Some generated models make an engine compute or allocate without bound, and
// a goroutine cannot be killed, so every (unit × engine × config) runs in its
// own process with a wall-clock and an RSS limit (the reachability probe showed this is
// necessary). The parent (Pool) re-executes the current binary, or an
// engine-specific binary, with EnvChild set; that binary must call MaybeChild
// first thing in main. The job goes to the child's stdin and the result comes
// back on file descriptor 3, so an engine may print what it likes.
package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"runtime/debug"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// EnvChild is set to "1" in worker processes.
const EnvChild = "ZL_WORKER_CHILD"

// EnvEngineMemoryMiB tells an adapter in container mode the memory limit for
// its engine container: the manifest's generator_policy.executor.rss_mib. The
// worker's own RSS limit does not see a container.
const EnvEngineMemoryMiB = "ZL_ENGINE_MEMORY_MIB"

// Refusal is an engine's refusal of a model or a write: an answer, not a
// harness failure. The contract has no Decision for LoadModel and Write, so
// adapters return it as a Go error that satisfies this interface (D24); it
// is found with errors.As, also inside joined or wrapped errors. A unit with
// a refusal is "not accepted by this engine": its answers under that config
// are dropped, it is counted, and it never reaches an oracle.
type Refusal interface {
	error
	EngineRefusal() ir.DecisionError
}

// Stamp is the commit a binary was built from (its VCS stamp).
type Stamp struct {
	Commit string `json:"commit,omitempty"`
	Dirty  bool   `json:"dirty,omitempty"`
	Known  bool   `json:"known,omitempty"` // false: no VCS stamp (go run, go test)
}

// SelfStamp reads the stamp of the running binary.
func SelfStamp() Stamp {
	var s Stamp
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, x := range info.Settings {
			switch x.Key {
			case "vcs.revision":
				s.Commit, s.Known = x.Value, true
			case "vcs.modified":
				s.Dirty = x.Value == "true"
			}
		}
	}
	return s
}

// Registry resolves a manifest engine entry to an adapter. ok is false if the
// binary does not contain that engine.
type Registry func(ir.EngineRef) (a contract.Adapter, ok bool)

// Job is one worker process: a base unit and the units that share its engine
// instance, caches included.
type Job struct {
	Describe bool `json:"describe,omitempty"` // only report the adapter's identity
	Cleanup  bool `json:"cleanup,omitempty"`  // only remove the engine's leftovers
	// ToolCommit is the campaign's tool commit. A stamped worker built from
	// another commit refuses the job.
	ToolCommit string          `json:"tool_commit,omitempty"`
	Engine     ir.EngineRef    `json:"engine"`
	Config     contract.Config `json:"config"`
	K          int             `json:"k"`
	ClockMode  string          `json:"clock_mode"`
	Base       ir.Unit         `json:"base"`
	// CoLocated units have the base unit's module, tuples and opseq. Their
	// queries are issued after all base queries, with no reload, opseq replay
	// or Reset in between (D19).
	CoLocated []ir.Unit `json:"co_located,omitempty"`
}

// Units returns the base unit followed by the co-located ones.
func (j Job) Units() []ir.Unit { return append([]ir.Unit{j.Base}, j.CoLocated...) }

// Description is an adapter's identity.
type Description struct {
	Name    string     `json:"name"`
	Version string     `json:"version"`
	Modes   []string   `json:"modes"`
	Profile ir.Profile `json:"profile"`
	Tool    Stamp      `json:"tool"` // of the worker binary
}

// UnitResult is what one unit produced in a worker: the answers to its slots,
// or a refusal and no answers.
type UnitResult struct {
	Answers []Answer          `json:"answers"`
	Refused *ir.DecisionError `json:"refused,omitempty"`
}

// Slot identifies one expected answer within a unit.
type Slot struct {
	Source   string `json:"source"` // final | opseq
	Query    int    `json:"query"`
	Item     int    `json:"item"` // batch item, or -1
	Repeat   int    `json:"repeat"`
	OpCursor int    `json:"op_cursor"`
	API      string `json:"api"`
}

// Answer is one answer. Token and clock are those in effect at the query.
type Answer struct {
	Slot
	Token     *string     `json:"token,omitempty"`
	ClockNS   *int64      `json:"clock_ns,omitempty"`
	Decision  ir.Decision `json:"decision"`
	LatencyUS int64       `json:"latency_us"`
}

// reply is what a child writes to fd 3.
type reply struct {
	Description *Description `json:"description,omitempty"`
	Units       []UnitResult `json:"units,omitempty"` // one per Job.Units()
}

func querySlots(out []Slot, q ir.Query, source string, index, k, cursor int) []Slot {
	for r := 1; r <= k; r++ {
		if q.Kind == "batch_check" {
			for i := range q.Items {
				out = append(out, Slot{source, index, i, r, cursor, "batch_check_item"})
			}
			continue
		}
		out = append(out, Slot{source, index, -1, r, cursor, q.Kind})
	}
	return out
}

// Slots lists the answers a unit must produce, in issue order: the opseq
// queries in place, then the final queries; each query k times in a row, one
// slot per batch item. A co-located unit has no opseq of its own to run.
// op_cursor is the number of opseq entries before the query.
func Slots(u ir.Unit, k int, coLocated bool) []Slot {
	out := []Slot{}
	if !coLocated {
		for i, op := range u.Opseq {
			if op.Op == "query" && op.Query != nil {
				out = querySlots(out, *op.Query, "opseq", i, k, i)
			}
		}
	}
	for i, q := range u.Queries {
		out = querySlots(out, q, "final", i, k, len(u.Opseq))
	}
	return out
}

var emptySHA = func() string { s := sha256.Sum256(nil); return hex.EncodeToString(s[:]) }()

// HarnessAnswer is the record of an answer the harness failed to get. It
// carries the class and nothing else: it says nothing about the engine.
func HarnessAnswer(s Slot) Answer {
	return Answer{Slot: s, Decision: ir.Decision{API: s.API, Error: &ir.DecisionError{Class: "harness"}, RawSHA256: emptySHA}}
}
