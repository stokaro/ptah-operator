package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/jobclaim"
	"github.com/stokaro/ptah-operator/internal/migrationplan"
	"github.com/stokaro/ptah-operator/internal/mutationlifecycle"
	"github.com/stokaro/ptah-operator/internal/policy"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/sourcepolicy"
	"github.com/stokaro/ptah-operator/internal/targetlock"
	"github.com/stokaro/ptah-operator/internal/telemetry"
	"github.com/stokaro/ptah-operator/internal/urlsource"
	"github.com/stokaro/ptah-operator/internal/workload"
)

// migrationApplyLeaseGrace is how much the Lease outlasts the Job's own
// deadline, so the executor cannot still be running when the Lease it was
// dispatched under expires. The runner holds its child to the claim's absolute
// execution deadline on its own clock and kills it runner.ChildStopDelay later,
// whether or not the API server can still reach the Pod.
const migrationApplyLeaseGrace = time.Minute

// reconcileMigrationApplyDecision decides what a published plan may do next.
//
// It is the only place that turns evidence into permission to run SQL, so
// everything it needs is re-read here rather than remembered: the plan, the
// history it was computed against, and the approval its policy requires.
func (r *MigrationReconciler) reconcileMigrationApplyDecision(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) (ctrl.Result, error) {
	plan, err := r.currentMigrationPlan(ctx, migration)
	if err != nil {
		// A plan that no longer describes this migration is not executed and not
		// repaired: the next reading of the history publishes the plan that does.
		return r.discardMigrationPlan(ctx, migration, err)
	}
	switch migration.Spec.Policy.Apply {
	case operatorv1alpha1.ApplyPolicyNever:
		return requeueAtDeadline(migration.Status.NextReconciliationTime, r.now()), nil
	case operatorv1alpha1.ApplyPolicyAlways:
		return r.claimMigrationApply(ctx, migration, plan, nil)
	}
	approval, err := r.findMigrationApproval(ctx, migration, plan)
	if err != nil {
		return ctrl.Result{}, err
	}
	if approval == nil {
		return requeueAtDeadline(migration.Status.NextReconciliationTime, r.now()), nil
	}
	return r.claimMigrationApply(ctx, migration, plan, approval)
}

// currentMigrationPlan re-reads the published plan and refuses one the current
// evidence no longer supports.
func (r *MigrationReconciler) currentMigrationPlan(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) (*operatorv1alpha1.PtahMigrationPlan, error) {
	if migration.Status.Plan == nil {
		return nil, errors.New("the migration has no published plan")
	}
	plan := &operatorv1alpha1.PtahMigrationPlan{}
	key := types.NamespacedName{Namespace: migration.Namespace, Name: migration.Status.Plan.Name}
	if err := r.directReader().Get(ctx, key, plan); err != nil {
		return nil, fmt.Errorf("read the current migration plan: %w", err)
	}
	if plan.UID != migration.Status.Plan.UID || plan.DeletionTimestamp != nil {
		return nil, errors.New("the published plan was replaced or is being deleted")
	}
	if !migrationplan.SupportedContractVersion(plan.Spec.ContractVersion) {
		return nil, errors.New("the published plan uses a contract version this manager does not publish")
	}
	binding := migration.Status.ExecutionBinding
	history := migration.Status.History
	if binding == nil || history == nil || migration.Status.Artifact == nil {
		return nil, errors.New("the migration lost the evidence its plan was computed from")
	}
	if plan.Spec.HistoryFingerprint != history.Fingerprint {
		return nil, errors.New("the database's history moved after the plan was published")
	}
	if plan.Spec.ShadowIdentityDigest != history.ShadowIdentityDigest {
		return nil, errors.New("the drift check's shadow database changed after the plan was published")
	}
	if plan.Spec.TargetIdentityDigest != history.TargetIdentityDigest {
		return nil, errors.New("the database identity changed after the plan was published")
	}
	statusArtifact, statusSource := sourcebinding.MigrationPlanSource(migration.Status.Artifact, migration.Status.ConfigMap, migration.Status.SourcePolicy)
	if !sourcebinding.SamePlanSource(plan.Spec.ArtifactDigest, plan.Spec.Source, statusArtifact, statusSource) {
		return nil, errors.New("the resolved artifact changed after the plan was published")
	}
	if plan.Spec.ExecutionBindingID != binding.Epoch ||
		plan.Spec.ControllerStateVersion != binding.ControllerStateVersion ||
		plan.Spec.PtahVersion != binding.PtahVersion ||
		plan.Spec.ExecutorImage != binding.ExecutorImage ||
		plan.Spec.RunnerProtocolVersion != binding.RunnerProtocolVersion {
		return nil, errors.New("an execution component changed after the plan was published")
	}
	policyFingerprint, err := migrationPolicyFingerprint(migration)
	if err != nil || policyFingerprint != plan.Spec.PolicyFingerprint {
		return nil, errors.New("the apply policy changed after the plan was published")
	}
	if err := r.verificationPolicyStillBinds(ctx, migration, plan); err != nil {
		return nil, err
	}
	return plan, nil
}

// verificationPolicyStillBinds re-reads the live verification policy and
// refuses a plan that was decided under another one.
//
// The plan records the policy object's UID and the digest of its content, and
// the admission that accepted the approval compared both -- once. Nothing
// repeated that comparison afterwards, so deleting the immutable ConfigMap and
// recreating it under the same name left the approval authorizing an Apply
// under terms that no longer exist. The UID is what catches exactly that: a
// replacement carries a new one even when the bytes are identical.
func (r *MigrationReconciler) verificationPolicyStillBinds(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	plan *operatorv1alpha1.PtahMigrationPlan,
) error {
	if plan.Spec.Source != nil {
		// A plan computed from a source other than OCI binds no verification
		// policy; its source binding is compared with the resolved source,
		// and its source policy with the one the migration names now.
		return sourcepolicy.StillBinds(ctx, r.directReader(), migration.Namespace, migration.Spec.Artifact.SourcePolicyFrom, plan.Spec.Source.Policy)
	}
	binding, err := policy.ConfigMapBinding(
		ctx, r.directReader(), migration.Namespace, migration.Spec.Artifact.VerificationPolicyFrom,
	)
	if err != nil {
		return fmt.Errorf("read the verification policy the plan was decided under: %w", err)
	}
	if binding.UID != plan.Spec.VerificationPolicyUID || binding.Digest != plan.Spec.VerificationPolicyDigest {
		return errors.New("the verification policy was replaced after the plan was published")
	}
	return nil
}

// claimedApplyPolicyStillBinds is the same question at the dispatch boundary,
// asked about the plan the claim itself named.
//
// The claim's input fingerprint names the policy object -- its ConfigMap name
// and key -- and never its identity or its content, so a policy replaced
// between the decision and this instant is invisible to it. An undispatched
// claim is therefore re-checked here rather than trusted.
func (r *MigrationReconciler) claimedApplyPolicyStillBinds(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	operation *operatorv1alpha1.MigrationOperationStatus,
) error {
	if operation.PlanRef == nil {
		return errors.New("the Apply claim names no plan to check the verification policy against")
	}
	plan := &operatorv1alpha1.PtahMigrationPlan{}
	key := types.NamespacedName{Namespace: migration.Namespace, Name: operation.PlanRef.Name}
	if err := r.directReader().Get(ctx, key, plan); err != nil {
		return fmt.Errorf("read the plan the Apply claim named: %w", err)
	}
	if plan.UID != operation.PlanRef.UID {
		return errors.New("the plan the Apply claim named was replaced")
	}
	return r.verificationPolicyStillBinds(ctx, migration, plan)
}

// findMigrationApproval returns the one approval that authorizes this exact
// plan, and nil when none does. An approval that names another migration,
// another plan, or this plan by a fingerprint it does not have is not one of
// them. The fingerprint binds the history, the sequence, the artifact, the
// policy and the execution binding the plan was computed under, so a plan
// computed under any other premise is another plan with another fingerprint,
// and the approval carries no copy of those to compare.
func (r *MigrationReconciler) findMigrationApproval(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	plan *operatorv1alpha1.PtahMigrationPlan,
) (*operatorv1alpha1.PtahMigrationApproval, error) {
	approvals := &operatorv1alpha1.PtahMigrationApprovalList{}
	if err := r.directReader().List(ctx, approvals, client.InNamespace(migration.Namespace)); err != nil {
		return nil, fmt.Errorf("list migration approvals: %w", err)
	}
	var found *operatorv1alpha1.PtahMigrationApproval
	for index := range approvals.Items {
		approval := &approvals.Items[index]
		if approval.DeletionTimestamp != nil ||
			approval.Spec.MigrationRef.UID != migration.UID ||
			approval.Spec.PlanRef.UID != plan.UID ||
			strings.TrimSpace(approval.Spec.PlanFingerprint) == "" ||
			approval.Spec.PlanFingerprint != plan.Spec.Fingerprint ||
			strings.TrimSpace(approval.Spec.Approver.Username) == "" ||
			strings.TrimSpace(approval.Spec.MutationRequestUID) == "" ||
			meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalStale) ||
			meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalConsumed) {
			continue
		}
		if found != nil {
			// Two approvals for one plan is not an error the controller resolves
			// by picking one: the oldest is the decision, and a later duplicate
			// changes nothing about it.
			if approval.CreationTimestamp.Time.Before(found.CreationTimestamp.Time) {
				found = approval
			}
			continue
		}
		found = approval
	}
	return found, nil
}

// errMigrationApprovalWithdrawn is an approval the claim names that is gone, or
// was replaced under its name, when the claim comes to spend it.
var errMigrationApprovalWithdrawn = errors.New("the approval this Apply was claimed under was deleted or replaced before dispatch")

// claimMigrationApply writes the claim that authorizes one execution. Every
// bound the run is held to -- the Lease it serializes under, the instant after
// which it may not dispatch, and the instant after which it may not still be
// running -- is decided here and persisted before the Job exists.
//
// The run itself is `ptah migrations up --expect-sequence`. The claim's plan
// travels to the runner, which hands Ptah the approved sequence, and Ptah
// compares it with what it selects under the migration lock the mutation takes.
// A history that moved after the approval, forwards or backwards, selects
// something else, and Ptah refuses before it changes anything: the run reads as
// Failed with nothing applied, and the history read that follows every failed
// run decides what comes next. What this controller checks here is the history
// it last read; the check that decides is the one under the lock.
func (r *MigrationReconciler) claimMigrationApply(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	plan *operatorv1alpha1.PtahMigrationPlan,
	approval *operatorv1alpha1.PtahMigrationApproval,
) (ctrl.Result, error) {
	if migration.Status.ActiveOperation != nil {
		// Unreachable in the normal dispatch: reconcile's own ActiveOperation
		// check sends a resource carrying one to reconcileActiveMigration before
		// this function is ever called. Requeuing rather than erroring keeps
		// that true if it ever stops being true.
		return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
	}
	// A run nobody accounted for refuses the next one here, where the claim is
	// taken, rather than only through the state the History reading leaves
	// behind.
	//
	// The record already blocks an Apply: a reading that refuses to settle it
	// puts the resource in Blocked and clears the plan, and a claim with no
	// plan cannot be built. But that is two cooperating sites holding one
	// invariant, and each of them is about something else -- one publishes a
	// phase, the other publishes a plan. Either could be given a branch that
	// leaves a plan standing, and the invariant would go with it silently. The
	// record is the authority on whether the database may be written again, so
	// it is read where that question is answered.
	if unresolved := migration.Status.UnresolvedRun; unresolved != nil {
		// Blocked rather than an error: this is where the resource belongs
		// while the record stands, and a pass that refuses without saying so
		// leaves a resource that reads as ready and never moves.
		return r.migrationBlocked(ctx, migration, operatorv1alpha1.ReasonApplyOutcomeUnknown, unresolvedRunHoldMessage(unresolved))
	}
	inputFingerprint, err := r.migrationInputFingerprint(ctx, migration, operatorv1alpha1.MigrationOperationApply)
	if err != nil {
		return r.migrationOperationFailure(ctx, migration, err)
	}
	id, err := r.newMigrationOperationID(inputFingerprint)
	if err != nil {
		return ctrl.Result{}, err
	}
	startedAt := r.now()
	leaseDuration := migrationLeaseDuration(migration)
	dispatchNotAfter := metav1.NewTime(startedAt.Add(migrationApplyWindow(migration)))
	operation := &operatorv1alpha1.MigrationOperationStatus{
		Type:                 operatorv1alpha1.MigrationOperationApply,
		ID:                   id,
		InputFingerprint:     inputFingerprint,
		StartedAt:            metav1.NewTime(startedAt),
		Attempt:              1,
		ExecutionBindingID:   migration.Status.ExecutionBinding.Epoch,
		Source:               migrationSourceBinding(migration),
		CoordinationDigest:   plan.Spec.CoordinationDigest,
		LeaseDurationSeconds: int32(leaseDuration / time.Second),
		LeaseEpoch:           "v1-" + strings.TrimPrefix(id, "sha256:")[:32],
		DispatchNotAfter:     &dispatchNotAfter,
		ExecutionNotAfter:    dispatchNotAfter.DeepCopy(),
		PlanRef:              &operatorv1alpha1.ImmutableObjectReference{Name: plan.Name, UID: plan.UID},
		PlanFingerprint:      plan.Spec.Fingerprint,
		Target:               new(databaseTargetBinding(migration.Spec.Target)),
	}
	if approval != nil {
		operation.ApprovalRef = &operatorv1alpha1.ImmutableObjectReference{Name: approval.Name, UID: approval.UID}
		operation.ApprovedBy = approval.Spec.Approver.DeepCopy()
		operation.ApprovedAt = approval.Spec.ApprovedAt.DeepCopy()
	}
	operation.Actor = workload.MigrationActor(migration, approval)
	operation.JobName, err = r.Jobs.NameForMigration(migration, *operation)
	if err != nil {
		return r.migrationOperationFailure(ctx, migration, fmt.Errorf("name the Apply Job: %w", err))
	}
	if err := r.ensureMigrationFinalizer(ctx, migration); err != nil {
		return ctrl.Result{}, err
	}
	before := migration.DeepCopy()
	migration.Status.ActiveOperation = operation
	migration.Status.ObservedGeneration = migration.Generation
	migration.Status.NextReconciliationTime = nil
	migration.Status.Phase = operatorv1alpha1.MigrationPhaseApplying
	setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionTrue,
		operatorv1alpha1.ReasonApprovedPlan, "Applying "+work(len(plan.Spec.Migrations), len(plan.Spec.Repeatables), "planned "))
	setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationApprovalRequired, metav1.ConditionFalse,
		operatorv1alpha1.ReasonSatisfied, "The plan's approval requirements are satisfied")
	if err := r.patchMigrationStatus(ctx, before, migration); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// waitForMigrationApplyLock is acquireMigrationApplyLock for a pass that can do
