package spicedb

import (
	"maps"
	"strings"

	"github.com/authzed/authzed-go/pkg/responsemeta"
	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"github.com/authzed/spicedb/pkg/cursor"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"google.golang.org/grpc/metadata"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
)

// queryStats are the per-lifetime counters read from responses.
type queryStats struct {
	dispatched, cached int
	lookupPaths        map[string]int
}

func newQueryStats() queryStats { return queryStats{lookupPaths: map[string]int{}} }

// noteDispatch adds the dispatch counts SpiceDB reports in response trailers.
func (i *instance) noteDispatch(md metadata.MD) {
	d, _ := responsemeta.GetIntResponseTrailerMetadata(md, responsemeta.DispatchedOperationsCount)
	c, _ := responsemeta.GetIntResponseTrailerMetadata(md, responsemeta.CachedOperationsCount)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.stats.dispatched += d
	i.stats.cached += c
}

// noteLookupPath records which LookupResources implementation answered, from
// what the engine did rather than from the configuration: LR2 flags the cursor
// it attaches to every result, LR3 attaches (and flags) one only under a limit,
// and the query plan counts its own dispatches. An empty answer from LR2 or LR3
// leaves nothing to tell them apart and is counted as "unobserved".
func (i *instance) noteLookupPath(c *v1.Cursor, items int, before lookupCounts) {
	now := i.lookupCounts()
	path := "unobserved"
	switch {
	case hasFlag(c, "lrv3"):
		path = "lr3"
	case hasFlag(c, "lrv2"):
		path = "lr2"
	case now.plan > before.plan:
		path = "query_plan"
	case items > 0 && now.lookup > before.lookup:
		path = "lr3"
	}
	i.mu.Lock()
	i.stats.lookupPaths[path]++
	i.mu.Unlock()
}

// lookupCounts are dispatch counters of the private registry.
type lookupCounts struct{ plan, lookup float64 }

func (i *instance) lookupCounts() lookupCounts {
	i.mu.Lock()
	reg := i.backend.registry()
	i.mu.Unlock()
	var n lookupCounts
	for k, v := range gather(reg) {
		switch {
		case strings.HasSuffix(k, "query_plan_total"):
			n.plan += v
		case strings.HasSuffix(k, "lookup_resources_total"):
			n.lookup += v
		}
	}
	return n
}

func hasFlag(c *v1.Cursor, flag string) bool {
	if c == nil {
		return false
	}
	_, ok, err := cursor.GetCursorFlag(c, flag)
	return err == nil && ok
}

// gather reads the instance's private registry; keys are
// "<metric>" or "<metric>{cache}" for the metrics labelled by cache.
func gather(reg *prometheus.Registry) map[string]float64 {
	out := map[string]float64{}
	if reg == nil {
		return out
	}
	fams, err := reg.Gather()
	if err != nil {
		return out
	}
	for _, f := range fams {
		n := f.GetName()
		if !strings.HasPrefix(n, "spicedb_cache_") && !strings.HasPrefix(n, "spicedb_dispatch") || f.GetType() != dto.MetricType_COUNTER {
			continue
		}
		for _, m := range f.GetMetric() {
			k := n
			for _, l := range m.GetLabel() {
				if l.GetName() == "cache" {
					k += "{" + l.GetValue() + "}"
				}
			}
			out[k] += m.GetCounter().GetValue()
		}
	}
	return out
}

// Coverage reports the cache and LookupResources-path counters since Start or
// the last Reset. Covered and Total stay 0: statement coverage comes from a
// `go build -cover` binary, not from the adapter. The engine does not export
// the number of cache entries, so insertion is visible as cost_added_bytes.
func (i *instance) Coverage() (contract.CoverageSample, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed || i.mode != ModeInproc {
		return contract.CoverageSample{}, false
	}
	g := gather(i.backend.registry())
	cacheStats := func(name string) map[string]any {
		return map[string]any{
			"hits": g["spicedb_cache_hits_total{"+name+"}"], "misses": g["spicedb_cache_misses_total{"+name+"}"],
			"cost_added_bytes":   g["spicedb_cache_cost_added_bytes{"+name+"}"],
			"cost_evicted_bytes": g["spicedb_cache_cost_evicted_bytes{"+name+"}"],
		}
	}
	return contract.CoverageSample{Kind: "engine", Detail: map[string]any{
		"dispatch_cache":         cacheStats("dispatch"),
		"cluster_dispatch_cache": cacheStats("cluster_dispatch"),
		"namespace_cache":        cacheStats("namespace"),
		"lookup_resources_paths": maps.Clone(i.stats.lookupPaths),
		"dispatched_operations":  i.stats.dispatched,
		"cached_operations":      i.stats.cached,
		"counters":               g,
	}}, true
}
