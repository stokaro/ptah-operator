package e2e

import (
	"fmt"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// lockWaitBound is how soon after a realm Lease comes free a claim waiting for
// it creates its Job. The claim asks every five seconds and needs two passes, one
// to record the epoch and one to dispatch, so this leaves room for a loaded
// cluster. The row's Lease has 300 seconds on it when the claim loses, and a
// claim that slept for what the Lease had left misses this by minutes.
const lockWaitBound = 60 * time.Second

// migrationLockWaitReported is an Apply claim that says it is waiting for the
// Lease named: Progressing True for WaitingForDatabaseLock.
func migrationLockWaitReported(migration *ptahv1alpha1.PtahMigration, lease string) bool {
	operation := migration.Status.ActiveOperation
	return operation != nil && operation.Type == ptahv1alpha1.MigrationOperationApply && operation.JobUID == "" &&
		conditionIs(migration.Status.Conditions, ptahv1alpha1.ConditionMigrationProgressing, metav1.ConditionTrue, "WaitingForDatabaseLock") &&
		strings.Contains(conditionMessage(migration.Status.Conditions, ptahv1alpha1.ConditionMigrationProgressing), lease)
}

// conditionMessage is the message of the condition of a type, empty with none.
func conditionMessage(conditions []metav1.Condition, conditionType string) string {
	for _, condition := range conditions {
		if condition.Type == conditionType {
			return condition.Message
		}
	}
	return ""
}

// leaseLastWrittenBy is when the API server recorded the last write a field
// manager made to a Lease. The instant comes from the same clock as a Job's
// creationTimestamp, so the two can be compared wherever the harness runs.
func leaseLastWrittenBy(lease *coordinationv1.Lease, manager string) (time.Time, error) {
	var written time.Time
	for _, entry := range lease.ManagedFields {
		if entry.Manager == manager && entry.Time != nil && entry.Time.After(written) {
			written = entry.Time.Time
		}
	}
	if written.IsZero() {
		return time.Time{}, fmt.Errorf("Lease %s records no write by %s", lease.Name, manager)
	}
	return written, nil
}

// jobCreatedPromptlyAfter refuses a Job created before the Lease it waited for
// came free, which would prove nothing about the wait, and one created past the
// bound.
func jobCreatedPromptlyAfter(job *batchv1.Job, free time.Time, bound time.Duration) error {
	created := job.CreationTimestamp.Time
	if created.IsZero() {
		return fmt.Errorf("Job %s has no creation time", job.Name)
	}
	// Both are whole seconds, so the same second is as good as after.
	if created.Before(free.Truncate(time.Second)) {
		return fmt.Errorf("Job %s was created at %s, before the Lease came free at %s", job.Name, created, free)
	}
	if waited := created.Sub(free); waited > bound {
		return fmt.Errorf("Job %s was created %s after the Lease came free, past the %s a claim that keeps asking takes", job.Name, waited, bound)
	}
	return nil
}

// lockWaitEngineSpelling is how the realm-Lease row spells its migration's
// engine. The MySQL phase spells it mysql against its MySQL server: until
// 0.2.21 the operator ran only the two names the API declares and stopped such
// a resource Blocked with UnsupportedEngine, and this is the PtahMigration that
// carries a MySQL-family spelling to InSync on a cluster. The PostgreSQL phase
// keeps the declared name, since the ConfigMap rows carry postgres.
func lockWaitEngineSpelling(engine migrationEngine) string {
	if engine.name == "mysql" {
		return "mysql"
	}
	return engine.kind
}

// spellTargetEngine is the edit that writes engine into a migration
// document's target.
func spellTargetEngine(engine string) func(spec map[string]any) {
	return func(spec map[string]any) {
		spec["target"].(map[string]any)["engine"] = engine
	}
}

// spelledMigrationApplied holds the reading the realm-Lease row settled on to
// what its engine spelling claims: the resource is InSync and still spelled as
// it was written, and the run its status records is the Apply Job the row
// dated, which applied. A PtahMigration's status names no engine, unlike a
// PtahSchema's status.target.engine, so the run is the evidence that the
// spelling ran.
func spelledMigrationApplied(migration *ptahv1alpha1.PtahMigration, spelling string, job types.UID) error {
	if engine := string(migration.Spec.Target.Engine); engine != spelling {
		return fmt.Errorf("%s is spelled %q, not %q", migration.Name, engine, spelling)
	}
	if migration.Status.Phase != ptahv1alpha1.MigrationPhaseInSync {
		return fmt.Errorf("%s is %s, not InSync", migration.Name, migration.Status.Phase)
	}
	switch run := migration.Status.LastRun; {
	case run == nil:
		return fmt.Errorf("%s records no run", migration.Name)
	case run.JobUID != job:
		return fmt.Errorf("%s records the run of Job %s %s, not the Apply Job %s", migration.Name, run.JobName, run.JobUID, job)
	case run.Outcome != ptahv1alpha1.MigrationRunOutcomeApplied:
		return fmt.Errorf("%s records its run as %s, not Applied", migration.Name, run.Outcome)
	}
	return nil
}
