package controller

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
)

// capturedStatusExecutor answers the one `migrations status` a history read
// runs with the document the pinned Ptah image printed for the runner harness,
// and fails a read that was meant to stop before its child.
type capturedStatusExecutor struct {
	t        *testing.T
	document string
	calls    int
}

func (e *capturedStatusExecutor) Execute(_ context.Context, spec runner.CommandSpec, stdout, _ io.Writer) (int, error) {
	e.t.Helper()
	e.calls++
	if e.document == "" {
		e.t.Fatalf("the read ran Ptah: %v", spec.Args)
	}
	_, _ = io.WriteString(stdout, e.document)
	return 0, nil
}

// engineHistoryRead is a history read of migration's claim, run through the
// runner against databaseURL under the engine the claim binds, with the
// captured status document as Ptah's answer where capture names one. It
// returns the frame the Job's Pod log carries.
func engineHistoryRead(
	t *testing.T, migration *operatorv1alpha1.PtahMigration, operation *operatorv1alpha1.MigrationOperationStatus,
	databaseURL, capture string,
) []byte {
	t.Helper()
	executor := &capturedStatusExecutor{t: t}
	if capture != "" {
		data, err := os.ReadFile(filepath.Join("..", "dataplane", "testdata", "runner-harness", "documents",
			"migrations-"+capture, "history-applied", "1-migrations-status.json"))
		if err != nil {
			t.Fatal(err)
		}
		executor.document = string(data)
	}
	result := runner.Run(context.Background(), runner.Config{
		Operation: runner.OperationMigrationHistory,
		Executor:  executor,
		Environment: []string{
			runner.EnvRunnerProtocolVersion + "=" + strconv.Itoa(runner.ProtocolVersion),
			runner.EnvOperationID + "=" + operation.ID,
			runner.EnvCoordinationDigest + "=" + operation.CoordinationDigest,
			runner.EnvDatabaseURL + "=" + databaseURL,
			runner.EnvExpectedDatabaseEngine + "=" + string(operation.Target.Engine),
			runner.EnvMigrationsDir + "=/source/migrations",
			runner.EnvTerminationGracePeriod + "=30",
		},
	})
	if (capture == "") != (executor.calls == 0) {
		t.Fatalf("the read ran Ptah %d times, want it to run only where it reads %q", executor.calls, capture)
	}
	return migrationFrame(t, result)
}

