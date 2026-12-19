package controller

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/workload"
)

// A History claim asks for the drift check for the reviewer only for a
// resource that declares a check, and only when no published plan the current
// evidence supports exists, so the read can publish a new one. A read that
// would confirm the existing plan replays nothing.
func TestAHistoryClaimAsksForTheDriftCheckOnlyWhereTheReadCanPublishAPlan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		checked    bool
		noPlan     bool
		moved      bool
		unresolved bool
		// released is a History Job of this resource that an earlier claim let
		// go of, in the state given; empty is none. other puts it under
		// another resource's name.
		released batchv1.JobConditionType
		running  bool
		other    bool
		asks     bool
	}{
		{name: "a check and no plan", checked: true, noPlan: true, asks: true},
		{name: "a check and a plan whose history moved", checked: true, moved: true, asks: true},
		{name: "a check and a plan the evidence supports", checked: true},
		{name: "no check and no plan", noPlan: true},
		{name: "a check, no plan and an unresolved run", checked: true, noPlan: true, unresolved: true},
		{name: "a check, no plan and a released History Job still running", checked: true, noPlan: true, running: true},
		{name: "a check, no plan and a released History Job that failed", checked: true, noPlan: true, released: batchv1.JobFailed, asks: true},
		{name: "a check, no plan and a released History Job that completed", checked: true, noPlan: true, released: batchv1.JobComplete, asks: true},
		{name: "a check, no plan and another resource's History Job running", checked: true, noPlan: true, running: true, other: true, asks: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migration, plan := awaitingApprovalFixture(t)
			if row.checked {
				withDriftCheck(migration)
				repolicyPlan(t, migration, plan)
			}
			migration.Status.Phase = operatorv1alpha1.MigrationPhaseReading
			if row.noPlan {
				migration.Status.Plan = nil
			}
			if row.moved {
				migration.Status.History.Fingerprint = "sha256:" + strings.Repeat("7", 64)
			}
			if row.unresolved {
				migration.Status.UnresolvedRun = &operatorv1alpha1.UnresolvedMigrationRunStatus{
					Outcome:              operatorv1alpha1.MigrationRunOutcomeUnknown,
					OperationID:          safetyOtherDigest,
					PlanRef:              operatorv1alpha1.ImmutableObjectReference{Name: "ptah-mplan-earlier", UID: "earlier-plan-uid"},
					TargetIdentityDigest: testDigest,
					RecordedAt:           metav1.NewTime(time.Date(2026, 8, 30, 11, 0, 0, 0, time.UTC)),
				}
			}
			objects := []client.Object{migration, plan, verificationPolicyConfigMap()}
			if row.running || row.released != "" {
				objects = append(objects, releasedHistoryJob(migration, row.released, row.other))
			}
			reconciler, api := fakeMigrationReconciler(t, staticLogs{}, objects...)
			if _, err := reconciler.Reconcile(context.Background(), migrationRequest(migration)); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			claim := readMigration(t, api, migration).Status.ActiveOperation
			if claim == nil || claim.Type != operatorv1alpha1.MigrationOperationHistory {
				t.Fatalf("the pass claimed %#v, want a History read", claim)
			}
			if claim.DriftAdvice != row.asks {
				t.Fatalf("the History claim asks for the drift check for the reviewer: %t, want %t", claim.DriftAdvice, row.asks)
			}
		})
	}
}

// releasedHistoryJob is a History Job a suspended claim let go of: labeled as
// the builder labels it, owned by nobody now, and finished as conditionType
// says, or still running when it is empty. other labels it for another
// resource.
func releasedHistoryJob(migration *operatorv1alpha1.PtahMigration, conditionType batchv1.JobConditionType, other bool) *batchv1.Job {
	name := migration.Name
	if other {
		name = "another-migration"
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Namespace: migration.Namespace, Name: "ptah-m-history-" + name + "-released", UID: "released-job-uid",
		Labels: map[string]string{
			workload.LabelComponent: workload.ComponentMigrationOperation,
			workload.LabelMigration: name,
			workload.LabelOperation: "history",
		},
	}}
	if conditionType != "" {
		job.Status.Conditions = []batchv1.JobCondition{{Type: conditionType, Status: corev1.ConditionTrue}}
	}
	return job
}

