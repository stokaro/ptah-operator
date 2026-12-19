package e2e

import (
	"bytes"
	"fmt"
	"sort"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

const (
	// alWatchCacheMetric counts the API server's consistent reads from its
	// watch cache. A read that waits out the cache's three-second block and
	// goes to etcd instead is counted with fallback="true".
	alWatchCacheMetric = "apiserver_watch_cache_consistent_read_total"
	// alWatchCacheGroup is the API group whose reads the operator's telemetry
	// snapshot makes. Every other group is left out of the report.
	alWatchCacheGroup = "operator.ptah.run"
)

// alWatchCacheSeries names one counter series of the operator's API group.
type alWatchCacheSeries struct{ resource, success, fallback string }

// alWatchCacheSamples reads the consistent-read counter of the operator's API
// group from the API server's /metrics text. A body with no such series gives
// an empty map; text that is not an exposition, or a metric of that name that
// is not a counter, is an error.
func alWatchCacheSamples(text []byte) (map[alWatchCacheSeries]float64, error) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(bytes.NewReader(text))
	if err != nil {
		return nil, fmt.Errorf("read the API server metrics: %w", err)
	}
	samples := map[alWatchCacheSeries]float64{}
	family := families[alWatchCacheMetric]
	if family == nil {
		return samples, nil
	}
	if family.GetType() != dto.MetricType_COUNTER {
		return nil, fmt.Errorf("%s is a %s, want a counter", alWatchCacheMetric, family.GetType())
	}
	for _, metric := range family.GetMetric() {
		labels := map[string]string{}
		for _, pair := range metric.GetLabel() {
			labels[pair.GetName()] = pair.GetValue()
		}
		if labels["group"] != alWatchCacheGroup {
			continue
		}
		samples[alWatchCacheSeries{labels["resource"], labels["success"], labels["fallback"]}] += metric.GetCounter().GetValue()
	}
	return samples, nil
}

// alWatchCacheSteps renders, per resource and success/fallback series, how the
// operator group's consistent-read counter moved between two /metrics bodies.
// A series that first appears after the window began counts from zero. A step
// in a fallback="true" series means a List waited out the watch cache's block
// and was served from etcd.
func alWatchCacheSteps(before, after []byte) ([]string, error) {
	start, err := alWatchCacheSamples(before)
	if err != nil {
		return nil, fmt.Errorf("window start: %w", err)
	}
	end, err := alWatchCacheSamples(after)
	if err != nil {
		return nil, fmt.Errorf("window end: %w", err)
	}
	keys := make([]alWatchCacheSeries, 0, len(end))
	for key := range end {
		keys = append(keys, key)
	}
	for key := range start {
		if _, ok := end[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.resource != b.resource {
			return a.resource < b.resource
		}
		if a.success != b.success {
			return a.success < b.success
		}
		return a.fallback < b.fallback
	})
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		lines = append(lines, fmt.Sprintf("resource=%s success=%s fallback=%s: %g -> %g (%+g)",
			key.resource, key.success, key.fallback, start[key], end[key], end[key]-start[key]))
	}
	return lines, nil
}
