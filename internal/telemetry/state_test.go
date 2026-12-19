package telemetry_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/telemetry"
)

// stateView is a view whose resources a test controls.
type stateView struct {
	synced     bool
	schemas    []operatorv1alpha1.PtahSchema
	migrations []operatorv1alpha1.PtahMigration
	err        error
}

func (v stateView) Synced() bool { return v.synced }

func (v stateView) ListSchemas(context.Context) ([]operatorv1alpha1.PtahSchema, error) {
	return v.schemas, v.err
}

func (v stateView) ListMigrations(context.Context) ([]operatorv1alpha1.PtahMigration, error) {
	return v.migrations, v.err
}

func gatherRegistry(t *testing.T, register func(*prometheus.Registry)) string {
	t.Helper()
	registry := prometheus.NewRegistry()
	register(registry)
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var out strings.Builder
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			out.WriteString(family.GetName())
			for _, label := range metric.GetLabel() {
				out.WriteString("{" + label.GetName() + "=" + label.GetValue() + "}")
			}
			switch {
			case metric.GetGauge() != nil:
				out.WriteString(" " + formatValue(metric.GetGauge().GetValue()))
			case metric.GetCounter() != nil:
				out.WriteString(" " + formatValue(metric.GetCounter().GetValue()))
			}
			out.WriteString("\n")
		}
	}
	return out.String()
}

func gatherState(t *testing.T, view telemetry.StateView) string {
	t.Helper()
	return gatherRegistry(t, func(registry *prometheus.Registry) {
		telemetry.NewStateCollector(registry, view, func() time.Time { return collectorNow })
	})
}

// minutesBefore dates a fixture distinctly from the collector's clock, so a
// comparison between the two instants measures something.
func minutesBefore(minutes int) *metav1.Time {
	at := metav1.NewTime(collectorNow.Add(-time.Duration(minutes) * time.Minute))
	return &at
}

// A view that has not caught up, or one whose read failed, publishes no state
// at all: an empty list would read as a fleet with nothing overdue.
func TestTheStateGaugesAreAbsentUntilTheViewCanBeRead(t *testing.T) {
	t.Parallel()
	for name, view := range map[string]stateView{
		"unsynchronized": {synced: false, schemas: []operatorv1alpha1.PtahSchema{{}}},
		"read failed":    {synced: true, err: errors.New("boom")},
	} {
		if out := gatherState(t, view); out != "" {
			t.Errorf("%s: the scrape published state:\n%s", name, out)
		}
	}
}

