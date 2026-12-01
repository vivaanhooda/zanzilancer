package openfga

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/openfga/openfga/pkg/server"
	"github.com/openfga/openfga/pkg/server/config"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
	"github.com/VivaanHooda/zanzilancer/core/ir"
)

// settings is one resolved engine configuration.
type settings struct {
	engine      *config.Config
	consistency openfgav1.ConsistencyPreference // applied to requests that name no mode
	set         map[string]any                  // the axes the caller set, by id
}

// setter applies one axis value (already checked against the profile's value
// list) to a configuration.
type setter func(s *settings, v any) error

// axisSetters maps every axis id of the profile to its effect. Config holds
// the binary's options, so both backends read the same struct: the in-process
// one as server options, the container one as `openfga run` flags.
var axisSetters = map[string]setter{
	"experimentals.pipeline_list_objects": boolAxis(func(c *config.Config, v bool) {
		// The binary always enables this experimental (cmd/run/run.go:987);
		// its off switch is --listObjects-pipeline-enabled, with the same effect
		// (commands/list_objects.go:276-278).
		c.ListObjectsPipelineEnabled = v
	}),
	"experimentals.enable_list_objects_optimizations": experimental(config.ExperimentalListObjectsOptimizations),
	"experimentals.pipeline_optimizations":            experimental(config.ExperimentalPipelineOptimizations),
	"experimentals.shadow_check":                      experimental(config.ExperimentalShadowCheck),
	"experimentals.shadow_weighted_graph_check":       experimental(config.ExperimentalShadowWeightedGraphCheck),
	"experimentals.weighted_graph_check":              experimental(config.ExperimentalWeightedGraphCheck),
	"experimentals.datastore_throttling": func(s *settings, v any) error {
		if v == true {
			// The flag alone is a no-op: a threshold of 0 (the default) disables
			// the throttler (storagewrappers/bounded_datastore.go:263).
			t := config.DatastoreThrottleConfig{Threshold: 1, Duration: time.Millisecond}
			s.engine.CheckDatastoreThrottle, s.engine.ListObjectsDatastoreThrottle, s.engine.ListUsersDatastoreThrottle = t, t, t
		}
		return experimental(config.ExperimentalDatastoreThrottling)(s, v)
	},
	"resolve_node_breadth_limit":          uint32Axis(func(c *config.Config, v uint32) { c.ResolveNodeBreadthLimit = v }),
	"resolve_node_limit":                  uint32Axis(func(c *config.Config, v uint32) { c.ResolveNodeLimit = v }),
	"check_dispatch_throttling.enabled":   boolAxis(func(c *config.Config, v bool) { c.CheckDispatchThrottling.Enabled = v }),
	"check_query_cache.enabled":           boolAxis(func(c *config.Config, v bool) { c.CheckQueryCache.Enabled = v }),
	"check_query_cache.ttl":               durationAxis(func(c *config.Config, v time.Duration) { c.CheckQueryCache.TTL = v }),
	"check_cache.limit":                   uint32Axis(func(c *config.Config, v uint32) { c.CheckCache.Limit = v }),
	"check_iterator_cache.enabled":        boolAxis(func(c *config.Config, v bool) { c.CheckIteratorCache.Enabled = v }),
	"list_objects_iterator_cache.enabled": boolAxis(func(c *config.Config, v bool) { c.ListObjectsIteratorCache.Enabled = v }),
	"shared_iterator.enabled":             boolAxis(func(c *config.Config, v bool) { c.SharedIterator.Enabled = v }),
	"cache_controller.enabled":            boolAxis(func(c *config.Config, v bool) { c.CacheController.Enabled = v }),
	"request.consistency": func(s *settings, v any) error {
		name, _ := v.(string)
		n, ok := openfgav1.ConsistencyPreference_value[name]
		if !ok {
			return fmt.Errorf("unknown consistency %q", name)
		}
		s.consistency = openfgav1.ConsistencyPreference(n)
		return nil
	},
	"datastore.engine": func(_ *settings, v any) error {
		if v != "memory" {
			return fmt.Errorf("backend %v is Stage 2; only memory can be started", v)
		}
		return nil
	},
	"list_objects.max_results_and_deadline": func(s *settings, v any) error {
		if v == "large" {
			// 0 = unlimited. The engine refuses a deadline above the request
			// timeout, so both are raised.
			s.engine.ListObjectsMaxResults = 0
			s.engine.ListObjectsDeadline = 10 * time.Second
			s.engine.RequestTimeout = 12 * time.Second
		}
		return nil
	},
}