// engineMismatchRefusal is the error the runner writes for a history read of a
// MySQL URL under engine PostgreSQL, from runner.Run itself, so the words a row
// expects are the runner's.
func engineMismatchRefusal(t *testing.T) *runner.ResultError {
	t.Helper()
	migration := migrationFixture()
	migration.Status.ExecutionBinding = migrationExecutionBinding()
	migration.Status.Artifact = resolvedMigrationArtifact()
	operation := migrationClaim(t, migration, operatorv1alpha1.MigrationOperationHistory)
	result, err := runner.ParseResultFor(engineHistoryRead(t, migration, operation, "mysql://app:secret@db.example:3306/app", ""),
		runner.OperationMigrationHistory, operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result.Error == nil || result.Error.Code != runner.CodeTargetEngineMismatch {
		t.Fatalf("the runner answered %#v, want %s", result.Error, runner.CodeTargetEngineMismatch)
	}
	return result.Error
}

// targetEngineRead is a migration under engine whose history read is harvested
// on the next pass, at a 37-minute interval, the frame being what the runner
// wrote for databaseURL.
func targetEngineRead(
	t *testing.T, engine operatorv1alpha1.DatabaseEngine, databaseURL, capture string,
) (*MigrationReconciler, client.WithWatch, *operatorv1alpha1.PtahMigration, *operatorv1alpha1.MigrationOperationStatus) {
	t.Helper()
	migration := migrationFixture()
	migration.Spec.Target.Engine = engine
	migration.Spec.Interval = metav1.Duration{Duration: 37 * time.Minute}
	migration.Status.ExecutionBinding = migrationExecutionBinding()
	migration.Status.Artifact = resolvedMigrationArtifact()
	migration.Status.Phase = operatorv1alpha1.MigrationPhaseReading
	migration.Finalizers = []string{migrationOperationFinalizer}
	operation := migrationClaim(t, migration, operatorv1alpha1.MigrationOperationHistory)
	job, pod := terminalMigrationWorkload(migration, batchv1.JobComplete)
	frame := engineHistoryRead(t, migration, operation, databaseURL, capture)
	reconciler, api := fakeMigrationReconciler(t, staticLogs{content: frame}, migration, job, pod, verificationPolicyConfigMap())
	return reconciler, api, migration, operation
}

// A history read whose database URL reaches a server of another engine than
// spec.target.engine names stops the resource before Ptah runs, under the
// schema family's dialect rule: Blocked with the runner's code and words, no
// history and no plan, and the next read one interval away rather than a
// failure retry. The control rows are the reads the same rule admits, a MySQL
// or MariaDB URL under engine MySQL and a PostgreSQL URL under PostgreSQL: each
// runs Ptah and records the history the captured document holds.
func TestAHistoryReadOfAnotherEnginesServerStopsBlocked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		engine  operatorv1alpha1.DatabaseEngine
		url     string
		capture string
		says    string
	}{
		{
			name: "a MySQL URL under PostgreSQL", engine: operatorv1alpha1.DatabaseEnginePostgreSQL,
			url:  "mysql://app:secret@db.example:3306/app",
			says: `target_engine_mismatch: the database URL is a MySQL or MariaDB URL, and the target's engine is "PostgreSQL"`,
		},
		{
			name: "a PostgreSQL URL under MySQL", engine: operatorv1alpha1.DatabaseEngineMySQL,
			url:  "postgres://app:secret@db.example/app",
			says: `target_engine_mismatch: the database URL is a PostgreSQL URL, and the target's engine is "MySQL"`,
		},
		{name: "a MySQL URL under MySQL", engine: operatorv1alpha1.DatabaseEngineMySQL, url: "mysql://app:secret@db.example:3306/app", capture: "mysql"},
		{name: "a MariaDB URL under MySQL", engine: operatorv1alpha1.DatabaseEngineMySQL, url: "mariadb://app:secret@db.example:3306/app", capture: "mysql"},
		{name: "a PostgreSQL URL under PostgreSQL", engine: operatorv1alpha1.DatabaseEnginePostgreSQL, url: "postgres://app:secret@db.example/app", capture: "postgres"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reconciler, api, migration, _ := targetEngineRead(t, row.engine, row.url, row.capture)
			recorder := record.NewFakeRecorder(16)
			reconciler.Recorder = recorder
			if _, err := reconciler.Reconcile(context.Background(), migrationRequest(migration)); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			actual := readMigration(t, api, migration)
			blocked := meta.FindStatusCondition(actual.Status.Conditions, operatorv1alpha1.ConditionMigrationBlocked)
			if row.capture != "" {
				if actual.Status.History == nil || actual.Status.History.CurrentVersion != 3 {
					t.Fatalf("the read did not record the captured history: %#v", actual.Status.History)
				}
				if blocked != nil && blocked.Reason == string(operatorv1alpha1.ReasonTargetEngineMismatch) {
					t.Fatalf("Blocked = %#v for a URL of the target's engine", blocked)
				}
				return
			}
			plans := &operatorv1alpha1.PtahMigrationPlanList{}
			if err := api.List(context.Background(), plans); err != nil {
				t.Fatal(err)
			}
			if actual.Status.History != nil || actual.Status.Plan != nil || len(plans.Items) != 0 {
				t.Fatalf("the refused read was recorded: history %#v, plan %#v, %d plans", actual.Status.History, actual.Status.Plan, len(plans.Items))
			}
			if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.MigrationPhaseBlocked ||
				actual.Status.ObservedGeneration != migration.Generation {
				t.Fatalf("status after the refusal: phase %s, claim %#v, observed %d",
					actual.Status.Phase, actual.Status.ActiveOperation, actual.Status.ObservedGeneration)
			}
			// One interval from the read's end, on the reconciler's clock: a
			// failure retry would be minutes or seconds.
			want := reconciler.now().Add(37 * time.Minute)
			if next := actual.Status.NextReconciliationTime; next == nil || !next.Time.Equal(want) {
				t.Fatalf("NextReconciliationTime = %v, want %v", next, want)
			}
			for _, condition := range []struct {
				conditionType string
				status        metav1.ConditionStatus
				says          string
			}{
				{operatorv1alpha1.ConditionMigrationBlocked, metav1.ConditionTrue, row.says},
				{operatorv1alpha1.ConditionMigrationReady, metav1.ConditionFalse, "another engine than spec.target.engine names"},
				{operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionFalse, "Nothing runs until spec.target.engine"},
			} {
				found := meta.FindStatusCondition(actual.Status.Conditions, condition.conditionType)
				if found == nil || found.Status != condition.status || found.ObservedGeneration != migration.Generation ||
					found.Reason != string(operatorv1alpha1.ReasonTargetEngineMismatch) || !strings.Contains(found.Message, condition.says) {
					t.Fatalf("%s = %#v, want %s for TargetEngineMismatch saying %q", condition.conditionType, found, condition.status, condition.says)
				}
			}
			if reachable := meta.FindStatusCondition(actual.Status.Conditions, operatorv1alpha1.ConditionMigrationDatabaseReachable); reachable != nil {
				t.Fatalf("DatabaseReachable = %#v after a read that logged in nowhere", reachable)
			}
			event := <-recorder.Events
			if want := corev1.EventTypeWarning + " TargetEngineMismatch " + row.says; event != want {
				t.Fatalf("Event = %q, want %q", event, want)
			}

			// The next pass before the interval claims nothing: the same URL
			// would give the same answer.
			if _, err := reconciler.Reconcile(context.Background(), migrationRequest(actual)); err != nil {
				t.Fatalf("second Reconcile() error = %v", err)
			}
			again := readMigration(t, api, migration)
			if again.Status.ActiveOperation != nil {
				t.Fatalf("the pass before the interval claimed %#v", again.Status.ActiveOperation)
			}

			// A spec edit, such as the engine corrected, reads at once from
			// the source on.
			again.Generation++ // what the API server stamps on a spec edit
			if err := api.Update(context.Background(), again); err != nil {
				t.Fatal(err)
			}
			if _, err := reconciler.Reconcile(context.Background(), migrationRequest(again)); err != nil {
				t.Fatalf("Reconcile() after the edit error = %v", err)
			}
			edited := readMigration(t, api, migration)
			if claim := edited.Status.ActiveOperation; claim == nil || claim.Type != operatorv1alpha1.MigrationOperationResolve {
				t.Fatalf("the pass after a spec edit claimed %#v, want a Resolve", claim)
			}
		})
	}
}