func TestTheStateGaugesReportTheFleetAsItIs(t *testing.T) {
	t.Parallel()
	schemas := []operatorv1alpha1.PtahSchema{
		// In sync and due in the future: counted, not overdue.
		{Status: operatorv1alpha1.PtahSchemaStatus{Phase: "InSync", NextReconciliationTime: minutesBefore(-5)}},
		// Seven minutes past its own next reconciliation, with an Observe in
		// flight for twelve.
		{Status: operatorv1alpha1.PtahSchemaStatus{
			Phase: "Observing", NextReconciliationTime: minutesBefore(7),
			ActiveOperation: &operatorv1alpha1.ActiveOperationStatus{Type: "Observe", StartedAt: *minutesBefore(12)},
		}},
		// Suspended: past its time, and not overdue, because nothing is due.
		{
			Spec:   operatorv1alpha1.PtahSchemaSpec{Suspend: true},
			Status: operatorv1alpha1.PtahSchemaStatus{Phase: "Suspended", NextReconciliationTime: minutesBefore(60)},
		},
		// Never reconciled: no phase yet.
		{},
		// A Resolve whose Job could not be built an hour ago, which waits for
		// its retry. The claim stays in status and is not an operation in flight.
		{Status: operatorv1alpha1.PtahSchemaStatus{
			Phase:           "Failed",
			ActiveOperation: &operatorv1alpha1.ActiveOperationStatus{Type: "Resolve", StartedAt: *minutesBefore(60)},
		}},
		// A proof whose target moved, which waits for a person between attempts.
		// Its claim is no more in flight than the one above.
		{Status: operatorv1alpha1.PtahSchemaStatus{
			Phase:              "Blocked",
			PendingObservation: &operatorv1alpha1.PendingObservationStatus{},
			ActiveOperation:    &operatorv1alpha1.ActiveOperationStatus{Type: "Plan", StartedAt: *minutesBefore(60)},
		}},
	}
	migrations := []operatorv1alpha1.PtahMigration{
		{Status: operatorv1alpha1.PtahMigrationStatus{
			Phase:              "Applying",
			ActiveOperation:    &operatorv1alpha1.MigrationOperationStatus{Type: "Apply", StartedAt: *minutesBefore(3)},
			PendingLockRelease: &operatorv1alpha1.TargetLockReleaseStatus{OperationID: "released-later"},
		}},
		{Status: operatorv1alpha1.PtahMigrationStatus{
			Phase:           "Applying",
			ActiveOperation: &operatorv1alpha1.MigrationOperationStatus{Type: "Apply", StartedAt: *minutesBefore(9)},
		}},
	}
	out := gatherState(t, stateView{synced: true, schemas: schemas, migrations: migrations})
	for _, want := range []string{
		"ptah_operator_resources{family=schema}{phase=InSync} 1",
		"ptah_operator_resources{family=schema}{phase=Observing} 1",
		"ptah_operator_resources{family=schema}{phase=Suspended} 1",
		"ptah_operator_resources{family=schema}{phase=Unset} 1",
		"ptah_operator_resources{family=schema}{phase=Failed} 1",
		"ptah_operator_resources{family=migration}{phase=Applying} 2",
		"ptah_operator_overdue_resources{family=schema} 1",
		"ptah_operator_overdue_seconds{family=schema} 420",
		"ptah_operator_overdue_resources{family=migration} 0",
		"ptah_operator_active_operations{family=schema}{operation=Observe} 1",
		"ptah_operator_active_operation_seconds{family=schema}{operation=Observe} 720",
		"ptah_operator_active_operations{family=migration}{operation=Apply} 2",
		"ptah_operator_active_operation_seconds{family=migration}{operation=Apply} 540",
		"ptah_operator_pending_lock_releases{family=migration} 1",
		"ptah_operator_pending_lock_releases{family=schema} 0",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("the scrape does not carry %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "{operation=Resolve}") || strings.Contains(out, "{operation=Plan}") {
		t.Errorf("a failed attempt waiting for its retry was published as in flight:\n%s", out)
	}
	// No overdue migration, so no age for one: zero would read as "one is due
	// this instant".
	if strings.Contains(out, "ptah_operator_overdue_seconds{family=migration}") {
		t.Errorf("an age was published for a family with nothing overdue:\n%s", out)
	}
}

// The blocked age is read from status.blockedSince, not from the phase: a
// blocked resource spends part of every interval in the read it repeats, and
// its age has to run on through that read (#1160).
func TestTheBlockedAgeIsTheOldestBlockOfAFamily(t *testing.T) {
	t.Parallel()
	schemas := []operatorv1alpha1.PtahSchema{
		// Blocked for thirty minutes and part-way through its interval read,
		// so the phase no longer says Blocked.
		{Status: operatorv1alpha1.PtahSchemaStatus{
			Phase: "Resolving", BlockedSince: minutesBefore(30),
			ActiveOperation: &operatorv1alpha1.ActiveOperationStatus{Type: "Resolve", StartedAt: *minutesBefore(1)},
		}},
		// Blocked for ten minutes: younger, so not the age.
		{Status: operatorv1alpha1.PtahSchemaStatus{Phase: "Blocked", BlockedSince: minutesBefore(10)}},
		// Suspended with an older date: a person stopped it, and nothing waits.
		{
			Spec:   operatorv1alpha1.PtahSchemaSpec{Suspend: true},
			Status: operatorv1alpha1.PtahSchemaStatus{Phase: "Blocked", BlockedSince: minutesBefore(90)},
		},
		// Blocked by apply: Never, which the controller does not date.
		{Status: operatorv1alpha1.PtahSchemaStatus{Phase: "Blocked"}},
	}
	migrations := []operatorv1alpha1.PtahMigration{
		{Status: operatorv1alpha1.PtahMigrationStatus{Phase: "Blocked"}},
		{Status: operatorv1alpha1.PtahMigrationStatus{Phase: "InSync"}},
	}
	out := gatherState(t, stateView{synced: true, schemas: schemas, migrations: migrations})
	if want := "ptah_operator_blocked_seconds{family=schema} 1800\n"; !strings.Contains(out, want) {
		t.Errorf("the scrape does not carry %q:\n%s", want, out)
	}
	// No migration carries a date, so no age for one: zero would read as "one
	// was blocked this instant", and a phase of Blocked does not count.
	if strings.Contains(out, "ptah_operator_blocked_seconds{family=migration}") {
		t.Errorf("an age was published for a family with nothing dated:\n%s", out)
	}
	out = gatherState(t, stateView{synced: true, migrations: []operatorv1alpha1.PtahMigration{
		{Status: operatorv1alpha1.PtahMigrationStatus{Phase: "Reading", BlockedSince: minutesBefore(5)}},
	}})
	if want := "ptah_operator_blocked_seconds{family=migration} 300\n"; !strings.Contains(out, want) {
		t.Errorf("the scrape does not carry %q:\n%s", want, out)
	}
}

// A date the stored status no longer explains is not counted. A manager that
// does not know the field leaves it on a resource it moves on, as a 0.2.15
// replica that still leads during a rollout does, and a schema Blocked under
// apply: Never by its own destructive-change policy waits for nobody (#1160).
func TestTheBlockedAgeCountsOnlyADateItsStatusStillExplains(t *testing.T) {
	t.Parallel()
	ready := func(reason operatorv1alpha1.ConditionReason) []metav1.Condition {
		return []metav1.Condition{{Type: operatorv1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: string(reason)}}
	}
	never := operatorv1alpha1.PtahSchemaSpec{Policy: operatorv1alpha1.ReconciliationPolicy{Apply: operatorv1alpha1.ApplyPolicyNever}}
	schemas := []operatorv1alpha1.PtahSchema{
		// Moved to InSync by a manager that kept the date it did not know.
		{Status: operatorv1alpha1.PtahSchemaStatus{Phase: "InSync", BlockedSince: minutesBefore(120)}},
		// Waiting for an approval: a person is asked, nobody is blocked.
		{Status: operatorv1alpha1.PtahSchemaStatus{Phase: "AwaitingApproval", BlockedSince: minutesBefore(110)}},
		// Blocked under Never by the destructive-change policy, as each place
		// that writes it names it.
		{Spec: never, Status: operatorv1alpha1.PtahSchemaStatus{Phase: "Blocked", BlockedSince: minutesBefore(100), Conditions: ready(operatorv1alpha1.ReasonPolicyBlocked)}},
		{Spec: never, Status: operatorv1alpha1.PtahSchemaStatus{Phase: "Blocked", BlockedSince: minutesBefore(95), Conditions: ready(operatorv1alpha1.ReasonDestructiveChangesDisabled)}},
		// Blocked under Never by a read fault: still a block.
		{Spec: never, Status: operatorv1alpha1.PtahSchemaStatus{Phase: "Blocked", BlockedSince: minutesBefore(20), Conditions: ready(operatorv1alpha1.ReasonPolicyRefused)}},
	}
	migrations := []operatorv1alpha1.PtahMigration{
		// A history read that found nothing blocking, and the plan it wrote.
		{Status: operatorv1alpha1.PtahMigrationStatus{Phase: "Planning", BlockedSince: minutesBefore(60)}},
		{Status: operatorv1alpha1.PtahMigrationStatus{Phase: "AwaitingApproval", BlockedSince: minutesBefore(50)}},
	}
	out := gatherState(t, stateView{synced: true, schemas: schemas, migrations: migrations})
	if want := "ptah_operator_blocked_seconds{family=schema} 1200\n"; !strings.Contains(out, want) {
		t.Errorf("the scrape does not carry %q:\n%s", want, out)
	}
	if strings.Contains(out, "ptah_operator_blocked_seconds{family=migration}") {
		t.Errorf("an age was published for migrations whose statuses are settled:\n%s", out)
	}
}

func TestTheCertificateExpiryIsTheCertificatesOwn(t *testing.T) {
	t.Parallel()
	notAfter := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "tls.crt")
	writeCertificate(t, path, notAfter)
	out := gatherRegistry(t, func(registry *prometheus.Registry) {
		telemetry.NewCertificateCollector(registry, path)
	})
	if want := "ptah_operator_webhook_certificate_expiry_timestamp_seconds " + formatValue(float64(notAfter.Unix())); !strings.Contains(out, want) {
		t.Fatalf("the scrape does not carry %q:\n%s", want, out)
	}

	missing := gatherRegistry(t, func(registry *prometheus.Registry) {
		telemetry.NewCertificateCollector(registry, filepath.Join(t.TempDir(), "absent.crt"))
	})
	if strings.Contains(missing, "expiry_timestamp_seconds") ||
		!strings.Contains(missing, "ptah_operator_webhook_certificate_read_failures_total 1") {
		t.Fatalf("an unreadable certificate was not reported as a failure:\n%s", missing)
	}
}