func boolAxis(f func(*config.Config, bool)) setter {
	return func(s *settings, v any) error {
		b, ok := v.(bool)
		if !ok {
			return fmt.Errorf("want a bool, got %T", v)
		}
		f(s.engine, b)
		return nil
	}
}

func experimental(name string) setter {
	return func(s *settings, v any) error {
		if v == true {
			s.engine.Experimentals = append(s.engine.Experimentals, name)
		}
		return nil
	}
}

func uint32Axis(f func(*config.Config, uint32)) setter {
	return func(s *settings, v any) error {
		n, err := strconv.ParseUint(fmt.Sprint(v), 10, 32)
		if err != nil {
			return err
		}
		f(s.engine, uint32(n))
		return nil
	}
}

func durationAxis(f func(*config.Config, time.Duration)) setter {
	return func(s *settings, v any) error {
		d, err := time.ParseDuration(fmt.Sprint(v))
		if err != nil {
			return err
		}
		f(s.engine, d)
		return nil
	}
}

// resolve checks cfg against the profile's axes and builds the configuration.
// Axes cfg leaves out keep the binary's default.
func resolve(cfg contract.Config) (*settings, error) {
	s := &settings{
		engine:      config.DefaultConfig(), // what `openfga run` starts from, pipeline_list_objects included
		consistency: openfgav1.ConsistencyPreference_MINIMIZE_LATENCY,
		set:         map[string]any{},
	}
	axes := map[string]ir.ProfileAxis{}
	for _, a := range engineProfile.typed.Axes {
		axes[a.ID] = a
	}
	for _, id := range sortedKeys(cfg) {
		a, ok := axes[id]
		if !ok {
			return nil, fmt.Errorf("openfga: unknown axis %q", id)
		}
		v, ok := matchValue(a, cfg[id])
		if !ok {
			return nil, fmt.Errorf("openfga: axis %s: value %v is not one of %v", id, cfg[id], a.Values)
		}
		if err := axisSetters[id](s, v); err != nil {
			return nil, fmt.Errorf("openfga: axis %s: %w", id, err)
		}
		s.set[id] = v
	}
	if err := s.engine.VerifyServerSettings(); err != nil {
		return nil, fmt.Errorf("openfga: the engine refuses this configuration: %w", err)
	}
	return s, nil
}

// matchValue finds v among the axis values. Values are compared as canonical
// JSON, so 25, 25.0 and json.Number("25") are one value and "25" is another.
func matchValue(a ir.ProfileAxis, v any) (any, bool) {
	want, err := marshalNoEscape(v)
	if err != nil {
		return nil, false
	}
	for _, x := range a.Values {
		if got, err := marshalNoEscape(x); err == nil && string(got) == string(want) {
			return x, true
		}
	}
	return nil, false
}