// A plan carries what the drift check the read ran for the reviewer found, in
// counts and Ptah's codes, or why the read reports no finding. Whatever the
// check did, the read itself is recorded and the plan published, and the plan
// is the same plan: the advice is outside its fingerprint. A resource that
// declares no check publishes a plan without advice. The resource's status
// keeps the same advice, dated by the read, when the read asked for the check.
func TestAPlanCarriesTheDriftAdviceOfTheReadThatPublishedIt(t *testing.T) {
	t.Parallel()
	notChecked := func(reason operatorv1alpha1.MigrationDriftAdviceReason) *operatorv1alpha1.MigrationDriftAdvice {
		return &operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: reason}
	}
	checked := func(summary dataplane.MigrationDriftSummary) *runner.DriftAdvice {
		return &runner.DriftAdvice{Check: &summary}
	}
	for _, row := range []struct {
		name      string
		unchecked bool
		asked     bool
		advice    *runner.DriftAdvice
		want      *operatorv1alpha1.MigrationDriftAdvice
	}{
		{name: "no check declared", unchecked: true},
		{
			name: "a claim that did not ask", advice: checked(dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftClean}),
			want: notChecked(operatorv1alpha1.MigrationDriftAdviceNotRequested),
		},
		{
			name: "clean", asked: true,
			advice: checked(dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftClean, Replayed: 2, ReplayedRepeatables: 1}),
			want:   &operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceClean, Replayed: 2, ReplayedRepeatables: 1},
		},
		{
			name: "clean with a selector that matched nothing", asked: true,
			advice: checked(dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftClean, Replayed: 2, UnmatchedExclude: []string{"audit.*"}}),
			want: &operatorv1alpha1.MigrationDriftAdvice{
				Outcome: operatorv1alpha1.MigrationDriftAdviceClean, Replayed: 2, UnmatchedExclude: []string{"audit.*"},
			},
		},
		{
			name: "drifted", asked: true,
			advice: checked(dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftDrifted, Findings: 3, Replayed: 2}),
			want:   &operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceDrifted, Findings: 3, Replayed: 2},
		},
		{
			name: "a shadow Ptah could not use", asked: true,
			advice: checked(dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftUnable, Stage: "claim", Reason: "not_clean"}),
			want: &operatorv1alpha1.MigrationDriftAdvice{
				Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: operatorv1alpha1.MigrationDriftAdviceShadowDatabaseUnavailable,
				CheckStage: "claim", CheckReason: "not_clean",
			},
		},
		{
			name: "a history that does not replay", asked: true,
			advice: checked(dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftUnable, Stage: "replay", Reason: "replay_failed", Replayed: 1}),
			want: &operatorv1alpha1.MigrationDriftAdvice{
				Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: operatorv1alpha1.MigrationDriftAdviceDriftCheckUnsupported,
				CheckStage: "replay", CheckReason: "replay_failed", Replayed: 1,
			},
		},
		{
			name: "out of time", asked: true, advice: &runner.DriftAdvice{NotChecked: runner.DriftAdviceTimedOut},
			want: notChecked(operatorv1alpha1.MigrationDriftAdviceTimedOut),
		},
		{
			name: "a history that moved under the check", asked: true, advice: &runner.DriftAdvice{NotChecked: runner.DriftAdviceHistoryMoved},
			want: notChecked(operatorv1alpha1.MigrationDriftAdviceHistoryMoved),
		},
		{
			name: "a check that failed", asked: true, advice: &runner.DriftAdvice{NotChecked: runner.DriftAdviceFailed},
			want: notChecked(operatorv1alpha1.MigrationDriftAdviceCheckFailed),
		},
		{name: "a read that asked and reports nothing", asked: true, want: notChecked(operatorv1alpha1.MigrationDriftAdviceCheckFailed)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			plan, status := publishFromHistoryRead(t, !row.unchecked, row.asked, row.advice)
			if status.History == nil {
				t.Fatal("the read was not recorded")
			}
			if !reflect.DeepEqual(plan.Spec.DriftAdvice, row.want) {
				t.Fatalf("the plan carries drift advice %#v, want %#v", plan.Spec.DriftAdvice, row.want)
			}
			var wantRecord *operatorv1alpha1.MigrationDriftAdviceRecord
			if row.asked {
				wantRecord = &operatorv1alpha1.MigrationDriftAdviceRecord{
					CheckedAt: status.History.ObservedAt, PlanName: plan.Name, Advice: *row.want,
				}
			}
			if !reflect.DeepEqual(status.LatestDriftAdvice, wantRecord) {
				t.Fatalf("the status records drift advice %#v, want %#v", status.LatestDriftAdvice, wantRecord)
			}
		})
	}
	t.Run("the advice is outside the fingerprint", func(t *testing.T) {
		t.Parallel()
		clean, _ := publishFromHistoryRead(t, true, true, checked(dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftClean}))
		drifted, _ := publishFromHistoryRead(t, true, true,
			checked(dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftDrifted, Findings: 1}))
		unasked, _ := publishFromHistoryRead(t, true, false, nil)
		if clean.Spec.Fingerprint != drifted.Spec.Fingerprint || clean.Spec.Fingerprint != unasked.Spec.Fingerprint ||
			clean.Name != drifted.Name {
			t.Fatalf("one history read published plans %s, %s and %s", clean.Name, drifted.Name, unasked.Name)
		}
	})
}