// TestTheEngineMismatchReadingIsWhatTheReconcilerStores keeps
// testdata/migration-target-engine-mismatch.json to the migration a history
// read of a MySQL URL under engine PostgreSQL leaves. The wait rows in
// internal/operate and cmd/kubectl-ptah read their conditions from it.
// Condition transition times and the next read's time come from the clocks
// and are left out.
func TestTheEngineMismatchReadingIsWhatTheReconcilerStores(t *testing.T) {
	t.Parallel()
	reconciler, api, migration, _ := targetEngineRead(t, operatorv1alpha1.DatabaseEnginePostgreSQL,
		"mysql://app:secret@db.example:3306/app", "")
	reconciler.Recorder = record.NewFakeRecorder(16)
	if _, err := reconciler.Reconcile(context.Background(), migrationRequest(migration)); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	stored := readMigration(t, api, migration)
	if stored.Status.Phase != operatorv1alpha1.MigrationPhaseBlocked {
		t.Fatalf("the read did not stop: phase %s", stored.Status.Phase)
	}
	status := stored.Status.DeepCopy()
	for index := range status.Conditions {
		status.Conditions[index].LastTransitionTime = metav1.Time{}
	}
	status.NextReconciliationTime = nil
	status.Journal = nil
	keepReading(t, "migration-target-engine-mismatch.json", map[string]any{
		"apiVersion": operatorv1alpha1.GroupVersion.String(),
		"kind":       "PtahMigration",
		"metadata":   map[string]any{"namespace": stored.Namespace, "name": stored.Name, "generation": stored.Generation},
		"status":     status,
	})
}