// nothing else until it holds the Lease, and it says so on the resource. A claim
// that lost the Lease before its dispatch has no Job and no Event, and the wait
// can outlast the Job it is waiting to create. A manager down for longer than the
// Lease lasts can lose it after the dispatch, with the Job still running.
func (r *MigrationReconciler) waitForMigrationApplyLock(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) (bool, time.Duration, error) {
	acquired, contended, requeue, err := r.tryMigrationApplyLock(ctx, migration)
	if err != nil || !contended {
		return acquired, requeue, err
	}
	operation := migration.Status.ActiveOperation
	before := migration.DeepCopy()
	setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionTrue,
		operatorv1alpha1.ReasonWaitingForDatabaseLock, migrationLockWaitMessage(operation))
	if err := r.patchMigrationStatus(ctx, before, migration); err != nil {
		return false, 0, err
	}
	return false, requeue, nil
}

// migrationLockWaitMessage says what a claim is waiting for, in the words a
// schema uses (lockWaitMessage).
func migrationLockWaitMessage(operation *operatorv1alpha1.MigrationOperationStatus) string {
	return lockWaitMessage(string(operation.Type), operation.JobName, operation.CoordinationDigest,
		migrationMayHaveDispatched(operation))
}

// acquireMigrationApplyLock serializes execution against every other operator
// operation that addresses the same database. The Lease is taken before the
// Job exists and its epoch is compared on every pass: a result produced across
// an epoch change is not this claim's result.
func (r *MigrationReconciler) acquireMigrationApplyLock(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) (bool, time.Duration, error) {
	acquired, _, requeue, err := r.tryMigrationApplyLock(ctx, migration)
	return acquired, requeue, err
}

// tryMigrationApplyLock is one attempt at the Lease. contended is a Lease another
// operation holds, as apart from the write this pass makes to record an epoch,
// which also ends the pass without the Lease in hand.
func (r *MigrationReconciler) tryMigrationApplyLock(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) (acquired, contended bool, requeue time.Duration, err error) {
	operation := migration.Status.ActiveOperation
	if !migrationOperation(operation).HoldsLock(false) {
		return true, false, 0, nil
	}
	if r.Locks == nil || strings.TrimSpace(r.LockNamespace) == "" {
		return false, false, 0, errors.New("the database lock coordinator is not configured")
	}
	if operation.CoordinationDigest == "" || operation.LeaseDurationSeconds < 1 {
		return false, false, 0, errors.New("the Apply claim carries no database lock binding")
	}
	result, err := r.Locks.Acquire(ctx, targetlock.Request{
		CoordinationNamespace: r.LockNamespace,
		CoordinationDigest:    operation.CoordinationDigest,
		Holder:                targetlock.Holder{SchemaUID: migration.UID, OperationID: operation.ID},
		Duration:              time.Duration(operation.LeaseDurationSeconds) * time.Second,
		ExpectedEpoch:         operation.LeaseEpoch,
	})
	if err != nil {
		return false, false, 0, fmt.Errorf("acquire the database lock: %w", err)
	}
	if !result.Acquired {
		return false, true, lockContentionRequeue(result.Contention), nil
	}
	if result.Epoch == operation.LeaseEpoch && !result.ContinuityLost {
		return true, false, 0, nil
	}
	continuityLost := operation.LeaseEpoch == "" || result.ContinuityLost || result.Epoch != operation.LeaseEpoch
	if continuityLost && operation.LeaseEpoch != "" && !migrationMayHaveDispatched(operation) {
		// The first acquisition necessarily assigns an epoch the claim could not
		// have known, and reports the loss for that reason. The claim persisted
		// its expected token before any dispatch, so adopting the assigned epoch
		// here cannot validate work that already ran.
		continuityLost = false
	}
	before := migration.DeepCopy()
	migration.Status.ActiveOperation.LeaseEpoch = result.Epoch
	// A wait ends here: taking the Lease from anybody else rotates its epoch, so
	// a claim that was waiting always reaches this write.
	if progressing := meta.FindStatusCondition(migration.Status.Conditions, operatorv1alpha1.ConditionMigrationProgressing); progressing != nil &&
		progressing.Reason == string(operatorv1alpha1.ReasonWaitingForDatabaseLock) {
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionTrue,
			operatorv1alpha1.ReasonOperationInProgress, fmt.Sprintf("%s operation is in progress", operation.Type))
	}
	migration.Status.ActiveOperation.LeaseContinuityLost = continuityLost
	if continuityLost {
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationReady, metav1.ConditionFalse,
			operatorv1alpha1.ReasonLeaseContinuityLost, "The database lock epoch changed under the running operation")
	}
	if err := r.patchMigrationStatus(ctx, before, migration); err != nil {
		return false, false, 0, err
	}
	return false, false, statusPatchRequeue, nil
}

// reportedMigrationApply is what a migration Apply's runner said about it, in
// the terms the controller decides by. It comes from the result frame, or, when
// the log held no frame, from the runner's termination summary; one decision,
// settleMigrationApply, reads either, so the summary cannot be taken where the
// frame would have been refused.
type reportedMigrationApply struct {
	// run is what the database accounted for, and nil when the runner decoded
	// no report.
	run *migrationRunAccount
	// failure is why there is no report, when there is none.
	failure              error
	coordinationDigest   string
	targetIdentityDigest string
}

// migrationRunAccount is a run report in the terms status keeps.
type migrationRunAccount struct {
	// log is what can be said of the run's Pod log.
	log     applyLogReading
	outcome operatorv1alpha1.MigrationRunOutcome
	applied []int64
	// appliedRepeatables are the repeatable migrations whose record says the
	// run applied them, in the order it ran them.
	appliedRepeatables []string
	message            string
	failure            *operatorv1alpha1.MigrationRunFailureStatus
	// migrationLog is what the run's writes to schema_migrations_log came to,
	// and nil when its report carried none. Only a frame's report can say; a
	// termination summary carries no such fact.
	migrationLog *operatorv1alpha1.MigrationLogStatus
	// stoppedBeforeSelecting is a run that stopped before Ptah selected any
	// migration, so it ran nothing and its report holds no history read after
	// it, as the verdict found. Only a frame's report can say so; a
	// termination summary cannot tell it from a first migration that failed.
	stoppedBeforeSelecting bool
	// targetFailure is why the run could not open its target, when it stopped
	// before selecting and the frame named a kind.
	targetFailure error
	// leftDirtyRecord is a run whose report holds the dirty revision row it
	// left, a repeatable migration it selected and did not finish, or the
	// unfinished one an earlier run left and Ptah refused this run over: the
	// History read that follows refuses on that record. Only a frame's report
	// can say so: a termination summary carries no such fact.
	leftDirtyRecord bool
	// unmatchedDriftExclude is what the run's drift check listed as matching
	// nothing, from a frame's report, less any selector the spec's
	// policy.driftCheck.exclude does not hold; unmatchedOmitted counts what
	// the runner's list left out.
	unmatchedDriftExclude []string
	unmatchedOmitted      int
	// openedTarget is a run whose report shows it reached the database. A
	// termination summary cannot show that, so a run read from one leaves
	// DatabaseReachable to the history read that follows.
	openedTarget bool
	// driftRefusal is the reason a drift check that did not come back clean
	// gives the resource, and empty for every other run. Such a run applied
	// nothing. Only a frame's report can say so.
	driftRefusal operatorv1alpha1.ConditionReason
}

// frameMigrationApply is what a result frame says about a migration Apply.
func (r *MigrationReconciler) frameMigrationApply(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	result runner.Result,
) reportedMigrationApply {
	reported := reportedMigrationApply{
		coordinationDigest:   result.CoordinationDigest,
		targetIdentityDigest: result.TargetIdentityDigest,
	}
	if result.MigrationRun != nil {
		run := r.reportedMigrationRun(ctx, migration, result.MigrationRun, result.Error)
		reported.run = &run
		return reported
	}
	reported.failure = errors.New("the Apply produced no readable account of what the database now holds")
	if result.Error != nil {
		reported.failure = resultFailure(result.Error, migrationURLSource(migration))
	}
	return reported
}

// settleMigrationApply decides a migration Apply from what its runner reported.
//
// A run with no report is one nobody accounted for. A run is taken only from
// the database the claim named, unless the account still reads Partial or
// Unknown: such a run blocks the resource whatever it names and is settled
// only by a reading of the database. The account's outcome is the verdict's,
// not the one Ptah gave, so a run Ptah reported unknown that ran nothing is
// Failed and held to the claimed database; taken from another database, it
// would put that database's record on this resource. The runner's uncertain
// mark follows Ptah's outcome and is not read here for that reason.
func (r *MigrationReconciler) settleMigrationApply(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	job *batchv1.Job,
	reported reportedMigrationApply,
) (ctrl.Result, error) {
	operation := migration.Status.ActiveOperation
	if reported.run == nil {
		return r.finishUncertainMigrationApply(ctx, migration, job, reported.failure, reported.targetIdentityDigest)
	}
	if !reported.run.takenFromAnyTarget() && (reported.coordinationDigest != operation.CoordinationDigest ||
		operation.Target != nil && reported.targetIdentityDigest != migration.Status.History.TargetIdentityDigest) {
		return r.finishUncertainMigrationApply(ctx, migration, job,
			errors.New("the Apply ran against a database other than the one it was planned for"),
			reported.targetIdentityDigest)
	}
	return r.recordMigrationRun(ctx, migration, job, *reported.run, reported.targetIdentityDigest)
}

// takenFromAnyTarget reports a run whose account is taken whatever database
// its result names: one whose outcome is still Partial or Unknown.
func (run migrationRunAccount) takenFromAnyTarget() bool {
	return jobclaim.MigrationRunUnresolved(run.outcome)
}

// migrationURLSource is where the active migration operation read its target
// URL from.
func migrationURLSource(migration *operatorv1alpha1.PtahMigration) urlsource.Source {
	var bound *operatorv1alpha1.DatabaseTargetBinding
	if operation := migration.Status.ActiveOperation; operation != nil {
		bound = operation.Target
	}
	return operationURLSource(bound, migration.Spec.Target)
}

// reportedMigrationRun is a run report in the terms status keeps. A missing
// report is an unknown outcome.
//
// A run that stopped before it selected anything ran nothing, and its message
// says so. When the runner named the reason a target could not be opened, the
// message is that reason's, which the frame carries as the result's code; a
// run that read the history is described by what it did, whatever the code.
func (r *MigrationReconciler) reportedMigrationRun(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	report *dataplane.MigrationRunReport,
	failure *runner.ResultError,
) migrationRunAccount {
	if report == nil {
		return migrationRunAccount{
			log:     applyLogUnread,
			outcome: operatorv1alpha1.MigrationRunOutcomeUnknown,
			message: "The run produced no readable evidence",
		}
	}
	verdict := classifyMigrationRun(*report)
	run := migrationRunAccount{
		log:                applyLogHoldsReport,
		outcome:            verdict.outcome,
		applied:            boundedVersions(report.Applied, 256),
		appliedRepeatables: boundedIdentities(report.AppliedRepeatables, operatorv1alpha1.MaxPlannedRepeatables),
		message:            verdict.message,
		failure:            migrationRunFailure(report.Failure),
		// Ptah reports no log for a run that stopped before it selected
		// anything, so this is nil for each one that returns early below.
		migrationLog:    migrationLogStatus(report.MigrationLog),
		leftDirtyRecord: verdict.stopsAtRecord,
	}
	if verdict.stoppedBeforeSelecting {
		run.stoppedBeforeSelecting = true
		if failure != nil {
			if kind, known := dataplane.ParseTargetFailureKind(failure.Code); known {
				run.targetFailure = &targetFailureError{kind: kind, url: migrationURLSource(migration)}
				run.message = run.targetFailure.Error()
				run.log = applyLogSaysNothing
			}
		}
		return run
	}
	run.openedTarget = true
	if refusal, refused := r.sequenceRefusal(ctx, migration, migration.Status.ActiveOperation, *report, verdict); refused {
		run.message = refusal
	}
	if summary := report.DriftSummary; summary.Refused() {
		run.driftRefusal, run.message = driftRefusal(*summary)
	}
	if summary := report.DriftSummary; summary != nil {
		run.unmatchedDriftExclude = unmatchedDriftExcludeInSpec(ctx, migration, summary.UnmatchedExclude)
		run.unmatchedOmitted = summary.UnmatchedExcludeOmitted
	}
	return run
}

// driftRefusal is the reason and the message a drift check that stopped a run
// gives the resource. Ptah's own words stay out of the frame: an unable
// check's message can carry what the driver said about the shadow database,
// and a finding's message can quote a default expression, so the runner keeps
// the outcome, the counts and the codes alone, and the message is made from
// them. The Pod log keeps the first line of Ptah's error, which names the first
// difference, and the message points at it as it does for any failed run.
//
// An unable check is grouped by the stage Ptah names. Choosing how to check
// the target's engine, reading the target's schema, reading the history,
// replaying it, selecting what to compare and comparing the result are what
// the check itself could not do: a migration that does not replay on an empty
// database, a target object Ptah cannot describe, or an exclude selector Ptah
// refuses, fails the same way on any shadow, so a fresh shadow would not help.
// Every other stage is the shadow database being unreachable, holding
// something, being the target under another name, or its login lacking what
// emptying it or reading it back takes. Reading the replayed schema back
// (re-introspect) is one of those: the target was read first by the same
// reader under a stricter scope, so an object neither can describe stops the
// check there, and what is left is the shadow's connection and its login. Ptah
// treats its stages as an open set, so a stage this build does not know reads
// as the shadow's.
func driftRefusal(summary dataplane.MigrationDriftSummary) (operatorv1alpha1.ConditionReason, string) {
	switch {
	case summary.Outcome == dataplane.MigrationDriftDrifted:
		// The check replays the applied repeatable migrations after the
		// versions, so the schema it compared is what both produce. A summary
		// that counts neither came from a runner that did not count them.
		replayed := "applied migrations"
		if summary.Replayed > 0 || summary.ReplayedRepeatables > 0 {
			replayed = work(summary.Replayed, summary.ReplayedRepeatables, "applied ")
		}
		return operatorv1alpha1.ReasonSchemaDrifted, fmt.Sprintf(
			"The drift check found %s between the database's schema and the one its %s produce, "+
				"so the run applied nothing: something changed the schema outside the migrations",
			countOf(summary.Findings, "difference", "differences"), replayed)
	case slices.Contains(driftCheckStages, summary.Stage):
		return operatorv1alpha1.ReasonDriftCheckUnsupported, fmt.Sprintf(
			"The drift check could not decide (stage %s, reason %s), so the run applied nothing", summary.Stage, summary.Reason)
	default:
		return operatorv1alpha1.ReasonShadowDatabaseUnavailable, fmt.Sprintf(
			"The drift check could not use its shadow database (stage %s, reason %s), so the run applied nothing",
			summary.Stage, summary.Reason)
	}
}

