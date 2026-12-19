package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/telemetry"
)

const operationsGuide = "docs/site/src/content/docs/use/operations.md"

// documentedSeries matches a metric named with its bare label set, which is
// how the guide declares one. A matcher written with a value, such as
// `ptah_operator_applies_total{outcome="uncertain"}`, is prose about one
// series rather than a declaration of the labels, and the quote excludes it.
var documentedSeries = regexp.MustCompile("`(ptah_operator_[a-z_]+)\\{([a-z,]*)\\}`")

// The guide is what an operator writes alerts from, so a label it names has to
// be a label the operator emits.
//
// Both halves matter. A documented label the collectors do not carry sends a
// reader to write a query that matches nothing; a label the collectors carry
// and the guide omits is a dimension nobody knows to split by, which is how
// the migration family went unnoticed in the apply counter for as long as it
// did.
func TestTheDocumentedMetricsAreTheOnesTheOperatorEmits(t *testing.T) {
	t.Parallel()
	emitted := emittedSeriesLabels(t)
	guide := string(readOperationsGuide(t))
	documented := make(map[string][]string)
	for _, match := range documentedSeries.FindAllStringSubmatch(guide, -1) {
		labels := strings.Split(match[2], ",")
		sort.Strings(labels)
		documented[match[1]] = labels
	}
	if len(documented) == 0 {
		t.Fatalf("%s documents no metric, so this check would pass over nothing", operationsGuide)
	}
	for name, labels := range documented {
		actual, found := emitted[name]
		if !found {
			t.Errorf("%s documents %q, which the operator does not register", operationsGuide, name)
			continue
		}
		if strings.Join(actual, ",") != strings.Join(labels, ",") {
			t.Errorf("%s documents %q with labels %v, and it carries %v",
				operationsGuide, name, labels, actual)
		}
	}
	for name := range emitted {
		if _, found := documented[name]; !found {
			t.Errorf("the operator registers %q, which %s does not document", name, operationsGuide)
		}
	}
}

// emittedSeriesLabels observes one sample on every collector and reads the
// label names back out of the registry, so the answer comes from the
// collectors rather than from a list restated here.
func emittedSeriesLabels(t *testing.T) map[string][]string {
	t.Helper()
	registry := prometheus.NewRegistry()
	metrics := telemetry.New(registry)
	metrics.ObserveReconciliation(telemetry.FamilySchema, telemetry.ReconciliationSucceeded)
	metrics.ObserveDrift(operatorv1alpha1.DatabaseEnginePostgreSQL, telemetry.DriftInSync)
	metrics.ObservePlan(telemetry.FamilySchema, operatorv1alpha1.DatabaseEnginePostgreSQL, telemetry.PlanDestructive)
	metrics.ObserveApproval(telemetry.FamilyMigration, telemetry.ApprovalAccepted)
	metrics.ObserveApply(telemetry.FamilyMigration, telemetry.ApplyUncertain)
	metrics.ObserveOperation(telemetry.FamilyMigration, telemetry.OperationHistory,
		telemetry.OperationSucceeded, time.Second)
	metrics.ObserveFailure(telemetry.FamilyMigration, telemetry.FailureStageHistory, telemetry.FailureOperation)
	// The unresolved gauges register separately, and a check that gathered
	// only the counters would let them ship undocumented -- which is the one
	// thing this test exists to refuse.
	telemetry.NewUnresolvedCollector(registry, syncedTestView{}, time.Now)
	// The state gauges too, from a fleet that has something in every one, and
	// the certificate collector once with a certificate it can read and once
	// with one it cannot, so both of its series are gathered.
	telemetry.NewStateCollector(registry, stateTestView{}, time.Now)
	telemetry.NewPlanStoreCollector(registry, planTestView{})
	telemetry.NewCertificateCollector(registry, writeTestCertificate(t))
	missingCertificate := prometheus.NewRegistry()
	telemetry.NewCertificateCollector(missingCertificate, filepath.Join(t.TempDir(), "absent.crt"))
	failures, err := missingCertificate.Gather()
	if err != nil {
		t.Fatalf("gather the certificate collector without a certificate: %v", err)
	}

	gathered, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather the operator collectors: %v", err)
	}
	gathered = append(gathered, failures...)
	// How long each List of the leader's reading took belongs to the reading
	// itself, so it comes from a snapshot collector that read once as leader.
	// That reading is of an empty fleet and leaves out series the views above
	// fill, so it adds only the families no collector above registered.
	registered := make(map[string]bool, len(gathered))
	for _, family := range gathered {
		registered[family.GetName()] = true
	}
	for _, family := range leaderSnapshotFamilies(t) {
		if !registered[family.GetName()] {
			gathered = append(gathered, family)
		}
	}
	emitted := make(map[string][]string, len(gathered))
	for _, family := range gathered {
		var labels []string
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				labels = append(labels, label.GetName())
			}
			break
		}
		sort.Strings(labels)
		emitted[family.GetName()] = labels
	}
	if len(emitted) == 0 {
		t.Fatal("no collector was gathered, so this check would pass over nothing")
	}
	return emitted
}

