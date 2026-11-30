package spicedb

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// Image identifies the engine a container-mode adapter runs.
type Image struct {
	Version string // engine version, e.g. "v1.46.2"
	// Source is the manifest form: "image@sha256:<digest>" or
	// "build:<repo>@<commit>" for a version that was never published.
	Source string
	// Local names the local image of a build: source (it is never pulled) and
	// LocalID the image id the recipe produced; both are required for builds.
	Local   string
	LocalID string
	// RecipeSHA is the sha256 of the build recipe (builds only).
	RecipeSHA string
}

// DefaultImage is the published image of the pinned release (multi-arch index).
var DefaultImage = Image{
	Version: EngineVersion,
	Source:  "authzed/spicedb@sha256:9ea6df2d3cca23ed63aa7205639cf6babaaf1dc9a264ffb1f50c6455658fd6ba",
}

var digestRef = regexp.MustCompile(`^[a-z0-9][a-z0-9./_-]*@sha256:[0-9a-f]{64}$`)
var buildRef = regexp.MustCompile(`^build:[A-Za-z0-9./_-]+@[0-9a-f]{40}$`)

// ref returns the reference docker runs. Tags are rejected: they can move.
func (i Image) ref() (string, error) {
	switch {
	case digestRef.MatchString(i.Source):
		return i.Source, nil
	case buildRef.MatchString(i.Source):
		if i.Local == "" || !strings.HasPrefix(i.LocalID, "sha256:") {
			return "", fmt.Errorf("spicedb: %s needs Local and LocalID", i.Source)
		}
		return i.Local, nil
	}
	return "", fmt.Errorf("spicedb: image source %q is neither image@sha256:<digest> nor build:<repo>@<commit>", i.Source)
}

// Labels. A worker that is killed cannot stop its container, so every
// container names its owner; whoever starts or closes a container removes the
// SpiceDB containers whose owner is gone (sweep).
const (
	containerLabel = "zl.role=engine"
	engineLabel    = "zl.engine=" + EngineName
	labelInstance  = "zl.instance"    // random id of this start, known before docker answers
	labelPID       = "zl.owner.pid"   // owning process ...
	labelStart     = "zl.owner.start" // ... and when it started (a pid can be reused)

	// maxEngines is the compute budget: at most 2 engine containers at once on
	// the 16 GB host (the one database is Stage 2).
	maxEngines = 2
	// The executor's RSS limit sees only the worker process, so the engine's
	// memory is limited on the container itself, without swap: the campaign's
	// executor.rss_mib, which the runner passes in ZL_ENGINE_MEMORY_MIB, or
	// this when run outside it.
	defaultContainerMemory = "2g"
	containerCPUs          = "2"
	startTimeout           = 60 * time.Second
)

// containerBackend runs `spicedb serve` in docker, published on 127.0.0.1 only.
type containerBackend struct {
	cfg   settings
	image Image

	instance string // value of labelInstance; empty when not started
	imageID  string
	arch     string
	cc       *grpc.ClientConn
}

func (b *containerBackend) conn() *grpc.ClientConn         { return b.cc }
func (b *containerBackend) registry() *prometheus.Registry { return nil }

func (b *containerBackend) engineRef() ir.EngineRef {
	emulated := b.arch != runtime.GOARCH
	return ir.EngineRef{Name: EngineName, Version: b.image.Version, Mode: ModeContainer, Source: b.image.Source,
		BuildRecipeSHA: b.image.RecipeSHA, Arch: b.arch, Emulated: &emulated, Backend: "memory"}
}

func docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// inspectImage makes sure the image is present and is the pinned one, and
// records its id, digest and architecture.
func (b *containerBackend) inspectImage(ctx context.Context, ref string) error {
	const format = `{"id":{{json .Id}},"arch":{{json .Architecture}},"digests":{{json .RepoDigests}}}`
	out, err := docker(ctx, "image", "inspect", "--format", format, ref)
	if err != nil {
		if b.image.LocalID != "" {
			return fmt.Errorf("spicedb: local build %s is missing; build it with the recorded recipe first: %w", ref, err)
		}
		if _, err := docker(ctx, "pull", "--quiet", ref); err != nil {
			return err
		}
		if out, err = docker(ctx, "image", "inspect", "--format", format, ref); err != nil {
			return err
		}
	}
	var info struct {
		ID      string   `json:"id"`
		Arch    string   `json:"arch"`
		Digests []string `json:"digests"`
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return err
	}
	if b.image.LocalID != "" && info.ID != b.image.LocalID {
		return fmt.Errorf("spicedb: local image %s has id %s, want %s", ref, info.ID, b.image.LocalID)
	}
	b.imageID, b.arch = info.ID, info.Arch
	return nil
}