// serverOptions is the option list cmd/run/run.go:1061-1127 passes, for every
// option that can affect an answer. Going through config.Config keeps the
// in-process server on the binary's defaults; NewServerWithOpts alone starts
// with no experimentals.
func (s *settings) serverOptions() []server.OpenFGAServiceV1Option {
	c := s.engine
	return []server.OpenFGAServiceV1Option{
		server.WithAuthorizationModelCacheSize(c.Datastore.MaxCacheSize),
		server.WithTypesystemCacheSize(c.Datastore.MaxTypesystemCacheSize),
		server.WithResolveNodeLimit(c.ResolveNodeLimit),
		server.WithResolveNodeBreadthLimit(c.ResolveNodeBreadthLimit),
		server.WithChangelogHorizonOffset(c.ChangelogHorizonOffset),
		server.WithListObjectsDeadline(c.ListObjectsDeadline),
		server.WithListObjectsMaxResults(c.ListObjectsMaxResults),
		server.WithListObjectsPipelineEnabled(c.ListObjectsPipelineEnabled),
		server.WithListUsersDeadline(c.ListUsersDeadline),
		server.WithListUsersMaxResults(c.ListUsersMaxResults),
		server.WithMaxConcurrentReadsForListObjects(c.MaxConcurrentReadsForListObjects),
		server.WithMaxConcurrentReadsForCheck(c.MaxConcurrentReadsForCheck),
		server.WithMaxConcurrentReadsForListUsers(c.MaxConcurrentReadsForListUsers),
		server.WithCacheControllerEnabled(c.CacheController.Enabled),
		server.WithCacheControllerTTL(c.CacheController.TTL),
		server.WithCheckCacheLimit(c.CheckCache.Limit),
		server.WithCheckIteratorCacheEnabled(c.CheckIteratorCache.Enabled),
		server.WithCheckIteratorCacheMaxResults(c.CheckIteratorCache.MaxResults),
		server.WithCheckIteratorCacheTTL(c.CheckIteratorCache.TTL),
		server.WithCheckQueryCacheEnabled(c.CheckQueryCache.Enabled),
		server.WithCheckQueryCacheTTL(c.CheckQueryCache.TTL),
		server.WithMaxAuthorizationModelSizeInBytes(c.MaxAuthorizationModelSizeInBytes),
		server.WithContextPropagationToDatastore(c.ContextPropagationToDatastore),
		server.WithDispatchThrottlingCheckResolverEnabled(c.CheckDispatchThrottling.Enabled),
		server.WithDispatchThrottlingCheckResolverFrequency(c.CheckDispatchThrottling.Frequency),
		server.WithDispatchThrottlingCheckResolverThreshold(c.CheckDispatchThrottling.Threshold),
		server.WithDispatchThrottlingCheckResolverMaxThreshold(c.CheckDispatchThrottling.MaxThreshold),
		server.WithCheckDatabaseThrottle(c.CheckDatastoreThrottle.Threshold, c.CheckDatastoreThrottle.Duration),
		server.WithListObjectsDatabaseThrottle(c.ListObjectsDatastoreThrottle.Threshold, c.ListObjectsDatastoreThrottle.Duration),
		server.WithListUsersDatabaseThrottle(c.ListUsersDatastoreThrottle.Threshold, c.ListUsersDatastoreThrottle.Duration),
		server.WithListObjectsIteratorCacheEnabled(c.ListObjectsIteratorCache.Enabled),
		server.WithListObjectsIteratorCacheMaxResults(c.ListObjectsIteratorCache.MaxResults),
		server.WithListObjectsIteratorCacheTTL(c.ListObjectsIteratorCache.TTL),
		server.WithCacheTTLJitterPercentage(c.CacheTTLJitterPercentage),
		server.WithMaxChecksPerBatchCheck(c.MaxChecksPerBatchCheck),
		server.WithMaxConcurrentChecksPerBatchCheck(c.MaxConcurrentChecksPerBatchCheck),
		server.WithSharedIteratorEnabled(c.SharedIterator.Enabled),
		server.WithSharedIteratorLimit(c.SharedIterator.Limit),
		server.WithSharedIteratorTTL(c.RequestTimeout + 2*time.Second),
		server.WithRequestTimeout(c.RequestTimeout),
		server.WithExperimentals(c.Experimentals...),
	}
}