// leaderSnapshotFamilies is what a snapshot collector publishes once it has
// read as leader.
func leaderSnapshotFamilies(t *testing.T) []*dto.MetricFamily {
	t.Helper()
	registry := prometheus.NewRegistry()
	collector := telemetry.NewSnapshotCollector(registry, emptyListReader{}, time.Now)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- collector.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		families, err := registry.Gather()
		if err != nil {
			t.Fatalf("gather the snapshot collector: %v", err)
		}
		for _, family := range families {
			if family.GetName() == "ptah_operator_unresolved_view_synced" && family.GetMetric()[0].GetGauge().GetValue() == 1 {
				return families
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the snapshot collector never read as leader, so the families of its reading were not gathered")
	return nil
}

// emptyListReader answers every List with nothing.
type emptyListReader struct{ client.Reader }

func (emptyListReader) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return nil
}

func readOperationsGuide(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(repositoryRoot(t), operationsGuide)
	content, err := os.ReadFile(path) //nolint:gosec // A path this test built from the repository root.
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return content
}

// syncedTestView reports one record in each family, so every series the
// unresolved collector can emit is present in the gather above.
type syncedTestView struct{}

func (syncedTestView) Synced() bool { return true }

func (syncedTestView) UnresolvedSchemas(context.Context) ([]time.Time, error) {
	return []time.Time{time.Now().Add(-time.Hour)}, nil
}

func (syncedTestView) UnresolvedMigrations(context.Context) ([]time.Time, error) {
	return []time.Time{time.Now().Add(-time.Hour)}, nil
}

// stateTestView is a fleet with a resource in every state the state gauges
// report: one schema overdue with an operation in flight and a lock release
// owed, and one migration with an Apply in flight.
type stateTestView struct{}

func (stateTestView) Synced() bool { return true }

func (stateTestView) ListSchemas(context.Context) ([]operatorv1alpha1.PtahSchema, error) {
	past := metav1.NewTime(time.Now().Add(-time.Hour))
	return []operatorv1alpha1.PtahSchema{{Status: operatorv1alpha1.PtahSchemaStatus{
		Phase:                  "Observing",
		NextReconciliationTime: &past,
		BlockedSince:           &past,
		ActiveOperation:        &operatorv1alpha1.ActiveOperationStatus{Type: "Observe", StartedAt: past},
		PendingLockRelease:     &operatorv1alpha1.TargetLockReleaseStatus{OperationID: "owed"},
	}}}, nil
}

func (stateTestView) ListMigrations(context.Context) ([]operatorv1alpha1.PtahMigration, error) {
	past := metav1.NewTime(time.Now().Add(-time.Hour))
	return []operatorv1alpha1.PtahMigration{{Status: operatorv1alpha1.PtahMigrationStatus{
		Phase:           "Applying",
		ActiveOperation: &operatorv1alpha1.MigrationOperationStatus{Type: "Apply", StartedAt: past},
	}}}, nil
}

// planTestView is a store with one plan of each family.
type planTestView struct{}

func (planTestView) Synced() bool { return true }

func (planTestView) ListSchemaPlans(context.Context) ([]operatorv1alpha1.PtahSchemaPlan, error) {
	return []operatorv1alpha1.PtahSchemaPlan{{Spec: operatorv1alpha1.PtahSchemaPlanSpec{Size: 1}}}, nil
}

func (planTestView) ListMigrationPlans(context.Context) ([]operatorv1alpha1.PtahMigrationPlan, error) {
	return []operatorv1alpha1.PtahMigrationPlan{{}}, nil
}

// writeTestCertificate writes a self-signed certificate the certificate
// collector can read, and returns its path.
func writeTestCertificate(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "webhook"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tls.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
