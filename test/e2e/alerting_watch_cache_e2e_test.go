//go:build e2e

package e2e

import (
	"context"
	"time"
)

// alWatchCacheReadTimeout bounds one read of the API server's /metrics, so a
// report on a failing window cannot hang the failure it explains.
const alWatchCacheReadTimeout = 15 * time.Second

// readWatchCacheMetrics reads the API server's /metrics through the admin
// client, as `kubectl get --raw /metrics` does. The context outlives a
// canceled scenario so the report on a failure can still be read.
func (a *alertingRun) readWatchCacheMetrics() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(a.ctx), alWatchCacheReadTimeout)
	defer cancel()
	return a.cluster.Raw(ctx, "/metrics")
}

// watchCacheWindow keeps the operator group's consistent-read counter as it
// stood when a window began. When the window fails, the change since then
// says whether a List waited out the watch cache and fell back to etcd, which
// is how a telemetry snapshot misses its budget with the API server healthy.
// The returned function ends the window; call it when the window passes.
// A read of /metrics that fails is logged and never hides the failure.
func (a *alertingRun) watchCacheWindow(name string) (end func()) {
	a.t.Helper()
	start, err := a.readWatchCacheMetrics()
	if err != nil {
		a.logf("watch cache window %q: read /metrics at the start: %v", name, err)
		return func() {}
	}
	a.beforeFatal = func() {
		a.t.Helper()
		after, err := a.readWatchCacheMetrics()
		if err != nil {
			a.logf("watch cache window %q: read /metrics at the failure: %v", name, err)
			return
		}
		lines, err := alWatchCacheSteps(start, after)
		if err != nil {
			a.logf("watch cache window %q: %v", name, err)
			return
		}
		if len(lines) == 0 {
			a.logf("watch cache window %q: %s has no series for group %s", name, alWatchCacheMetric, alWatchCacheGroup)
			return
		}
		a.logf("watch cache window %q: change in %s for group %s; a step in fallback=true is a List that waited out the watch cache and read etcd:", name, alWatchCacheMetric, alWatchCacheGroup)
		for _, line := range lines {
			a.logf("  %s", line)
		}
	}
	return func() { a.beforeFatal = nil }
}
