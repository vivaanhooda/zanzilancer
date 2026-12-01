package openfga

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

const (
	grpcPort       = "8081/tcp"
	healthTimeout  = 60 * time.Second
	cleanupTimeout = 30 * time.Second

	// Labels. The role label is shared by every ZanziLancer engine adapter:
	// workers are separate processes, so the D7 limit of two engine
	// containers is counted in Docker. The other two say whose container it is
	// (leftovers.go).
	engineLabel  = "zl.role=engine"
	adapterLabel = "zl.adapter=" + Name
	ownerLabel   = "zl.owner"

	maxEngineContainers = 2

	// The executor's RSS limit sees the worker process only, so the container
	// has its own, without swap: the campaign's executor.rss_mib, which the
	// runner passes in ZL_ENGINE_MEMORY_MIB, or this when run outside it. An
	// engine that exceeds it is killed, which surfaces as a lost connection
	// (harness failure).
	defaultContainerMemory = "1g"
)

// containerMemory is the docker --memory value.
func containerMemory() string {
	if n, err := strconv.Atoi(os.Getenv("ZL_ENGINE_MEMORY_MIB")); err == nil && n > 0 {
		return strconv.Itoa(n) + "m"
	}
	return defaultContainerMemory
}

// Image identifies the engine build container mode runs.
type Image struct {
	Version string // what the binary must report, e.g. "v1.13.0"
	// Source is the manifest form: "<repo>@sha256:<digest>", or
	// "build:<repo>@<commit>" for a version without an arm64 image (D7).
	Source string
	// LocalID is the image id ("sha256:…") of a build, RecipeSHA the sha256 of
	// its recipe. Both are for build: sources only, and are never pulled.
	LocalID   string
	RecipeSHA string
}

// DefaultImage is the published multi-arch index of the pinned release.
var DefaultImage = Image{
	Version: inprocVersion,
	Source:  "openfga/openfga@sha256:2a1b4ef95f2f27e6d420f11cf14390b4f537e699de8d18b6a07d8b355e11cf02",
}