func writeCertificate(t *testing.T, path string, notAfter time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "webhook"},
		NotBefore:    notAfter.Add(-24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A schema's read tried again keeps its claim and phase, as a migration's does,
// and waits for the deadline its retry wrote on nextReconciliationTime. The wait
// is not an operation in flight, and the attempt after it is aged from the
// deadline. A first attempt is aged from its start whatever the deadline says.
func TestSchemaRetryWaitIsNotAnOperationInFlight(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		attempt    int32
		delay      time.Duration
		dispatched bool
		// wantAge is the published age in seconds, or "" for no operation.
		wantAge string
	}{
		{name: "future", attempt: 2, delay: time.Minute},
		{name: "due", attempt: 2, delay: 0, wantAge: "0"},
		{name: "overdue", attempt: 2, delay: -30 * time.Second, wantAge: "30"},
		{name: "dispatched retry", attempt: 3, delay: -30 * time.Second, dispatched: true, wantAge: "30"},
		{name: "a first attempt is aged from its start", attempt: 1, delay: time.Minute, wantAge: "600"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deadline := metav1.NewTime(collectorNow.Add(tt.delay))
			active := &operatorv1alpha1.ActiveOperationStatus{
				Type: operatorv1alpha1.OperationObserve, StartedAt: *minutesBefore(10), Attempt: tt.attempt,
			}
			if tt.dispatched {
				active.JobUID = "retry-job"
			}
			out := gatherState(t, stateView{synced: true, schemas: []operatorv1alpha1.PtahSchema{{Status: operatorv1alpha1.PtahSchemaStatus{
				Phase: operatorv1alpha1.PhaseObserving, NextReconciliationTime: &deadline, ActiveOperation: active,
			}}}})
			labels := "{family=schema}{operation=Observe}"
			if tt.wantAge == "" {
				if strings.Contains(out, labels) {
					t.Fatalf("deferred retry published as in flight:\n%s", out)
				}
				return
			}
			for _, want := range []string{"ptah_operator_active_operations" + labels + " 1\n", "ptah_operator_active_operation_seconds" + labels + " " + tt.wantAge + "\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q:\n%s", want, out)
				}
			}
		})
	}
}