// A read that finds a plan published already under the same fingerprint
// leaves it as it is: the plan is immutable, and its advice describes the read
// that published it, not the one that found it again. The check the later
// read ran is kept on the resource, naming the plan it found.
func TestAReadThatFindsItsPlanKeepsThatPlansAdvice(t *testing.T) {
	t.Parallel()
	published, _ := publishFromHistoryRead(t, true, true,
		&runner.DriftAdvice{Check: &dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftDrifted, Findings: 2}})
	migration, _, job, pod, frame := historyReadFixture(t, true, true,
		&runner.DriftAdvice{Check: &dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftClean, Replayed: 2}})
	existing := published.DeepCopy()
	existing.ResourceVersion = ""
	reconciler, api := fakeMigrationReconciler(
		t, staticLogs{content: frame}, migration, job, pod, existing, verificationPolicyConfigMap(),
	)
	if _, err := reconciler.Reconcile(context.Background(), migrationRequest(migration)); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	actual := readMigration(t, api, migration)
	if actual.Status.Plan == nil || actual.Status.Plan.Name != existing.Name {
		t.Fatalf("the read names plan %#v, want %s", actual.Status.Plan, existing.Name)
	}
	plans := &operatorv1alpha1.PtahMigrationPlanList{}
	if err := api.List(context.Background(), plans); err != nil {
		t.Fatal(err)
	}
	if len(plans.Items) != 1 || !reflect.DeepEqual(plans.Items[0].Spec.DriftAdvice, published.Spec.DriftAdvice) {
		t.Fatalf("plans %#v, want the one published with its advice %#v", plans.Items, published.Spec.DriftAdvice)
	}
	want := &operatorv1alpha1.MigrationDriftAdviceRecord{
		CheckedAt: actual.Status.History.ObservedAt, PlanName: existing.Name,
		Advice: operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceClean, Replayed: 2},
	}
	if !reflect.DeepEqual(actual.Status.LatestDriftAdvice, want) {
		t.Fatalf("the status records drift advice %#v, want the later read's %#v", actual.Status.LatestDriftAdvice, want)
	}
}

// historyReadFixture is a History claim of a migration in Reading, with the
// Job and Pod it ran in and the frame a runner wrote: a pending history, the
// shadow when the resource declares a check, and the drift advice given.
func historyReadFixture(
	t *testing.T,
	checked, asked bool,
	advice *runner.DriftAdvice,
) (*operatorv1alpha1.PtahMigration, *operatorv1alpha1.MigrationOperationStatus, *batchv1.Job, *corev1.Pod, []byte) {
	t.Helper()
	migration := migrationFixture()
	shadow := ""
	if checked {
		migration.Spec.Policy.DriftCheck = driftCheckPolicy()
		shadow = testShadowDigest
	}
	migration.Status.ExecutionBinding = migrationExecutionBinding()
	migration.Status.Artifact = resolvedMigrationArtifact()
	migration.Status.Phase = operatorv1alpha1.MigrationPhaseReading
	migration.Finalizers = []string{migrationOperationFinalizer}
	operation := migrationClaim(t, migration, operatorv1alpha1.MigrationOperationHistory)
	operation.DriftAdvice = asked
	job, pod := terminalMigrationWorkload(migration, batchv1.JobComplete)
	report := pendingMigrationHistory()
	frame := migrationFrame(t, runner.Result{
		ProtocolVersion: runner.ProtocolVersion, Operation: runner.OperationMigrationHistory,
		OperationID: operation.ID, ChildExitCode: 0,
		CoordinationDigest:   operation.CoordinationDigest,
		TargetIdentityDigest: testDigest,
		ShadowIdentityDigest: shadow,
		MigrationHistory:     &report,
		DriftAdvice:          advice,
	})
	return migration, operation, job, pod, frame
}

// publishFromHistoryRead consumes the History read historyReadFixture builds
// and returns the one plan it published and the status it recorded.
func publishFromHistoryRead(
	t *testing.T,
	checked, asked bool,
	advice *runner.DriftAdvice,
) (*operatorv1alpha1.PtahMigrationPlan, operatorv1alpha1.PtahMigrationStatus) {
	t.Helper()
	migration, _, job, pod, frame := historyReadFixture(t, checked, asked, advice)
	reconciler, api := fakeMigrationReconciler(t, staticLogs{content: frame}, migration, job, pod, verificationPolicyConfigMap())
	if _, err := reconciler.Reconcile(context.Background(), migrationRequest(migration)); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	plans := &operatorv1alpha1.PtahMigrationPlanList{}
	if err := api.List(context.Background(), plans); err != nil {
		t.Fatal(err)
	}
	if len(plans.Items) != 1 {
		t.Fatalf("the read published %d plans, want 1", len(plans.Items))
	}
	return &plans.Items[0], readMigration(t, api, migration).Status
}
