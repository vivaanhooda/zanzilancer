package spicedb

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// settings is a validated configuration: the profile's default for every axis,
// overridden by the contract.Config. The defaults are those of `spicedb serve`
// (pkg/cmd/serve.go); TestDefaultsMirrorServe checks them against the engine.
type settings struct {
	DispatchCache bool
	ClusterCache  bool
	SchemaCache   bool
	LR            string // "lr2" | "lr3"
	ChunkSize     uint16
	Concurrency   uint16
	Topology      string // "local" | "cluster_dispatch"
	QueryPlan     []string
	MaxDepth      uint32
	Consistency   string
	Quantization  time.Duration
	WatchSchema   bool

	set map[string]bool // axes whose value differs from the default
}

// axisSetters has exactly one entry per profile axis (TestEveryAxisHasASetter).
// The values were already checked against the profile, so the type assertions
// cannot fail for a well-formed profile.
var axisSetters = map[string]func(*settings, any) error{
	"dispatch_cache.enabled":                func(s *settings, v any) error { return as(v, &s.DispatchCache) },
	"cluster_dispatch_cache.enabled":        func(s *settings, v any) error { return as(v, &s.ClusterCache) },
	"namespace_cache.enabled":               func(s *settings, v any) error { return as(v, &s.SchemaCache) },
	"experimental_lookup_resources_version": func(s *settings, v any) error { return as(v, &s.LR) },
	"dispatch_chunk_size":                   func(s *settings, v any) error { return as(v, &s.ChunkSize) },
	"global_dispatch_concurrency_limit":     func(s *settings, v any) error { return as(v, &s.Concurrency) },
	"dispatch.topology":                     func(s *settings, v any) error { return as(v, &s.Topology) },
	"experimental_query_plan":               func(s *settings, v any) error { return as(v, &s.QueryPlan) },
	"dispatch_max_depth":                    func(s *settings, v any) error { return as(v, &s.MaxDepth) },
	"request.consistency":                   func(s *settings, v any) error { return as(v, &s.Consistency) },
	"watchable_schema_cache.enabled":        func(s *settings, v any) error { return as(v, &s.WatchSchema) },
	"datastore.revision_quantization": func(s *settings, v any) error {
		var d string
		if err := as(v, &d); err != nil {
			return err
		}
		var err error
		s.Quantization, err = time.ParseDuration(d)
		return err
	},
}

// as converts a decoded JSON value (or the equivalent Go value) to T.
func as[T any](v any, out *T) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// parseConfig rejects unknown axes and values the profile does not list.
func parseConfig(p ir.Profile, cfg contract.Config) (settings, error) {
	s := settings{set: map[string]bool{}}
	known := map[string]bool{}
	for _, ax := range p.Axes {
		known[ax.ID] = true
		set := axisSetters[ax.ID]
		if set == nil {
			return s, fmt.Errorf("spicedb: axis %q of the profile is not implemented", ax.ID)
		}
		v := ax.Default
		if c, ok := cfg[ax.ID]; ok {
			if !slices.ContainsFunc(ax.Values, func(x any) bool { return sameJSON(x, c) }) {
				return s, fmt.Errorf("spicedb: axis %q: value %v is not one of %v", ax.ID, c, ax.Values)
			}
			s.set[ax.ID] = !sameJSON(c, ax.Default)
			v = c
		}
		if err := set(&s, v); err != nil {
			return s, fmt.Errorf("spicedb: axis %q: %w", ax.ID, err)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(cfg)) {
		if !known[id] {
			return s, fmt.Errorf("spicedb: unknown axis %q", id)
		}
	}
	return s, nil
}

// clusterPort is where a container's dispatch server listens (inside the
// container only; it is never published).
const clusterPort = "50053"

// serveFlags renders the non-default axes as `spicedb serve` flags. Defaults
// are left out on purpose: a historical version runs with its own defaults
// unless the configuration says otherwise, and may not know newer flags.
func (s settings) serveFlags() []string {
	var f []string
	add := func(axis, flag string, val any) {
		if s.set[axis] {
			f = append(f, fmt.Sprintf("--%s=%v", flag, val))
		}
	}
	add("dispatch_cache.enabled", "dispatch-cache-enabled", s.DispatchCache)
	add("cluster_dispatch_cache.enabled", "dispatch-cluster-cache-enabled", s.ClusterCache)
	add("namespace_cache.enabled", "ns-cache-enabled", s.SchemaCache)
	if s.LR != "lr2" { // lr2 is what an empty flag selects
		add("experimental_lookup_resources_version", "experimental-lookup-resources-version", s.LR)
	}
	add("dispatch_chunk_size", "dispatch-chunk-size", s.ChunkSize)
	add("global_dispatch_concurrency_limit", "dispatch-concurrency-limit", s.Concurrency)
	if s.Topology == "cluster_dispatch" {
		f = append(f, "--dispatch-cluster-enabled=true", "--dispatch-upstream-addr=127.0.0.1:"+clusterPort)
	}
	add("experimental_query_plan", "experimental-query-plan", strings.Join(s.QueryPlan, ","))
	add("dispatch_max_depth", "dispatch-max-depth", s.MaxDepth)
	add("datastore.revision_quantization", "datastore-revision-quantization-interval", s.Quantization)
	add("watchable_schema_cache.enabled", "enable-experimental-watchable-schema-cache", strconv.FormatBool(s.WatchSchema))
	return f
}
