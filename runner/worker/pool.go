package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Container concurrency (D7): at most two engines and one database at once.
const (
	maxContainers = 2
	maxDatabases  = 1
)

// Limits bound one worker process.
type Limits struct {
	Wall   time.Duration
	RSSMiB int64
}

// Failure says why a worker produced no result. It is for local diagnosis
// and tests; stored records carry only the error class "harness".
type Failure string

// Failures.
const (
	FailWall  Failure = "wall"
	FailRSS   Failure = "rss"
	FailCrash Failure = "crash" // non-zero exit or an unusable reply
)

// Pool starts worker processes, a bounded number at a time.
type Pool struct {
	// Executables maps an engine name to the worker binary that contains its
	// adapter (engines with their own Go module). Others run in Self.
	Executables map[string]string
	Self        string    // default: the current executable
	Stderr      io.Writer // engine and worker messages; nil discards them
	Poll        time.Duration

	slots, containers, databases chan struct{}
}

// NewPool returns a pool of n concurrent workers (default: one per CPU).
func NewPool(n int) (*Pool, error) {
	if n <= 0 {
		n = runtime.NumCPU()
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &Pool{Self: self, Poll: 50 * time.Millisecond, slots: make(chan struct{}, n),
		containers: make(chan struct{}, maxContainers), databases: make(chan struct{}, maxDatabases)}, nil
}

// Size is the number of concurrent workers.
func (p *Pool) Size() int { return cap(p.slots) }

// usesDatabase: the engine stores its data in a separate database server.
func usesDatabase(j Job) bool {
	external := func(s string) bool { return s != "" && s != "memory" && s != "sqlite" }
	s, _ := j.Config["datastore.engine"].(string)
	return external(j.Engine.Backend) || external(s)
}

// acquire takes the tokens a job needs, always in the same order (database,
// container, worker), so that two jobs cannot wait for each other.
func (p *Pool) acquire(ctx context.Context, j Job) (release func(), err error) {
	var need []chan struct{}
	if !j.Describe && !j.Cleanup { // those start no engine
		if usesDatabase(j) {
			need = append(need, p.databases)
		}
		if j.Engine.Mode == "container" {
			need = append(need, p.containers)
		}
	}
	need = append(need, p.slots)
	var held []chan struct{}
	release = func() {
		for _, c := range held {
			<-c
		}
	}
	for _, c := range need {
		select {
		case c <- struct{}{}:
			held = append(held, c)
		case <-ctx.Done():
			release()
			return nil, ctx.Err()
		}
	}
	return release, nil
}

// Run executes a job and returns the result of each unit: exactly the expected
// slots, or a refusal. If the worker hits a limit or dies, everything it had
// answered is dropped (how far it got depends on timing) and every slot is a
// harness error; for a container-mode engine, the worker binary then removes
// what the killed worker left behind. The error result means that the job did
// not run at all and nothing may be recorded (ctx ended, no process could be
// started), or that leftovers could not be removed.
func (p *Pool) Run(ctx context.Context, j Job, lim Limits) ([]UnitResult, Failure, error) {
	units := j.Units()
	rep, fail, err := p.exec(ctx, j, lim)
	if err != nil {
		// A cancelled worker was killed like one over its limits.
		if ctx.Err() != nil && j.Engine.Mode == "container" {
			err = errors.Join(err, p.cleanup(ctx, j))
		}
		return nil, "", err
	}
	if fail == "" && !complete(units, j.K, rep.Units) {
		fail = FailCrash
	}
	if fail == "" {
		return rep.Units, "", nil
	}
	if j.Engine.Mode == "container" {
		if err := p.cleanup(ctx, j); err != nil {
			return nil, "", err
		}
	}
	out := make([]UnitResult, len(units))
	for i, u := range units {
		out[i].Answers = []Answer{}
		for _, s := range Slots(u, j.K, i > 0) {
			out[i].Answers = append(out[i].Answers, HarnessAnswer(s))
		}
	}
	return out, fail, nil
}

// cleanupWall bounds a cleanup worker: a few docker calls.
const cleanupWall = 2 * time.Minute

// cleanup runs the binary of j's engine in cleanup mode. The killed worker is
// gone by now, so its containers count as leftovers.
func (p *Pool) cleanup(ctx context.Context, j Job) error {
	_, fail, err := p.exec(context.WithoutCancel(ctx), Job{Cleanup: true, Engine: j.Engine, ToolCommit: j.ToolCommit},
		Limits{Wall: cleanupWall, RSSMiB: 1 << 20})
	if err == nil && fail != "" {
		err = fmt.Errorf("worker: removing leftovers of %s failed (%s)", j.Engine.Name, fail)
	}
	return err
}

func complete(units []ir.Unit, k int, got []UnitResult) bool {
	if len(got) != len(units) {
		return false
	}
	for i, u := range units {
		if got[i].Refused != nil {
			if len(got[i].Answers) != 0 {
				return false
			}
			continue
		}
		want := Slots(u, k, i > 0)
		if len(got[i].Answers) != len(want) {
			return false
		}
		for n := range want {
			if got[i].Answers[n].Slot != want[n] {
				return false
			}
		}
	}
	return true
}

// Describe returns the identity of an engine's adapter.
func (p *Pool) Describe(ctx context.Context, e ir.EngineRef, toolCommit string, lim Limits) (Description, error) {
	rep, fail, err := p.exec(ctx, Job{Describe: true, Engine: e, ToolCommit: toolCommit}, lim)
	if err != nil {
		return Description{}, err
	}
	if fail != "" || rep.Description == nil {
		hint := ""
		if p.Executables[e.Name] == "" && e.Name != "toy" {
			hint = fmt.Sprintf("; pass its worker binary with -worker %s=<path>", e.Name)
		}
		return Description{}, fmt.Errorf("worker: engine %s@%s (%s) is not available in its worker binary, or the binary is from another commit%s",
			e.Name, e.Version, e.Mode, hint)
	}
	return *rep.Description, nil
}

func (p *Pool) exec(ctx context.Context, j Job, lim Limits) (reply, Failure, error) {
	release, err := p.acquire(ctx, j)
	if err != nil {
		return reply{}, "", err
	}
	defer release()
	in, err := json.Marshal(j)
	if err != nil {
		return reply{}, "", err
	}
	exe := p.Self
	if x := p.Executables[j.Engine.Name]; x != "" {
		exe = x
	}
	r, w, err := os.Pipe()
	if err != nil {
		return reply{}, "", err
	}
	defer func() { _ = r.Close() }()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), EnvChild+"=1", EnvEngineMemoryMiB+"="+strconv.FormatInt(lim.RSSMiB, 10))
	cmd.ExtraFiles = []*os.File{w} // fd 3 in the child
	cmd.Stderr, cmd.Stdout = p.Stderr, p.Stderr
	// Own process group, so that helpers started by the engine die with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	_ = w.Close()
	if err != nil {
		return reply{}, "", fmt.Errorf("worker: start: %w", err)
	}
	pid := cmd.Process.Pid
	kill := func() { _ = syscall.Kill(-pid, syscall.SIGKILL) }
	go func() { _, _ = stdin.Write(append(in, '\n')) }() // stays open, see child

	var out bytes.Buffer
	read := make(chan error, 1)
	go func() { _, err := io.Copy(&out, r); read <- err }()
	var reason atomic.Value
	done := make(chan struct{})
	watch := make(chan struct{})
	go func() {
		defer close(watch)
		p.watch(ctx, pid, lim, done, func(f Failure) { reason.Store(f); kill() }, kill)
	}()
	readErr := <-read // the child's fd 3 closes when it ends, whatever the reason
	close(done)
	<-watch
	// Kill helpers left in the group before reaping the leader: until then its
	// pid, and so the group id, cannot be reused. The exit status is ignored;
	// whether the reply is complete decides.
	kill()
	_ = cmd.Wait()
	if ctx.Err() != nil {
		return reply{}, "", ctx.Err()
	}
	if f, ok := reason.Load().(Failure); ok {
		return reply{}, f, nil
	}
	var rep reply
	if readErr != nil || json.Unmarshal(out.Bytes(), &rep) != nil {
		return reply{}, FailCrash, nil
	}
	return rep, "", nil
}

// watch enforces the limits until done is closed.
func (p *Pool) watch(ctx context.Context, pid int, lim Limits, done <-chan struct{}, limit func(Failure), kill func()) {
	wall := time.NewTimer(lim.Wall)
	defer wall.Stop()
	tick := time.NewTicker(p.Poll)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			kill()
			return
		case <-wall.C:
			limit(FailWall)
			return
		case <-tick.C:
			if kib, ok := rssKiB(pid); ok && kib > lim.RSSMiB*1024 {
				limit(FailRSS)
				return
			}
		}
	}
}

// rssKiB is the resident set size of a process.
func rssKiB(pid int) (int64, bool) {
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm"); err == nil { // Linux
		if f := strings.Fields(string(b)); len(f) > 1 {
			n, err := strconv.ParseInt(f[1], 10, 64)
			return n * int64(os.Getpagesize()) / 1024, err == nil
		}
	}
	o, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(o)), 10, 64)
	return n, err == nil
}