// driftCheckStages are the stages of an unable drift check that are about the
// check rather than the shadow database, as Ptah v0.28.0 names them: Ptah has
// no way to check the target's engine (configuration), the target's schema
// could not be read (target-introspect), the target's applied history could
// not be read or cannot be replayed in the order it ran (history), the applied
// migrations failed on the shadow (replay), policy.driftCheck.exclude holds a
// selector Ptah refused (scope), or the comparison could not describe an
// object (schema-match).
var driftCheckStages = []string{"configuration", "target-introspect", "history", "replay", "scope", "schema-match"}

func countOf(count int, singular, plural string) string {
	if count == 1 {
		return "1 " + singular
	}
	return strconv.Itoa(count) + " " + plural
}

// recordMigrationRun writes a finished run into status and retires its claim. The
// verdict is the one Ptah read from the revision table, never the Job's exit status:
// a run that stopped is exactly the run whose controller has to be told what the
// database now holds. reportedTarget is the database the run's result named, which
// is the one an unresolved record has to name.
func (r *MigrationReconciler) recordMigrationRun(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	job *batchv1.Job,
	run migrationRunAccount,
	reportedTarget string,
) (ctrl.Result, error) {
	operation := migration.Status.ActiveOperation
	outcome := run.outcome
	message := run.message
	switch outcome {
	case operatorv1alpha1.MigrationRunOutcomeApplied, operatorv1alpha1.MigrationRunOutcomeUpToDate:
		if err := r.harvestMigrationJob(ctx, migration, job); err != nil {
			return ctrl.Result{}, err
		}
	default:
		keepLog := jobclaim.MigrationRunKeepsLog(operation.ApprovalRef != nil, outcome, run.leftDirtyRecord)
		// The run was read from the Job's Pods, as a harvest's is, so a refused
		// cleanup leaves the Job in place and the run is still recorded, pointing
		// at the log for as long as the Job stays.
		stays, err := r.settleMigrationJobCleanup(ctx, migration, job, retainFailedApplyJob(ctx, r.Client, job, keepLog, func(text string) {
			r.event(migration, corev1.EventTypeWarning, "FailedApplyLogShortened", "%s", text)
		}))
		if err != nil {
			return ctrl.Result{}, err
		}
		message = withLogPointer(message, job, servedLogReading(ctx, r.directReader(), job, run.log), stays)
	}
	finishedAt := metav1.NewTime(r.now())
	before := migration.DeepCopy()
	var storedUnmatched []string
	if migration.Status.LastRun != nil {
		storedUnmatched = migration.Status.LastRun.UnmatchedDriftExclude
	}
	warnUnmatched := unmatchedExcludeChanged(storedUnmatched, run.unmatchedDriftExclude)
	migration.Status.LastRun = &operatorv1alpha1.MigrationRunStatus{
		Outcome:            outcome,
		JobName:            job.Name,
		JobUID:             job.UID,
		StartedAt:          operation.StartedAt,
		FinishedAt:         &finishedAt,
		AppliedVersions:    run.applied,
		AppliedRepeatables: run.appliedRepeatables,
		DispatchedBy:       dispatcherRecord(job),
		Message:            bounded(message, 1024),
		Failure:            run.failure,
		MigrationLog:       run.migrationLog,

		UnmatchedDriftExclude: run.unmatchedDriftExclude,
	}
	recordMigrationRunProvenance(migration.Status.LastRun, migration, operation, reportedTarget)
	migration.Status.Plan = nil
	setMigrationTargetFailure(migration, run.targetFailure)
	setMigrationRunLogged(migration, run.migrationLog, migration.Status.LastRun.OperationID)
	if run.openedTarget {
		setMigrationTargetOpened(migration, "The Apply opened the database")
	}
	switch {
	case jobclaim.MigrationRunUnresolved(outcome):
		recordUnresolvedMigrationRun(migration, operation, migration.Status.LastRun,
			reportedTarget, r.now())
		migration.Status.Phase = operatorv1alpha1.MigrationPhaseBlocked
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationBlocked, metav1.ConditionTrue,
			operatorv1alpha1.ReasonApplyOutcomeUnknown, bounded(message, 1024))
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationReady, metav1.ConditionFalse,
			operatorv1alpha1.ReasonApplyOutcomeUnknown, "The database has to be read by a person before anything else runs")
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionFalse,
			operatorv1alpha1.ReasonApplyOutcomeUnknown, "The run stopped and may not be retried")
		next := metav1.NewTime(r.now().Add(migrationInterval(migration)))
		migration.Status.NextReconciliationTime = &next
	case run.driftRefusal != "":
		// The check stood between the history and the migrations and refused
		// the run, so nothing ran and the history is as the plan read it.
		// Reading it back would find the same plan and, under the Always
		// policy, start the same refusal at once, so the resource waits the
		// failure interval as a run that stopped before selecting does. What
		// changed the schema is a person's to find; the check runs again on
		// the next Apply and passes once the schema matches its history.
		migration.Status.Phase = operatorv1alpha1.MigrationPhaseFailed
		next := metav1.NewTime(r.now().Add(migrationFailureRetry(migration)))
		migration.Status.NextReconciliationTime = &next
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationReady, metav1.ConditionFalse,
			run.driftRefusal, bounded(message, 1024))
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionFalse,
			run.driftRefusal, bounded(message, 1024))
	case run.stoppedBeforeSelecting:
		// A run that stopped before it selected anything ran nothing and left
		// the history as the plan read it, so reading it back now would find
		// the same plan and, under the Always policy, start the same refusal
		// at once. Ptah refuses some runs for a reason the history read does
		// not share -- a lock or a timeout the server cannot carry, a lint
		// policy that does not load -- and the target that could not be
		// opened may answer the read and not the run. So the resource waits
		// the failure interval as a failed operation does, and then starts the
		// read-only chain again from resolution, which reads the history
		// before anything is planned or applied.
		migration.Status.Phase = operatorv1alpha1.MigrationPhaseFailed
		next := metav1.NewTime(r.now().Add(migrationFailureRetry(migration)))
		migration.Status.NextReconciliationTime = &next
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationReady, metav1.ConditionFalse,
			operatorv1alpha1.ReasonOperationFailed, bounded(message, 1024))
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionFalse,
			operatorv1alpha1.ReasonOperationFailed, bounded(message, 1024))
	default:
		// Every other outcome is confirmed by reading the history back. What the
		// run claims and what the revision table holds are two statements, and
		// only the second one settles the resource.
		migration.Status.Phase = operatorv1alpha1.MigrationPhaseVerifyingHistory
		setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionTrue,
			operatorv1alpha1.ReasonVerifyingConvergence, "Reading the history back to confirm what the run did")
	}
	// The run was read from its one Pod after the Job reached a terminal
	// condition, so nothing it dispatched can still write.
	if err := r.retireMigrationClaim(ctx, before, migration, mutationlifecycle.DispositionAccounted, false); err != nil {
		return ctrl.Result{}, err
	}
	r.event(migration, migrationRunEventType(outcome), "MigrationRunFinished", "%s: %s", outcome,
		bounded(message, migrationRunEventBytes))
	if warnUnmatched {
		r.event(migration, corev1.EventTypeWarning, "ExcludeMatchedNothing", "%s",
			unmatchedExcludeMessage("spec.policy.driftCheck.exclude", run.unmatchedDriftExclude, driftLeftOut(job, migration, run.unmatchedOmitted)))
	}
	r.observeMigrationRun(operation, outcome)
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// sequenceRefusal names the selection Ptah refused to run.
//
// The runner hands Ptah the approved sequence, and Ptah refuses the run before
// it changes anything when what it selects under the migration lock is not that
// sequence. That reads as a failed run that applied nothing, which is also what
// a first migration failing looks like; what tells them apart is that only the
// refusal selected something other than the plan. The plan is read for its
// list, and when it cannot be read the run keeps the general message rather
// than a guess.
func (r *MigrationReconciler) sequenceRefusal(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	operation *operatorv1alpha1.MigrationOperationStatus,
	report dataplane.MigrationRunReport,
	verdict migrationRunVerdict,
) (string, bool) {
	if !verdict.comparesSelection || operation == nil || operation.PlanRef == nil {
		return "", false
	}
	plan := &operatorv1alpha1.PtahMigrationPlan{}
	key := types.NamespacedName{Namespace: migration.Namespace, Name: operation.PlanRef.Name}
	if err := r.directReader().Get(ctx, key, plan); err != nil || plan.UID != operation.PlanRef.UID {
		return "", false
	}
	approved := make([]int64, 0, len(plan.Spec.Migrations))
	for _, planned := range plan.Spec.Migrations {
		approved = append(approved, planned.Version)
	}
	if !slices.Equal(approved, report.Planned) {
		return fmt.Sprintf("Ptah selected %s under the migration lock and the plan approved %s, so it ran nothing: "+
			"the history moved after the approval", versionList(report.Planned), versionList(approved)), true
	}
	// Ptah compares each repeatable migration by identity and by the digest
	// of the content it would run, so a record another run wrote, or content
	// that is not the approved content, refuses the run the same way.
	approvedRepeatables := make([]string, 0, len(plan.Spec.Repeatables))
	for _, planned := range plan.Spec.Repeatables {
		approvedRepeatables = append(approvedRepeatables, planned.Identity+"@"+planned.Checksum)
	}
	selectedRepeatables := make([]string, 0, len(report.PlannedRepeatables))
	for _, selected := range report.PlannedRepeatables {
		selectedRepeatables = append(selectedRepeatables, selected.Identity+"@"+selected.Checksum)
	}
	if slices.Equal(approvedRepeatables, selectedRepeatables) {
		return "", false
	}
	approvedNames := make([]string, 0, len(plan.Spec.Repeatables))
	for _, planned := range plan.Spec.Repeatables {
		approvedNames = append(approvedNames, planned.Identity)
	}
	selectedNames := report.PlannedRepeatableIdentities()
	if slices.Equal(approvedNames, selectedNames) {
		return "Ptah selected other content for the repeatable migrations under the migration lock than the plan " +
			"approved, so it ran nothing: the history moved after the approval", true
	}
	return fmt.Sprintf("Ptah selected repeatable migrations %s under the migration lock and the plan approved %s, "+
		"so it ran nothing: the history moved after the approval",
		identityList(selectedNames), identityList(approvedNames)), true
}

