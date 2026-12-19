package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/telemetry"
)

type snapshotReader struct {
	client.Reader
	list func(context.Context, client.ObjectList) error
}

func (r snapshotReader) List(ctx context.Context, list client.ObjectList, _ ...client.ListOption) error {
	return r.list(ctx, list)
}

func snapshotMetrics(t *testing.T, registry *prometheus.Registry) map[string]*dto.MetricFamily {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]*dto.MetricFamily{}
	for _, family := range families {
		result[family.GetName()] = family
	}
	return result
}

func startSnapshot(t *testing.T, collector *telemetry.SnapshotCollector, registry *prometheus.Registry) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- collector.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("telemetry leadership did not stop")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if snapshotMetrics(t, registry)["ptah_operator_unresolved_view_synced"].GetMetric()[0].GetGauge().GetValue() == 1 {
			return cancel
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("telemetry leader did not publish its API reading")
	return cancel
}

// listDurationFamily is the one family a failed or inactive reading may carry
// besides the view's own: how long each List took is not state.
const listDurationFamily = "ptah_operator_unresolved_view_list_duration_seconds"

func assertSnapshotMissing(t *testing.T, metrics map[string]*dto.MetricFamily, failures float64) {
	t.Helper()
	state := maps.Clone(metrics)
	delete(state, listDurationFamily)
	if len(state) != 2 || metrics["ptah_operator_unresolved_view_synced"].GetMetric()[0].GetGauge().GetValue() != 0 ||
		metrics["ptah_operator_unresolved_view_read_failures_total"].GetMetric()[0].GetCounter().GetValue() != failures {
		t.Fatalf("failed or inactive snapshot exposed state or the wrong failure count: %v", metrics)
	}
}

// listDurations is the recorded sample count and sum of each kind's List
// duration.
func listDurations(metrics map[string]*dto.MetricFamily) map[string][2]float64 {
	durations := map[string][2]float64{}
	for _, metric := range metrics[listDurationFamily].GetMetric() {
		for _, label := range metric.GetLabel() {
			if label.GetName() == "kind" {
				durations[label.GetValue()] = [2]float64{float64(metric.GetHistogram().GetSampleCount()), metric.GetHistogram().GetSampleSum()}
			}
		}
	}
	return durations
}

func TestSnapshotRejectsPartialReadsAndRecoversWithoutOldState(t *testing.T) {
	t.Parallel()
	for _, failedKind := range []string{"*v1alpha1.PtahSchemaList", "*v1alpha1.PtahMigrationList", "*v1alpha1.PtahSchemaPlanList", "*v1alpha1.PtahMigrationPlanList"} {
		t.Run(failedKind, func(t *testing.T) {
			fail, populated := false, true
			calls := map[string]int{}
			var callsMu sync.Mutex
			reader := snapshotReader{list: func(ctx context.Context, list client.ObjectList) error {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 3*time.Second {
					return errors.New("API reading has no shared three-second bound")
				}
				kind := fmt.Sprintf("%T", list)
				callsMu.Lock()
				calls[kind]++
				callsMu.Unlock()
				if fail && kind == failedKind {
					return errors.New("API read refused")
				}
				if populated {
					switch value := list.(type) {
					case *operatorv1alpha1.PtahSchemaList:
						value.Items = []operatorv1alpha1.PtahSchema{{Status: operatorv1alpha1.PtahSchemaStatus{Phase: "Blocked"}}}
					case *operatorv1alpha1.PtahSchemaPlanList:
						value.Items = []operatorv1alpha1.PtahSchemaPlan{{Spec: operatorv1alpha1.PtahSchemaPlanSpec{Size: 4096}}}
					}
				}
				return nil
			}}
			registry := prometheus.NewRegistry()
			collector := telemetry.NewSnapshotCollector(registry, reader, nil)
			startSnapshot(t, collector, registry)
			clear(calls)
			metrics := snapshotMetrics(t, registry)
			if len(calls) != 4 || metrics["ptah_operator_stored_plan_bytes"].GetMetric()[0].GetGauge().GetValue() != 4096 {
				t.Fatalf("incomplete initial snapshot: calls=%v metrics=%v", calls, metrics)
			}
			for _, count := range calls {
				if count != 1 {
					t.Fatalf("a kind was read more than once per scrape: %v", calls)
				}
			}
			fail = true
			assertSnapshotMissing(t, snapshotMetrics(t, registry), 1)
			assertSnapshotMissing(t, snapshotMetrics(t, registry), 2)
			fail, populated = false, false
			metrics = snapshotMetrics(t, registry)
			if metrics["ptah_operator_unresolved_view_synced"].GetMetric()[0].GetGauge().GetValue() != 1 ||
				metrics["ptah_operator_stored_plan_bytes"].GetMetric()[0].GetGauge().GetValue() != 0 ||
				metrics["ptah_operator_unresolved_view_read_failures_total"].GetMetric()[0].GetCounter().GetValue() != 2 {
				t.Fatalf("recovery retained old data or lost the failure counter: %v", metrics)
			}
		})
	}
}

