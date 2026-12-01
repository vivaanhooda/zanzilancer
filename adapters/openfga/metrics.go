package openfga

import (
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/openfga/openfga/pkg/server"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/VivaanHooda/zanzilancer/adapters/profile/contract"
)

// coverageSnapshot is the engine's own counters at one moment.
type coverageSnapshot struct {
	counters map[string]float64        // summed over labels, process-wide
	planner  map[string]map[string]int // planner key -> strategy -> selections, per server
}

// engineCounters are the metric families Coverage reports.
var engineCounters = []string{
	"openfga_check_cache_total_count",
	"openfga_check_cache_hit_count",
	"openfga_check_cache_invalid_hit_count",
	"openfga_tuples_cache_total_count", // the iterator cache
	"openfga_tuples_cache_hit_count",
	"openfga_tuples_cache_discard_count",
	"openfga_shared_iterator_count",
	"openfga_shared_iterator_clone_count",
	"openfga_shared_iterator_bypassed",
	"openfga_cachecontroller_cache_total_count",
	"openfga_cachecontroller_cache_hit_count",
	"openfga_cachecontroller_cache_invalidation_count",
	"openfga_list_objects_optimization_count",
	"openfga_list_objects_further_eval_required_count",
	"openfga_list_objects_no_further_eval_required_count",
	"openfga_throttled_requests_count",
}

// plannerStrategies are the strategies of both Check engines and the initial
// Lambda of each (internal/graph/*_resolver.go, internal/check/strategies.go
// at v1.23.0). Every completed selection adds exactly 1 to Lambda.
var plannerStrategies = map[string]float64{"default": 1, "weight2": 10, "recursive": 3}

// Coverage reports what the engine did since Start or Reset. In-process only.
// See the package comment for what the counters can be attributed to.
func (in *instance) Coverage() (contract.CoverageSample, bool) {
	now, ok := in.backend.coverage()
	if !ok {
		return contract.CoverageSample{}, false
	}
	counters := map[string]any{}
	covered := 0
	for _, n := range engineCounters {
		d := now.counters[n] - in.baseline.counters[n]
		counters[n] = int64(d)
		if d > 0 {
			covered++
		}
	}
	strategies := map[string]any{}
	for s := range plannerStrategies {
		total := 0
		for _, sel := range now.planner {
			total += sel[s]
		}
		strategies[s] = total
		if total > 0 {
			covered++
		}
	}
	// The planner belongs to the server, which Start and Reset create anew: no
	// baseline to subtract.
	multi := 0
	for _, sel := range now.planner {
		if len(sel) > 1 {
			multi++
		}
	}
	return contract.CoverageSample{
		Kind: "engine", Covered: covered, Total: len(engineCounters) + len(plannerStrategies),
		Detail: map[string]any{
			"counters":                    counters,
			"counters_scope":              "process",
			"check_cache_hits":            counters["openfga_check_cache_hit_count"],
			"check_cache_misses":          counters["openfga_check_cache_total_count"].(int64) - counters["openfga_check_cache_hit_count"].(int64),
			"iterator_cache_hits":         counters["openfga_tuples_cache_hit_count"],
			"planner_strategies":          strategies,
			"planner_keys":                len(now.planner),
			"planner_keys_multi_strategy": multi,
		},
	}, true
}

func (b *inproc) coverage() (coverageSnapshot, bool) {
	planner, err := plannerSelections(b.srv)
	if err != nil {
		// The private layout changed, so the pin did. TestPlannerReflection
		// fails before a campaign can run like this.
		planner = nil
	}
	return coverageSnapshot{counters: readCounters(), planner: planner}, true
}

func readCounters() map[string]float64 {
	out := map[string]float64{}
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		return out // a broken registry reads as no progress, never as made-up progress
	}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			if c := m.GetCounter(); c != nil {
				out[f.GetName()] += c.GetValue()
			}
		}
	}
	return out
}

// samplingParams mirrors internal/planner.samplingParams at v1.23.0.
type samplingParams struct{ mu, lambda, alpha, beta float64 }

// plannerSelections reads the server's private planner by reflection: it has
// no metrics, and server.WithPlanner takes an internal type. It copies values
// out through sync.Map and atomic loads, as the planner itself does.
func plannerSelections(s *server.Server) (out map[string]map[string]int, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("openfga: planner layout differs from v1.23.0: %v", r)
		}
	}()
	out = map[string]map[string]int{}
	planner := reflect.ValueOf(s).Elem().FieldByName("planner")
	keys := (*sync.Map)(unsafe.Pointer(planner.Elem().FieldByName("keys").UnsafeAddr()))
	keys.Range(func(k, plan any) bool {
		stats := (*sync.Map)(unsafe.Pointer(reflect.ValueOf(plan).Elem().FieldByName("stats").UnsafeAddr()))
		stats.Range(func(name, ts any) bool {
			strategy := fmt.Sprint(name)
			lambda0, known := plannerStrategies[strategy]
			if !known {
				panic("unknown strategy " + strategy)
			}
			p := loadParams(ts)
			if n := int(p.lambda - lambda0 + 0.5); n > 0 {
				key := fmt.Sprint(k)
				if out[key] == nil {
					out[key] = map[string]int{}
				}
				out[key][strategy] = n
			}
			return true
		})
		return true
	})
	return out, nil
}

func loadParams(ts any) samplingParams {
	f := reflect.ValueOf(ts).Elem().FieldByName("params")
	if f.Kind() != reflect.UnsafePointer {
		panic("params is " + f.Type().String())
	}
	p := (*samplingParams)(atomic.LoadPointer((*unsafe.Pointer)(unsafe.Pointer(f.UnsafeAddr()))))
	if p == nil {
		panic("params unset")
	}
	return *p
}