// identityList spells a list of repeatable migration identities for a status
// message, as versionList spells versions.
func identityList(identities []string) string {
	const shown = 8
	parts := make([]string, 0, shown+1)
	for index, identity := range identities {
		if index == shown {
			parts = append(parts, fmt.Sprintf("and %d more", len(identities)-shown))
			break
		}
		parts = append(parts, identity)
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// versionList spells a list of versions for a status message, naming the
// first few and counting the rest so the message keeps its point within its
// bound.
func versionList(versions []int64) string {
	const shown = 8
	parts := make([]string, 0, shown+1)
	for index, version := range versions {
		if index == shown {
			parts = append(parts, fmt.Sprintf("and %d more", len(versions)-shown))
			break
		}
		parts = append(parts, strconv.FormatInt(version, 10))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// observeMigrationRun reports what the Apply did.
//
// Partial and Unknown are one signal here. The documented alert watches for an
// apply whose effect on the database nobody established, and a run that
// committed part of a migration and cannot say which part is that case as
// squarely as one that produced no evidence at all: both leave the record only
// a person can clear, and neither may be retried.
//
// Failed is not. A run that reported a failure said what it did, and the
// history read that follows confirms it; it is counted as an operation failure
// and not as an uncertain apply.
func (r *MigrationReconciler) observeMigrationRun(
	operation *operatorv1alpha1.MigrationOperationStatus,
	outcome operatorv1alpha1.MigrationRunOutcome,
) {
	if r.Telemetry == nil {
		return
	}
	switch outcome {
	case operatorv1alpha1.MigrationRunOutcomePartial, operatorv1alpha1.MigrationRunOutcomeUnknown:
		r.Telemetry.ObserveApply(telemetry.FamilyMigration, telemetry.ApplyUncertain)
		r.Telemetry.ObserveFailure(telemetry.FamilyMigration, telemetry.FailureStageApply, telemetry.FailureUncertain)
		r.observeMigrationOperation(operation, telemetry.OperationUncertain)
	case operatorv1alpha1.MigrationRunOutcomeFailed:
		r.Telemetry.ObserveFailure(telemetry.FamilyMigration, telemetry.FailureStageApply, telemetry.FailureOperation)
		r.observeMigrationOperation(operation, telemetry.OperationSucceeded)
	default:
		r.Telemetry.ObserveApply(telemetry.FamilyMigration, telemetry.ApplyCompleted)
		r.observeMigrationOperation(operation, telemetry.OperationSucceeded)
	}
}

// recordUnresolvedMigrationRun latches the run whose effect on the database
// nobody established, and names what a person has to go and look at: the
// attempt, the Job it ran as, the plan it was carrying out, and the database it
// addressed.
//
// It is a record rather than a condition because a condition is about now. Any
// later refusal rewrites the reason this run left, and a refusal that was
// rewritten says nothing about whether the mutation was ever accounted for.
// Only a reading of that same database with nothing pending removes it.
//
// Both callers retire an Apply claim, and the one place that writes an Apply
// claim names its plan, so the attempt and the plan are always known here.
func recordUnresolvedMigrationRun(
	migration *operatorv1alpha1.PtahMigration,
	operation *operatorv1alpha1.MigrationOperationStatus,
	run *operatorv1alpha1.MigrationRunStatus,
	reportedTarget string,
	now time.Time,
) {
	if run == nil {
		return
	}
	unresolved := &operatorv1alpha1.UnresolvedMigrationRunStatus{
		Outcome:      run.Outcome,
		OperationID:  operation.ID,
		JobName:      run.JobName,
		JobUID:       run.JobUID,
		PlanRef:      *operation.PlanRef,
		DispatchedBy: run.DispatchedBy.DeepCopy(),
		RecordedAt:   metav1.NewTime(now),
	}
	unresolved.TargetIdentityDigest = migrationRunTarget(migration, reportedTarget)
	migration.Status.UnresolvedRun = unresolved
}

// migrationRunTarget is the database a hold on a run names.
//
// The run's own account wins. A result frame names the target the Pod's Secret
// held, and the runner refuses an Apply whose target is not its plan's before
// Ptah starts (target_binding_mismatch). So a frame that names another target
// than the plan's reports a refusal that changed nothing, and the hold names
// where that refusal looked, which is the database a person would go and read.
//
// With no frame, or one that named no target or something the status schema would
// refuse, the hold names the database the plan was computed against, which is the
// last history this resource read. By the same refusal it is the only database the
// run can have changed, so a clean reading of it says what the run did, and a
// reading of another one settles nothing. The run's own record does not take that
// value: it says what the run reported, and the run reported nothing.
func migrationRunTarget(migration *operatorv1alpha1.PtahMigration, reportedTarget string) string {
	if sha256Digest.MatchString(reportedTarget) {
		return reportedTarget
	}
	if history := migration.Status.History; history != nil {
		return history.TargetIdentityDigest
	}
	return ""
}

// recordMigrationRunProvenance writes what the claim knows about the run it
// dispatched into the run's record.
//
// The claim was written before the Job existed and it outlives the Job, the result,
// the approval and the plan, none of which is read here. Two values come from
// beside it. A source other than OCI takes its source policy, and a ConfigMap
// source its ConfigMap revision, from status, which only a Resolve writes, and no
// Resolve runs while this claim stands. The database is the one the run's result named, and stays absent
// where it named none, since nothing then says where the run went.
//
// What the claim does not hold stays absent: a claim written by a release that
// copied less keeps its run's approver unknown, since an approval that holds the
// name today may be another decision.
func recordMigrationRunProvenance(
	run *operatorv1alpha1.MigrationRunStatus,
	migration *operatorv1alpha1.PtahMigration,
	operation *operatorv1alpha1.MigrationOperationStatus,
	reportedTarget string,
) {
	run.OperationID = operation.ID
	run.PlanRef = operation.PlanRef.DeepCopy()
	run.PlanFingerprint = operation.PlanFingerprint
	run.ArtifactDigest, run.Source = sourcebinding.MigrationPlanSource(
		operation.Source, migration.Status.ConfigMap, migration.Status.SourcePolicy)
	if sha256Digest.MatchString(reportedTarget) {
		run.TargetIdentityDigest = reportedTarget
	}
	run.ExecutionBindingID = operation.ExecutionBindingID
	run.Authorization = &operatorv1alpha1.MigrationRunAuthorizationStatus{
		Kind: operatorv1alpha1.MigrationRunAuthorizedByPolicy,
	}
	if operation.ApprovalRef != nil {
		run.Authorization = &operatorv1alpha1.MigrationRunAuthorizationStatus{
			Kind:        operatorv1alpha1.MigrationRunAuthorizedByApproval,
			ApprovalRef: operation.ApprovalRef.DeepCopy(),
			Approver:    operation.ApprovedBy.DeepCopy(),
			ApprovedAt:  operation.ApprovedAt.DeepCopy(),
		}
	}
}

// recordMigrationRunVerification records the first reading of a run's database
// after the run ended, in the status write that records the reading. A History
// claim is only ever taken with no Apply claim standing, so a reading harvested
// beside a finished run began after that run.
//
// A reading of another database says nothing about what the run did, so it leaves
// the run unverified, as it leaves an unresolved one unsettled. That covers a run
// that named no database, since a reading always names one: the run reported
// nothing, so a clean reading of the planned one is no statement about it. Its outcome is Unknown or Partial, which a wait stops on without
// a reading, and what settles its hold is not this record. A run with no operation ID
// was recorded by a release without this field and stays as it was.
func recordMigrationRunVerification(migration *operatorv1alpha1.PtahMigration) {
	run, history := migration.Status.LastRun, migration.Status.History
	if run == nil || run.FinishedAt == nil || run.OperationID == "" || run.Verification != nil || history == nil ||
		run.TargetIdentityDigest != history.TargetIdentityDigest {
		return
	}
	result := operatorv1alpha1.MigrationRunVerifiedPending
	switch migration.Status.Phase {
	case operatorv1alpha1.MigrationPhaseInSync:
		result = operatorv1alpha1.MigrationRunVerifiedInSync
	case operatorv1alpha1.MigrationPhaseBlocked:
		result = operatorv1alpha1.MigrationRunVerifiedBlocked
	}
	run.Verification = &operatorv1alpha1.MigrationRunVerificationStatus{
		ObservedAt:         history.ObservedAt,
		HistoryFingerprint: history.Fingerprint,
		CurrentVersion:     history.CurrentVersion,
		Result:             result,
	}
}

// targetLockReleaseForMigrationOperation builds the complete credential-free
// release request out of the claim that took the Lease. Every field is
// required: a release that names no epoch is refused outright, and one that
// names no duration cannot reproduce the request that acquired it.
func targetLockReleaseForMigrationOperation(
	operation *operatorv1alpha1.MigrationOperationStatus,
) (*operatorv1alpha1.TargetLockReleaseStatus, error) {
	if operation == nil {
		return nil, fmt.Errorf("persist target lock release: %w", mutationlifecycle.ErrIncompleteBinding)
	}
	return mutationlifecycle.OwedRelease(mutationlifecycle.LockBinding{
		CoordinationDigest:   operation.CoordinationDigest,
		OperationID:          operation.ID,
		LeaseEpoch:           operation.LeaseEpoch,
		LeaseDurationSeconds: operation.LeaseDurationSeconds,
	})
}

// stageMigrationLockRelease records the release on the resource so the caller's
// own status patch carries it. The obligation and the claim it came from move
// in one write, which is what makes the gap between them survivable: a manager
// that stops after the write finds the record and hands the realm back, and
// one that stops before it finds the claim and re-derives the same verdict.
//
// It is never staged for a claim that took no Lease, and refuses to replace a
// release already owed -- two obligations on one resource would mean one of
// them was silently dropped.
func stageMigrationLockRelease(
	migration *operatorv1alpha1.PtahMigration,
	operation *operatorv1alpha1.MigrationOperationStatus,
) error {
	if migration == nil {
		return fmt.Errorf("persist target lock release: migration is required")
	}
	if operation == nil || operation.LeaseEpoch == "" {
		return nil
	}
	release, err := targetLockReleaseForMigrationOperation(operation)
	if err != nil {
		return err
	}
	if migration.Status.PendingLockRelease != nil {
		return fmt.Errorf("persist target lock release: another release is already pending")
	}
	migration.Status.PendingLockRelease = release
	return nil
}

// completeMigrationPendingLockRelease performs the release the resource owes
// and clears the record only once it succeeded. A failed release leaves the
// record standing, so the next pass tries again rather than leaving the realm
// claimed until the Lease expires.
func (r *MigrationReconciler) completeMigrationPendingLockRelease(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) error {
	before := migration.DeepCopy()
	return mutationlifecycle.CompleteRelease(ctx, r.Locks, r.LockNamespace, migrationLockOwner{migration},
		func(ctx context.Context) error { return r.patchMigrationStatus(ctx, before, migration) })
}

// migrationRealmClaim describes a migration claim to the decision about what
// retiring it hands back. No migration claim carries out a proof: the History
// reading that settles a run takes no Lease.
func migrationRealmClaim(operation *operatorv1alpha1.MigrationOperationStatus) mutationlifecycle.RealmClaim {
	if operation == nil {
		return mutationlifecycle.RealmClaim{}
	}
	kind := migrationOperation(operation)
	return mutationlifecycle.RealmClaim{
		Mutating:    kind.Mutating,
		ServesProof: kind.ServesProof,
		Locked:      operation.LeaseEpoch != "",
	}
}

// retireMigrationClaim drops the active claim in one status write. The write
// carries everything the caller recorded on migration since before -- the run,
// the record of a run nobody accounted for, the phase and the conditions --
// and the database release the retirement owes, which
// mutationlifecycle.Retirement decides from the claim as it stood and why it is
// going. The release itself follows the write.
//
// The claim is the only stored thing that names the epoch its Lease was taken
// with, so the obligation moves into the write that drops the claim. A manager
// that stops after the write finds the record and hands the realm back on the
// next pass; one that stops before it finds the claim and reaches the same
// verdict again. Without that, every other claimant of the database waits out
// the whole lease duration -- sixteen minutes by default, and as much as a day
// where the claim asked for one -- for a claim that is already gone.
//
// A migration hands the realm back once nothing its claim dispatched can still
// write, so the caller asks mayStillWrite before the write, not after it: the
// obligation is recorded only where the release is safe, and a Lease left
// under a Pod that may still be running retains the claim and its renewal
// until the API server can confirm that workload stopped.
//
// Staging and releasing are best effort. The write carries the evidence of
// what a run did, which must not be lost to bookkeeping. Where the obligation
// cannot be staged the Lease expires as it would have, and a staged release
// that fails stays recorded for the top of the next pass.
func (r *MigrationReconciler) retireMigrationClaim(
	ctx context.Context,
	before, migration *operatorv1alpha1.PtahMigration,
	disposition mutationlifecycle.Disposition,
	mayStillWrite bool,
) error {
	operation := before.Status.ActiveOperation
	retirement := mutationlifecycle.Retirement{
		Claim:         migrationRealmClaim(operation),
		Disposition:   disposition,
		MayStillWrite: mayStillWrite,
	}
	if retirement.Releases() == mutationlifecycle.OwnerClaim {
		if err := stageMigrationLockRelease(migration, operation); err != nil {
			ctrl.LoggerFrom(ctx).Info("could not record the database release the claim owes", "error", err.Error())
		}
	}
	if disposition == mutationlifecycle.DispositionUnaccounted && mayStillWrite {
		// The record explains what is unknown; the claim still names the live
		// workload, its deadlines and its realm. Losing it would let deletion
		// collect the executor and would stop renewal under an isolated Pod.
		migration.Status.ActiveOperation = operation.DeepCopy()
	} else {
		migration.Status.ActiveOperation = nil
	}
	if err := r.patchMigrationStatus(ctx, before, migration); err != nil {
		return err
	}
	if migration.Status.PendingLockRelease == nil {
		return nil
	}
	if err := r.completeMigrationPendingLockRelease(ctx, migration); err != nil {
		ctrl.LoggerFrom(ctx).Info("could not release the database lock", "error", err.Error())
		r.event(migration, corev1.EventTypeWarning, "TargetLockReleaseOwed",
			"the database lock was not released and will be retried: %s", bounded(err.Error(), 256))
	}
	return nil
}

// An unresolved run is never harvested again, even when its original executor
// eventually reports success. Only a fresh History reading or acknowledgment
// can settle that record. This path waits for the workload and releases just
// its claim, preserving the original run evidence throughout.
func (r *MigrationReconciler) reconcileUnaccountedMigrationApply(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) (ctrl.Result, error) {
	// The common gate treats failed Job/Pod reads as still writing. Renewal
	// must continue there too: an unreadable workload is not a stopped one.
	if mayStillWrite, gone := r.dispatchedApplyMayStillWrite(ctx, migration.Namespace, migration.Status.ActiveOperation, nil); mayStillWrite {
		if _, _, err := r.acquireMigrationApplyLock(ctx, migration); err != nil {
			return ctrl.Result{}, err
		}
		// A Pod on a node that is gone keeps this wait going with no bound, as
		// it keeps a deletion's, so a person is told which Pod it is.
		r.warnStuckUnaccountedMigrationApplyPods(ctx, migration)
		r.warnMigrationApplyPodGone(migration, gone)
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	if err := r.scheduleStoppedMigrationJobCleanup(ctx, migration); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.retireMigrationClaim(ctx, migration.DeepCopy(), migration, mutationlifecycle.DispositionUnaccounted, false); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// scheduleStoppedMigrationJobCleanup schedules the cleanup of the Job a retained
// claim names, once nothing that claim dispatched can still write, and before the
// write that drops the claim.
//
// That write is the last moment admission accepts the TTL. The controller-write
// webhook admits a migration Job's cleanup only once the Job has finished and only
// on the Job an active claim names by UID. A Job still running when its run went
// unknown was refused the TTL then, and the claim was kept because the Job could
// still write; once the claim is gone nothing can schedule it, and the Job stays
// until the resource is deleted, holding a place in the namespace's Job quota.
//
// A refusal does not hold the claim: a Job admission will not let the manager
// touch is not a reason to keep the database. Any other failure does, and the pass
// is retried, because the claim is what makes the next attempt possible. A read of
// the Job that fails holds it the same way.
//
// A claim that never recorded its Job's UID records it first (adoptMigrationJob),
// since admission admits the TTL only on the Job a claim names by UID, and names the
// Job in the run it recorded unknown. The pass that recorded the run does that for a
// claim it keeps, so a claim reaches here without one where an earlier release kept
// it, where that pass could not read the name, or where the Job under the name is not
// the claim's. A Job this resource does not own exactly is another's, and is left
// alone. A Job it owns that fails what the claim fixes is not recorded
// (unrecordedMigrationJobRefusal), and a Warning names it, because this is the last
// pass that can. A write of the UID that fails holds the claim too.
//
// A deleting resource is never held for any of that, because a failure that kept
// recurring would keep the finalizer on. A Job that goes with the resource needs no
// TTL (migrationJobGoesWithResource). One that outlives it, under a deletion that
// orphans dependents, still gets its TTL, since nothing else collects it once its
// owner is gone. A failure on the way is reported as MigrationJobCleanupDeferred,
// and the claim goes.
func (r *MigrationReconciler) scheduleStoppedMigrationJobCleanup(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) error {
	err := r.scheduleStoppedMigrationJobTTL(ctx, migration)
	if err == nil || migration.DeletionTimestamp == nil {
		return err
	}
	operation := migration.Status.ActiveOperation
	r.migrationJobCleanupNotScheduled(migration, operation,
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: migration.Namespace, Name: operation.JobName}}, err)
	return nil
}

// scheduleStoppedMigrationJobTTL is scheduleStoppedMigrationJobCleanup up to the
// failure it returns.
func (r *MigrationReconciler) scheduleStoppedMigrationJobTTL(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
) error {
	operation := migration.Status.ActiveOperation
	job := &batchv1.Job{}
	key := types.NamespacedName{Namespace: migration.Namespace, Name: operation.JobName}
	switch err := r.directReader().Get(ctx, key, job); {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("read the stopped Apply Job: %w", err)
	}
	if migrationJobGoesWithResource(migration, job) {
		return nil
	}
	if operation.JobUID == "" {
		if refusal := unrecordedMigrationJobRefusal(migration, job); refusal != nil {
			if job.Spec.TTLSecondsAfterFinished == nil {
				r.migrationJobCleanupNotScheduled(migration, operation, job, refusal)
			}
			return nil
		}
		adopted, err := r.adoptMigrationJob(ctx, migration, job)
		if err != nil {
			return fmt.Errorf("record the stopped Apply Job: %w", err)
		}
		if !adopted {
			// Another resource's Job holds the name, and admission would refuse
			// its TTL.
			return nil
		}
		operation = migration.Status.ActiveOperation
	}
	if job.UID != operation.JobUID {
		// The name holds a later Job, and admission would refuse its TTL.
		return nil
	}
	_, err := r.settleMigrationJobCleanup(ctx, migration, job, r.scheduleUnaccountedMigrationJobCleanup(ctx, migration, job))
	return err
}

// scheduleUnaccountedMigrationJobCleanup schedules the cleanup of the Job of an
// Apply nobody accounted for, by the rule every migration run keeps its Pod log by:
// what the run's own Pod reported, and whether a person approved it. No report of a
// dirty revision reaches here, so a run that reported Failed keeps the short TTL
// whatever it left behind. A Job that already carries a TTL keeps it.
func (r *MigrationReconciler) scheduleUnaccountedMigrationJobCleanup(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	job *batchv1.Job,
) error {
	if job.Spec.TTLSecondsAfterFinished != nil {
		return nil
	}
	operation := migration.Status.ActiveOperation
	approved := operation != nil && operation.ApprovalRef != nil
	keepLog := jobclaim.MigrationRunKeepsLog(approved, r.reportedMigrationOutcome(ctx, job, operation), false)
	return retainFailedApplyJob(ctx, r.Client, job, keepLog, func(text string) {
		// A Job deleted with its resource keeps its log for neither time.
		if !migrationJobGoesWithResource(migration, job) {
			r.event(migration, corev1.EventTypeWarning, "FailedApplyLogShortened", "%s", text)
		}
	})
}

// settleMigrationJobCleanupAnswer settles the answer to a migration Job's cleanup
// TTL write by the rule both families keep (settleJobCleanupAnswer). A Warning
// names a Job admission refused the TTL.
func (r *MigrationReconciler) settleMigrationJobCleanupAnswer(
	migration *operatorv1alpha1.PtahMigration,
	operation *operatorv1alpha1.MigrationOperationStatus,
	job *batchv1.Job,
	err error,
) error {
	return settleJobCleanupAnswer(err, func(refusal error) {
		r.migrationJobCleanupNotScheduled(migration, operation, job, refusal)
	})
}

// migrationJobCleanupNotScheduled says that a Job will not be collected by a TTL.
// Nothing else collects it while its owner lives.
func (r *MigrationReconciler) migrationJobCleanupNotScheduled(
	migration *operatorv1alpha1.PtahMigration,
	operation *operatorv1alpha1.MigrationOperationStatus,
	job *batchv1.Job,
	err error,
) {
	r.event(migration, corev1.EventTypeWarning, "MigrationJobCleanupDeferred",
		"%s Job %q has no cleanup scheduled, so it stays until it is deleted by hand or with its owner: %s",
		operation.Type, job.Name, bounded(err.Error(), 512))
}

// dispatchedApplyMayStillWrite reports whether the Apply this claim dispatched
// could still be executing SQL: its Job has not reached a terminal condition,
// a Pod that Job owns has not stopped, or a Pod it had is gone with nothing to
// say it stopped and the claim's Lease term has not ended
// (migrationApplyPodGone). The identity it asks that about comes from the
// claim, from the Job the caller already read, or -- when the claim never
// recorded a UID -- from the API server under the name the claim reserved.
// Where the Pod-gone hold is what keeps it, it also returns that hold, so the
// caller can say why it waits and until when; it is nil otherwise.
//
// It decides whether the database may be handed back. An uncertain outcome
// says nothing about whether the executor is still running, and releasing the
// Lease under a live Pod is the one thing the Lease exists to prevent -- the
// next claimant acquires it and runs DDL beside that executor. So a Pod that
// has not stopped, and a read that could not say, both keep the original claim
// and its renewable Lease. migrationApplyLeaseGrace is the fallback horizon
// if no manager can continue the renewal.
func (r *MigrationReconciler) dispatchedApplyMayStillWrite(
	ctx context.Context,
	namespace string,
	operation *operatorv1alpha1.MigrationOperationStatus,
	job *batchv1.Job,
) (bool, *applyPodGoneHold) {
	jobName, jobUID := operation.JobName, operation.JobUID
	if jobUID == "" && job != nil {
		jobName, jobUID = job.Name, job.UID
	}
	if jobUID == "" && jobName == "" {
		// Nothing was named and nothing was created, so nothing can be writing.
		return false, nil
	}
	if job == nil || job.UID != jobUID {
		// The caller had no snapshot of this claim's Job, or held a different
		// object under the same name. Either way whether that Job can still
		// start a Pod is unanswered, and the Pod list does not answer it: a Job
		// the scheduler has not reached owns no Pod yet and is still about to
		// run SQL. The continuity-loss path reaches here with a UID and no
		// snapshot, so reading the Job is what keeps the Lease held.
		//
		// A claim with no UID is not evidence that nothing was created either.
		// A create that fails with anything other than AlreadyExists leaves the
		// question open: a client timeout or a 5xx after the write persisted
		// leaves a Job running under the name this claim reserved, and nothing
		// collects it while the migration lives.
		job = nil
		if jobName != "" {
			dispatched := &batchv1.Job{}
			key := types.NamespacedName{Namespace: namespace, Name: jobName}
			switch err := r.directReader().Get(ctx, key, dispatched); {
			case apierrors.IsNotFound(err):
				// Nothing stands under the reserved name. With no UID recorded
				// that is as close as the controller comes to proof the create
				// never landed; with one, this claim's Job is gone and only the
				// Pods it owned can still be running, which the read below
				// settles.
				if jobUID == "" {
					return false, nil
				}
			case err != nil:
				ctrl.LoggerFrom(ctx).Info("could not read the dispatched Apply Job", "error", err.Error())
				return true, nil
			default:
				if jobUID == "" || dispatched.UID == jobUID {
					job, jobName, jobUID = dispatched, dispatched.Name, dispatched.UID
				}
				// Otherwise a different object holds the name, so this claim's
				// Job is gone and only its Pods matter.
			}
		}
	}
	if job != nil && job.UID == jobUID && !jobTerminal(job) {
		return true, nil
	}
	pods, err := podsOwnedByJob(ctx, r.directReader(), namespace, jobName, jobUID)
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("could not read the dispatched Apply's Pods", "error", err.Error())
		return true, nil
	}
	var unconfirmed *corev1.Pod
	var why unconfirmedStop
	for _, pod := range pods {
		if pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
			return true, nil
		}
		if unconfirmed == nil {
			if stop := podStopUnconfirmed(pod); stop != stopConfirmed {
				unconfirmed, why = pod, stop
			}
		}
	}
	if unconfirmed != nil || len(pods) == 0 && migrationApplyPodGone(job) {
		if until := migrationApplyLeaseTermEnd(operation); r.now().Before(until) {
			hold := &applyPodGoneHold{jobName: jobName, jobUID: jobUID, until: until}
			if unconfirmed != nil {
				hold.podName, hold.podPhase, hold.stop = unconfirmed.Name, unconfirmed.Status.Phase, why
			}
			return true, hold
		}
	}
	return false, nil
}

// applyPodGoneHold is the wait dispatchedApplyMayStillWrite reports where
// nothing says the executor of the claim's Job stopped: the API server has no
// Pod of that Job left (migrationApplyPodGone), or a Pod stands whose terminal
// phase is not the kubelet's (podStopUnconfirmed). It names the Job, by the
// name and the UID it asked about, the end of the claim's Lease term, when the
// wait ends, and the standing Pod, where there is one.
type applyPodGoneHold struct {
	jobName string
	jobUID  types.UID
	until   time.Time
	// podName and podPhase are the standing Pod, and empty where none stands.
	podName  string
	podPhase corev1.PodPhase
	// stop is why nothing says that Pod's executor stopped.
	stop unconfirmedStop
}

// unconfirmedStop is what podStopUnconfirmed finds on a Pod: whether its
// terminal phase comes with the kubelet's account that the executor stopped,
// and where it does not, why not.
type unconfirmedStop int

const (
	// stopConfirmed is a Pod that has not ended, or one whose executor the
	// kubelet accounted for.
	stopConfirmed unconfirmedStop = iota
	// stopUnconfirmedRunning is a terminal Pod whose executor reads running.
	stopUnconfirmedRunning
	// stopUnconfirmedByPodGC is a Pod under PodGC's DisruptionTarget condition
	// whose executor never read terminated.
	stopUnconfirmedByPodGC
)

// podGCDeletionReason is the reason of the DisruptionTarget condition PodGC
// writes, with the Failed phase, on a Pod whose Node object is gone
// (pkg/controller/podgc, gcOrphaned, v1.35.8, v1.36.4 and v1.37.0). k8s.io/api
// declares no constant for it.
const podGCDeletionReason = "DeletionByPodGC"

// podStopUnconfirmed reports whether a Pod that reads Succeeded or Failed has
// that phase without the kubelet's account that its executor stopped, and why,
// so it is read as a Pod that is gone (migrationApplyPodGone).
//
// The kubelet does not publish a terminal phase for a Pod that could still have
// a running container: mergePodStatus holds the phase back until the pod worker
// has stopped the Pod's containers, and TerminatePod writes each container of
// an initialized Pod that is not terminated as terminated, reason
// ContainerStatusUnknown (pkg/kubelet/status, v1.35.8, v1.36.4 and v1.37.0). So
// a terminal Pod whose executor reads running took its phase from something
// else. PodGC writes it (pkg/controller/podgc, markFailedAndDeletePod, the same
// releases), and only on a Pod that is not already Succeeded or Failed: on a
// Pod whose Node object is still gone after its 40-second quarantine, with the
// DisruptionTarget condition (gcOrphaned), and on a terminating Pod on a node
// that is not ready and is tainted node.kubernetes.io/out-of-service, with no
// condition (gcTerminating). It keeps the container statuses the kubelet last
// reported, and then force-deletes the Pod. Where that delete fails, or succeeds
// while another finalizer holds the Pod, the Pod stands Failed while its
// container can still run on a machine the API server cannot reach. Under the
// condition, an executor that reads waiting, or nothing, may have started since
// its kubelet last reported, so anything short of terminated is unconfirmed too.
// With no condition only a running executor is: an out-of-service taint is a
// person's word that the node is shut down.
//
// A terminated executor, ContainerStatusUnknown included, is the kubelet's
// account that the container is not running: it writes ContainerStatusUnknown
// when it has ended the Pod, and when the runtime no longer lists a container
// that was running (convertToAPIContainerStatuses). An executor the kubelet
// never started, on a Pod it ended itself, is confirmed too: an admission
// refusal such as OutOfcpu records no container, and a Pod ended before it
// initialized leaves its executor waiting.
func podStopUnconfirmed(pod *corev1.Pod) unconfirmedStop {
	if pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
		return stopConfirmed
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != executorContainerName {
			continue
		}
		if status.State.Terminated != nil {
			return stopConfirmed
		}
		if status.State.Running != nil {
			return stopUnconfirmedRunning
		}
		break
	}
	if deletedByPodGC(pod) {
		return stopUnconfirmedByPodGC
	}
	return stopConfirmed
}

// migrationApplyPodGone reports whether a Pod of the claim's Job may be gone
// with nothing to say that its executor stopped, where the claim lists none.
// job is the claim's Job, which has finished here, or nil where it is gone.
//
// A Pod is gone from the API server without its kubelet saying so when a
// person deletes it with --force, deletes its Job and then the Pod, or deletes
// its Node object, and when PodGC force-deletes a terminating Pod on a node
// that is not ready and is tainted node.kubernetes.io/out-of-service. On a node
// the API server cannot reach the container can still be running and writing.
// The Job controller keeps its job-tracking finalizer on a Pod it has not
// accounted for, and with podReplacementPolicy Failed it accounts for a Pod
// that is deleted but has not failed only once the Job is past its deadline.
// Before that, a forced delete leaves the Pod standing Terminating. A deleted
// Job's Pods lose the finalizer at once, and so does a Pod PodGC marks Failed,
// whether because its Node object is gone or because it is terminating on an
// out-of-service node.
//
// A finished Job with no Pod failed had no Pod to lose: the Job controller marks
// a Job finished only once every Pod it created is counted, and counts a Pod
// that did not succeed as failed (pkg/controller/job, enactJobFinished and
// trackJobStatusAndRemoveFinalizers, 1.35 and 1.37). That is a Job whose Pod the
// API server refused, or one that completed. A Job that is gone says nothing,
// so it is read as one that had a Pod.
func migrationApplyPodGone(job *batchv1.Job) bool {
	return job == nil || job.Status.Failed > 0
}

// migrationApplyLeaseTermEnd is when the Lease an Apply claim took runs out if
// it is never renewed: the claim's start plus the duration it took the Lease
// for. migrationLeaseDuration sizes that duration so the Apply's executor cannot
// still be running at its end, wherever its Pod is. The window ends at the
// claim's absolute execution deadline, which the runner holds its child to on
// its own clock, killing it runner.ChildStopDelay later, and the Job's deadline
// grace and migrationApplyLeaseGrace follow it. Both fields are written with the
// claim, so a later release reads the term the claim was dispatched under.
func migrationApplyLeaseTermEnd(operation *operatorv1alpha1.MigrationOperationStatus) time.Time {
	return operation.StartedAt.Add(time.Duration(operation.LeaseDurationSeconds) * time.Second)
}

// finishUncertainMigrationApply is where an Apply goes when the controller
// cannot read what it did. The resource is blocked; the claim remains while
// its workload may still write. A fresh database history or acknowledgment
// settles the record before another Apply can be authorized.
//
// reportedTarget is the database the run's result named, and is empty wherever
// no result frame was read -- which is most of the ways in. A run the runner
// refused because its Secret named another target arrives here through exactly
// one of them, with that target named. Naming the planned database instead
// would make the record say something the run's own result contradicts.
//
// Whether the database goes back in the same write depends on whether anything
// the claim dispatched can still write, and that is read here, before the
// write, so the write records the release only where it is safe.
func (r *MigrationReconciler) finishUncertainMigrationApply(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	job *batchv1.Job,
	failure error,
	reportedTarget string,
) (ctrl.Result, error) {
	job, unread, err := r.adoptUnrecordedApplyJob(ctx, migration, job)
	if err != nil {
		return ctrl.Result{}, err
	}
	mayStillWrite := unread
	if !unread {
		var gone *applyPodGoneHold
		mayStillWrite, gone = r.dispatchedApplyMayStillWrite(ctx, migration.Namespace, migration.Status.ActiveOperation, job)
		r.warnMigrationApplyPodGone(migration, gone)
	}
	return r.retireUncertainMigrationApply(ctx, migration, job, failure, reportedTarget, mayStillWrite)
}

// adoptUnrecordedApplyJob records the Job an Apply claim dispatched before the run
// is recorded unknown, where the claim never recorded its UID, and returns the Job
// the rest of the pass settles: the one it recorded, or job as it was handed in. It
// reports unread where it could not read the name the claim reserved.
//
// The claim that never recorded a UID is one whose pass created the Job and
// stopped, or lost the create's answer, before it wrote the UID; a release that
// moved the executor then meets the claim before any pass has adopted the Job. With
// the UID recorded, the Job is settled by the rule a recorded one is. A finished
// Job takes its cleanup TTL in this pass and the run names its log. A running one
// keeps the claim, and the pass that retires it once the Job has stopped schedules
// the TTL (scheduleStoppedMigrationJobCleanup). Without it, admission admits no TTL
// on the Job, which stays until it is deleted by hand or with its owner.
//
// A Job this resource does not own exactly is not adopted (adoptMigrationJob), and
// neither is one it owns that fails what the claim fixes without a rebuild
// (unrecordedMigrationJobRefusal). That one is still the Job under the claim's name,
// so it is handed on for the run to name, and the pass that drops the claim says it
// stays. A read that fails adopts nothing and records the run all the same, and the
// caller keeps the claim and its Lease, as it does for any read that cannot say
// whether the Job may still write (dispatchedApplyMayStillWrite). The pass that
// retires the claim records the UID then. A write that fails fails the pass before
// anything else is recorded, so the retry finds the claim as it was.
func (r *MigrationReconciler) adoptUnrecordedApplyJob(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	job *batchv1.Job,
) (settled *batchv1.Job, unread bool, err error) {
	operation := migration.Status.ActiveOperation
	if operation.JobUID != "" {
		return job, false, nil
	}
	standing := job
	if standing == nil {
		standing = &batchv1.Job{}
		key := types.NamespacedName{Namespace: migration.Namespace, Name: operation.JobName}
		switch readErr := r.directReader().Get(ctx, key, standing); {
		case apierrors.IsNotFound(readErr):
			return nil, false, nil
		case readErr != nil:
			ctrl.LoggerFrom(ctx).Info("could not read the dispatched Apply Job to record it",
				"job", operation.JobName, "error", readErr.Error())
			return nil, true, nil
		}
	}
	if unrecordedMigrationJobRefusal(migration, standing) != nil {
		return standing, false, nil
	}
	adopted, writeErr := r.adoptMigrationJob(ctx, migration, standing)
	if writeErr != nil {
		return nil, false, fmt.Errorf("record the dispatched Apply Job: %w", writeErr)
	}
	if adopted {
		return standing, false, nil
	}
	return job, false, nil
}

// unrecordedMigrationJobRefusal says why the Job under the name an unrecorded claim
// reserved, which this resource owns exactly, is not one the claim may record: it
// fails what the claim fixes without a rebuild (validateMigrationJobEnvelope), the
// match admission holds the Job's cleanup TTL to. It is nil for a Job the claim may
// record, and for one the claim would not adopt in any case: one a claim with a UID
// names, or one this resource does not own exactly.
//
// Owning the Job does not make it the claim's. The controller-write webhook holds
// only the manager's own creates to the claim (validateMigrationJobCreate), so a Job
// anyone else created under the name, with this resource as its owner, is held to
// nothing. holdMigrationJobToItsClaim refuses such a Job, and recording its UID would
// make it the claim's after all: the Pod fence would bind to it, and the pass that
// retires the claim would ask for its TTL. The claim never records it, and the Job
// stays until it is deleted by hand or with its owner.
func unrecordedMigrationJobRefusal(migration *operatorv1alpha1.PtahMigration, job *batchv1.Job) error {
	if job == nil {
		return nil
	}
	if verdict, _ := mutationlifecycle.VerdictFor(migrationJobClaim(migration, job)); verdict != mutationlifecycle.VerdictAdopt {
		return nil
	}
	if err := validateMigrationJobEnvelope(job, migration); err != nil {
		return unrecordedJobRefusal(err)
	}
	return nil
}

// migrationJobGoesWithResource reports whether job goes when the migration being
// deleted goes, so that nothing of it outlives the resource: no TTL to collect it
// later and no Pod log to read after it. Every place that treats a deleting
// resource's Job as gone asks this, rather than whether the resource is deleting.
//
// The resource controls its Job, and the Job its Pods. Once the finalizer comes
// off, the garbage collector deletes the Job and its Pod with the PtahMigration,
// under the default propagation and the foreground one alike. Other finalizers on
// the resource only delay that.
//
// A deletion that orphans dependents is the exception. The garbage collector takes
// the owner reference off the Job and then the orphan finalizer off the resource,
// so a Job the resource still carries that finalizer over, or no longer controls,
// outlives it, and its TTL is what collects it. A Job that is itself being deleted
// goes in any case.
//
// The chart's orphan-deletion guard refuses such a deletion at admission
// (internal/crdupgrade/orphan_deletion_guard.go), and a pass can meet one all the
// same: a resource deleted that way before the guard was installed keeps the
// orphan finalizer until it is deleted again with a named propagation, and
// deleting the CRD deletes every resource without admission, honoring the
// orphan finalizer one carries.
func migrationJobGoesWithResource(migration *operatorv1alpha1.PtahMigration, job *batchv1.Job) bool {
	switch {
	case migration.DeletionTimestamp == nil || job == nil:
		return false
	case job.DeletionTimestamp != nil:
		return true
	default:
		return metav1.IsControlledBy(job, migration) &&
			!slices.Contains(migration.Finalizers, metav1.FinalizerOrphanDependents)
	}
}

// migrationApplyLogPointer is failedApplyLogPointer for a migration's Apply Job,
// which a deletion may take with the resource. The TTL is still asked for, but it
// does not keep such a Job past its owner, so the record says the log goes rather
// than where to read it for a day. A Job that outlives the resource gets the usual
// pointer, which says the log stays until the Job is deleted where the caller says
// the Job stays.
//
// A Job already being deleted may have lost its Pod before this pass read it: a
// foreground deletion deletes the Pods first. Its record says the log was there.
// A log that was on a node that is gone was never readable through the Job, so
// its record says where it was, as failedApplyLogPointer does for any Job.
func migrationApplyLogPointer(
	migration *operatorv1alpha1.PtahMigration,
	job *batchv1.Job,
	reading applyLogReading,
	stays bool,
) string {
	if reading.nodeGone() || !migrationJobGoesWithResource(migration, job) {
		return failedApplyLogPointer(job, reading, stays)
	}
	switch subject := applyLogSubject(reading); {
	case subject == "":
		return ""
	case job.DeletionTimestamp != nil:
		return fmt.Sprintf("%s was in the Pod log of Job %s, which is being deleted with its Pod", subject, job.Name)
	default:
		return fmt.Sprintf("%s is in the Pod log of Job %s, and the Job and its Pod are deleted with the PtahMigration",
			subject, job.Name)
	}
}

// retireUncertainMigrationApply is finishUncertainMigrationApply for a caller
// that already knows whether anything the claim dispatched can still write.
func (r *MigrationReconciler) retireUncertainMigrationApply(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	job *batchv1.Job,
	failure error,
	reportedTarget string,
	mayStillWrite bool,
) (ctrl.Result, error) {
	operation := migration.Status.ActiveOperation
	// retain keeps the claim past this write. A Job that may still write keeps it,
	// and so does a TTL write that met a newer version of the Job.
	retain := mayStillWrite
	if job != nil {
		// Scheduling the Job's cleanup is tidiness; recording a run nobody
		// accounted for is the point. A TTL this manager cannot set leaves a
		// finished Job in place until it is deleted with its owner. A record it
		// cannot write leaves a claim active over a Job a later pass can bind
		// and process -- the exact replay this path exists to refuse.
		//
		// The guard refuses the cleanup patch whenever the claim does not name
		// this Job by UID. finishUncertainMigrationApply has recorded the UID of
		// the Job a claim dispatched (adoptUnrecordedApplyJob), so that is a Job
		// this resource does not own exactly, a later Job under the name, or the
		// Job of a deleting resource, which the garbage collector takes with its
		// owner. So the failure is reported and the record is written. A Job
		// this resource owns that the claim does not record, because it fails
		// what the claim fixes, is refused for certain, so the TTL is not asked
		// for, and the pass that drops the claim says the Job stays.
		//
		// A conflict says the Job changed between the read and the patch, as it
		// does when the Job controller writes its status. Admission admits the
		// TTL only while the claim names the Job, so the claim stays for the pass
		// that retires it, which reads the Job again and asks once more
		// (scheduleStoppedMigrationJobCleanup). A deleting resource whose Job goes
		// with it does not wait for it (migrationJobGoesWithResource). One whose
		// Job outlives it waits one pass, which does not return what it meets.
		//
		// It refuses it on a Job that has not finished as well. Where the claim
		// names this Job and stays because the Job may still write, the pass
		// that retires the claim once nothing can write schedules the cleanup
		// (scheduleStoppedMigrationJobCleanup), so it is not asked for here. That
		// covers a finished Job whose Pod has not stopped too: the TTL then follows
		// what the stopped Pod reported, rather than a report it has not made yet.
		later := mayStillWrite && job.UID == operation.JobUID
		// stays is a Job whose TTL write failed in a way the Warning reports as
		// the Job staying until it is deleted, so the record says the same.
		stays := false
		switch refusal := unrecordedMigrationJobRefusal(migration, job); {
		case refusal != nil:
			if !mayStillWrite && job.Spec.TTLSecondsAfterFinished == nil {
				r.migrationJobCleanupNotScheduled(migration, operation, job, refusal)
			}
		case !later:
			switch err := r.scheduleUnaccountedMigrationJobCleanup(ctx, migration, job); {
			case err == nil, apierrors.IsNotFound(err):
				// A Job deleted since it was read stays nowhere, so nothing
				// is said about it.
			case apierrors.IsConflict(err) && job.UID == operation.JobUID && !migrationJobGoesWithResource(migration, job):
				retain = true
			default:
				stays = true
				r.migrationJobCleanupNotScheduled(migration, operation, job, err)
			}
		}
		if pointer := migrationApplyLogPointer(migration, job, failedApplyLogReading(ctx, r.directReader(), job, failure), stays); pointer != "" {
			failure = fmt.Errorf("%w. %s", failure, pointer)
		}
	}
	before := migration.DeepCopy()
	finishedAt := metav1.NewTime(r.now())
	run := &operatorv1alpha1.MigrationRunStatus{
		Outcome:    operatorv1alpha1.MigrationRunOutcomeUnknown,
		StartedAt:  operation.StartedAt,
		FinishedAt: &finishedAt,
		Message:    bounded(failure.Error(), 1024),
	}
	switch {
	case job != nil && (operation.JobUID == "" || job.UID == operation.JobUID):
		run.JobName = job.Name
		run.JobUID = job.UID
		run.DispatchedBy = dispatcherRecord(job)
	case operation.JobUID != "":
		// Either no Job was handed in, or the one that was is not this claim's.
		// A Job that took the reserved name after this claim's was gone is a
		// later attempt, and naming it would point whoever has to account for
		// the run at an execution that did not perform it.
		//
		// The Job is gone -- collected, or removed by hand -- and the claim is
		// the only thing left that knows what ran. That is exactly when naming
		// it matters: status.lastRun exists so a person can see what happened
		// without the Job, and the commonest way into this branch is the Job
		// being missing. The UID is taken from the claim rather than the name
		// alone, because it is what separates this attempt from a later one
		// that reused the name.
		//
		// A recorded UID is also the proof a Job existed. A claim that started
		// a dispatch and never recorded one names nothing here, because the
		// name it reserved is not evidence that anything was created under it.
		run.JobName = operation.JobName
		run.JobUID = operation.JobUID
	}
	recordMigrationRunProvenance(run, migration, operation, reportedTarget)
	migration.Status.LastRun = run
	recordUnresolvedMigrationRun(migration, operation, run, reportedTarget, r.now())
	migration.Status.Plan = nil
	migration.Status.Phase = operatorv1alpha1.MigrationPhaseBlocked
	setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationBlocked, metav1.ConditionTrue,
		operatorv1alpha1.ReasonApplyOutcomeUnknown, bounded(failure.Error(), 1024))
	setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationReady, metav1.ConditionFalse,
		operatorv1alpha1.ReasonApplyOutcomeUnknown, "What the dispatched run did is unknown until the database is read")
	setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationProgressing, metav1.ConditionFalse,
		operatorv1alpha1.ReasonApplyOutcomeUnknown, "The dispatched run's outcome is unknown and may not be retried")
	setMigrationTargetFailure(migration, failure)
	next := metav1.NewTime(r.now().Add(migrationInterval(migration)))
	migration.Status.NextReconciliationTime = &next
	if err := r.retireMigrationClaim(
		ctx, before, migration, mutationlifecycle.DispositionUnaccounted, retain,
	); err != nil {
		return ctrl.Result{}, err
	}
	r.event(migration, corev1.EventTypeWarning, "MigrationRunUncertain", "%s",
		bounded(failure.Error(), 512))
	if r.Telemetry != nil {
		r.Telemetry.ObserveApply(telemetry.FamilyMigration, telemetry.ApplyUncertain)
		r.Telemetry.ObserveFailure(telemetry.FamilyMigration, telemetry.FailureStageApply, telemetry.FailureUncertain)
	}
	r.observeMigrationOperation(operation, telemetry.OperationUncertain)
	// The reading that clears this record is the one this return schedules.
	//
	// Nothing else would. A status patch bumps no generation, the primary
	// watch filters on generation, annotations and labels, and the cache
	// resync re-delivers an unchanged object into the same filter. Where a Job
	// survives, marking it for cleanup above is an update to an owned object,
	// and that is what woke the resource -- so the shape that needed the
	// requeue most was the one shape that never got it: an Apply whose create
	// was never confirmed, or whose Job is already gone, leaves no owned
	// object behind to produce an event at all.
	if retain {
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	return requeueAtDeadline(migration.Status.NextReconciliationTime, r.now()), nil
}

