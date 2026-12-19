package telemetry

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// snapshotReadTimeout leaves room in the qualification profile's four-second
// scrape timeout for encoding and transport. All four lists share this budget.
const snapshotReadTimeout = 3 * time.Second

// snapshotListBuckets resolve a List's duration up to the shared budget, which a
// List outlives only by the time it takes to notice that its context ended.
var snapshotListBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 1.5, 2, 2.5, 3}

type viewLifetime struct{ ctx context.Context }

// SnapshotCollector reads current API state once per leader scrape and shares
// it across the unresolved, resource-state and plan-store collectors. A warm
// informer cache can keep answering after its API access has failed; it cannot
// establish whether the state behind these alerts is still readable.
//
// The reader must be the manager's APIReader, not its cached client. Lists do
// not request resourceVersion=0: an arbitrarily stale API cache is not enough.
// The four kinds are not an atomic cross-kind snapshot. Any failed list rejects
// the entire reading, so no other gauge presents a partial census as complete.
// Plan chunks and ConfigMap payloads are never listed.
//
// Each List's duration is recorded by kind, and a reading that runs out of its
// budget logs each List that did, so a missed budget says where the time went.
type SnapshotCollector struct {
	reader       client.Reader
	lifetime     atomic.Pointer[viewLifetime]
	mutex        sync.Mutex
	view         stateSnapshot
	listDuration *prometheus.HistogramVec
	children     []prometheus.Collector
}

// NewSnapshotCollector registers the state metrics as one collection. Add the
// returned collector to the manager as a leader-elected Runnable as well.
func NewSnapshotCollector(registerer prometheus.Registerer, reader client.Reader, now func() time.Time) *SnapshotCollector {
	c := &SnapshotCollector{reader: reader}
	c.listDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "ptah_operator",
		Name:      "unresolved_view_list_duration_seconds",
		Help:      "Duration of each List the leader's state reading makes, by kind, including a List the shared three-second budget cut short.",
		Buckets:   snapshotListBuckets,
	}, []string{"kind"})
	c.children = []prometheus.Collector{
		NewUnresolvedCollector(nil, &c.view, now),
		NewStateCollector(nil, &c.view, now),
		NewPlanStoreCollector(nil, &c.view),
		c.listDuration,
	}
	if registerer != nil {
		registerer.MustRegister(c)
	}
	return c
}

// NeedLeaderElection keeps a healthy follower from hiding a lost leader scrape.
func (*SnapshotCollector) NeedLeaderElection() bool { return true }

// Start permits reads only for this leadership lifetime. Cancellation also
// cancels an in-progress API read and prevents an old leader publishing counts.
func (c *SnapshotCollector) Start(ctx context.Context) error {
	lifetime := &viewLifetime{ctx: ctx}
	if !c.lifetime.CompareAndSwap(nil, lifetime) {
		return errors.New("the telemetry view is already running")
	}
	defer c.lifetime.CompareAndSwap(lifetime, nil)
	<-ctx.Done()
	return nil
}

func (c *SnapshotCollector) Describe(into chan<- *prometheus.Desc) {
	for _, child := range c.children {
		child.Describe(into)
	}
}

func (c *SnapshotCollector) Collect(into chan<- prometheus.Metric) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.view = stateSnapshot{}
	lifetime := c.lifetime.Load()
	if lifetime != nil && lifetime.ctx.Err() == nil {
		c.read(lifetime.ctx)
	}
	for _, child := range c.children {
		child.Collect(into)
	}
	// Do not retain full resources between scrapes.
	c.view = stateSnapshot{}
}

// snapshotList is one of the four Lists a reading makes.
type snapshotList struct {
	kind string
	list client.ObjectList
}

// listResult is what one List came back with, and when.
type listResult struct {
	kind    string
	elapsed time.Duration
	err     error
	ranOut  bool
}

// read makes the four Lists of one reading into c.view, records how long each
// took, and logs each one the shared budget cut short. It holds c.mutex.
func (c *SnapshotCollector) read(lifetime context.Context) {
	ctx, cancel := context.WithTimeout(lifetime, snapshotReadTimeout)
	defer cancel()
	c.view.active = true
	// The kinds are independent. Read all four within the same deadline
	// instead of adding their API latencies, which can discard a healthy
	// reading even when every individual request fits the scrape budget.
	lists := []snapshotList{
		{kind: "PtahSchema", list: &c.view.schemas},
		{kind: "PtahMigration", list: &c.view.migrations},
		{kind: "PtahSchemaPlan", list: &c.view.schemaPlans},
		{kind: "PtahMigrationPlan", list: &c.view.migrationPlans},
	}
	reads := make(chan listResult, len(lists))
	for _, list := range lists {
		go func() {
			started := time.Now()
			err := c.reader.List(ctx, list.list)
			// A List that fails once the budget is spent ran out of time,
			// whatever error it reports: client-go's rate limiter, for one,
			// answers a deadline it cannot meet with an error of its own.
			ranOut := err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)
			reads <- listResult{kind: list.kind, elapsed: time.Since(started), err: err, ranOut: ranOut}
		}()
	}
	results := make([]listResult, 0, len(lists))
	for range lists {
		result := <-reads
		if c.view.err == nil {
			c.view.err = result.err
		}
		results = append(results, result)
	}
	c.view.active = lifetime.Err() == nil
	if !c.view.active {
		// A leader that lost its lease publishes nothing from this reading.
		return
	}
	logger := log.FromContext(lifetime).WithName("telemetry-snapshot")
	for _, result := range results {
		c.listDuration.WithLabelValues(result.kind).Observe(result.elapsed.Seconds())
		if result.ranOut {
			logger.Info("a List of the state reading ran out of its time budget",
				"kind", result.kind, "elapsed", result.elapsed.String(), "budget", snapshotReadTimeout.String())
		}
	}
}

type stateSnapshot struct {
	active         bool
	err            error
	schemas        operatorv1alpha1.PtahSchemaList
	migrations     operatorv1alpha1.PtahMigrationList
	schemaPlans    operatorv1alpha1.PtahSchemaPlanList
	migrationPlans operatorv1alpha1.PtahMigrationPlanList
}

func (v *stateSnapshot) Synced() bool { return v.active }

func (v *stateSnapshot) UnresolvedSchemas(context.Context) ([]time.Time, error) {
	return UnresolvedSchemaRecords(v.schemas.Items), v.err
}

func (v *stateSnapshot) UnresolvedMigrations(context.Context) ([]time.Time, error) {
	return UnresolvedMigrationRecords(v.migrations.Items), v.err
}

func (v *stateSnapshot) ListSchemas(context.Context) ([]operatorv1alpha1.PtahSchema, error) {
	return v.schemas.Items, v.err
}

func (v *stateSnapshot) ListMigrations(context.Context) ([]operatorv1alpha1.PtahMigration, error) {
	return v.migrations.Items, v.err
}

func (v *stateSnapshot) ListSchemaPlans(context.Context) ([]operatorv1alpha1.PtahSchemaPlan, error) {
	return v.schemaPlans.Items, v.err
}

func (v *stateSnapshot) ListMigrationPlans(context.Context) ([]operatorv1alpha1.PtahMigrationPlan, error) {
	return v.migrationPlans.Items, v.err
}
