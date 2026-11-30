package spicedb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/authzed/spicedb/pkg/cmd/server"
	"github.com/authzed/spicedb/pkg/cmd/util"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/balancer"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// presharedKey authenticates the adapter to the engine it started itself.
const presharedKey = "zl-local-only"

// stopTimeout bounds the shutdown of an in-process server. SpiceDB's own
// grace period is 5 s; exceeding this means a request ignored cancellation.
const stopTimeout = 20 * time.Second

// backend is one running engine, reachable over gRPC.
type backend interface {
	start(ctx context.Context) error
	stop() error
	conn() *grpc.ClientConn
	registry() *prometheus.Registry // nil when the engine's metrics are out of reach
	engineRef() ir.EngineRef
}

// The spicedb binary registers this balancer in main; a clustered dispatcher
// cannot start without it.
func init() { balancer.Register(server.ConsistentHashringBuilder) }

type inprocBackend struct {
	cfg    settings
	cc     *grpc.ClientConn
	reg    *prometheus.Registry
	cancel context.CancelFunc
	done   chan error
}

func (b *inprocBackend) conn() *grpc.ClientConn         { return b.cc }
func (b *inprocBackend) registry() *prometheus.Registry { return b.reg }

func (b *inprocBackend) engineRef() ir.EngineRef {
	return ir.EngineRef{Name: EngineName, Version: EngineVersion, Mode: ModeInproc,
		Source: "go:github.com/authzed/spicedb@" + EngineVersion, Backend: "memory"}
}

// freePort returns a localhost port that is free now. The dispatch server of a
// clustered instance needs a port known before it starts (it dials itself).
func freePort() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port), nil
}

// serverConfig starts from the library defaults, which SpiceDB keeps equal to
// the `spicedb serve` flag defaults (Config.SetDefaults, and their
// TestConfigDefaultsMatchCLIFlags). The deviations are the ones a process
// hosting many short-lived engines needs, and none is a decision input:
//   - no network listeners, HTTP gateway, metrics endpoint or telemetry;
//   - a private Prometheus registry, so instances do not share counters;
//   - the two dispatch caches are capped at 64 MiB instead of 30%/70% of the
//     machine's memory;
//   - the memory-protection middleware is off: it is a no-op in a library
//     build anyway (no DefaultMemoryUsageProvider) and only logs a warning.
func (b *inprocBackend) serverConfig() (*server.Config, error) {
	s := b.cfg
	cacheCfg := func(name, cost string, on bool) server.CacheConfig {
		return server.CacheConfig{Name: name, Enabled: on, Metrics: true, MaxCost: cost}
	}
	dispatchSrv := util.GRPCServerConfig{Enabled: false}
	upstream := ""
	if s.Topology == "cluster_dispatch" {
		// A one-node cluster: every dispatch leaves through the cluster client
		// and comes back through the dispatch server, so the remote path and
		// the cluster dispatch cache are really exercised.
		port, err := freePort()
		if err != nil {
			return nil, err
		}
		upstream = net.JoinHostPort("127.0.0.1", port)
		dispatchSrv = util.GRPCServerConfig{Enabled: true, Network: "tcp", Address: upstream}
	}
	lr := s.LR
	if lr == "lr2" {
		lr = "" // the flag's default value; it selects lr2
	}
	c := server.NewConfigWithOptionsAndDefaults(
		server.WithPresharedSecureKey(presharedKey),
		server.WithGRPCServer(util.GRPCServerConfig{Network: util.BufferedNetwork, Enabled: true}),
		server.WithHTTPGateway(util.HTTPServerConfig{HTTPEnabled: false}),
		server.WithMetricsAPI(util.HTTPServerConfig{HTTPEnabled: false}),
		server.WithDispatchServer(dispatchSrv),
		server.WithDispatchUpstreamAddr(upstream),
		server.WithSilentlyDisableTelemetry(true),
		server.WithTelemetryEndpoint(""),
		server.WithEnableMemoryProtectionMiddleware(false),
		server.WithOTel(server.OTelConfig{Provider: "none", PrometheusRegistry: b.reg}),
		server.WithNamespaceCacheConfig(cacheCfg("namespace", "32MiB", s.SchemaCache)),
		server.WithDispatchCacheConfig(cacheCfg("dispatch", "64MiB", s.DispatchCache)),
		server.WithClusterDispatchCacheConfig(cacheCfg("cluster_dispatch", "64MiB", s.ClusterCache)),
		server.WithExperimentalLookupResourcesVersion(lr),
		server.WithDispatchChunkSize(s.ChunkSize),
		server.WithGlobalDispatchConcurrencyLimit(s.Concurrency),
		server.WithDispatchMaxDepth(s.MaxDepth),
		server.SetExperimentalQueryPlan(s.QueryPlan),
		server.WithEnableExperimentalWatchableSchemaCache(s.WatchSchema),
	)
	c.DatastoreConfig.RevisionQuantization = s.Quantization
	return c, nil
}

func (b *inprocBackend) start(ctx context.Context) error {
	b.reg = prometheus.NewRegistry()
	c, err := b.serverConfig()
	if err != nil {
		return fmt.Errorf("spicedb: config: %w", err)
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	srv, err := c.Complete(run)
	if err != nil {
		cancel()
		return fmt.Errorf("spicedb: start: %w", err)
	}
	b.cancel, b.done = cancel, make(chan error, 1)
	go func() { b.done <- srv.Run(run) }()
	b.cc, err = srv.NewClient(grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return errors.Join(fmt.Errorf("spicedb: client: %w", err), b.stop())
	}
	if err := waitReady(ctx, b.cc); err != nil {
		return errors.Join(err, b.stop())
	}
	return nil
}

func (b *inprocBackend) stop() error {
	if b.cancel == nil {
		return nil
	}
	var err error
	if b.cc != nil {
		err = b.cc.Close()
		b.cc = nil
	}
	b.cancel()
	b.cancel = nil
	select {
	case rerr := <-b.done:
		if rerr != nil && !errors.Is(rerr, context.Canceled) && !errors.Is(rerr, grpc.ErrServerStopped) {
			err = errors.Join(err, rerr)
		}
		return err
	case <-time.After(stopTimeout):
		return errors.Join(err, fmt.Errorf("spicedb: server did not stop within %v", stopTimeout))
	}
}