func (b *containerBackend) start(ctx context.Context) (err error) {
	ref, err := b.image.ref()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	if err := b.inspectImage(ctx, ref); err != nil {
		return err
	}
	if err := sweep(ctx); err != nil {
		return err
	}
	running, err := docker(ctx, "ps", "--quiet", "--filter", "label="+containerLabel)
	if err != nil {
		return err
	}
	if n := len(strings.Fields(running)); n >= maxEngines {
		return fmt.Errorf("spicedb: %d engine containers are already running (limit %d)", n, maxEngines)
	}
	pid := os.Getpid()
	started, err := processStart(ctx, pid)
	if err != nil {
		return err
	}
	b.instance = rand.Text()
	args := []string{"run", "--detach", "--rm", "--label", containerLabel, "--label", engineLabel,
		"--label", labelInstance + "=" + b.instance, "--label", fmt.Sprintf("%s=%d", labelPID, pid), "--label", labelStart + "=" + started,
		"--publish", "127.0.0.1::50051", "--memory", containerMemory(), "--memory-swap", containerMemory(), "--cpus", containerCPUs}
	if b.image.LocalID != "" {
		args = append(args, "--pull", "never")
	}
	args = append(args, ref, "serve", "--grpc-preshared-key", presharedKey, "--datastore-engine", "memory",
		"--telemetry-endpoint", "", "--skip-release-check", "--log-format", "json")
	args = append(args, b.cfg.serveFlags()...)
	id := ""
	defer func() {
		if err != nil {
			if id != "" {
				if logs, _ := docker(context.WithoutCancel(ctx), "logs", "--tail", "20", id); logs != "" {
					err = fmt.Errorf("%w\n%s", err, logs)
				}
			}
			err = errors.Join(err, b.stop())
		}
	}()
	if id, err = docker(ctx, args...); err != nil {
		return err
	}
	addr, err := docker(ctx, "port", id, "50051/tcp")
	if err != nil {
		return err
	}
	addr, _, _ = strings.Cut(addr, "\n")
	if b.cc, err = grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials())); err != nil {
		return err
	}
	return waitReady(ctx, b.cc)
}

// stop removes the container by its instance label, so it also finds one whose
// `docker run` was interrupted before it reported an id, and then sweeps.
func (b *containerBackend) stop() error {
	var err error
	if b.cc != nil {
		err = b.cc.Close()
		b.cc = nil
	}
	if b.instance == "" {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	ids, lerr := docker(ctx, "ps", "--all", "--quiet", "--filter", "label="+labelInstance+"="+b.instance)
	err = errors.Join(err, lerr)
	for _, id := range strings.Fields(ids) {
		err = errors.Join(err, remove(ctx, id))
	}
	if lerr == nil {
		b.instance = ""
	}
	return errors.Join(err, sweep(ctx))
}

// containerMemory is the docker --memory value.
func containerMemory() string {
	if n, err := strconv.Atoi(os.Getenv("ZL_ENGINE_MEMORY_MIB")); err == nil && n > 0 {
		return strconv.Itoa(n) + "m"
	}
	return defaultContainerMemory
}

// RemoveLeftovers removes the SpiceDB engine containers of processes that no
// longer exist, such as a killed worker's. The executor calls it after a kill
// (worker.MaybeChildCleanup); containers of live workers stay.
func RemoveLeftovers(ctx context.Context) error { return sweep(ctx) }

func remove(ctx context.Context, id string) error {
	_, err := docker(ctx, "rm", "--force", id)
	if err != nil && (strings.Contains(err.Error(), "No such container") || strings.Contains(err.Error(), "already in progress")) {
		return nil // gone, or being removed (--rm, or another sweeper)
	}
	return err
}

// sweep removes SpiceDB engine containers whose owning process no longer
// exists. Containers of live owners (other workers) are left alone.
func sweep(ctx context.Context) error {
	out, err := docker(ctx, "ps", "--all", "--filter", "label="+containerLabel, "--filter", "label="+engineLabel,
		"--format", fmt.Sprintf(`{{.ID}}|{{.Label %q}}|{{.Label %q}}`, labelPID, labelStart))
	if err != nil {
		return err
	}
	var errs error
	for _, line := range strings.Split(out, "\n") {
		id, owner, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}
		pidText, started, _ := strings.Cut(owner, "|")
		pid, perr := strconv.Atoi(pidText)
		if perr != nil {
			continue // not one of ours: no readable owner, so never removed
		}
		alive, serr := ownerAlive(ctx, pid, started)
		if serr != nil {
			errs = errors.Join(errs, serr)
			continue
		}
		if !alive {
			errs = errors.Join(errs, remove(ctx, id))
		}
	}
	return errs
}

func ownerAlive(ctx context.Context, pid int, started string) (bool, error) {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	now, err := processStart(ctx, pid)
	if errors.Is(err, errNoProcess) {
		return false, nil
	}
	return now == started, err
}

var errNoProcess = errors.New("spicedb: no such process")

// processStart is the start time of a process as printed by ps, squeezed to
// one token so that it can be a label value.
func processStart(ctx context.Context, pid int) (string, error) {
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		var xe *exec.ExitError
		if errors.As(err, &xe) && ctx.Err() == nil {
			return "", errNoProcess
		}
		return "", err
	}
	return strings.Join(strings.Fields(string(out)), "_"), nil
}

// waitReady polls the standard gRPC health service (unauthenticated in SpiceDB).
func waitReady(ctx context.Context, cc *grpc.ClientConn) error {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	h := grpc_health_v1.NewHealthClient(cc)
	var last error
	for {
		r, err := h.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "authzed.api.v1.PermissionsService"})
		switch {
		case err == nil && r.GetStatus() == grpc_health_v1.HealthCheckResponse_SERVING:
			return nil
		case err != nil && status.Code(err) != codes.DeadlineExceeded:
			last = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("spicedb: engine not ready: %w (last: %v)", ctx.Err(), last)
		case <-time.After(20 * time.Millisecond):
		}
	}
}
