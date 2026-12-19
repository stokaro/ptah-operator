package controller

import (
	"context"
	"reflect"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/runner"
)

// A History claim asks for the drift check for the reviewer only for a
// resource that declares a check, and only when no published plan the current
// evidence supports exists, so the read can publish a new one. A read that
// would confirm the existing plan replays nothing.
func TestAHistoryClaimAsksForTheDriftCheckOnlyWhereTheReadCanPublishAPlan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		checked bool
		noPlan  bool
		moved   bool
		asks    bool
	}{
		{name: "a check and no plan", checked: true, noPlan: true, asks: true},
		{name: "a check and a plan whose history moved", checked: true, moved: true, asks: true},
		{name: "a check and a plan the evidence supports", checked: true},
		{name: "no check and no plan", noPlan: true},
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
			reconciler, api := fakeMigrationReconciler(t, staticLogs{}, migration, plan, verificationPolicyConfigMap())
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

// A plan carries what the drift check the read ran for the reviewer found, in
// counts and Ptah's codes, or why the read reports no finding. Whatever the
// check did, the read itself is recorded and the plan published, and the plan
// is the same plan: the advice is outside its fingerprint. A resource that
// declares no check publishes a plan without advice.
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
			plan, history := publishFromHistoryRead(t, !row.unchecked, row.asked, row.advice)
			if history == nil {
				t.Fatal("the read was not recorded")
			}
			if !reflect.DeepEqual(plan.Spec.DriftAdvice, row.want) {
				t.Fatalf("the plan carries drift advice %#v, want %#v", plan.Spec.DriftAdvice, row.want)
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
// that published it, not the one that found it again.
func TestAReadThatFindsItsPlanKeepsThatPlansAdvice(t *testing.T) {
	t.Parallel()
	published, _ := publishFromHistoryRead(t, true, true,
		&runner.DriftAdvice{Check: &dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftDrifted, Findings: 2}})
	migration, _, job, pod, frame := historyReadFixture(t, true, false, nil)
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
// and returns the one plan it published and the history it recorded.
func publishFromHistoryRead(
	t *testing.T,
	checked, asked bool,
	advice *runner.DriftAdvice,
) (*operatorv1alpha1.PtahMigrationPlan, *operatorv1alpha1.MigrationHistoryStatus) {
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
	return &plans.Items[0], readMigration(t, api, migration).Status.History
}