func TestSnapshotFollowerAndCanceledLeaderPublishNoState(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	reader := snapshotReader{list: func(context.Context, client.ObjectList) error { calls.Add(1); return nil }}
	registry := prometheus.NewRegistry()
	collector := telemetry.NewSnapshotCollector(registry, reader, nil)
	if !collector.NeedLeaderElection() {
		t.Fatal("a follower would hide a lost leader scrape")
	}
	assertSnapshotMissing(t, snapshotMetrics(t, registry), 0)
	if calls.Load() != 0 {
		t.Fatal("the follower queried the API")
	}
	cancel := startSnapshot(t, collector, registry)
	cancel()
	before := calls.Load()
	assertSnapshotMissing(t, snapshotMetrics(t, registry), 0)
	if calls.Load() != before {
		t.Fatal("the canceled leader queried the API")
	}
}

func TestSnapshotDoesNotAddIndependentAPIReadLatencies(t *testing.T) {
	t.Parallel()
	var slow atomic.Bool
	reader := snapshotReader{list: func(ctx context.Context, list client.ObjectList) error {
		if slow.Load() {
			timer := time.NewTimer(time.Second)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
			}
		}
		if plans, ok := list.(*operatorv1alpha1.PtahSchemaPlanList); ok {
			plans.Items = []operatorv1alpha1.PtahSchemaPlan{{Spec: operatorv1alpha1.PtahSchemaPlanSpec{Size: 4096}}}
		}
		return nil
	}}
	registry := prometheus.NewRegistry()
	collector := telemetry.NewSnapshotCollector(registry, reader, nil)
	startSnapshot(t, collector, registry)
	slow.Store(true)
	metrics := snapshotMetrics(t, registry)
	bytes := metrics["ptah_operator_stored_plan_bytes"]
	if bytes == nil || len(bytes.GetMetric()) != 1 || bytes.GetMetric()[0].GetGauge().GetValue() != 4096 {
		t.Fatal("independent one-second API reads lost the plan-store reading within the shared three-second budget")
	}
	if metrics["ptah_operator_unresolved_view_synced"].GetMetric()[0].GetGauge().GetValue() != 1 ||
		metrics["ptah_operator_unresolved_view_read_failures_total"].GetMetric()[0].GetCounter().GetValue() != 0 {
		t.Fatal("bounded successful API reads were reported as a failed snapshot")
	}
}

func TestSnapshotHungReadExpiresAndLeadershipLossCancelsIt(t *testing.T) {
	t.Parallel()
	for _, loseLeadership := range []bool{false, true} {
		t.Run(fmt.Sprint(loseLeadership), func(t *testing.T) {
			var block atomic.Bool
			entered := make(chan struct{}, 1)
			reader := snapshotReader{list: func(ctx context.Context, _ client.ObjectList) error {
				if block.Load() {
					select {
					case entered <- struct{}{}:
					default:
					}
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			}}
			registry := prometheus.NewRegistry()
			collector := telemetry.NewSnapshotCollector(registry, reader, nil)
			cancel := startSnapshot(t, collector, registry)
			recorded := listDurations(snapshotMetrics(t, registry))
			block.Store(true)
			done := make(chan map[string]*dto.MetricFamily, 1)
			go func() { done <- snapshotMetrics(t, registry) }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("API read never started")
			}
			bound, failures, samples := 5*time.Second, 1.0, 1.0
			if loseLeadership {
				cancel()
				bound, failures, samples = time.Second, 0, 0
			}
			select {
			case metrics := <-done:
				assertSnapshotMissing(t, metrics, failures)
				// A reading the budget cut short records each List; one a
				// lost lease cut short records nothing.
				after := listDurations(metrics)
				if len(recorded) != 4 || len(after) != 4 {
					t.Fatalf("List durations = %v before the cut-short reading and %v after, want all four kinds", recorded, after)
				}
				for kind, duration := range after {
					if duration[0] != recorded[kind][0]+samples {
						t.Fatalf("%s List durations recorded = %v after %v, want %v more", kind, duration[0], recorded[kind][0], samples)
					}
				}
			case <-time.After(bound):
				t.Fatal("API read ignored its timeout or leadership cancellation")
			}
		})
	}
}