// A migration retains its claim and phase while a read-only retry is deferred.
// Its age starts when dispatch becomes eligible, including after dispatch.
func TestMigrationRetryWaitIsNotAnOperationInFlight(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name       string
		delay      time.Duration
		dispatched bool
		apply      bool
		wantAge    string
	}{
		{name: "future", delay: time.Minute},
		{name: "due", delay: 0, wantAge: "0"},
		{name: "overdue", delay: -30 * time.Second, wantAge: "30"},
		{name: "dispatched retry", delay: -30 * time.Second, dispatched: true, wantAge: "30"},
		{name: "Apply cannot hide behind a read-only retry", delay: time.Minute, apply: true, wantAge: "600"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			operation := operatorv1alpha1.MigrationOperationResolve
			if tt.apply {
				operation = operatorv1alpha1.MigrationOperationApply
			}
			deadline := metav1.NewTime(collectorNow.Add(tt.delay))
			active := &operatorv1alpha1.MigrationOperationStatus{Type: operation, StartedAt: *minutesBefore(10), RetryNotBefore: &deadline}
			if tt.dispatched {
				active.JobUID = "retry-job"
			}
			out := gatherState(t, stateView{synced: true, migrations: []operatorv1alpha1.PtahMigration{{Status: operatorv1alpha1.PtahMigrationStatus{
				Phase: operatorv1alpha1.MigrationPhaseResolving, ActiveOperation: active,
			}}}})
			labels := "{family=migration}{operation=" + string(operation) + "}"
			if tt.wantAge == "" {
				if strings.Contains(out, labels) {
					t.Fatalf("deferred retry published as in flight:\n%s", out)
				}
				return
			}
			for _, want := range []string{"ptah_operator_active_operations" + labels + " 1\n", "ptah_operator_active_operation_seconds" + labels + " " + tt.wantAge + "\n"} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q:\n%s", want, out)
				}
			}
		})
	}
}