// reportedMigrationOutcome is the outcome this Job's Pod reported, read the way the
// webhook reads it. This path blocks the resource whatever the run reported, because
// something else may have stopped it: an edit of the resource, a changed component,
// another database. Only what the run reported earns the long TTL, so an edit cannot.
// A read that fails leaves the outcome unknown, and the webhook, which reads the Pods
// itself, answers next.
func (r *MigrationReconciler) reportedMigrationOutcome(
	ctx context.Context,
	job *batchv1.Job,
	operation *operatorv1alpha1.MigrationOperationStatus,
) operatorv1alpha1.MigrationRunOutcome {
	if operation == nil {
		return operatorv1alpha1.MigrationRunOutcomeUnknown
	}
	pods := &corev1.PodList{}
	if err := r.directReader().List(ctx, pods, client.InNamespace(job.Namespace)); err != nil {
		ctrl.LoggerFrom(ctx).Info("could not read what the dispatched Apply reported", "job", job.Name, "error", err.Error())
		return operatorv1alpha1.MigrationRunOutcomeUnknown
	}
	return jobclaim.ReportedMigrationRun(pods.Items, job.UID, operation.ID)
}

// markMigrationApprovalsStale withdraws the decisions of this migration that name
// any plan but keep, so that a plan published later waits for a person even if it
// is the plan they approved. A plan's name comes from its fingerprint and an
// identical plan is the object already stored, so without this a plan that a
// reading replaced comes back with its UID and runs under the old approval, with
// nobody watching and after the person was told it authorized nothing.
//
// It is the one thing that makes a migration approval stale, and it answers where
// a read ended rather than where the plan went: a refusal and a reading that
// leaves no plan keep nothing, and a published plan keeps its own. A read that
// ends at the plan it began with keeps the decision, and so does a plan discarded
// between two reads, until the next one says what is current.
//
// Every approval of the migration, rather than those of the plan its status
// names, because a discarded plan leaves its status naming none. One already
// spent stays as the record of the run it authorized, and one being deleted
// authorizes nothing.
//
// The list is read from the API server. An approval admitted just before this
// pass may not have reached the cache, and it is the one this exists for.
func (r *MigrationReconciler) markMigrationApprovalsStale(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	keep *operatorv1alpha1.ImmutableObjectReference,
	reason operatorv1alpha1.ConditionReason,
	message string,
) error {
	return r.markMigrationApprovalsStaleWhere(ctx, migration, reason, message,
		func(approval *operatorv1alpha1.PtahMigrationApproval) bool {
			return keep == nil || approval.Spec.PlanRef.UID != keep.UID
		})
}