// startSnapshotIn starts the collector's leadership lifetime with ctx and
// returns once Start holds it. It runs inside a synctest bubble, so the wait is
// for Start to block rather than for a reading.
func startSnapshotIn(t *testing.T, ctx context.Context, collector *telemetry.SnapshotCollector) {
	t.Helper()
	go func() {
		if err := collector.Start(ctx); err != nil {
			t.Error(err)
		}
	}()
	synctest.Wait()
}

// logLines decodes the JSON lines zap wrote, without the time stamp.
func logLines(t *testing.T, written string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(written) {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		delete(decoded, "ts")
		lines = append(lines, decoded)
	}
	return lines
}

// Each List's duration is recorded under its kind. The bubble's clock moves
// only when every goroutine waits, so each duration is the one the reader
// took, and the reading as a whole takes as long as its slowest List.
func TestSnapshotRecordsEachListsDurationByKind(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		took := map[string]time.Duration{
			"*v1alpha1.PtahSchemaList":        10 * time.Millisecond,
			"*v1alpha1.PtahMigrationList":     200 * time.Millisecond,
			"*v1alpha1.PtahSchemaPlanList":    1200 * time.Millisecond,
			"*v1alpha1.PtahMigrationPlanList": 2 * time.Second,
		}
		reader := snapshotReader{list: func(ctx context.Context, list client.ObjectList) error {
			timer := time.NewTimer(took[fmt.Sprintf("%T", list)])
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}}
		var written bytes.Buffer
		ctx, cancel := context.WithCancel(log.IntoContext(t.Context(), zap.New(zap.WriteTo(&written))))
		defer cancel()
		registry := prometheus.NewRegistry()
		collector := telemetry.NewSnapshotCollector(registry, reader, nil)
		startSnapshotIn(t, ctx, collector)

		started := time.Now()
		metrics := snapshotMetrics(t, registry)
		if elapsed := time.Since(started); elapsed != 2*time.Second {
			t.Fatalf("the reading took %s, want the slowest List's 2s", elapsed)
		}
		if metrics["ptah_operator_unresolved_view_synced"].GetMetric()[0].GetGauge().GetValue() != 1 {
			t.Fatalf("Lists that each fit the budget, though their sum does not, failed the reading: %v", metrics)
		}
		want := map[string][2]float64{
			"PtahSchema": {1, 0.01}, "PtahMigration": {1, 0.2}, "PtahSchemaPlan": {1, 1.2}, "PtahMigrationPlan": {1, 2},
		}
		if got := listDurations(metrics); !maps.Equal(got, want) {
			t.Fatalf("List durations = %v, want %v", got, want)
		}
		if family := metrics[listDurationFamily]; family.GetType() != dto.MetricType_HISTOGRAM {
			t.Fatalf("%s is a %v, want a histogram", listDurationFamily, family.GetType())
		}
		if lines := logLines(t, written.String()); len(lines) != 0 {
			t.Fatalf("a reading inside its budget logged %v", lines)
		}
	})
}

// A reading that runs out of its budget names each List that did, and only
// those. The List here fails with the error client-go's rate limiter gives for
// a deadline it cannot meet, which is not context.DeadlineExceeded, so the log
// does not depend on how a List reports the deadline.
func TestSnapshotLogsTheListThatRanOutOfTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		reader := snapshotReader{list: func(ctx context.Context, list client.ObjectList) error {
			if _, slow := list.(*operatorv1alpha1.PtahMigrationPlanList); slow {
				<-ctx.Done()
				return errors.New("client rate limiter Wait returned an error: rate: Wait(n=1) would exceed context deadline")
			}
			time.Sleep(100 * time.Millisecond)
			return nil
		}}
		var written bytes.Buffer
		ctx, cancel := context.WithCancel(log.IntoContext(t.Context(), zap.New(zap.WriteTo(&written))))
		defer cancel()
		registry := prometheus.NewRegistry()
		collector := telemetry.NewSnapshotCollector(registry, reader, nil)
		startSnapshotIn(t, ctx, collector)

		metrics := snapshotMetrics(t, registry)
		assertSnapshotMissing(t, metrics, 1)
		want := map[string][2]float64{
			"PtahSchema": {1, 0.1}, "PtahMigration": {1, 0.1}, "PtahSchemaPlan": {1, 0.1}, "PtahMigrationPlan": {1, 3},
		}
		if got := listDurations(metrics); !maps.Equal(got, want) {
			t.Fatalf("List durations = %v, want %v", got, want)
		}
		lines := logLines(t, written.String())
		wantLine := map[string]any{
			"level": "info", "logger": "telemetry-snapshot", "msg": "a List of the state reading ran out of its time budget",
			"kind": "PtahMigrationPlan", "elapsed": "3s", "budget": "3s",
		}
		if len(lines) != 1 || !maps.Equal(lines[0], wantLine) {
			t.Fatalf("log lines = %v, want only %v", lines, wantLine)
		}
	})
}