// runFlags renders the axes the caller set as `openfga run` flags. Axes left
// out produce no flag: historical images have fewer flags and other defaults,
// and replay wants the image's own.
func (s *settings) runFlags(version string) ([]string, error) {
	c := s.engine
	byAxis := map[string]func() []string{
		"experimentals.pipeline_list_objects": func() []string { return flag("listObjects-pipeline-enabled", c.ListObjectsPipelineEnabled) },
		"resolve_node_breadth_limit":          func() []string { return flag("resolve-node-breadth-limit", c.ResolveNodeBreadthLimit) },
		"resolve_node_limit":                  func() []string { return flag("resolve-node-limit", c.ResolveNodeLimit) },
		"check_dispatch_throttling.enabled":   func() []string { return flag("check-dispatch-throttling-enabled", c.CheckDispatchThrottling.Enabled) },
		"check_query_cache.enabled":           func() []string { return flag("check-query-cache-enabled", c.CheckQueryCache.Enabled) },
		"check_query_cache.ttl":               func() []string { return flag("check-query-cache-ttl", c.CheckQueryCache.TTL) },
		"check_cache.limit":                   func() []string { return flag("check-cache-limit", c.CheckCache.Limit) },
		"check_iterator_cache.enabled":        func() []string { return flag("check-iterator-cache-enabled", c.CheckIteratorCache.Enabled) },
		"list_objects_iterator_cache.enabled": func() []string {
			return flag("list-objects-iterator-cache-enabled", c.ListObjectsIteratorCache.Enabled)
		},
		"shared_iterator.enabled":               func() []string { return flag("shared-iterator-enabled", c.SharedIterator.Enabled) },
		"cache_controller.enabled":              func() []string { return flag("cache-controller-enabled", c.CacheController.Enabled) },
		"request.consistency":                   func() []string { return nil }, // a request field
		"datastore.engine":                      func() []string { return nil }, // always passed
		"list_objects.max_results_and_deadline": s.listObjectsFlags,
	}
	var out []string
	for _, id := range sortedKeys(s.set) {
		if f, ok := byAxis[id]; ok {
			out = append(out, f()...)
			continue
		}
		// What remains are experimentals. `openfga run` accepts unknown names
		// silently, so outside the profile's version range a run would be
		// labelled with a flag the engine may not have.
		if s.set[id] == true && !inVersionRange(version) {
			return nil, fmt.Errorf("openfga: axis %s is not verified for %s (profile covers %s)", id, version, engineProfile.typed.VersionRange)
		}
	}
	if t := c.CheckDatastoreThrottle; t.Threshold > 0 {
		for _, api := range []string{"check", "listObjects", "listUsers"} {
			out = append(out, flag(api+"-datastore-throttle-threshold", t.Threshold)...)
			out = append(out, flag(api+"-datastore-throttle-duration", t.Duration)...)
		}
	}
	// The binary prepends its default experimentals; pass only the extra ones.
	for _, e := range c.Experimentals[len(config.DefaultConfig().Experimentals):] {
		out = append(out, "--experimentals="+e)
	}
	if s.consistency == openfgav1.ConsistencyPreference_HIGHER_CONSISTENCY && versionLess(version, consistencySince) {
		return nil, errors.New("openfga: request.consistency=HIGHER_CONSISTENCY: " + version + " ignores the request field (added in " + consistencySince + ")")
	}
	return out, nil
}

// consistencySince is the first release that honours the consistency request
// field without an experimental flag (CHANGELOG.md, 1.6.0).
const consistencySince = "v1.6.0"

func (s *settings) listObjectsFlags() []string {
	c := s.engine
	if s.set["list_objects.max_results_and_deadline"] != "large" {
		return nil
	}
	out := flag("listObjects-max-results", c.ListObjectsMaxResults)
	out = append(out, flag("listObjects-deadline", c.ListObjectsDeadline)...)
	return append(out, flag("request-timeout", c.RequestTimeout)...)
}

func flag(name string, v any) []string { return []string{fmt.Sprintf("--%s=%v", name, v)} }