// markMigrationApprovalsStaleWhere is the writer, for the approvals of this
// migration that withdraw selects among those still able to authorize a run.
func (r *MigrationReconciler) markMigrationApprovalsStaleWhere(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	reason operatorv1alpha1.ConditionReason,
	message string,
	withdraw func(*operatorv1alpha1.PtahMigrationApproval) bool,
) error {
	approvals := &operatorv1alpha1.PtahMigrationApprovalList{}
	if err := r.directReader().List(ctx, approvals, client.InNamespace(migration.Namespace)); err != nil {
		return fmt.Errorf("list migration approvals to withdraw: %w", err)
	}
	for index := range approvals.Items {
		approval := &approvals.Items[index]
		if approval.Spec.MigrationRef.UID != migration.UID || approval.DeletionTimestamp != nil ||
			!withdraw(approval) ||
			meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalStale) ||
			meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalConsumed) {
			continue
		}
		if err := r.markMigrationApprovalStale(ctx, approval, reason, message); err != nil {
			return err
		}
	}
	return nil
}

// markMigrationApprovalStale writes the mark on one approval, and answers nothing
// for one that is gone: a deleted approval authorizes nothing either.
func (r *MigrationReconciler) markMigrationApprovalStale(
	ctx context.Context,
	approval *operatorv1alpha1.PtahMigrationApproval,
	reason operatorv1alpha1.ConditionReason,
	message string,
) error {
	before := approval.DeepCopy()
	meta.SetStatusCondition(&approval.Status.Conditions, metav1.Condition{
		Type:               operatorv1alpha1.ConditionApprovalStale,
		Status:             metav1.ConditionTrue,
		Reason:             string(reason),
		Message:            message,
		ObservedGeneration: approval.Generation,
		LastTransitionTime: metav1.NewTime(r.now()),
	})
	approval.Status.ObservedGeneration = approval.Generation
	if err := r.Client.Status().Patch(ctx, approval, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("mark migration approval %s stale: %w", approval.Name, err)
	}
	r.event(approval, corev1.EventTypeWarning, "ApprovalStale", "%s", message)
	if r.Telemetry != nil {
		r.Telemetry.ObserveApproval(telemetry.FamilyMigration, telemetry.ApprovalStale)
	}
	return nil
}