var (
	digestSource = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*@sha256:[0-9a-f]{64}$`)
	buildSource  = regexp.MustCompile(`^build:[A-Za-z0-9._/-]+@[0-9a-f]{7,40}$`)
	imageID      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	versionLine  = regexp.MustCompile("version `(v[0-9]+\\.[0-9]+\\.[0-9]+)`")
)

// ref is the reference docker runs. Tags are refused: they can move.
func (i Image) ref() (string, error) {
	switch {
	case digestSource.MatchString(i.Source):
		return i.Source, nil
	case buildSource.MatchString(i.Source) && imageID.MatchString(i.LocalID):
		return i.LocalID, nil
	}
	return "", fmt.Errorf("openfga: image %+v is not pinned: want <repo>@sha256:<digest>, or build:<repo>@<commit> with a local image id", i)
}

// container is a backend over one `docker run`, on an ephemeral localhost port
// with the memory datastore.
type container struct {
	settings *settings
	image    Image
	arch     string
	emulated bool

	id     string // the container name
	conn   *grpc.ClientConn
	client openfgav1.OpenFGAServiceClient
}

func (c *container) version() string { return c.image.Version }

func (c *container) engineRef() ir.EngineRef {
	emulated := c.emulated
	return ir.EngineRef{Name: Name, Version: c.image.Version, Mode: modeContainer, Source: c.image.Source,
		BuildRecipeSHA: c.image.RecipeSHA, Arch: c.arch, Emulated: &emulated, Backend: "memory"}
}

// inspect makes the image available and checks that it is the build it claims.
func (c *container) inspect(ctx context.Context, ref string) (err error) {
	if c.arch, err = docker(ctx, "image", "inspect", "--format", "{{.Architecture}}", ref); err != nil {
		if c.image.LocalID != "" {
			return fmt.Errorf("openfga: %s has no local image: %w", c.image.Source, err)
		}
		if _, err = docker(ctx, "pull", "--quiet", ref); err != nil {
			return err
		}
		if c.arch, err = docker(ctx, "image", "inspect", "--format", "{{.Architecture}}", ref); err != nil {
			return err
		}
	}
	host, err := docker(ctx, "version", "--format", "{{.Server.Arch}}")
	if err != nil {
		return err
	}
	c.emulated = c.arch != host
	// The images have no version label, so ask the binary.
	probe := containerName()
	args, err := runArgs("--name", probe, "--network", "none", ref, "version")
	if err != nil {
		return err
	}
	out, err := dockerCombined(ctx, args...)
	if err = errors.Join(err, removeNow(probe)); err != nil {
		return err
	}
	if m := versionLine.FindStringSubmatch(out); m == nil || m[1] != c.image.Version {
		return fmt.Errorf("openfga: image %s should be %s but reports %q", ref, c.image.Version, out)
	}
	return nil
}

func (c *container) start(ctx context.Context) error {
	if err := c.run(ctx); err != nil {
		return errors.Join(err, c.close())
	}
	return nil
}

func (c *container) run(ctx context.Context) error {
	ref, err := c.image.ref()
	if err != nil {
		return err
	}
	flags, err := c.settings.runFlags(c.image.Version)
	if err != nil {
		return err
	}
	if err := RemoveLeftovers(ctx); err != nil {
		return err
	}
	if c.arch == "" { // once per instance; Reset runs the same image again
		if err := c.inspect(ctx, ref); err != nil {
			return err
		}
	}
	// Named before it exists: if ctx ends while docker run is in flight, close
	// can still remove what the daemon created.
	c.id = containerName()
	args, err := runArgs("--detach", "--name", c.id, "--label", engineLabel, "--publish", "127.0.0.1::"+grpcPort, ref,
		"run", "--datastore-engine=memory", "--playground-enabled=false", "--log-format=json")
	if err != nil {
		return err
	}
	if _, err := docker(ctx, append(args, flags...)...); err != nil {
		return err
	}
	// Counting after the start closes the race between two starters: both may
	// back off, but the limit is never exceeded for longer than this call.
	running, err := docker(ctx, "ps", "--quiet", "--filter", "label="+engineLabel)
	if err != nil {
		return err
	}
	if n := len(strings.Fields(running)); n > maxEngineContainers {
		return fmt.Errorf("openfga: %d engine containers would run, the limit is %d (D7)", n, maxEngineContainers)
	}
	addr, err := docker(ctx, "port", c.id, grpcPort)
	if err != nil {
		return c.withLogs(ctx, err)
	}
	addr, _, _ = strings.Cut(addr, "\n")
	if c.conn, err = grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials())); err != nil {
		return fmt.Errorf("openfga: connect to %s: %w", addr, err)
	}
	c.client = openfgav1.NewOpenFGAServiceClient(c.conn)
	return c.waitHealthy(ctx)
}

func (c *container) waitHealthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	client := healthv1.NewHealthClient(c.conn)
	for {
		r, err := client.Check(ctx, &healthv1.HealthCheckRequest{Service: openfgav1.OpenFGAService_ServiceDesc.ServiceName})
		if err == nil && r.GetStatus() == healthv1.HealthCheckResponse_SERVING {
			return nil
		}
		if state, ierr := docker(ctx, "inspect", "--format", "{{.State.Running}}", c.id); ierr == nil && state != "true" {
			return c.withLogs(ctx, errors.New("openfga: the engine exited during startup"))
		}
		select {
		case <-ctx.Done():
			return c.withLogs(context.WithoutCancel(ctx), fmt.Errorf("openfga: engine not healthy: %w", errors.Join(ctx.Err(), err)))
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func containerName() string { return "zl-openfga-" + strings.ToLower(rand.Text()) }

// removeNow removes a container of this process whatever became of the
// caller's context: a cancelled run must not leave its container behind. The
// daemon may still be creating it, so one miss is not proof.
func removeNow(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	return removeContainer(ctx, name)
}

// runArgs is a `docker run` of one of our containers: labelled with its owner
// from creation on, and memory-limited.
func runArgs(rest ...string) ([]string, error) {
	owner, err := ownerID(os.Getpid())
	if err != nil {
		return nil, err
	}
	return append([]string{"run", "--label", adapterLabel, "--label", ownerLabel + "=" + owner,
		"--memory", containerMemory(), "--memory-swap", containerMemory()}, rest...), nil
}

func (c *container) withLogs(ctx context.Context, err error) error {
	out, lerr := dockerCombined(ctx, "logs", "--tail", "5", c.id)
	if lerr != nil {
		return err
	}
	return fmt.Errorf("%w; engine log: %s", err, out)
}

func (c *container) close() error {
	var errs []error
	if c.conn != nil {
		errs = append(errs, c.conn.Close())
		c.conn = nil
	}
	if c.id != "" {
		err := removeNow(c.id)
		errs = append(errs, err)
		if err == nil {
			c.id = ""
		}
		ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		errs = append(errs, RemoveLeftovers(ctx))
	}
	return errors.Join(errs...)
}

func (c *container) CreateStore(ctx context.Context, r *openfgav1.CreateStoreRequest) (*openfgav1.CreateStoreResponse, error) {
	return c.client.CreateStore(ctx, r)
}

func (c *container) WriteAuthorizationModel(ctx context.Context, r *openfgav1.WriteAuthorizationModelRequest) (*openfgav1.WriteAuthorizationModelResponse, error) {
	return c.client.WriteAuthorizationModel(ctx, r)
}

func (c *container) Write(ctx context.Context, r *openfgav1.WriteRequest) (*openfgav1.WriteResponse, error) {
	return c.client.Write(ctx, r)
}

func (c *container) Check(ctx context.Context, r *openfgav1.CheckRequest) (*openfgav1.CheckResponse, error) {
	return c.client.Check(ctx, r)
}

func (c *container) BatchCheck(ctx context.Context, r *openfgav1.BatchCheckRequest) (*openfgav1.BatchCheckResponse, error) {
	return c.client.BatchCheck(ctx, r)
}

func (c *container) ListObjects(ctx context.Context, r *openfgav1.ListObjectsRequest) (*openfgav1.ListObjectsResponse, error) {
	return c.client.ListObjects(ctx, r)
}

func (c *container) ListUsers(ctx context.Context, r *openfgav1.ListUsersRequest) (*openfgav1.ListUsersResponse, error) {
	return c.client.ListUsers(ctx, r)
}

func (c *container) Expand(ctx context.Context, r *openfgav1.ExpandRequest) (*openfgav1.ExpandResponse, error) {
	return c.client.Expand(ctx, r)
}

func (c *container) StreamedListObjects(ctx context.Context, r *openfgav1.StreamedListObjectsRequest, yield func(string) bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := c.client.StreamedListObjects(ctx, r)
	if err != nil {
		return err
	}
	for {
		m, err := st.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if !yield(m.GetObject()) {
			return nil
		}
	}
}

// coverage: the metrics endpoint of a replayed image is not collected.
func (c *container) coverage() (coverageSnapshot, bool) { return coverageSnapshot{}, false }

// docker runs one docker command and returns its trimmed standard output.
func docker(ctx context.Context, args ...string) (string, error) {
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("openfga: docker %s: %w: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func dockerCombined(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("openfga: docker %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return string(bytes.TrimSpace(out)), nil
}