// discardMigrationPlan drops a plan the current evidence no longer supports.
// The next reading of the history publishes the plan that does.
func (r *MigrationReconciler) discardMigrationPlan(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	failure error,
) (ctrl.Result, error) {
	before := migration.DeepCopy()
	migration.Status.Plan = nil
	migration.Status.Phase = operatorv1alpha1.MigrationPhasePending
	setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationApprovalRequired, metav1.ConditionFalse,
		operatorv1alpha1.ReasonPlanNoLongerCurrent, bounded(failure.Error(), 512))
	setMigrationCondition(migration, operatorv1alpha1.ConditionMigrationReady, metav1.ConditionFalse,
		operatorv1alpha1.ReasonPlanNoLongerCurrent, bounded(failure.Error(), 512))
	if err := r.patchMigrationStatus(ctx, before, migration); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// consumeMigrationApproval records that the decision was acted on. An approval
// authorizes one execution: a second Apply needs a second decision.
//
// That holds for the plan too. Another approval of the same plan would otherwise
// run it again once this run ended, if the reading after it ended at the same plan,
// as it does after a run that failed with nothing applied, and nobody would have
// seen the failure. So the plan's other approvals go stale here, after this one
// is spent, and a pass that finds it spent already finishes them.
func (r *MigrationReconciler) consumeMigrationApproval(
	ctx context.Context,
	migration *operatorv1alpha1.PtahMigration,
	reference *operatorv1alpha1.ImmutableObjectReference,
) error {
	if reference == nil {
		return nil
	}
	approval := &operatorv1alpha1.PtahMigrationApproval{}
	key := types.NamespacedName{Namespace: migration.Namespace, Name: reference.Name}
	if err := r.directReader().Get(ctx, key, approval); err != nil {
		if apierrors.IsNotFound(err) {
			return errMigrationApprovalWithdrawn
		}
		return err
	}
	if approval.UID != reference.UID {
		return errMigrationApprovalWithdrawn
	}
	if !meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalConsumed) {
		if err := r.recordMigrationApprovalConsumed(ctx, approval); err != nil {
			return err
		}
	}
	return r.markMigrationApprovalsStaleWhere(ctx, migration, operatorv1alpha1.ReasonSupersededApproval,
		fmt.Sprintf("Approval %s of the same plan was spent on a run, and an approval authorizes one run of a plan", approval.Name),
		func(other *operatorv1alpha1.PtahMigrationApproval) bool {
			return other.Spec.PlanRef.UID == approval.Spec.PlanRef.UID && other.UID != approval.UID
		})
}

// recordMigrationApprovalConsumed writes Consumed on the approval a claim spends.
func (r *MigrationReconciler) recordMigrationApprovalConsumed(
	ctx context.Context,
	approval *operatorv1alpha1.PtahMigrationApproval,
) error {
	before := approval.DeepCopy()
	meta.SetStatusCondition(&approval.Status.Conditions, metav1.Condition{
		Type:               operatorv1alpha1.ConditionApprovalConsumed,
		Status:             metav1.ConditionTrue,
		Reason:             string(operatorv1alpha1.ReasonDispatchCommitted),
		Message:            "The approved plan was dispatched",
		ObservedGeneration: approval.Generation,
		LastTransitionTime: metav1.NewTime(r.now()),
	})
	approval.Status.ObservedGeneration = approval.Generation
	if err := r.Client.Status().Patch(ctx, approval, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("record the consumed approval: %w", err)
	}
	// One increment per decision. consumeMigrationApproval calls this only for
	// an approval not yet marked consumed, so a pass that re-reads this one
	// after a lost answer counts nothing.
	if r.Telemetry != nil {
		r.Telemetry.ObserveApproval(telemetry.FamilyMigration, telemetry.ApprovalAccepted)
	}
	return nil
}

func (r *MigrationReconciler) newMigrationOperationID(inputFingerprint string) (string, error) {
	nonce, err := randomNonce()
	if err != nil {
		return "", err
	}
	return fingerprint.DigestCanonicalJSON(map[string]string{"input": inputFingerprint, "nonce": nonce})
}

// byCount picks the words that agree with count in a sentence a person reads in
// status. Zero takes the plural.
func byCount(count int, one, other string) string {
	if count == 1 {
		return one
	}
	return other
}

// appliedBefore is the end of the sentence about a migration that failed.
func appliedBefore(count int) string {
	return fmt.Sprintf("%d %s recorded applied", count, byCount(count, "migration before it is", "migrations before it are"))
}

// workBefore is the end of the sentence about a repeatable migration that did
// not finish: what the run applied before it, versioned and repeatable.
func workBefore(report dataplane.MigrationRunReport) string {
	if len(report.AppliedRepeatables) == 0 {
		return appliedBefore(len(report.Applied))
	}
	total := len(report.Applied) + len(report.AppliedRepeatables)
	return fmt.Sprintf("%s before it %s recorded applied",
		work(len(report.Applied), len(report.AppliedRepeatables), ""), byCount(total, "is", "are"))
}

// unfinishedRepeatable is the repeatable migration the run selected and did
// not finish, as the record it read back after it stopped says. Ptah stops at
// the first one, so there is at most one.
func unfinishedRepeatable(report dataplane.MigrationRunReport) (dataplane.MigrationRepeatable, bool) {
	if report.Status == nil {
		return dataplane.MigrationRepeatable{}, false
	}
	for _, repeatable := range report.Status.UnfinishedRepeatables() {
		if slices.Contains(report.PlannedRepeatableIdentities(), repeatable.Identity) {
			return repeatable, true
		}
	}
	return dataplane.MigrationRepeatable{}, false
}

// refusedOverUnfinishedRepeatable is the repeatable migration a run found
// unfinished before it selected anything. Ptah refuses every run over one, and
// reports the run by that record's state, so a run that ran nothing can read
// as failed or unknown. The history read refuses on it before planning, so
// only a record another run left between that read and this run reaches here.
func refusedOverUnfinishedRepeatable(report dataplane.MigrationRunReport) (dataplane.MigrationRepeatable, bool) {
	if report.Status == nil || len(report.Planned) != 0 || len(report.PlannedRepeatables) != 0 ||
		report.Failure != nil || report.Status.DirtyRevision != nil {
		return dataplane.MigrationRepeatable{}, false
	}
	unfinished := report.Status.UnfinishedRepeatables()
	if len(unfinished) == 0 {
		return dataplane.MigrationRepeatable{}, false
	}
	return unfinished[0], true
}

// migrationRunVerdict is what a run report says once it is read: the outcome
// status records, the message that explains it, what the report says of the
// history after the run, and whether its selection can be held against the
// plan. classifyMigrationRun decides them together, so no run reads Unknown in
// its outcome and "ran nothing" in its message, and no later step reads the
// report again to decide one of them differently.
type migrationRunVerdict struct {
	outcome operatorv1alpha1.MigrationRunOutcome
	message string
	// stopsAtRecord is a run whose report holds a dirty revision row, a
	// repeatable migration it selected and did not finish, or the unfinished
	// one an earlier run left and Ptah refused this run over. A run that
	// selected nothing beside such a record was refused over it, so its empty
	// selection says nothing about the plan it was given.
	stopsAtRecord bool
	// stoppedBeforeSelecting is a run that selected nothing and whose report
	// holds no reading of the history after it. Ptah reports a run that
	// failed before it selected as failed, and as unknown when the history
	// read after the failure failed too, as on a lost connection. Either way
	// the history is as the plan read it, so reading it back at once would
	// find the same plan, and nothing in the report tells a refused
	// selection from a run that never selected.
	stoppedBeforeSelecting bool
	// comparesSelection is a run whose selection may be held against the plan
	// to name a refusal: Ptah reported it failed, it applied nothing, it did
	// not stop before selecting, and no record stopped it. Ptah's refusal of
	// a selection that is not the approved one reads exactly so, and only the
	// plan's list tells it from a first migration that failed and committed
	// nothing. A run Ptah reported partial or unknown is never such a
	// refusal, whatever outcome the verdict gives it.
	comparesSelection bool
}

// classifyMigrationRun decides a run report's outcome, its message and the
// record it stops at, in one place.
//
// A run that selected nothing and applied nothing ran nothing, whatever
// outcome Ptah gave it. Ptah v0.33.1 reports a run by the state of an
// unfinished repeatable record even when it refused the run before selecting
// anything: over a record left running, and over one that failed outside a
// transaction, the refusal reads unknown. Recorded as Unknown, such a run
// would keep an unresolved run for work nobody did, and the history read
// could not settle it once the repair makes the file pending again, so a
// person would have to acknowledge a run that never started. It is Failed:
// it changed nothing, and the record it was refused over stops the history
// read that follows. A run that selected a repeatable migration and failed
// outside a transaction stays Unknown, since it may have left work behind.
//
// Only an outcome Ptah gives a run that did not finish is read this way. One
// this build does not know stays Unknown whatever the report lists, since
// nothing says what such a report leaves out. DecodeMigrationRun refuses such
// an outcome before a report gets here, so that branch is defense in depth for
// a caller that builds a report another way.
func classifyMigrationRun(report dataplane.MigrationRunReport) migrationRunVerdict {
	verdict := migrationRunVerdict{outcome: jobclaim.MigrationRunOutcome(report.Outcome)}
	var ranNothing bool
	switch report.Outcome {
	case dataplane.MigrationOutcomeFailed, dataplane.MigrationOutcomePartial, dataplane.MigrationOutcomeUnknown:
		ranNothing = len(report.Planned) == 0 && len(report.PlannedRepeatables) == 0 &&
			len(report.Applied) == 0 && len(report.AppliedRepeatables) == 0
	}
	if ranNothing {
		verdict.outcome = operatorv1alpha1.MigrationRunOutcomeFailed
	}
	if ranNothing && report.Status == nil && report.Failure == nil {
		verdict.stoppedBeforeSelecting = true
		verdict.message = "Ptah stopped before it selected any migration and could not read the history after it, " +
			"so it ran nothing"
		if report.Outcome == dataplane.MigrationOutcomeFailed {
			verdict.message = "The run stopped before it selected any migration, and ran none"
		}
		return verdict
	}
	if repeatable, refused := refusedOverUnfinishedRepeatable(report); refused && ranNothing {
		verdict.message = fmt.Sprintf("Ptah ran nothing, because repeatable migration %s did not finish in an earlier run",
			repeatableName(repeatable.Identity))
		verdict.stopsAtRecord = true
		return verdict
	}
	_, leftUnfinished := unfinishedRepeatable(report)
	dirty := dirtyRevision(report)
	verdict.stopsAtRecord = dirty != nil || leftUnfinished
	verdict.comparesSelection = report.Outcome == dataplane.MigrationOutcomeFailed &&
		len(report.Applied) == 0 && len(report.AppliedRepeatables) == 0 && !verdict.stopsAtRecord
	switch {
	case ranNothing && dirty != nil:
		verdict.message = fmt.Sprintf("Ptah ran nothing, because revision %d is recorded dirty by an earlier run", dirty.Version)
	case ranNothing && report.Outcome != dataplane.MigrationOutcomeFailed:
		verdict.message = "Ptah selected no migration and ran nothing"
	default:
		verdict.message = migrationRunMessage(report)
	}
	return verdict
}

// repeatableName is a repeatable migration's identity as a message prints it.
// A record read from the database may hold an identity no file name carries,
// which may be any text, so that one is quoted.
func repeatableName(identity string) string {
	if dataplane.IsRepeatableIdentity(identity) {
		return identity
	}
	return strconv.Quote(identity)
}

// repeatableRunMessage says what a run did when it stopped at a repeatable
// migration it selected, and false when it did not.
func repeatableRunMessage(report dataplane.MigrationRunReport) (string, bool) {
	if report.Failure != nil || dirtyRevision(report) != nil {
		return "", false
	}
	repeatable, found := unfinishedRepeatable(report)
	if !found {
		return "", false
	}
	name := repeatableName(repeatable.Identity)
	switch {
	case repeatable.State == dataplane.RepeatableStateRunning:
		return fmt.Sprintf("Repeatable migration %s recorded its start and no outcome, so whether its statements "+
			"took effect is not known; %s", name, workBefore(report)), true
	case repeatable.NoTransaction:
		return fmt.Sprintf("Repeatable migration %s failed outside a transaction and may have left part of its work "+
			"behind; %s", name, workBefore(report)), true
	default:
		return fmt.Sprintf("Repeatable migration %s failed inside a transaction, which took no effect; %s",
			name, workBefore(report)), true
	}
}

// migrationRunMessage says what happened without carrying database rows or the
// SQL a migration ran.
func migrationRunMessage(report dataplane.MigrationRunReport) string {
	switch report.Outcome {
	case dataplane.MigrationOutcomeUpToDate:
		return "The database already had every planned migration"
	case dataplane.MigrationOutcomeApplied:
		total := len(report.Applied) + len(report.AppliedRepeatables)
		return fmt.Sprintf("%s %s recorded applied", work(len(report.Applied), len(report.AppliedRepeatables), ""),
			byCount(total, "is", "are"))
	case dataplane.MigrationOutcomeDryRun:
		return "The run was a dry run and changed nothing"
	case dataplane.MigrationOutcomeFailed:
		if message, stopped := repeatableRunMessage(report); stopped {
			return message
		}
		if failure := report.Failure; failure != nil && failure.Commit {
			// Every statement ran and the commit that ends them failed, so no
			// statement is to blame. The failure names the migration whose
			// commit it was: under --tx-mode all that is the last selected
			// one, and nothing before it is applied either, which the count
			// says.
			return fmt.Sprintf("%s failed at its commit%s and committed nothing; %s",
				migrationName(report, failure.Version), databaseAnswer(*failure), appliedBefore(len(report.Applied)))
		}
		version, found := stoppedMigration(report)
		if !found {
			return "A migration failed and committed nothing; " + appliedBefore(len(report.Applied))
		}
		where := ""
		if failure := failureIn(report, version); failure != nil {
			where = fmt.Sprintf(" at statement %d of %d%s", failure.Statement, failure.Statements, databaseAnswer(*failure))
		}
		return fmt.Sprintf("%s failed%s and committed nothing; %s",
			migrationName(report, version), where, appliedBefore(len(report.Applied)))
	case dataplane.MigrationOutcomePartial:
		if message, stopped := repeatableRunMessage(report); stopped {
			return message
		}
		if dirty := dirtyRevision(report); dirty != nil && dirty.Total > 0 {
			// The statements before the failed one are what the dirty row
			// counts, so only the database's answer is added.
			rest := " and not the rest"
			if failure := failureIn(report, dirty.Version); failure != nil && databaseAnswer(*failure) != "" {
				rest = ", then failed" + databaseAnswer(*failure)
			}
			return fmt.Sprintf("%s committed %d of its %d statements%s; retrying the file would run them twice",
				migrationName(report, dirty.Version), dirty.Applied, dirty.Total, rest)
		}
		return "A migration committed some of its statements and not the rest; retrying the file would run them twice"
	case dataplane.MigrationOutcomeUnknown:
		if message, stopped := repeatableRunMessage(report); stopped {
			return message
		}
		if dirty, failure := statementInFlight(report); failure != nil {
			return fmt.Sprintf("%s stopped at statement %d of %d%s, and whether it committed is not recorded",
				migrationName(report, dirty.Version), failure.Statement, failure.Statements, databaseAnswer(*failure))
		}
		return "The database's own account of the run could not be read"
	default:
		return "The database's own account of the run could not be read"
	}
}

// statementInFlight is the revision row and the failure of a run that stopped
// with a statement whose fate the database did not record. Since v0.23.0 Ptah
// reports such a run unknown: on MySQL a failed DDL statement such as CREATE
// UNIQUE INDEX may have committed on its own. The row it left counts the
// statements before the failed one as committed, and the failure names the
// next one in the same migration. The runner clears the row's text, Ptah's
// in-flight marker, so the shape is what identifies it. Anything else returns
// nil, and the message says the account could not be read.
func statementInFlight(report dataplane.MigrationRunReport) (*dataplane.MigrationDirty, *dataplane.MigrationRunFailure) {
	dirty := dirtyRevision(report)
	if dirty == nil {
		return nil, nil
	}
	failure := failureIn(report, dirty.Version)
	if failure == nil || failure.Commit || failure.Statement != dirty.Applied+1 || failure.Statements != dirty.Total {
		return nil, nil
	}
	return dirty, failure
}

// migrationDescriptionBytes bounds the description a run message quotes, so a
// message about a migration stays within 256 bytes and its version, counts
// and the database's answer are never the part an Event cuts.
const migrationDescriptionBytes = 64

// migrationRunEventBytes is how much of a run's message its
// MigrationRunFinished Event keeps: as much as the other failure Events, which
// holds a target failure's sentence whole for any Secret name and key under
// about a hundred bytes each. The run's own status keeps 1024.
const migrationRunEventBytes = 512

// stoppedMigration is the migration a failed run stopped in, from the run's
// own report: the revision row it left dirty, or, where it left none, the
// first version it selected and did not apply. The engine's message about why
// stays out (#69); the version and the description the artifact gave it carry
// no row, and they tell a reader which file to open (#678).
//
// A run that applied nothing and left no dirty row names a version only when
// it selected one. Since v0.29.0 Ptah asks every selected file what its
// transaction or its text refuses before the first of them runs
// (stokaro/ptah#6052, #6055), and a refusal there leaves no revision row and
// nothing in the report that says which file it was. The first selected
// version would be a guess, and a wrong one whenever that file was fine.
func stoppedMigration(report dataplane.MigrationRunReport) (int64, bool) {
	if dirty := dirtyRevision(report); dirty != nil {
		return dirty.Version, true
	}
	if len(report.Applied) == 0 && len(report.Planned) != 1 {
		return 0, false
	}
	for _, version := range report.Planned {
		if !slices.Contains(report.Applied, version) {
			return version, true
		}
	}
	return 0, false
}

// migrationRunFailure is where the report says the run stopped, in the terms
// status keeps. The decoder already held the statement position, the SQLSTATE
// and the error number to the forms the API schema admits.
//
// A failed commit has no statement position, and the schema's statement
// counts from one, so it stays out of status: the run's message names the
// migration and the database's answer instead.
func migrationRunFailure(failure *dataplane.MigrationRunFailure) *operatorv1alpha1.MigrationRunFailureStatus {
	if failure == nil || failure.Commit {
		return nil
	}
	return &operatorv1alpha1.MigrationRunFailureStatus{
		Version:     failure.Version,
		Statement:   int32(failure.Statement),  // At most the statement count, which fits an int32.
		Statements:  int32(failure.Statements), // Bounded by maxMigrationStatements.
		SQLState:    failure.SQLState,
		ErrorNumber: int32(failure.ErrorNumber), // At most 65535.
	}
}

// failureIn is the run's failure when it is about the migration the message
// names, and nil otherwise, so a sentence never puts one migration's name and
// another's statement together.
func failureIn(report dataplane.MigrationRunReport, version int64) *dataplane.MigrationRunFailure {
	if report.Failure == nil || report.Failure.Version != version {
		return nil
	}
	return report.Failure
}

// databaseAnswer is the code the database gave for the failed statement, and
// nothing when it gave none, as after a lost connection. The runner admitted
// only a five-character SQLSTATE and a number, so neither can carry a row.
func databaseAnswer(failure dataplane.MigrationRunFailure) string {
	switch {
	case failure.SQLState != "" && failure.ErrorNumber > 0:
		return fmt.Sprintf(" with SQLSTATE %s (error %d)", failure.SQLState, failure.ErrorNumber)
	case failure.SQLState != "":
		return " with SQLSTATE " + failure.SQLState
	case failure.ErrorNumber > 0:
		return fmt.Sprintf(" with error %d", failure.ErrorNumber)
	default:
		return ""
	}
}

func dirtyRevision(report dataplane.MigrationRunReport) *dataplane.MigrationDirty {
	if report.Status == nil {
		return nil
	}
	return report.Status.DirtyRevision
}

// migrationName is "Migration 2 (Read Ledger)", or "Migration 2" for a
// version the report describes nowhere.
func migrationName(report dataplane.MigrationRunReport, version int64) string {
	name := "Migration " + strconv.FormatInt(version, 10)
	if report.Status == nil {
		return name
	}
	for _, record := range report.Status.Migrations {
		if record.Version != version {
			continue
		}
		description := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, strings.ToValidUTF8(record.Description, "�")))
		if description == "" {
			return name
		}
		if len(description) > migrationDescriptionBytes {
			cut := migrationDescriptionBytes
			for !utf8.RuneStart(description[cut]) {
				cut--
			}
			description = description[:cut] + "..."
		}
		return name + " (" + description + ")"
	}
	return name
}

func migrationRunEventType(outcome operatorv1alpha1.MigrationRunOutcome) string {
	switch outcome {
	case operatorv1alpha1.MigrationRunOutcomeApplied, operatorv1alpha1.MigrationRunOutcomeUpToDate:
		return corev1.EventTypeNormal
	default:
		return corev1.EventTypeWarning
	}
}

func migrationLeaseDuration(migration *operatorv1alpha1.PtahMigration) time.Duration {
	return migrationApplyWindow(migration) + workload.JobDeadlineGrace + migrationApplyLeaseGrace
}

// migrationApplyWindow is how long a migration Apply is authorized for. The Job
// outlives it by workload.JobDeadlineGrace and the Lease outlives the Job, for
// the reasons stated on those constants.
func migrationApplyWindow(migration *operatorv1alpha1.PtahMigration) time.Duration {
	return time.Duration(migrationActiveDeadline(migration)) * time.Second
}

func migrationActiveDeadline(migration *operatorv1alpha1.PtahMigration) int64 {
	if migration.Spec.Execution.ActiveDeadlineSeconds > 0 {
		return migration.Spec.Execution.ActiveDeadlineSeconds
	}
	// The builder's own default, in the same unit the CRD uses.
	return 900
}
