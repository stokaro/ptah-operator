// Package controller reconciles credential-isolated desired schema state.
package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/blockedsince"
	"github.com/stokaro/ptah-operator/internal/controllerstate"
	"github.com/stokaro/ptah-operator/internal/coordination"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/jobclaim"
	"github.com/stokaro/ptah-operator/internal/lifecyclejournal"
	"github.com/stokaro/ptah-operator/internal/mutationlifecycle"
	"github.com/stokaro/ptah-operator/internal/ocireference"
	"github.com/stokaro/ptah-operator/internal/planseal"
	"github.com/stokaro/ptah-operator/internal/planstore"
	"github.com/stokaro/ptah-operator/internal/podintent"
	"github.com/stokaro/ptah-operator/internal/policy"
	"github.com/stokaro/ptah-operator/internal/resultconsumer"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/schemaselector"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/targetlock"
	"github.com/stokaro/ptah-operator/internal/telemetry"
	"github.com/stokaro/ptah-operator/internal/workload"
)

const (
	activeOperationFinalizer = "operator.ptah.run/active-operation"
	executorContainerName    = "ptah"
	approvalSchemaIndex      = "spec.schemaRef.name"
	// schemaPolicyIndex finds the schemas a ConfigMap change concerns: the
	// verification policy of an OCI source, or a ConfigMap source itself.
	schemaPolicyIndex     = "spec.desired.configMaps"
	defaultInterval       = 10 * time.Minute
	defaultFailureRetry   = 30 * time.Second
	terminalPodGrace      = 10 * time.Second
	jobCleanupTTLSeconds  = jobclaim.CleanupTTLSeconds
	failedApplyTTLSeconds = jobclaim.FailedApplyRetentionTTLSeconds
	maxLockContentionPoll = 5 * time.Second
	// statusPatchRequeue ends a pass whose last act was a status write the
	// next pass has to start from, and asks for that pass at once. Neither
	// primary watch passes a status-only update, so the write wakes nothing by
	// itself, and the next pass reads the object through the API reader rather
	// than a cache that may not have seen the write yet.
	statusPatchRequeue = time.Millisecond
	// dueRequeue is what requeueAtDeadline returns for a deadline that has
	// already passed, or was never set: the next pass should run at once, the
	// same intent as statusPatchRequeue but for a different reason, so it gets
	// its own name rather than borrowing that comment.
	//
	// It has to be RequeueAfter and not Result{Requeue: true}. In the pinned
	// controller-runtime (pkg/internal/controller/controller.go), the
	// RequeueAfter branch calls Queue.Forget before re-adding the item, and the
	// Requeue branch does not; Requeue adds it through the rate limiter with no
	// Forget in between. A resource sitting at a due-now deadline calls this on
	// every pass, so the per-item exponential backoff that limiter applies
	// would grow on every one of those passes instead of resetting, turning
	// "check again at once" into a wait that gets longer each time nothing else
	// changed.
	dueRequeue = time.Millisecond
	// applyTerminationGrace is recorded on every Apply claim. The builder
	// gives the Apply Pod this grace and tells the runner the same number, and
	// the controller dates the end of the Apply's execution horizon by it.
	applyTerminationGrace = runner.DefaultTerminationGracePeriod
)

var (
	controllerImagePattern = regexp.MustCompile(`^[^[:space:]@]+@sha256:[0-9a-f]{64}$`)
	sha256DigestPattern    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// JobBuilder turns one already-persisted operation claim into a deterministic
// Job. It must never read Secret content.
type JobBuilder interface {
	NameFor(schema *operatorv1alpha1.PtahSchema, operation operatorv1alpha1.ActiveOperationStatus) (string, error)
	Build(schema *operatorv1alpha1.PtahSchema, operation operatorv1alpha1.ActiveOperationStatus, plan *operatorv1alpha1.PtahSchemaPlan) (*batchv1.Job, error)
	// BuildUnderBinding is Build under the executor image and Ptah version
	// binding names rather than this manager's own. It rebuilds the Job of a
	// dispatched Apply a rollout's rotation waits for, under the binding the
	// claim was made under.
	BuildUnderBinding(
		binding *operatorv1alpha1.ExecutionBindingStatus,
		schema *operatorv1alpha1.PtahSchema,
		operation operatorv1alpha1.ActiveOperationStatus,
		plan *operatorv1alpha1.PtahSchemaPlan,
	) (*batchv1.Job, error)
	NameForMigration(migration *operatorv1alpha1.PtahMigration, operation operatorv1alpha1.MigrationOperationStatus) (string, error)
	BuildMigration(
		migration *operatorv1alpha1.PtahMigration,
		operation operatorv1alpha1.MigrationOperationStatus,
		plan *operatorv1alpha1.PtahMigrationPlan,
	) (*batchv1.Job, error)
	// ExecutionBinding is what this manager executes with: the components a
	// plan and an approval bind, and whose change starts a new epoch.
	ExecutionBinding() (
		controllerStateVersion int32,
		ptahVersion string,
		executorImage string,
		runnerProtocolVersion int32,
	)
	// ManagerIdentity is the manager's own release and the runner image built
	// beside it. What the manager publishes records it; nothing binds it.
	ManagerIdentity() (controllerImage, controllerRevision, runnerImage string)
}

// SchemaReconciler implements the Resolve -> Verify -> Observe -> Plan ->
// Approval -> Apply -> Observe convergence state machine.
type SchemaReconciler struct {
	client.Client
	APIReader client.Reader
	// CachedReader reads what the manager's watches hold. A ConfigMap there
	// carries no payload (see managercache), so it serves only a read that
	// needs an object's name, labels and owner and may be a little behind:
	// listing the source snapshots to retire after every resolution. Nil
	// reads through Client.
	CachedReader      client.Reader
	Scheme            *runtime.Scheme
	Recorder          record.EventRecorder
	Logs              PodLogReader
	Results           OperationResults
	ResultCredentials ResultCredentialIssuer
	enrollmentHints   *resultEnrollmentHints
	// ResultReadTimeout bounds the pod/log read of one terminal operation.
	// Zero means defaultResultReadTimeout, which is what the manager runs.
	ResultReadTimeout time.Duration
	// resultLogs is when this process first failed to read each result log
	// it is still waiting on; resultLogLossWindow is measured on it. It is made
	// on first use, by resultLogFailuresOf.
	resultLogs *resultLogFailures
	// stuckPods is when the next PodStuckTerminating Warning about each Pod a
	// wait holds for is due, for each wait. It is made on first use, by
	// stuckPodWarningsOf.
	stuckPods *stuckPodWarnings
	// goneApplyPods is the same for the ApplyPodGone Warning, by the wait and
	// the Job whose Pods are gone.
	goneApplyPods *stuckPodWarnings
	Jobs          JobBuilder
	// SealKey is this manager process's key pair. The Plan Job builder is
	// given its public half; this reconciler opens the Plan payload sealed
	// to it. The private half is never persisted, so a process that
	// generated a different key pair before a restart cannot open a Plan
	// result it dispatched before that restart, and re-plans instead.
	SealKey planseal.KeyPair
	Plans   planstore.Store
	Locks   *targetlock.Locker
	// LockNamespace is one shared coordination namespace for every managed
	// PtahSchema, including schemas that live in different namespaces.
	LockNamespace string
	Clock         func() time.Time
	Telemetry     telemetry.Observer
	// JournalLog receives each journal entry a status write stored. Nil writes
	// none.
	JournalLog JournalLog
	// AdmissionOptions must match cluster-wide built-in Pod admission settings.
	// The exact values are copied into each durable operation snapshot.
	AdmissionOptions podintent.Options

	// dispatch takes a claim to its one permitted create. Its zero value runs
	// the order mutationlifecycle writes down; tests swap two of its steps to
	// show which boundary each of them holds.
	dispatch mutationlifecycle.Driver
	// missingJobs is when this process first found each marked Apply with no
	// Job; mutationlifecycle.MissingJobGrace is measured on it. It is made on
	// first use, by missingJobsOf.
	missingJobs *mutationlifecycle.MissingJobs
}

func (r *SchemaReconciler) Reconcile(ctx context.Context, request ctrl.Request) (result ctrl.Result, err error) {
	logger := ctrl.LoggerFrom(ctx)
	logger.V(1).Info("reconciliation started")
	defer func() {
		if err != nil {
			logger.Error(err, "reconciliation failed")
		} else {
			logger.V(1).Info(
				"reconciliation completed",
				"requeueAfter", result.RequeueAfter,
			)
		}
		if r.Telemetry == nil {
			return
		}
		if err != nil {
			r.Telemetry.ObserveReconciliation(telemetry.FamilySchema, telemetry.ReconciliationFailed)
			r.Telemetry.ObserveFailure(telemetry.FamilySchema, telemetry.FailureStageController, telemetry.FailureInfrastructure)
			return
		}
		r.Telemetry.ObserveReconciliation(telemetry.FamilySchema, telemetry.ReconciliationSucceeded)
	}()
	return r.reconcile(ctx, request)
}

func (r *SchemaReconciler) reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	schema := &operatorv1alpha1.PtahSchema{}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	if err := reader.Get(ctx, request.NamespacedName, schema); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if err := r.rejectUnsupportedStoredControllerState(schema); err != nil {
		return ctrl.Result{}, err
	}
	if schema.Status.PendingLockRelease != nil {
		return r.reconcilePendingLockRelease(ctx, schema)
	}
	if schema.DeletionTimestamp != nil {
		return r.reconcileDeletion(ctx, schema)
	}
	if result, handled, err := r.reconcileExecutionBinding(ctx, schema); handled || err != nil {
		return result, err
	}
	if schema.Status.ActiveOperation != nil {
		return r.reconcileActive(ctx, schema)
	}
	if controllerutil.ContainsFinalizer(schema, activeOperationFinalizer) && schema.Status.PendingObservation == nil {
		if err := r.removeActiveFinalizer(ctx, schema); err != nil {
			return ctrl.Result{}, err
		}
		// The metadata patch advances resourceVersion. Reload and repeat the
		// downgrade fence before a status transition in this pass. An in-flight
		// concurrent status write conflicts with the optimistic finalizer patch;
		// a write after it is caught by this direct reload.
		if err := reader.Get(ctx, request.NamespacedName, schema); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		if err := r.rejectUnsupportedStoredControllerState(schema); err != nil {
			return ctrl.Result{}, err
		}
	}

	now := r.now()
	// Post-apply proof is safety work, not ordinary desired-state progress. It
	// survives display-phase changes and takes priority over suspension and a
	// newer generation until no mutating Pod can still run.
	if schema.Status.PendingObservation != nil {
		return r.reconcilePendingObservation(ctx, schema)
	}
	if result, handled, engineErr := r.reconcileEngineSupport(ctx, schema); handled || engineErr != nil {
		return result, engineErr
	}
	if validationErr := schemaselector.Validate(schema.Spec.Policy.Exclude); validationErr != nil {
		return r.operationFailure(ctx, schema, fmt.Errorf("invalid reconciliation policy: %w", validationErr))
	}
	if schema.Status.Plan != nil {
		if bindingErr := r.ensureCurrentStatusExecutionBinding(schema, schema.Status.Plan); bindingErr != nil {
			return r.executionBindingChanged(ctx, schema, bindingErr)
		}
	}
	if schema.Status.Source.Verified {
		if policyErr := r.verifiedSourcePolicyError(ctx, schema); policyErr != nil {
			return r.verificationPolicyChanged(ctx, schema, policyErr)
		}
	}
	if schema.Spec.Suspend {
		before := schema.DeepCopy()
		schema.Status.Phase = operatorv1alpha1.PhaseSuspended
		schema.Status.ObservedGeneration = schema.Generation
		setCondition(schema, operatorv1alpha1.ConditionSuspended, metav1.ConditionTrue, operatorv1alpha1.ReasonRequested, "New database operations are suspended")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonSuspended, "Reconciliation is suspended")
		return ctrl.Result{}, r.patchStatus(ctx, before, schema)
	}
	// After suspension and before any claim: a suspended resource runs nothing
	// and needs no verdict about the realm, and the durable mutation-safety
	// boundaries above have already returned for anything in flight.
	verdict, censusErr := takeRealmCensus(ctx, r.Client, schema.Namespace, schema.Spec.Target)
	if censusErr != nil {
		return ctrl.Result{}, censusErr
	}
	if refusal, refused := verdict.refusal(); refused {
		return r.schemaRealmBlocked(ctx, schema, refusal)
	}
	setCondition(schema, operatorv1alpha1.ConditionSuspended, metav1.ConditionFalse, operatorv1alpha1.ReasonActive, "Reconciliation is active")
	if schema.Status.ObservedGeneration != schema.Generation {
		return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
	}
	if moved, movedErr := sourcePolicyMoved(ctx, r.directReader(), schema.Namespace, schema.Spec.Desired,
		schema.Status.Source.SourcePolicy, schemaSourceResolved(schema)); movedErr != nil {
		return ctrl.Result{}, movedErr
	} else if moved {
		// Another source policy is read now, and the source checked against
		// it: a plan made under the old one does not apply.
		return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
	}
	if moved, movedErr := configMapSourceMoved(ctx, r.directReader(), schema.Namespace, schema.Spec.Desired.ConfigMap, schema.Status.Source.ConfigMap); movedErr != nil {
		return ctrl.Result{}, movedErr
	} else if moved {
		// An edit to the source ConfigMap is read now rather than at the next
		// interval. Unchanged selected bytes give the same snapshot, and the
		// cycle that follows reaches the same plan.
		return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
	}
	if request := readRequestOf(schema.Annotations, schema.Status.LastReadRequest); request.pending {
		on := schemaReadOnRequest(schema.Status.Phase, due(schema.Status.NextReconciliationTime, now))
		if on.answer || !request.instant {
			return r.answerReadRequest(ctx, schema, request, on.schedule)
		}
	}

	switch schema.Status.Phase {
	case operatorv1alpha1.PhaseVerifying:
		return r.claim(ctx, schema, operatorv1alpha1.OperationVerify)
	case operatorv1alpha1.PhaseObserving, operatorv1alpha1.PhaseVerifyingConvergence:
		return r.claim(ctx, schema, operatorv1alpha1.OperationObserve)
	case operatorv1alpha1.PhasePlanning:
		return r.claim(ctx, schema, operatorv1alpha1.OperationPlan)
	case operatorv1alpha1.PhaseReadyToApply, operatorv1alpha1.PhaseAwaitingApproval:
		if due(schema.Status.NextReconciliationTime, now) && !approvalPrecedesRead(schema) {
			// Refresh the complete evidence chain before an automatic Apply and
			// before an approval is recorded. This keeps an expired plan from
			// racing a moved tag or database drift the read would find.
			//
			// An approval already recorded is a person's decision about this
			// plan, and the read would spend it: its Observe marks a recorded
			// approval stale whatever the database says. reconcileApproval
			// judges the recorded approval first, and the Apply it authorizes
			// runs before the read. Ptah refuses to apply a plan the database
			// has moved away from, and the Apply's own proof reads the database.
			return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
		}
		return r.reconcileApproval(ctx, schema)
	case operatorv1alpha1.PhaseBlocked:
		if !due(schema.Status.NextReconciliationTime, now) {
			return requeueAtDeadline(schema.Status.NextReconciliationTime, r.now()), nil
		}
		// Every blocked decision is periodically refreshed through the complete
		// Resolve -> Verify -> Observe -> Plan pipeline. This observes moved tags,
		// policy changes, and external database drift without discarding current
		// evidence before the new resolution has been harvested.
		return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
	case operatorv1alpha1.PhaseInSync:
		if !due(schema.Status.NextReconciliationTime, now) {
			return requeueAtDeadline(schema.Status.NextReconciliationTime, r.now()), nil
		}
	case operatorv1alpha1.PhaseFailed:
		if !due(schema.Status.NextReconciliationTime, now) {
			return requeueAtDeadline(schema.Status.NextReconciliationTime, r.now()), nil
		}
	}

	// A changed desired reference or a regular interval always starts with a
	// fresh resolution. This is what makes mutable tags observable.
	return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
}

// answerReadRequest records a read request as answered. One that is an
// instant and may bring the next read forward does, so the pass after this
// one starts the read the interval would have started; one that is not an
// instant starts nothing and says so once, in a Warning that a restart after
// the write loses. status.lastReadRequest, written first, is the record that
// the value was answered and started nothing.
func (r *SchemaReconciler) answerReadRequest(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	request readRequest,
	schedule bool,
) (ctrl.Result, error) {
	before := schema.DeepCopy()
	schema.Status.LastReadRequest = request.token
	scheduled := request.instant && schedule
	if scheduled {
		now := metav1.NewTime(r.now())
		schema.Status.NextReconciliationTime = &now
	}
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return ctrl.Result{}, err
	}
	switch {
	case !request.instant:
		r.event(schema, corev1.EventTypeWarning, "ReadRequestInvalid",
			"%s is %q, which is not an RFC 3339 instant; no read was started", operatorv1alpha1.ReadRequestAnnotation, request.token)
	case scheduled && approvalPrecedesRead(schema):
		// The read was brought forward, and the next pass claims the Apply
		// first, as at the interval: the read is the proof after it.
		r.event(schema, corev1.EventTypeNormal, "ReadRequested", "A read was requested; it follows the Apply the recorded approval authorizes")
	case scheduled:
		r.event(schema, corev1.EventTypeNormal, "ReadRequested", "A read was requested; it starts now")
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// schemaRealmBlocked refuses a claim the realm census does not allow: a
// database more than one resource claims, or a PtahRealm that does not admit
// this resource.
//
// Blocked with ApprovalRequired false is the fence the approval webhook reads,
// so no request beginning after this patch can authorize a plan. What ends the
// refusal is another object's change -- a peer's spec, or the realm's grant --
// and a peer's events do not reach this one, so the verdict is re-taken on a
// bounded cadence rather than waited on: the shorter of this resource's
// interval and a minute.
func (r *SchemaReconciler) schemaRealmBlocked(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	refusal realmRefusal,
) (ctrl.Result, error) {
	now := r.now()
	next := realmBlockDeadline(schema.Status.NextReconciliationTime, now, schema.Spec.Interval.Duration)
	before := schema.DeepCopy()
	schema.Status.Phase = operatorv1alpha1.PhaseBlocked
	schema.Status.ObservedGeneration = schema.Generation
	schema.Status.NextReconciliationTime = &next
	setCondition(schema, operatorv1alpha1.ConditionSuspended, metav1.ConditionFalse, operatorv1alpha1.ReasonActive, "Reconciliation is active")
	setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, refusal.Reason, refusal.Approval)
	setCondition(schema, operatorv1alpha1.ConditionApplying, metav1.ConditionFalse, refusal.Reason, refusal.Apply)
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, refusal.Reason, refusal.Message)
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return ctrl.Result{}, err
	}
	return requeueAtDeadline(&next, r.now()), nil
}

// reconcileEngineSupport is deliberately after every durable mutation-safety
// boundary and before ordinary desired-state progress. A dispatched Apply and
// its read-only proof must finish first; an undispatched or read-only stale
// operation is retired by reconcileActive before this point. Once idle, the
// unsupported status closes approval admission before bounded approval cleanup
// and before any new Job can be claimed.
func (r *SchemaReconciler) reconcileEngineSupport(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
) (ctrl.Result, bool, error) {
	if databaseEngineSupported(schema.Spec.Target.Engine) {
		condition := meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionEngineSupported)
		if condition != nil && condition.Status == metav1.ConditionTrue &&
			condition.Reason == string(operatorv1alpha1.ReasonSupportedEngine) {
			return ctrl.Result{}, false, nil
		}
		before := schema.DeepCopy()
		setCondition(
			schema,
			operatorv1alpha1.ConditionEngineSupported,
			metav1.ConditionTrue,
			operatorv1alpha1.ReasonSupportedEngine,
			engineSupportedMessage(schema.Spec.Target.Engine),
		)
		if apiequality.Semantic.DeepEqual(before.Status, schema.Status) {
			return ctrl.Result{}, false, nil
		}
		if err := r.patchStatus(ctx, before, schema); err != nil {
			return ctrl.Result{}, true, err
		}
		return ctrl.Result{RequeueAfter: statusPatchRequeue}, true, nil
	}

	message := fmt.Sprintf("Database engine %q is not supported", schema.Spec.Target.Engine)
	before := schema.DeepCopy()
	schema.Status.Phase = operatorv1alpha1.PhaseBlocked
	schema.Status.ObservedGeneration = schema.Generation
	schema.Status.NextReconciliationTime = nil
	setCondition(schema, operatorv1alpha1.ConditionEngineSupported, metav1.ConditionFalse, operatorv1alpha1.ReasonUnsupportedEngine, message)
	setCondition(schema, operatorv1alpha1.ConditionDatabaseReachable, metav1.ConditionUnknown, operatorv1alpha1.ReasonUnsupportedEngine, "Database access is disabled for an unsupported engine")
	setCondition(schema, operatorv1alpha1.ConditionDriftDetected, metav1.ConditionUnknown, operatorv1alpha1.ReasonUnsupportedEngine, "Drift is unknown because the database engine is unsupported")
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonUnsupportedEngine, "No plan can be produced for an unsupported engine")
	setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonUnsupportedEngine, "An unsupported engine cannot produce an approvable plan")
	setCondition(schema, operatorv1alpha1.ConditionApplying, metav1.ConditionFalse, operatorv1alpha1.ReasonUnsupportedEngine, "No Apply operation is authorized for an unsupported engine")
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonUnsupportedEngine, "Convergence is unknown because the database engine is unsupported")
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonUnsupportedEngine, message)

	// Persist the status fence while retaining any current plan identity. The
	// approval webhook observes Phase=Blocked and ApprovalRequired=False, so no
	// request beginning after this patch can authorize a plan. Later passes
	// retire approvals one at a time; approval watch events also catch CREATEs
	// that crossed this fence before the plan pointer is eventually cleared.
	if !apiequality.Semantic.DeepEqual(before.Status, schema.Status) {
		if err := r.patchStatus(ctx, before, schema); err != nil {
			return ctrl.Result{}, true, err
		}
		return ctrl.Result{RequeueAfter: statusPatchRequeue}, true, nil
	}
	marked, err := r.markOneSchemaApprovalStaleWithReason(
		ctx,
		schema,
		operatorv1alpha1.ReasonUnsupportedEngine,
		message,
	)
	if err != nil {
		return ctrl.Result{}, true, err
	}
	if marked {
		return ctrl.Result{RequeueAfter: statusPatchRequeue}, true, nil
	}
	if schema.Status.Plan == nil {
		return ctrl.Result{}, true, nil
	}
	before = schema.DeepCopy()
	schema.Status.Plan = nil
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return ctrl.Result{}, true, err
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, true, nil
}

// engineSupportedMessage is the EngineSupported=True message, which names the
// family engine runs as rather than its spelling.
func engineSupportedMessage(engine operatorv1alpha1.DatabaseEngine) string {
	return fmt.Sprintf("Database engine %q is supported", fingerprint.DatabaseEngineName(string(engine)))
}

// databaseEngineSupported reports whether engine is a spelling of a family the
// operator runs. It reads fingerprint's table, the one the realm and Lease
// digests fold an engine through, so a resource the census counts under a
// family is one that runs as it: postgres, postgresql and pgx are PostgreSQL,
// and mysql and mariadb are MySQL, in any letter case.
func databaseEngineSupported(engine operatorv1alpha1.DatabaseEngine) bool {
	_, err := fingerprint.CanonicalDatabaseEngine(string(engine))
	return err == nil
}

// rejectUnsupportedStoredControllerState is the first check after the direct
// API read. A manager that encounters state written by a newer controller must
// not rotate bindings, alter finalizers, renew or release Leases, or interpret
// an operation claim. Existing Job deadlines and Lease horizons provide
// containment until a capable manager resumes the object.
func (r *SchemaReconciler) rejectUnsupportedStoredControllerState(schema *operatorv1alpha1.PtahSchema) error {
	configured, err := r.configuredExecutionBinding()
	if err != nil {
		return err
	}
	if schema == nil {
		return fmt.Errorf("schema is unavailable")
	}

	type storedVersion struct {
		name    string
		version int32
	}
	versions := make([]storedVersion, 0, 4)
	if schema.Status.ExecutionBinding != nil {
		versions = append(versions, storedVersion{"status.executionBinding", schema.Status.ExecutionBinding.ControllerStateVersion})
	}
	if schema.Status.Plan != nil {
		versions = append(versions, storedVersion{"status.plan", schema.Status.Plan.ControllerStateVersion})
	}
	if schema.Status.Applied != nil {
		versions = append(versions, storedVersion{"status.applied", schema.Status.Applied.ControllerStateVersion})
	}
	if schema.Status.PendingObservation != nil {
		versions = append(versions, storedVersion{"status.pendingObservation.plan", schema.Status.PendingObservation.Plan.ControllerStateVersion})
	}
	for _, stored := range versions {
		if stored.version < 0 {
			return fmt.Errorf("stored %s controller state version %d is invalid; refusing to interpret or write PtahSchema state", stored.name, stored.version)
		}
		if stored.version > configured.ControllerStateVersion {
			return fmt.Errorf(
				"stored %s controller state version %d exceeds supported version %d; refusing to interpret or write PtahSchema state",
				stored.name,
				stored.version,
				configured.ControllerStateVersion,
			)
		}
	}
	return nil
}

func (r *SchemaReconciler) reconcilePendingObservation(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (ctrl.Result, error) {
	pending := schema.Status.PendingObservation
	if pending == nil {
		return ctrl.Result{}, nil
	}
	acquired, requeue, err := r.acquirePendingLock(ctx, schema, pending)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !acquired {
		return ctrl.Result{RequeueAfter: requeue}, nil
	}
	activePod, err := r.possibleApplyPodActive(ctx, schema, pending)
	if err != nil {
		return ctrl.Result{}, err
	}
	wait := until(pending.ObserveAfter, r.now())

	if schema.Spec.Suspend {
		before := schema.DeepCopy()
		schema.Status.Phase = operatorv1alpha1.PhaseSuspended
		setCondition(schema, operatorv1alpha1.ConditionSuspended, metav1.ConditionTrue, operatorv1alpha1.ReasonRequested, "New database operations are suspended")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonSuspended, "Reconciliation is suspended")
		if err := r.patchStatus(ctx, before, schema); err != nil {
			return ctrl.Result{}, err
		}
		// Suspension prevents the read-only proof Job, but it cannot make an
		// unresolved Apply auditable. Keep renewing the original holder until
		// proof completes (or deletion explicitly abandons the resource), so an
		// intervening mutation cannot be mistaken for this plan's convergence.
		return ctrl.Result{RequeueAfter: maxLockContentionPoll}, nil
	}

	setCondition(schema, operatorv1alpha1.ConditionSuspended, metav1.ConditionFalse, operatorv1alpha1.ReasonActive, "Reconciliation is active")
	if activePod {
		return ctrl.Result{RequeueAfter: maxLockContentionPoll}, nil
	}
	if wait > 0 {
		if wait > maxLockContentionPoll {
			wait = maxLockContentionPoll
		}
		return ctrl.Result{RequeueAfter: wait}, nil
	}
	operation := operatorv1alpha1.OperationObserve
	if pending.PlanRequired {
		operation = operatorv1alpha1.OperationPlan
	}
	return r.claim(ctx, schema, operation)
}

// reconcileExecutionBinding establishes one durable evidence epoch before any
// operation is claimed or any existing read-only result is accepted. The
// explicit component tuple is audit evidence; the opaque epoch prevents an old
// approval from becoming current again after a byte-identical rollback.
//
// Only the components that decide what a plan means when it runs are
// compared. A manager release that changes its own image, its revision or the
// runner image built beside it and nothing else finds the binding equal: the
// epoch, the current plan and any pending approval carry over, and work the
// previous manager dispatched is adopted as it stands.
//
// A dispatched Apply holds a rotation back while it can still be read under
// the binding its claim was made under (dispatchedApplyHoldsRotation): the pass
// goes on to supervise and consume it as any Apply, and the binding moves on
// the first pass with no claim in flight, with the Apply's proof still owed.
// One that cannot be read that way is recorded outcome unknown in the write
// that rotates the binding.
func (r *SchemaReconciler) reconcileExecutionBinding(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
) (ctrl.Result, bool, error) {
	configured, err := r.configuredExecutionBinding()
	if err != nil {
		return ctrl.Result{}, true, err
	}
	// One retirement at a time: what the last rotation owes is worked off
	// before another rotation can replace the epoch the record names. Even a
	// configuration rolled back to the retired components waits, and then
	// claims an epoch of its own rather than reopening the retired one.
	if schema.Status.PendingBindingRetirement != nil {
		return r.reconcileBindingRetirement(ctx, schema)
	}

	current := schema.Status.ExecutionBinding
	if current != nil && validExecutionBindingID(current.Epoch) &&
		executionBindingComponentsEqual(current, configured) {
		if operation := schema.Status.ActiveOperation; operation != nil && operation.ExecutionBindingID != current.Epoch {
			result, err := r.executionBindingChanged(
				ctx,
				schema,
				fmt.Errorf("active %s operation belongs to an unprovable execution-binding epoch", operation.Type),
			)
			return result, true, err
		}
		return ctrl.Result{}, false, nil
	}

	operation := schema.Status.ActiveOperation
	if schemaOperation(operation).Mutating && schemaMayHaveDispatched(operation) {
		holds, err := r.dispatchedApplyHoldsRotation(ctx, schema, configured)
		if err != nil {
			return ctrl.Result{}, true, err
		}
		if holds {
			return r.waitForApplyUnderRotation(ctx, schema)
		}
		result, err := r.finishUncertainApplyForExecutionBindingChange(
			ctx,
			schema,
			configured,
			fmt.Errorf("execution binding changed after Apply dispatch"),
		)
		return result, true, err
	}

	if !hasExecutionBindingEvidence(schema) {
		binding, err := newExecutionBinding(configured)
		if err != nil {
			return ctrl.Result{}, true, err
		}
		before := schema.DeepCopy()
		schema.Status.ExecutionBinding = binding
		if err := r.patchStatus(ctx, before, schema); err != nil {
			return ctrl.Result{}, true, err
		}
		return ctrl.Result{RequeueAfter: statusPatchRequeue}, true, nil
	}

	result, err := r.executionBindingChanged(
		ctx,
		schema,
		fmt.Errorf("configured execution components changed"),
	)
	return result, true, err
}

func (r *SchemaReconciler) configuredExecutionBinding() (*operatorv1alpha1.ExecutionBindingStatus, error) {
	if r.Jobs == nil {
		return nil, fmt.Errorf("Job builder is not configured")
	}
	controllerStateVersion, ptahVersion, executorImage, protocolVersion := r.Jobs.ExecutionBinding()
	if controllerStateVersion < 1 ||
		strings.TrimSpace(ptahVersion) == "" || strings.TrimSpace(ptahVersion) != ptahVersion ||
		strings.TrimSpace(executorImage) == "" || strings.TrimSpace(executorImage) != executorImage || protocolVersion < 1 {
		return nil, fmt.Errorf("Job builder execution binding is incomplete")
	}
	return &operatorv1alpha1.ExecutionBindingStatus{
		ControllerStateVersion: controllerStateVersion,
		PtahVersion:            ptahVersion, ExecutorImage: executorImage,
		RunnerProtocolVersion: protocolVersion,
	}, nil
}

// managerIdentity is what this manager records on the plans it publishes.
func (r *SchemaReconciler) managerIdentity() (controllerImage, controllerRevision, runnerImage string, err error) {
	if r.Jobs == nil {
		return "", "", "", fmt.Errorf("the Job builder is not configured")
	}
	controllerImage, controllerRevision, runnerImage = r.Jobs.ManagerIdentity()
	if !controllerImagePattern.MatchString(controllerImage) ||
		controllerstate.ValidateRevision(controllerRevision) != nil ||
		strings.TrimSpace(runnerImage) == "" || strings.TrimSpace(runnerImage) != runnerImage {
		return "", "", "", fmt.Errorf("the Job builder's manager identity is incomplete")
	}
	return controllerImage, controllerRevision, runnerImage, nil
}

func newExecutionBinding(configured *operatorv1alpha1.ExecutionBindingStatus) (*operatorv1alpha1.ExecutionBindingStatus, error) {
	if configured == nil {
		return nil, fmt.Errorf("configured execution binding is unavailable")
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("create execution-binding ID: %w", err)
	}
	binding := configured.DeepCopy()
	binding.Epoch = "v1-" + hex.EncodeToString(nonce)
	return binding, nil
}

func validExecutionBindingID(id string) bool {
	if len(id) != len("v1-")+32 || !strings.HasPrefix(id, "v1-") {
		return false
	}
	encoded := strings.TrimPrefix(id, "v1-")
	if encoded != strings.ToLower(encoded) {
		return false
	}
	decoded, err := hex.DecodeString(encoded)
	return err == nil && len(decoded) == 16
}

// executionBindingComponentsEqual compares what an epoch binds. Nothing in it
// names the manager's own release, so a manager-only upgrade compares equal.
func executionBindingComponentsEqual(
	left *operatorv1alpha1.ExecutionBindingStatus,
	right *operatorv1alpha1.ExecutionBindingStatus,
) bool {
	return left != nil && right != nil &&
		left.ControllerStateVersion == right.ControllerStateVersion &&
		left.PtahVersion == right.PtahVersion &&
		left.ExecutorImage == right.ExecutorImage &&
		left.RunnerProtocolVersion == right.RunnerProtocolVersion
}

func hasExecutionBindingEvidence(schema *operatorv1alpha1.PtahSchema) bool {
	if schema == nil {
		return false
	}
	return schema.Status.ActiveOperation != nil || schema.Status.PendingObservation != nil ||
		schema.Status.Plan != nil || schema.Status.Applied != nil ||
		schema.Status.ObservedGeneration != 0 || schema.Status.Phase != "" ||
		len(schema.Status.Conditions) != 0 ||
		!reflect.DeepEqual(schema.Status.Source, operatorv1alpha1.SchemaSourceStatus{}) ||
		!reflect.DeepEqual(schema.Status.Target, operatorv1alpha1.TargetStatus{})
}

// possibleApplyPodActive is whether a live schema's proof waits for a Pod of
// the Apply it proves, which applyPodsActive answers. The proof does not read
// the database while one may still run, and the database Lease is renewed for as
// long, so a Pod on a node that is gone holds it with no bound, as it holds a
// deleted schema. A person is told which Pod it is in the same Warning, worded
// for the proof. A Job lookup that fails warns about nothing and is not
// returned, for the reason the claim's own wait does not return it.
//
// Both waits that ask go through here. The proof claim is taken once this said
// no Pod was active, and a Pod that comes later cannot dispatch: under the
// Job's backoffLimit 0 the one Pod that can still come is the Job's first,
// created late by a Job that was active with no Pod when its Apply ended, and
// the runner refuses it past the Apply's DispatchNotAfter.
func (r *SchemaReconciler) possibleApplyPodActive(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	pending *operatorv1alpha1.PendingObservationStatus,
) (bool, error) {
	active, pods, err := r.applyPodsActive(ctx, schema, pending)
	if active {
		if warnErr := r.warnStuckApplyPods(ctx, schema, pending, pods, proofWaits); warnErr != nil {
			ctrl.LoggerFrom(ctx).Info("could not look for a stuck Apply Pod the proof waits for", "error", warnErr.Error())
		}
	}
	return active, err
}

// applyPodsActive is possibleApplyPodActive with the Pods it listed, which
// are none when the record names no Job UID.
func (r *SchemaReconciler) applyPodsActive(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	pending *operatorv1alpha1.PendingObservationStatus,
) (bool, []*corev1.Pod, error) {
	if pending == nil || pending.ApplyOperationID == "" {
		return false, nil, fmt.Errorf("pending observation lacks an Apply operation identity")
	}
	// A retirement record that names this Apply's Job holds the proof back
	// until the Job is accounted for: its UID adopted or given up on, and its
	// cleanup scheduled. Each step is a status write of its own, so the pass
	// reports a possibly active Pod and the next one re-reads.
	retired := retiredApplyJob(schema, pending) != nil
	if pending.ApplyJobUID == "" {
		if !retired {
			// An uncertain create is protected by the immutable ObserveAfter
			// horizon instead of Pod discovery.
			return false, nil, nil
		}
		return true, nil, r.adoptRetiredApplyJobUID(ctx, schema, pending)
	}
	if pending.ApplyJobName == "" {
		return false, nil, fmt.Errorf("pending observation has a Job UID without its immutable name")
	}
	pods, err := r.podsOwnedByJob(ctx, schema.Namespace, pending.ApplyJobName, pending.ApplyJobUID)
	if err != nil {
		return false, nil, err
	}
	evidence := podIdentityEvidence(pods)
	before := schema.DeepCopy()
	if mergePodEvidence(pending, evidence) {
		if err := r.patchStatus(ctx, before, schema); err != nil {
			return false, pods, err
		}
	}
	for _, pod := range pods {
		if pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
			return true, pods, nil
		}
	}
	if retired {
		return true, pods, r.cleanupRetiredApplyJob(ctx, schema, pending)
	}
	return false, pods, nil
}

func (r *SchemaReconciler) reconcileDeletion(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(schema, activeOperationFinalizer) {
		return ctrl.Result{}, nil
	}
	if schema.Status.ActiveOperation != nil {
		operation := schema.Status.ActiveOperation
		if operation.LeaseContinuityLost {
			return r.recoverLeaseContinuity(ctx, schema)
		}
		job := &batchv1.Job{}
		err := r.directReader().Get(ctx, types.NamespacedName{Namespace: schema.Namespace, Name: operation.JobName}, job)
		// A deleting schema does not wait MissingJobGrace for a missing Job:
		// the Job-write webhook refuses a create for an owner being deleted.
		dispatchedApplyUnknown := schemaOperation(operation).Mutating &&
			schemaMayHaveDispatched(operation) &&
			(apierrors.IsNotFound(err) || err == nil && (operation.JobUID != "" && operation.JobUID != job.UID || !ownedByUID(job.OwnerReferences, schema.UID)))
		// A running Job is waited on only while the claim holds the database
		// lock: an Apply, a Plan, or the Observe that proves an Apply. The lock
		// goes back when the claim is dropped, and another claimant must not
		// get it while this one's Pod can still reach the database. A Resolve,
		// a Verify or an ordinary Observe holds nothing, so its claim is
		// discarded and cascading deletion takes the Job, as a PtahMigration
		// discards a read-only claim. Waiting on it would hold the resource
		// for the Job's whole deadline when its Pod is refused at admission
		// and never runs.
		//
		// A Plan and a proof Observe are waited on only until the Job's stop
		// bound (stopWaitingForJob), by the bound alone, suspended or not, as a
		// claim whose epoch moved is (recoverLeaseContinuity). Neither writes to
		// the database, so past the bound the Lease protects nothing but a read
		// whose result nobody uses, and a Pod on a node that is gone would hold
		// the realm and the resource forever. The bound is checked before the
		// claim renews the Lease, so the claim does not renew it past the
		// bound. An Apply is waited on until its Job stops, however long that
		// takes.
		waitsForJob := err == nil && !dispatchedApplyUnknown && !jobTerminal(job) && schemaClaimHoldsLock(schema)
		readOverdue := waitsForJob && !schemaOperation(operation).Mutating && stopWaitingForJob(job, r.now(), true) != nil
		if waitsForJob && !readOverdue {
			acquired, requeue, lockErr := r.acquireOperationLock(ctx, schema)
			if lockErr != nil {
				return ctrl.Result{}, lockErr
			}
			if !acquired {
				return ctrl.Result{RequeueAfter: requeue}, nil
			}
			// The look Apply supervision takes at a Job in flight, for the
			// reason a deleted PtahMigration takes it: the ending this wait
			// leads to carries what Ready last said about the Pod, so a Pod
			// that starts while the resource waits has to take those words off
			// first. A look that fails leaves them standing, still worded as
			// the last report, and is not returned: an error requeue backs off,
			// and this wait is what renews the Lease.
			if schemaOperation(operation).Mutating && operation.JobUID != "" {
				if err := r.reportPodAdmission(ctx, schema, job); err != nil {
					ctrl.LoggerFrom(ctx).Info("could not look at the dispatched Apply Pod during deletion", "error", err.Error())
				}
			}
			// A Pod on a node that is gone keeps an Apply's wait going with no
			// bound, so a person is told which Pod it is. A list that fails
			// warns about nothing, for the reason the look above is not
			// returned. A read's wait ends at the bound this warns past.
			if err := r.warnStuckPods(ctx, schema, job, deletionWaits); err != nil {
				ctrl.LoggerFrom(ctx).Info("could not look for a stuck Pod during deletion", "error", err.Error())
			}
			return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
		}
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("observe active Job during deletion: %w", err)
		}
		if dispatchedApplyUnknown {
			acquired, requeue, lockErr := r.acquireApplyLock(ctx, schema)
			if lockErr != nil {
				return ctrl.Result{}, lockErr
			}
			if !acquired {
				return ctrl.Result{RequeueAfter: requeue}, nil
			}
			// The status goes with the resource; the ApplyOutcomeUnknown Event
			// is what keeps the ending and the report.
			var reported *batchv1.Job
			if err == nil {
				reported = job
			}
			return r.finishUncertainApplyWithReport(ctx, schema, nil, nil,
				applyEndingSentence("dispatched Apply Job identity was lost during deletion"), schemaPodReport(schema, reported))
		}
		if schemaOperation(operation).Mutating && err == nil {
			// An Apply holds the realm, so its Job was waited on above until it
			// stopped. What the Pods show decides how the Apply ended, and
			// either way nothing read its result: the outcome is unknown, and
			// the ApplyOutcomeUnknown Event is what stays of it, as the
			// MigrationRunUncertain Event stays of a deleted PtahMigration's
			// run. The report goes when a Pod shows its executor started.
			evidence, selected, evidenceErr := r.collectTerminalPodEvidence(ctx, schema, job)
			if evidenceErr != nil &&
				!errors.Is(evidenceErr, errTerminalPodMultiplicity) &&
				!errors.Is(evidenceErr, errTerminalPodIntent) {
				return ctrl.Result{}, evidenceErr
			}
			report := schemaPodReport(schema, job).withPodsRead(evidence)
			if evidenceErr != nil || !executorRanAndStopped(evidence, selected) {
				return r.finishUncertainApplyWithEvidence(ctx, schema, nil,
					withLastPodReport(applyEndingSentence("Apply executor termination is not proven during deletion"), report),
					evidence.PodUIDs, evidence.PodCount, true)
			}
			// The one Pod's executor ran and stopped under a Job that is
			// terminal, so nothing can still write, and the database goes
			// back without waiting out the Apply's horizon.
			return r.finishUncertainApplyWithEvidence(ctx, schema, nil,
				withLastPodReport(applyEndingSentence("Apply executor ended and its result was not read during deletion"), report),
				evidence.PodUIDs, evidence.PodCount, false)
		}
		// Nothing the claim dispatched can still be writing here, and no Apply
		// ran under it: a read-only claim's Job goes with the resource, and an
		// Apply claim that reaches here has no Job and never dispatched one.
		before := schema.DeepCopy()
		if readOverdue {
			// The read's Pod may still be running, so a Warning names it. A
			// proof that was never read is recorded unknown on the write that
			// discards its claim, as a lost epoch records it.
			r.warnReadJobOverdue(ctx, schema, job, "Deletion discards the claim and goes on.")
			if pending := schema.Status.PendingObservation; pending != nil {
				pending.Outcome = operatorv1alpha1.PendingObservationOutcomeUnknown
				pending.PlanRequired = false
			}
		}
		err = r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard)
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		r.observeOperation(operation, telemetry.OperationCanceled)
	}
	if schema.Status.PendingObservation != nil {
		pending := schema.Status.PendingObservation
		acquired, requeue, err := r.acquirePendingLock(ctx, schema, pending)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !acquired {
			return ctrl.Result{RequeueAfter: requeue}, nil
		}
		activePod, pods, err := r.applyPodsActive(ctx, schema, pending)
		if err != nil {
			return ctrl.Result{}, err
		}
		if activePod {
			// A Pod on a node that is gone keeps this wait going with no
			// bound, as it does the claim's wait above, so a person is told
			// which Pod it is.
			if err := r.warnStuckApplyPods(ctx, schema, pending, pods, deletionWaits); err != nil {
				ctrl.LoggerFrom(ctx).Info("could not look for a stuck Pod during deletion", "error", err.Error())
			}
			return ctrl.Result{RequeueAfter: maxLockContentionPoll}, nil
		}
		if until(pending.ObserveAfter, r.now()) > 0 {
			// With no active Pod left to wait for, the wait still lasts until
			// the Apply's horizon, and a deleted schema says so nowhere else:
			// the Warning names a stopped Pod that stands, or says none does.
			r.warnApplyPodGone(schema, pending, pods, pending.ObserveAfter.Time)
			return ctrl.Result{RequeueAfter: maxLockContentionPoll}, nil
		}
		before := schema.DeepCopy()
		if err := stagePendingLockRelease(schema, pending); err != nil {
			return ctrl.Result{}, err
		}
		schema.Status.PendingObservation = nil
		if err := r.patchStatus(ctx, before, schema); err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		if schema.Status.PendingLockRelease != nil {
			if err := r.completePendingLockRelease(ctx, schema); err != nil && !apierrors.IsNotFound(err) {
				return ctrl.Result{}, err
			}
		}
	}
	return ctrl.Result{}, r.removeActiveFinalizer(ctx, schema)
}

func (r *SchemaReconciler) reconcileActive(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	if operation == nil {
		return ctrl.Result{}, nil
	}
	if operation.LeaseContinuityLost {
		return r.recoverLeaseContinuity(ctx, schema)
	}
	if schemaClaimServesProof(schema) {
		// A Job that was active with no Pod when its Apply ended can create
		// its first exact-owner Apply Pod after that ending was recorded. That
		// Pod cannot dispatch past the Apply's DispatchNotAfter, but it is
		// evidence all the same. Refresh that immutable evidence before
		// inspecting or consuming any post-Apply proof result. An active
		// attempt blocks proof consumption; newly observed terminal evidence
		// changes the proof fingerprint and makes the current result stale.
		acquired, requeue, lockErr := r.waitForOperationLock(ctx, schema, false)
		if lockErr != nil {
			return ctrl.Result{}, lockErr
		}
		if !acquired {
			return ctrl.Result{RequeueAfter: requeue}, nil
		}
		activePod, podErr := r.possibleApplyPodActive(ctx, schema, schema.Status.PendingObservation)
		if podErr != nil {
			return ctrl.Result{}, podErr
		}
		if activePod {
			return ctrl.Result{RequeueAfter: maxLockContentionPoll}, nil
		}
		operation = schema.Status.ActiveOperation
	}
	if schemaOperation(operation).Mutating && !schemaMayHaveDispatched(operation) &&
		schema.Status.Plan != nil {
		if bindingErr := r.ensureCurrentStatusExecutionBinding(schema, schema.Status.Plan); bindingErr != nil {
			return r.executionBindingChanged(ctx, schema, bindingErr)
		}
	}
	if !schema.Spec.Suspend && (schemaAttemptFailed(schema) || schemaProofBlocked(schema)) {
		if request, unreadable := unreadableRequestOfFailedSchemaRead(schema); unreadable {
			return r.answerReadRequest(ctx, schema, request, false)
		}
		failedRetryTime := r.now()
		if reason, err := r.failedSchemaReadGivesWay(ctx, schema, failedRetryTime); err != nil {
			return ctrl.Result{}, err
		} else if reason != "" {
			return r.giveWayToResolve(ctx, schema, reason)
		}
		if !due(schema.Status.NextReconciliationTime, failedRetryTime) {
			result := requeueAtDeadline(schema.Status.NextReconciliationTime, failedRetryTime)
			if schemaClaimServesProof(schema) {
				// Retry timers are user-configurable and may exceed the immutable
				// Apply Lease. Renew the same holder while proof is pending.
				if result.RequeueAfter > maxLockContentionPoll {
					result.RequeueAfter = maxLockContentionPoll
				}
			}
			return result, nil
		}
	}

	job := &batchv1.Job{}
	key := types.NamespacedName{Namespace: schema.Namespace, Name: operation.JobName}
	err := r.directReader().Get(ctx, key, job)
	if apierrors.IsNotFound(err) {
		verdict, _, wait := r.jobVerdict(schema, mutationlifecycle.JobClaim{
			Mutating:        schemaOperation(operation).Mutating,
			DispatchStarted: operation.DispatchStarted,
			RecordedJobUID:  string(operation.JobUID),
		})
		switch verdict {
		case mutationlifecycle.VerdictAwait:
			return awaitMarkedCreate(ctx, operation.JobName, wait), nil
		case mutationlifecycle.VerdictUnaccounted:
			acquired, requeue, lockErr := r.acquireApplyLock(ctx, schema)
			if lockErr != nil {
				return ctrl.Result{}, lockErr
			}
			if !acquired {
				return ctrl.Result{RequeueAfter: requeue}, nil
			}
			return r.finishUncertainApplyWithReport(ctx, schema, nil, nil,
				errors.New("dispatched Apply Job is missing and will not be recreated"), schemaPodReport(schema, nil))
		}
		return r.dispatch.Dispatch(ctx, &schemaDispatch{r: r, schema: schema})
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read active Job: %w", err)
	}
	// Suspension is the stop button, and a read-only operation has produced
	// nothing durable. Waiting for its dispatched Job to reach its own active
	// deadline holds a suspended schema for that entire budget, a quarter of an
	// hour by default. Discard it exactly as a changed input discards a
	// dispatched read-only operation: the Job keeps its own deadline, and its
	// Pods can no longer claim an operation this schema no longer has. The claim
	// first settles at once what it owes the Job, since it is what lets admission
	// accept the Job's cleanup TTL. A claim of a suspended resource that serves no
	// proof never waits (schemaClaimMayWait), so it has no words for a wait.
	// Post-apply proof is excluded because that work outranks suspension by design.
	if schema.Spec.Suspend && schema.Status.PendingObservation == nil && isReadOnlyOperation(operation) {
		if _, _, err := r.letGoOfReadOnlySchemaJob(ctx, schema, job, ""); err != nil {
			return ctrl.Result{}, err
		}
		return r.suspendActiveOperation(ctx, schema)
	}
	// The same decision both families make about the Job under a reserved
	// name, with the wording each one owes its reader kept here.
	verdict, cause, _ := r.jobVerdict(schema, schemaJobClaim(schema, job))
	switch verdict {
	case mutationlifecycle.VerdictUnaccounted:
		// A replacement under the name is not the claim's Job, and the report
		// does not take its success as the claim's Pod having run.
		return r.finishUnknownRunningApply(ctx, schema,
			withLastPodReport(errors.New(unaccountedSchemaJobReason(cause)), schemaPodReport(schema, job)))
	case mutationlifecycle.VerdictRetry:
		return r.retryOperation(ctx, schema, nil, errors.New(retriedSchemaJobReason(cause)))
	}
	currentInputs, inputErr := r.operationInputFingerprint(schema, operation.Type)
	if inputErr == nil && currentInputs == operation.InputFingerprint {
		expectedJob, expectedErr := r.expectedJob(ctx, schema, operation)
		if expectedErr != nil {
			if schemaOperation(operation).Mutating {
				return r.finishUnknownRunningApply(ctx, schema, withLastPodReport(
					fmt.Errorf("rebuild immutable Apply Job intent: %w", expectedErr), schemaPodReport(schema, job)))
			}
			return r.retryPastRefusedSchemaJob(ctx, schema, job, fmt.Errorf("rebuild immutable Job intent: %w", expectedErr))
		}
		if intentErr := validateAdoptedJobIntent(job, expectedJob, schema, operation); intentErr != nil {
			if schemaOperation(operation).Mutating {
				return r.finishUnknownRunningApply(ctx, schema, withLastPodReport(
					fmt.Errorf("dispatched Apply Job intent changed: %w", intentErr), schemaPodReport(schema, job)))
			}
			return r.retryPastRefusedSchemaJob(ctx, schema, job, fmt.Errorf("active Job intent changed: %w", intentErr))
		}
	} else if envelopeErr := validateJobEnvelope(job, schema, operation); envelopeErr != nil {
		// The inputs moved, so the claim cannot rebuild its Job, but it still
		// fixes the Job's epoch, labels, annotations and Pod template. A Job
		// that fails them is not recorded, and is settled as one that fails
		// the rebuild is.
		if schemaOperation(operation).Mutating {
			return r.finishUnknownRunningApply(ctx, schema, withLastPodReport(
				fmt.Errorf("dispatched Apply Job is not its claim's: %w", envelopeErr), schemaPodReport(schema, job)))
		}
		return r.retryPastRefusedSchemaJob(ctx, schema, job, fmt.Errorf("active Job is not its claim's: %w", envelopeErr))
	}
	if operation.JobUID == "" {
		before := schema.DeepCopy()
		schema.Status.ActiveOperation.JobUID = job.UID
		if schemaOperation(operation).Mutating {
			schema.Status.ActiveOperation.DispatchStarted = true
		}
		if err := r.patchStatus(ctx, before, schema); err != nil {
			return ctrl.Result{}, err
		}
		operation = schema.Status.ActiveOperation
	}
	// A read is supervised until its Job stops, and no longer than the Job's
	// stop bound, whether or not the Job controller has marked the Job
	// (readJobStopOverdue). The check comes before the renewal, so a Plan's
	// Lease is not renewed past it.
	if isReadOnlyOperation(operation) && readJobStopOverdue(job, r.now()) {
		return r.retryPastOverdueSchemaJob(ctx, schema, job)
	}
	if schemaClaimHoldsLock(schema) {
		acquired, requeue, lockErr := r.waitForOperationLock(ctx, schema, jobTerminal(job))
		if lockErr != nil {
			return ctrl.Result{}, lockErr
		}
		if !acquired {
			return ctrl.Result{RequeueAfter: requeue}, nil
		}
	}
	if !jobTerminal(job) {
		if err := r.reportPodAdmission(ctx, schema, job); err != nil {
			return ctrl.Result{}, err
		}
		// An Apply is supervised until its Job stops, and the Lease renewed
		// above for as long, since its Pod may still write. A Pod on a node
		// that is gone keeps the Job from stopping with no bound, so a person
		// is told which Pod it is, as a deleted schema's wait tells them. A
		// list that fails warns about nothing and is not returned: an error
		// requeue backs off, and this pass is what renews the Lease.
		if schemaOperation(operation).Mutating {
			if err := r.warnStuckPods(ctx, schema, job, applyWaits); err != nil {
				ctrl.LoggerFrom(ctx).Info("could not look for a stuck Apply Pod", "error", err.Error())
			}
		}
		if durableDeliveryRequested(job) {
			engine := ""
			if operation.Target != nil {
				engine = string(operation.Target.Engine)
			}
			issued, issueErr := issueResultCredential(ctx, r.directReader(), r.ResultCredentials, resultEnrollmentHintsOf(&r.enrollmentHints), schema, "PtahSchema", job, operation.AdmissionSnapshot, operation.ExecutionBindingID, operation.InputFingerprint, string(schemaOperation(operation).Runner), operation.ID, engine)
			if issueErr != nil {
				r.event(schema, corev1.EventTypeWarning, "ResultCredentialFailed", "Result delivery credential is not ready; issuance will be retried")
			}
			if issueErr != nil || !issued {
				return ctrl.Result{RequeueAfter: resultReadRetryInterval}, nil
			}
		}
		return ctrl.Result{RequeueAfter: activeJobPollInterval(schemaClaimHoldsLock(schema))}, nil
	}
	current, currentErr := r.operationInputFingerprint(schema, operation.Type)
	if currentErr != nil || current != operation.InputFingerprint {
		if currentErr == nil {
			currentErr = fmt.Errorf("operation inputs changed while the Job was running")
		}
		if mutationlifecycle.HarvestFailure(
			mutationlifecycle.FaultInputsChanged, schemaOperation(operation).Mutating,
		) == mutationlifecycle.DispositionUnaccounted {
			// Once an Apply Job exists, a mutation may have started even when
			// its formerly exact inputs became stale. Never classify that case
			// like an undispatched read-only operation: force fresh observation
			// before any later plan can run.
			return r.finishUncertainApplyWithReport(ctx, schema, job, job, currentErr, schemaPodReport(schema, job))
		}
		if err := r.harvestJob(ctx, schema, job); err != nil {
			return ctrl.Result{}, err
		}
		return r.discardStaleOperation(ctx, schema, currentErr)
	}

	evidence, err := r.terminalLogs(ctx, schema, job)
	if err != nil {
		if errors.Is(err, errResultReadCooling) {
			return ctrl.Result{RequeueAfter: resultReadRetryInterval}, nil
		}
		if errors.Is(err, errTerminalPodPending) {
			return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
		}
		if errors.Is(err, errTerminalPodMultiplicity) || errors.Is(err, errTerminalPodIntent) {
			failure := err
			if errors.Is(err, errTerminalPodMultiplicity) {
				failure = fmt.Errorf("Job produced multiple executor Pods")
			}
			if mutationlifecycle.HarvestFailure(
				mutationlifecycle.FaultPodMultiplicity, schemaOperation(operation).Mutating,
			) == mutationlifecycle.DispositionUnaccounted {
				return r.finishUncertainApplyWithEvidence(ctx, schema, job,
					withLastPodReport(failure, schemaPodReport(schema, job).withPodsRead(evidence)),
					evidence.PodUIDs, evidence.PodCount, true)
			}
			return r.retryOperation(ctx, schema, job, failure)
		}
		if errors.Is(err, errResultReadRetry) {
			if errors.Is(err, context.DeadlineExceeded) {
				r.event(schema, corev1.EventTypeWarning, "ResultReadTimedOut",
					"reading the %s result took longer than its bound: %s",
					operation.Type, bounded(err.Error(), 512))
			} else {
				r.event(schema, corev1.EventTypeWarning, "ResultReadFailed",
					"reading the %s result failed and will be tried again: %s",
					operation.Type, bounded(err.Error(), 512))
			}
			return ctrl.Result{RequeueAfter: resultReadRetryInterval}, nil
		}
		return ctrl.Result{}, err
	}
	result, parseErr := evidence.parseResult(schemaOperation(operation).Runner, operation.ID)
	// An Apply that ends uncertain here waits for its execution horizon unless
	// the one Pod's executor ran and stopped. A durable result proves neither:
	// it can be read after the Pod is gone, or from a Pod whose executor the
	// kubelet lost.
	waitForHorizon := !evidence.Stopped
	if requeue, wait := awaitFrameArrival(job, parseErr, r.now()); wait {
		return ctrl.Result{RequeueAfter: requeue}, nil
	}
	if refusal := runnerProtocolRefusal(result, parseErr); refusal != nil {
		r.event(schema, corev1.EventTypeWarning, "RunnerProtocolMismatch",
			"the %s runner refused the Job before starting the executor: %s", operation.Type, bounded(refusal.Error(), 512))
		if schemaOperation(operation).Mutating {
			// The refusal says this Pod started nothing, and it is the Pod's
			// own account. A Job may run its Pod more than once, so an Apply
			// still owes the read-only proof every Apply error owes; that
			// proof meets the same runner and is refused the same way, which
			// names the cause where a reader looks.
			return r.finishUncertainApplyWithEvidence(ctx, schema, job,
				fmt.Errorf("apply result is uncertain: %w", refusal), evidence.PodUIDs, evidence.PodCount, waitForHorizon)
		}
		return r.retryOperationAs(ctx, schema, job, operatorv1alpha1.ReasonRunnerProtocolMismatch, refusal, nil)
	}
	if parseErr != nil || !jobSucceeded(job) {
		if mutationlifecycle.HarvestFailure(
			mutationlifecycle.FaultUnreadableResult, schemaOperation(operation).Mutating,
		) == mutationlifecycle.DispositionUnaccounted {
			failure := parseErr
			if failure == nil {
				failure = fmt.Errorf("Apply Job did not complete successfully")
			}
			// terminalLogs listed the Job's Pods, so a Pod whose executor
			// started after the last look takes the report off here, as
			// finishUncertainApplyWithReport does on the endings that read no
			// terminal Pod. That finisher is not used: it would list the Pods
			// again, and it always waits for the Apply's horizon, where this
			// ending does not wait for an executor that ran and stopped.
			failure = withUnstartedPod(failure, schemaPodReport(schema, job).withPodsRead(evidence))
			return r.finishUncertainApplyWithEvidence(
				ctx, schema, job, fmt.Errorf("apply result is uncertain: %w", failure),
				evidence.PodUIDs, evidence.PodCount, waitForHorizon,
			)
		}
		if parseErr != nil {
			if boundary, boundaryErr := failedInitBoundary(ctx, r.directReader(), job); boundaryErr != nil {
				return ctrl.Result{}, boundaryErr
			} else if boundary != "" {
				return r.retryOperation(ctx, schema, job, errors.New(boundary))
			}
			return r.retryOperation(ctx, schema, job, withUnstartedPod(fmt.Errorf("read %s result: %w", operation.Type, parseErr),
				schemaPodReport(schema, job)))
		}
		return r.retryOperation(ctx, schema, job, fmt.Errorf("%s Job failed", operation.Type))
	}
	// Ahead of the result's own error: the runner names the target before the
	// child starts. A proof's read is bound to its plan's target, so the runner
	// refuses one whose URL names another with target_binding_mismatch, and that
	// refusal has to stop the proof rather than fail it as an ordinary read.
	if schemaClaimServesProof(schema) && proofReadAnotherTarget(schema.Status.PendingObservation, result.TargetIdentityDigest) {
		if proofSettlementAsked(schema, result.TargetIdentityDigest) {
			return r.settleProofOnMovedTarget(ctx, schema, job)
		}
		return r.blockProofOnMovedTarget(ctx, schema, job, result.TargetIdentityDigest)
	}
	if result.Error != nil {
		err := schemaResultFailure(result.Error, operation, schema.Spec.Target)
		if operation.Type == operatorv1alpha1.OperationVerify && result.Error.Code == verificationRefusedCode {
			if !verificationRefusalHolds(result, schema.Status.Source.Digest, operation.VerificationPolicyDigest) ||
				operation.VerificationPolicyUID == "" {
				return r.retryOperation(ctx, schema, job, errVerificationRefusalEvidence)
			}
			if policyErr := r.verificationResultPolicyError(ctx, schema, result.VerificationPolicyDigest); policyErr != nil {
				if err := r.harvestJob(ctx, schema, job); err != nil {
					return ctrl.Result{}, err
				}
				return r.verificationPolicyChanged(ctx, schema, policyErr)
			}
			return r.blockVerification(ctx, schema, job, result.VerificationRequirements, operation.VerificationPolicyUID, result.VerificationPolicyDigest)
		}
		// A fenced plan is not a run that went wrong: Ptah refused to compute a
		// plan that would change a table the policy protects, and it saved
		// nothing. A plan of notes is not a fault either: Ptah found a
		// difference it cannot plan, said why, and planned nothing to approve
		// or run. Naming each keeps a reader from reading it as a fault.
		if end, refused := planEndFor(operation.Type, result.Error); refused {
			return r.endRefusedPlan(ctx, schema, job, result, end, evidence.PodUIDs, evidence.PodCount, evidence.Durable)
		}
		if schemaOperation(operation).Mutating || result.Uncertain {
			// A terminal result belongs to only one Pod attempt. Kubernetes may
			// start a Job workload more than once, so no child-side pre-mutation
			// claim can prove that every attempt stayed pre-mutation. Once Job
			// dispatch was possible, every Apply error requires read-only proof.
			return r.finishReportedApplyFailure(ctx, schema, job, err, result.ApplyFailure, evidence.PodUIDs, evidence.PodCount, waitForHorizon)
		}
		// A desired schema Ptah cannot read, or reads and refuses, is not a
		// run that went wrong either: the runner asked Ptah again with no
		// target, and Ptah said what in the file it refuses. Another attempt
		// reads the same file and gets the same answer, so the read stops
		// rather than retrying. So does a Plan Ptah refused under a code:
		// another Plan against the same server is refused the same way.
		if refusal, refused := schemaRefusalOf(operation.Type, result.Error); refused {
			return r.refuseSchemaSource(ctx, schema, job, result, refusal, evidence.PodUIDs, evidence.PodCount, evidence.Durable)
		}
		if failureReadTheTarget(operation.Type, result.Error.Code) {
			return r.retryOperationAs(ctx, schema, job, operatorv1alpha1.ReasonOperationFailed, err, setSchemaTargetObserved)
		}
		return r.retryOperation(ctx, schema, job, err)
	}
	if result.Truncation != nil && result.Truncation.Stdout {
		return r.retryOperation(ctx, schema, job, fmt.Errorf("%s result was truncated", operation.Type))
	}
	if schemaOperation(operation).Mutating {
		if schema.Status.Plan == nil || result.CoordinationDigest != schema.Status.Plan.CoordinationDigest ||
			result.TargetIdentityDigest != schema.Status.Plan.TargetIdentityDigest {
			return r.finishUncertainApplyWithEvidence(
				ctx, schema, job, fmt.Errorf("apply target identity changed after approval"),
				evidence.PodUIDs, evidence.PodCount, waitForHorizon,
			)
		}
	}
	return r.consumeResultWithTransport(ctx, schema, job, result, evidence.PodUIDs, evidence.PodCount, evidence.Durable)
}

func (r *SchemaReconciler) recoverLeaseContinuity(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	if operation == nil || !operation.LeaseContinuityLost || !schemaClaimHoldsLock(schema) {
		return ctrl.Result{}, fmt.Errorf("database lock continuity recovery lacks an active locked operation")
	}
	// An Apply's Pod may still write, so its claim takes the Lease before it
	// reads anything. A read's claim takes it only while it waits for its Job.
	mutating := schemaOperation(operation).Mutating
	if mutating {
		acquired, requeue, err := r.acquireOperationLock(ctx, schema)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !acquired {
			return ctrl.Result{RequeueAfter: requeue}, nil
		}
	}

	job := &batchv1.Job{}
	jobErr := r.directReader().Get(ctx, types.NamespacedName{Namespace: schema.Namespace, Name: operation.JobName}, job)
	if jobErr != nil && !apierrors.IsNotFound(jobErr) {
		return ctrl.Result{}, fmt.Errorf("read operation Job after database lock continuity loss: %w", jobErr)
	}
	honestJob := jobErr == nil && (operation.JobUID == "" || operation.JobUID == job.UID) &&
		exactControllerOwner(job.OwnerReferences, operatorv1alpha1.GroupVersion.String(), "PtahSchema", schema.Name, schema.UID)
	if mutating {
		// The report is asked about the Job under the name even when the
		// finisher is not given it: claimJobRan takes only the claim's own
		// Job's success as the Pod having run.
		var reported *batchv1.Job
		if jobErr == nil {
			reported = job
		}
		report := schemaPodReport(schema, reported)
		// A claim that never recorded its Job's UID has its Pods listed under
		// the honest Job, which a deleted schema's finisher is not given.
		var listed *batchv1.Job
		if honestJob {
			listed = job
		}
		// A deleted schema's record then names no dispatcher, which
		// pendingObservationFor reads from the Job it is given. Nothing reads
		// it there: only a proof that completes carries it into
		// status.applied, and a deleted schema runs no proof, so the record
		// goes with it once its wait is over.
		if !honestJob || schema.DeletionTimestamp != nil {
			job = nil
		}
		return r.finishUncertainApplyWithReport(ctx, schema, job, listed,
			applyEndingSentence("database lock continuity was lost during Apply"), report)
	}
	// A read under a lost epoch is discarded, but its Job is still the claim's,
	// and its Pod may still reach the database, so the claim keeps renewing the
	// Lease until the Job stops. It waits by the rule every read-only claim
	// waiting for its Job keeps (stopWaitingForJob): not at all for a suspended
	// resource, and no longer than jobStopBound, past which a Job that carries
	// only FailureTarget would hold the realm forever. A resource being deleted
	// waits by the bound alone, suspended or not: deletion waits on a running Job
	// for every claim that holds the lock (reconcileDeletion), and this is the
	// pass it hands a claim whose epoch moved.
	//
	// The claim takes the Lease only while it waits, as the wait of a retired
	// claim does (cleanupRetiredReadOnlyJob), so the bound is checked before the
	// renewal (#1006). A claim that waits no longer, past the bound or over a Job
	// that stopped, is gone or is not its own, renews nothing and is discarded
	// whoever holds the Lease: the release that discards it names its own epoch
	// and lets go of nothing a sibling took in the meantime, while a claim that
	// asked for the Lease first would wait for that sibling past its own bound.
	switch {
	case honestJob && !jobTerminal(job):
		stop := stopWaitingForJob(job, r.now(), schemaClaimMayWait(schema) || schema.DeletionTimestamp != nil)
		if stop == nil {
			acquired, requeue, err := r.acquireOperationLock(ctx, schema)
			if err != nil {
				return ctrl.Result{}, err
			}
			if !acquired {
				return ctrl.Result{RequeueAfter: requeue}, nil
			}
			return ctrl.Result{RequeueAfter: maxLockContentionPoll}, nil
		}
		r.schemaJobCleanupNotScheduled(schema, operation, job, stop)
	case honestJob && schema.DeletionTimestamp == nil:
		if err := settleJobCleanupAnswer(r.markJobHarvested(ctx, job), func(refusal error) {
			r.schemaJobCleanupNotScheduled(schema, operation, job, refusal)
		}); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}

	before := schema.DeepCopy()
	schema.Status.Plan = nil
	schema.Status.NextReconciliationTime = nil
	if schema.Status.PendingObservation != nil {
		schema.Status.PendingObservation.Outcome = operatorv1alpha1.PendingObservationOutcomeUnknown
		schema.Status.PendingObservation.PlanRequired = false
		schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
	} else {
		schema.Status.Phase = operatorv1alpha1.PhaseObserving
	}
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonLeaseContinuityLost, "The result was discarded because the database lock epoch changed")
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonLeaseContinuityLost, "A fresh observation is required after database lock continuity was lost")
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonLeaseContinuityLost, "The operator is restarting read-only observation")
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard); err != nil {
		return ctrl.Result{}, err
	}
	r.observeOperation(operation, telemetry.OperationStale)
	if schema.Status.PendingObservation == nil {
		if err := r.removeActiveFinalizer(ctx, schema); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

func (r *SchemaReconciler) verificationResultPolicyError(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	resultDigest string,
) error {
	operation := schema.Status.ActiveOperation
	if operation == nil || operation.Type != operatorv1alpha1.OperationVerify ||
		operation.VerificationPolicyUID == "" || operation.VerificationPolicyDigest == "" {
		return fmt.Errorf("verification operation lacks an immutable policy binding")
	}
	current, err := policy.ConfigMapBinding(
		ctx,
		r.directReader(),
		schema.Namespace,
		schema.Spec.Desired.VerificationPolicyFrom,
	)
	if err != nil {
		return err
	}
	if resultDigest == "" || resultDigest != operation.VerificationPolicyDigest ||
		current.UID != operation.VerificationPolicyUID || current.Digest != operation.VerificationPolicyDigest {
		return fmt.Errorf("verification policy object changed while the verification Job was running")
	}
	return nil
}

func (r *SchemaReconciler) verifiedSourcePolicyError(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
) error {
	if schema.Status.Source.Snapshot != nil {
		// A ConfigMap source has no verification policy to have changed.
		if schema.Spec.Desired.ConfigMap == nil {
			return fmt.Errorf("the source is no longer the ConfigMap it was read from")
		}
		return nil
	}
	if schema.Status.Source.Git != nil {
		// Nor has a Git source.
		if !sourcebinding.GitResolved(schema.Spec.Desired.Git, schema.Status.Source.Git) {
			return fmt.Errorf("the source is no longer the Git source it was resolved from")
		}
		return nil
	}
	if schema.Status.Source.HTTPS != nil {
		// Nor has an HTTPS source: its digest is in the spec. The Plan
		// harvest calls this check whether or not the source was verified.
		if !sourcebinding.HTTPSResolved(schema.Spec.Desired.HTTPS, schema.Status.Source.HTTPS) {
			return fmt.Errorf("the source is no longer the HTTPS download it was resolved from")
		}
		return nil
	}
	if schema.Status.Source.S3 != nil {
		// Nor has an S3 source: its digest is in the spec.
		if !sourcebinding.S3Resolved(schema.Spec.Desired.S3, schema.Status.Source.S3) {
			return fmt.Errorf("the source is no longer the S3 object it was resolved from")
		}
		return nil
	}
	if !schema.Status.Source.Verified || schema.Status.Source.VerificationPolicyUID == "" ||
		schema.Status.Source.VerificationPolicyDigest == "" {
		return fmt.Errorf("verified source lacks an immutable verification policy binding")
	}
	current, err := policy.ConfigMapBinding(
		ctx,
		r.directReader(),
		schema.Namespace,
		schema.Spec.Desired.VerificationPolicyFrom,
	)
	if err != nil {
		return err
	}
	if current.UID != schema.Status.Source.VerificationPolicyUID ||
		current.Digest != schema.Status.Source.VerificationPolicyDigest {
		return fmt.Errorf("verification policy object changed after artifact verification")
	}
	return nil
}

func pendingProofPolicyBindingError(
	schema *operatorv1alpha1.PtahSchema,
	pending *operatorv1alpha1.PendingObservationStatus,
) error {
	if schema != nil && pending != nil && pending.Plan.Source != nil {
		// A plan computed from a source other than OCI binds no verification
		// policy. The proof reads the source the plan was computed from.
		if !sourcebinding.AccessGives(pending.Source, pending.Plan.ArtifactDigest, pending.Plan.Source) ||
			!proofReadsTheCurrentSource(schema.Status.Source, pending.Source) ||
			pending.Plan.CoordinationDigest != pending.CoordinationDigest {
			return fmt.Errorf("post-apply proof policy or source snapshot is internally inconsistent")
		}
		return nil
	}
	if schema == nil || pending == nil || pending.Plan.VerificationPolicyUID == "" ||
		pending.Plan.VerificationPolicyDigest == "" {
		return fmt.Errorf("post-apply proof lacks an immutable verification policy binding")
	}
	// Execution-component rollover deliberately clears Source.Verified before
	// post-Apply proof runs. The immutable pending snapshot remains valid input
	// for attributing the already-dispatched Apply; it cannot authorize another
	// mutation, and current-source verification is refreshed afterward.
	if schema.Status.Source.VerificationPolicyUID != pending.Plan.VerificationPolicyUID ||
		schema.Status.Source.VerificationPolicyDigest != pending.Plan.VerificationPolicyDigest ||
		schema.Status.Source.Digest != pending.Source.Digest ||
		schema.Status.Source.ResolvedReference != pending.Source.ResolvedReference ||
		pending.Plan.ArtifactDigest != pending.Source.Digest ||
		pending.Plan.CoordinationDigest != pending.CoordinationDigest {
		return fmt.Errorf("post-apply proof policy or source snapshot is internally inconsistent")
	}
	return nil
}

// verificationRefusedCode is the result code of an artifact the verification
// policy refused.
const verificationRefusedCode = "verification_refused"

var errVerificationRefusalEvidence = errors.New("verification refusal evidence does not match the resolved artifact")

// verificationRefusalHolds holds a refusal to the artifact and the policy the
// claim was made for: Ptah's own refusal at exit status 2, or the runner's of a
// requested tag after Ptah accepted the digest, with the requirements it names
// and no output of the artifact's.
func verificationRefusalHolds(result runner.Result, resolvedDigest, policyDigest string) bool {
	localDigestPinRefusal := result.ChildExitCode == 0 && len(result.VerificationRequirements) == 1 &&
		result.VerificationRequirements[0] == "require_digest_pin"
	return result.Stdout == "" && (result.ChildExitCode == 2 || localDigestPinRefusal) &&
		len(result.VerificationRequirements) != 0 && result.ResolvedDigest == resolvedDigest &&
		result.VerificationPolicyDigest != "" && result.VerificationPolicyDigest == policyDigest
}

func (r *SchemaReconciler) blockVerification(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	requirements []string,
	policyUID types.UID,
	policyDigest string,
) (ctrl.Result, error) {
	if err := r.harvestJob(ctx, schema, job); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	operation := schema.Status.ActiveOperation
	now := metav1.NewTime(r.now())
	next := cycleDeadline(schema.Status.NextReconciliationTime, r.now(), interval(schema))
	before := schema.DeepCopy()
	schema.Status.ObservedGeneration = schema.Generation
	schema.Status.LastAttemptTime = &now
	schema.Status.NextReconciliationTime = &next
	schema.Status.Source.Verified = false
	schema.Status.Source.VerifiedAt = nil
	schema.Status.Source.VerificationPolicyUID = policyUID
	schema.Status.Source.VerificationPolicyDigest = policyDigest
	schema.Status.Plan = nil
	schema.Status.Phase = operatorv1alpha1.PhaseBlocked
	clearFailure(schema)
	message := fmt.Sprintf("Verification policy refused the artifact with %d finding(s)", len(requirements))
	if len(requirements) > 0 {
		message += ": " + strings.Join(requirements, ", ")
	}
	setCondition(schema, operatorv1alpha1.ConditionArtifactVerified, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyRefused, bounded(message, 512))
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonArtifactUnverified, "No plan may be used for an artifact refused by policy")
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyRefused, "In-sync status requires an artifact accepted by the current verification policy")
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyRefused, "Artifact verification policy must be satisfied before database access")
	blockSchema(schema, operatorv1alpha1.ReasonPolicyRefused, bounded(message, 512))
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionAccounted); err != nil {
		return ctrl.Result{}, err
	}
	r.observeOperation(operation, telemetry.OperationSucceeded)
	if err := r.removeActiveFinalizer(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	r.event(schema, corev1.EventTypeWarning, "ArtifactVerificationRefused", "%s", bounded(message, 512))
	return ctrl.Result{RequeueAfter: interval(schema)}, nil
}

// planEndFor is how a Plan that ended with nothing to publish, and is no
// failure of the run, reads: a fence refusal (protectedTableEnd) or a plan of
// notes (unplannableDifferenceEnd). Any other result is not one.
func planEndFor(operation operatorv1alpha1.OperationType, failure *runner.ResultError) (planEnd, bool) {
	if operation != operatorv1alpha1.OperationPlan || failure == nil {
		return planEnd{}, false
	}
	switch failure.Code {
	case "protected_table":
		return protectedTableEnd(failure.Message), true
	case runner.CodeDifferenceNotPlannable:
		return unplannableDifferenceEnd(failure.Message), true
	}
	return planEnd{}, false
}

// protectedTableEnd is a plan Ptah refused because it would change a table
// the policy fences off.
//
// It is a refusal rather than a failure of the run, and it carries no override:
// the fence is the statement that no approval, no allowDestructive and no
// severity makes this change permissible from the declarative path. So the
// conditions name it, the resource reads as blocked the way a refused
// verification policy does, and no failure is reported for a run that did
// exactly what the policy asked. Ptah refuses only a plan that would change
// the table, so the database differs from the artifact there.
//
// It also ends the operation rather than retrying it. A retry would re-plan
// within the second and be refused again for as long as the fence and the
// artifact disagree, which is a loop that reads as progress and holds a
// database lock on every pass. The refusal stands until the fence goes or the
// artifact stops asking for the change, and the blocked interval is when this
// operator looks for either.
func protectedTableEnd(message string) planEnd {
	return planEnd{
		reason:    operatorv1alpha1.ReasonProtectedTable,
		drift:     "The managed scope differs from the artifact in a table spec.policy.protectedTables fences off",
		planReady: "No plan may change a table spec.policy.protectedTables fences off",
		inSync:    "The artifact asks for a change to a protected table, so the managed scope cannot converge",
		ready:     "Remove the protectedTables entry to plan the change, or write the rows as a migration",
		blocked: "Ptah refused a plan that changes a table spec.policy.protectedTables fences off; " +
			"remove the protectedTables entry to plan the change, or write the rows as a migration",
		message: message,
	}
}

// unplannableDifferenceEnd is a plan Ptah saved with notes and no statement:
// since Ptah v0.30.0 that is what a difference Ptah cannot plan produces, such
// as a generated column whose expression changed on a PostgreSQL before 17
// (stokaro/ptah#6165). The database differs, so the resource is not in sync,
// and there is nothing to approve or apply.
//
// It ends the operation the way a fence refusal does, for the same reason: a
// re-plan would find the same difference within the second. The notes go to
// Ready and to an Event, and the next read at the interval picks up a person's
// change to the database or the artifact.
func unplannableDifferenceEnd(message string) planEnd {
	return planEnd{
		reason:    operatorv1alpha1.ReasonDifferenceNotPlannable,
		drift:     "The managed scope differs from the artifact in a way Ptah cannot plan",
		planReady: "Ptah found a difference it cannot plan and planned no statement",
		inSync:    "The managed scope differs from the artifact in a way Ptah cannot plan",
		ready: strings.TrimSuffix(bounded(message, 512), ".") +
			". Nothing is planned: make the change by hand or with a migration, or change the artifact",
		message: message,
	}
}

// planEnd is how a Plan that ends with no plan to publish reads: the reason
// every condition it sets carries, their messages, and what the Warning
// recorded once the status is written says (warnPlanEnd). Each such end found
// a difference, so DriftDetected becomes true. blocked is what Blocked says of
// an end that is a refusal, and is empty for one that is not.
type planEnd struct {
	reason                                            operatorv1alpha1.ConditionReason
	drift, planReady, inSync, ready, blocked, message string
}

// setPlanEndBlocked records on Blocked what a Plan that ended with nothing to
// publish says of the refusals of a plan, once Ready says how it ended: a fence
// refusal holds the schema, and a plan of notes refuses nothing.
func setPlanEndBlocked(schema *operatorv1alpha1.PtahSchema, end planEnd) {
	if end.blocked != "" {
		blockSchema(schema, end.reason, end.blocked)
		return
	}
	liftSchemaPlanRefusal(schema)
}

// warnPlanEnd records the Warning a Plan that ended with nothing to publish
// owes, once the status that says so is written.
func (r *SchemaReconciler) warnPlanEnd(schema *operatorv1alpha1.PtahSchema, end planEnd) {
	switch end.reason {
	case operatorv1alpha1.ReasonProtectedTable:
		r.event(schema, corev1.EventTypeWarning, "ProtectedTableRefused", "%s", bounded(end.message, 512))
	case operatorv1alpha1.ReasonDifferenceNotPlannable:
		r.event(schema, corev1.EventTypeWarning, "DifferenceNotPlannable", "%s", bounded(end.message, 512))
	}
}

// setPlanEndConditions records what a Plan that ended with nothing to publish
// found, in a proof or outside one: no plan, a database that differs, and no
// plan ready.
func setPlanEndConditions(schema *operatorv1alpha1.PtahSchema, end planEnd) {
	schema.Status.Plan = nil
	setCondition(schema, operatorv1alpha1.ConditionDriftDetected, metav1.ConditionTrue, end.reason, end.drift)
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, end.reason, end.planReady)
	endApprovalRequirement(schema)
}

// endApprovalRequirement records that a plan which was waiting for an approval
// went away with nothing in its place, so nobody can approve it. Left
// standing, the condition would keep asking for an approval beside Blocked.
//
// ApprovalRequired says what became of that plan, PlanNoLongerCurrent, and
// not why Ptah planned nothing, which the other conditions carry. NoChanges
// would say the database converged, and the journal reads it as a plan
// nothing replaces: here nothing showed the database converged, so a plan
// approved and never run is still the one the next plan replaces.
func endApprovalRequirement(schema *operatorv1alpha1.PtahSchema) {
	if outstandingPlan, _ := lifecyclejournal.OutstandingPlan(schema.Status.Journal); outstandingPlan != "" ||
		meta.IsStatusConditionTrue(schema.Status.Conditions, operatorv1alpha1.ConditionApprovalRequired) {
		setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonPlanNoLongerCurrent,
			"No plan is waiting: the plan that was is no longer current, and Ptah planned none in its place")
	}
}

// endRefusedPlan records a Plan that ended with nothing to publish. A proof's
// read that ends this way found the database after the Apply differing from
// the artifact, so consumeResultWithTransport settles the proof: no Applied
// record, and the realm released. Kept, the proof would claim its read again
// at the next pass, and every pass would read the same difference while it
// held the database. Any other Plan ends the operation (endPlanWithoutPlan).
func (r *SchemaReconciler) endRefusedPlan(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	result runner.Result,
	end planEnd,
	podUIDs []types.UID,
	podCount int32,
	durable bool,
) (ctrl.Result, error) {
	if schemaClaimServesProof(schema) {
		return r.consumeResultWithTransport(ctx, schema, job, result, podUIDs, podCount, durable)
	}
	return r.endPlanWithoutPlan(ctx, schema, job, end)
}

// endPlanWithoutPlan records a Plan that ended with nothing to publish and is
// no failure of the run, outside a proof: the conditions name why, the
// resource reads as blocked, and the operator reads again at the interval.
// endRefusedPlan sends every Plan that serves a proof to the proof's own
// settlement, so no proof is pending here and the finalizer goes with the
// claim.
func (r *SchemaReconciler) endPlanWithoutPlan(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	end planEnd,
) (ctrl.Result, error) {
	if err := r.harvestJob(ctx, schema, job); err != nil {
		return ctrl.Result{}, err
	}
	// No plan survives the refusal, so an approval recorded for the plan this
	// operation replaced may not stay approvable.
	if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	operation := schema.Status.ActiveOperation
	now := metav1.NewTime(r.now())
	next := cycleDeadline(schema.Status.NextReconciliationTime, r.now(), interval(schema))
	before := schema.DeepCopy()
	schema.Status.LastAttemptTime = &now
	schema.Status.NextReconciliationTime = &next
	schema.Status.Phase = operatorv1alpha1.PhaseBlocked
	clearFailure(schema)
	// The plan compared the artifact with the target, so the target answered.
	setSchemaTargetObserved(schema)
	setPlanEndConditions(schema, end)
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, end.reason, end.inSync)
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, end.reason, end.ready)
	setPlanEndBlocked(schema, end)
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionAccounted); err != nil {
		return ctrl.Result{}, err
	}
	r.observeOperation(operation, telemetry.OperationSucceeded)
	if err := r.removeActiveFinalizer(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	r.warnPlanEnd(schema, end)
	return requeueAtDeadline(&next, r.now()), nil
}

func (r *SchemaReconciler) suspendActiveOperation(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	before := schema.DeepCopy()
	schema.Status.Phase = operatorv1alpha1.PhaseSuspended
	schema.Status.ObservedGeneration = schema.Generation
	if operation != nil && operation.Type == operatorv1alpha1.OperationResolve {
		markSourceRefreshSuspended(schema)
	}
	setCondition(schema, operatorv1alpha1.ConditionSuspended, metav1.ConditionTrue, operatorv1alpha1.ReasonRequested, "New database operations are suspended")
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonSuspended, "Reconciliation is suspended")
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard); err != nil {
		return ctrl.Result{}, err
	}
	r.observeOperation(operation, telemetry.OperationCanceled)
	if schema.Status.PendingObservation != nil {
		// The proof still holds the realm, and nothing else wakes a suspended
		// resource: an unrenewed Lease would let another claimant take the
		// database and cost the Apply its credit.
		return ctrl.Result{RequeueAfter: maxLockContentionPoll}, nil
	}
	return ctrl.Result{}, r.removeActiveFinalizer(ctx, schema)
}

func (r *SchemaReconciler) consumeResult(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	result runner.Result,
	podUIDs []types.UID,
	podCount int32,
) (ctrl.Result, error) {
	return r.consumeResultWithTransport(ctx, schema, job, result, podUIDs, podCount, false)
}

func (r *SchemaReconciler) consumeResultWithTransport(ctx context.Context, schema *operatorv1alpha1.PtahSchema, job *batchv1.Job, result runner.Result, podUIDs []types.UID, podCount int32, durable bool) (ctrl.Result, error) {
	// The pass harvests the Job once, here, before any exit below writes
	// status. The retries below are handed no Job, so none of them asks for
	// its cleanup again: under a refusal admission keeps giving, a second ask
	// would be refused again and warned about twice in the same pass.
	if err := r.harvestJob(ctx, schema, job); err != nil {
		return ctrl.Result{}, err
	}
	before := schema.DeepCopy()
	operation := schema.Status.ActiveOperation
	var observedDrift *bool
	var completedProofPolicyErr error
	var completedProofExecutionBindingErr error
	// undecided is what a Plan could not decide, which the Warning after the
	// status write carries.
	var undecided string
	// unmatched is what a Plan's read listed as matching nothing where it
	// differs from what the status showed, warned about once the status
	// write that records it is done; unmatchedOmitted counts what the list
	// left out, and unmatchedField names the list the selectors came from.
	var (
		unmatched        []string
		unmatchedOmitted int
		unmatchedField   string
	)
	// planEnded is how a proof's read ended that planned nothing, whose
	// Warning follows the status write.
	var planEnded *planEnd
	// refusalMessage is what a proof's read said of a desired schema Ptah
	// could not read or refused (refuseSchemaSource), whose Warning, of the
	// refusal's reason, follows the status write.
	var refusalMessage string
	now := metav1.NewTime(r.now())
	schema.Status.LastAttemptTime = &now
	if schemaClaimServesProof(schema) {
		schema.Status.ObservedGeneration = schema.Status.PendingObservation.ApplyGeneration
	} else {
		schema.Status.ObservedGeneration = schema.Generation
	}
	clearFailure(schema)

	operationType := schema.Status.ActiveOperation.Type
	refusal, refused := schemaRefusalOf(operationType, result.Error)
	switch {
	case refused:
		// Ptah could not read the desired schema the Apply ran from, refused
		// it, or refused to plan it. Only a proof's read reaches here with one
		// of those codes.
		pending := schema.Status.PendingObservation
		if pending == nil {
			return r.retryOperation(ctx, schema, nil, fmt.Errorf("a refused desired schema reached the result of a read that serves no proof"))
		}
		// The read after an Apply marks the approval that Apply consumed, as an
		// Observe that read the database does.
		if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
			return ctrl.Result{}, err
		}
		policyErr := r.verifiedSourcePolicyError(ctx, schema)
		bindingErr := r.ensureCurrentStatusExecutionBinding(schema, &pending.Plan)
		// An invalid schema or a refused plan says the read opened the
		// database, as it does outside a proof (refuseSchemaSource), but only
		// under the binding the resource holds now. A read under a retired
		// binding is historical evidence, and settleProofInputs records
		// DatabaseReachable unknown for it; this write does not depend on
		// coming before that.
		if bindingErr == nil && failureReadTheTarget(operationType, result.Error.Code) {
			setSchemaTargetObserved(schema)
		}
		refusalMessage = resultCodeMessage(result.Error.Code, result.Error.Message)
		r.endProofOnRefusedSchema(schema, pending, refusal, refusalMessage, policyErr == nil && bindingErr == nil)
		if err := r.settleProofInputs(ctx, schema, pending, policyErr, bindingErr); err != nil {
			return ctrl.Result{}, err
		}
		if bindingErr == nil && policyErr != nil {
			// settleProofInputs words InSync for a proof that read the database.
			setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged,
				"Ptah "+refusal.refused+" the desired schema the Apply ran from, so nothing proved the Apply, and the artifact requires verification against the current policy")
		}
		schema.Status.PendingObservation = nil
	case operationType == operatorv1alpha1.OperationResolve:
		if git := schema.Spec.Desired.Git; git != nil {
			revision, err := gitResolution(git, result)
			if err != nil {
				return r.retryOperation(ctx, schema, nil, err)
			}
			policy, policyBinding, err := sourcePolicyFor(ctx, r.directReader(), schema.Namespace, schema.Spec.Desired)
			if err == nil {
				err = checkGitSource(policy, git, result.ResolvedContentBytes)
			}
			if err != nil {
				if errors.Is(err, errSourceRefused) {
					return r.retryOperationAs(ctx, schema, nil, operatorv1alpha1.ReasonConfigurationError, err, nil)
				}
				return ctrl.Result{}, err
			}
			if gitResolutionChanged(schema.Status.Source.Git, revision) ||
				!sourcebinding.SamePolicy(schema.Status.Source.SourcePolicy, policyBinding) {
				if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
					return ctrl.Result{}, err
				}
				schema.Status.Plan = nil
				schema.Status.Applied = nil
			}
			schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{Git: &revision, ResolvedAt: &now, SourcePolicy: policyBinding}
			// A Git source has no verification policy, so there is no Verify
			// step: observation reads the commit next.
			schema.Status.Phase = operatorv1alpha1.PhaseObserving
			schema.Status.NextReconciliationTime = handoffDeadline(schema.Status.NextReconciliationTime, now)
			setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionTrue, operatorv1alpha1.ReasonCommitResolved,
				fmt.Sprintf("The Git ref resolved to commit %s", revision.Commit))
			meta.RemoveStatusCondition(&schema.Status.Conditions, operatorv1alpha1.ConditionArtifactVerified)
			liftSchemaRefusal(schema, schemaVerificationRefusals, operatorv1alpha1.ReasonCommitResolved, schemaSourceResolvedMessage)
			break
		}
		if download := schema.Spec.Desired.HTTPS; download != nil {
			revision, err := httpsResolution(download, result)
			if err != nil {
				return r.retryOperation(ctx, schema, nil, err)
			}
			policy, policyBinding, err := sourcePolicyFor(ctx, r.directReader(), schema.Namespace, schema.Spec.Desired)
			if err == nil {
				err = checkHTTPSSource(policy, download, result.ResolvedContentBytes)
			}
			if err != nil {
				if errors.Is(err, errSourceRefused) {
					return r.retryOperationAs(ctx, schema, nil, operatorv1alpha1.ReasonConfigurationError, err, nil)
				}
				return ctrl.Result{}, err
			}
			if httpsResolutionChanged(schema.Status.Source.HTTPS, revision) ||
				!sourcebinding.SamePolicy(schema.Status.Source.SourcePolicy, policyBinding) {
				if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
					return ctrl.Result{}, err
				}
				schema.Status.Plan = nil
				schema.Status.Applied = nil
			}
			schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{HTTPS: &revision, ResolvedAt: &now, SourcePolicy: policyBinding}
			// The pinned digest is the whole trust decision for an HTTPS
			// source, and the Resolve Job already held the download to it,
			// so there is no Verify step: observation reads the files next.
			schema.Status.Phase = operatorv1alpha1.PhaseObserving
			schema.Status.NextReconciliationTime = handoffDeadline(schema.Status.NextReconciliationTime, now)
			setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionTrue, operatorv1alpha1.ReasonDownloadVerified,
				httpsResolvedMessage(revision))
			meta.RemoveStatusCondition(&schema.Status.Conditions, operatorv1alpha1.ConditionArtifactVerified)
			liftSchemaRefusal(schema, schemaVerificationRefusals, operatorv1alpha1.ReasonDownloadVerified, schemaSourceResolvedMessage)
			break
		}
		if object := schema.Spec.Desired.S3; object != nil {
			revision, err := s3Resolution(object, result)
			if err != nil {
				return r.retryOperation(ctx, schema, nil, err)
			}
			policy, policyBinding, err := sourcePolicyFor(ctx, r.directReader(), schema.Namespace, schema.Spec.Desired)
			if err == nil {
				err = checkS3Source(policy, object, result.ResolvedContentBytes)
			}
			if err != nil {
				if errors.Is(err, errSourceRefused) {
					return r.retryOperationAs(ctx, schema, nil, operatorv1alpha1.ReasonConfigurationError, err, nil)
				}
				return ctrl.Result{}, err
			}
			if s3ResolutionChanged(schema.Status.Source.S3, revision) ||
				!sourcebinding.SamePolicy(schema.Status.Source.SourcePolicy, policyBinding) {
				if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
					return ctrl.Result{}, err
				}
				schema.Status.Plan = nil
				schema.Status.Applied = nil
			}
			schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{S3: &revision, ResolvedAt: &now, SourcePolicy: policyBinding}
			// The pinned digest is the whole trust decision for an S3
			// source, as for an HTTPS one, and the Resolve Job already held
			// the object to it, so there is no Verify step: observation
			// reads the files next.
			schema.Status.Phase = operatorv1alpha1.PhaseObserving
			schema.Status.NextReconciliationTime = handoffDeadline(schema.Status.NextReconciliationTime, now)
			setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionTrue, operatorv1alpha1.ReasonDownloadVerified,
				s3ResolvedMessage(revision))
			meta.RemoveStatusCondition(&schema.Status.Conditions, operatorv1alpha1.ConditionArtifactVerified)
			liftSchemaRefusal(schema, schemaVerificationRefusals, operatorv1alpha1.ReasonDownloadVerified, schemaSourceResolvedMessage)
			break
		}
		if result.Stdout != "" || ocireference.ValidateResolution(
			schema.Spec.Desired.OCIRef, result.ResolvedReference, result.ResolvedDigest,
		) != nil {
			return r.retryOperation(ctx, schema, nil, fmt.Errorf("resolved reference does not match the requested source"))
		}
		// A refusal is an answer about one artifact. Another digest under the
		// reference is another artifact, whatever Verify goes on to say of it.
		moved := schema.Status.Source.Digest != result.ResolvedDigest
		changed := moved || schema.Status.Source.RequestedReference != schema.Spec.Desired.OCIRef
		schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{
			RequestedReference: schema.Spec.Desired.OCIRef,
			ResolvedReference:  result.ResolvedReference,
			Digest:             result.ResolvedDigest,
			MediaType:          result.ResolvedMediaType,
			Size:               result.ResolvedSize,
			ResolvedAt:         &now,
		}
		if changed {
			if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
				return ctrl.Result{}, err
			}
			schema.Status.Plan = nil
			schema.Status.Applied = nil
		}
		schema.Status.Phase = operatorv1alpha1.PhaseVerifying
		// Persist when the next step became due before retiring this claim.
		schema.Status.NextReconciliationTime = handoffDeadline(schema.Status.NextReconciliationTime, now)
		setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionTrue, operatorv1alpha1.ReasonDigestPinned, "Desired OCI reference resolved to immutable content")
		setCondition(schema, operatorv1alpha1.ConditionArtifactVerified, metav1.ConditionFalse, operatorv1alpha1.ReasonPending, "Resolved content has not been verified")
		if moved {
			liftSchemaRefusal(schema, schemaVerificationRefusals, operatorv1alpha1.ReasonDigestPinned, schemaDigestMovedMessage)
		}
	case operationType == operatorv1alpha1.OperationVerify:
		if result.Stdout != "" || len(result.VerificationRequirements) != 0 || result.ResolvedDigest != schema.Status.Source.Digest ||
			result.ObservedArtifactType != dataplane.SchemaArtifactType || result.VerificationPolicyDigest == "" ||
			operation.VerificationPolicyUID == "" || result.VerificationPolicyDigest != operation.VerificationPolicyDigest {
			return r.retryOperation(ctx, schema, nil, fmt.Errorf("verification evidence does not match the resolved schema artifact"))
		}
		if policyErr := r.verificationResultPolicyError(ctx, schema, result.VerificationPolicyDigest); policyErr != nil {
			return r.verificationPolicyChanged(ctx, schema, policyErr)
		}
		schema.Status.Source.Verified = true
		schema.Status.Source.ArtifactType = result.ObservedArtifactType
		schema.Status.Source.VerificationPolicyUID = operation.VerificationPolicyUID
		schema.Status.Source.VerificationPolicyDigest = result.VerificationPolicyDigest
		schema.Status.Source.VerifiedAt = &now
		schema.Status.Phase = operatorv1alpha1.PhaseObserving
		schema.Status.NextReconciliationTime = handoffDeadline(schema.Status.NextReconciliationTime, now)
		setCondition(schema, operatorv1alpha1.ConditionArtifactVerified, metav1.ConditionTrue, operatorv1alpha1.ReasonPolicySatisfied, "Artifact type and verification policy were satisfied")
		liftSchemaRefusal(schema, schemaVerificationRefusals, operatorv1alpha1.ReasonPolicySatisfied, schemaVerifiedMessage)
	case operationType == operatorv1alpha1.OperationObserve:
		if result.Stdout != "" || result.CoordinationDigest == "" || result.TargetIdentityDigest == "" ||
			result.DriftReportDigest == "" || result.DriftFindingCount < 0 {
			return r.retryOperation(ctx, schema, nil, fmt.Errorf("observation lacks credential-free target evidence"))
		}
		pending := schema.Status.PendingObservation
		engine := schema.Spec.Target.Engine
		var expectedCoordination string
		if pending != nil {
			engine = pending.Target.Engine
			expectedCoordination = pending.CoordinationDigest
			if pending.Plan.CoordinationDigest != expectedCoordination || result.CoordinationDigest != expectedCoordination ||
				result.TargetIdentityDigest != pending.Plan.TargetIdentityDigest {
				return r.retryOperation(ctx, schema, nil, fmt.Errorf("post-apply observation target does not match the applied plan"))
			}
		} else {
			var err error
			expectedCoordination, err = coordination.Digest(schema.Namespace, schema.Spec.Target)
			if err != nil {
				return r.retryOperation(ctx, schema, nil, fmt.Errorf("derive database coordination digest: %w", err))
			}
		}
		if result.CoordinationDigest != expectedCoordination {
			return r.retryOperation(ctx, schema, nil, fmt.Errorf("observation coordination realm does not match the configured target"))
		}
		// The family, as the API names it, so the refusal names it too.
		family := fingerprint.DatabaseEngineName(string(engine))
		if !dataplane.DialectMatches(family, result.ObservedDialect) {
			return r.retryOperation(ctx, schema, nil, fmt.Errorf("observation dialect %q does not match target engine %q", result.ObservedDialect, family))
		}
		findings := make([]operatorv1alpha1.DriftFindingStatus, len(result.DriftFindings))
		for index, finding := range result.DriftFindings {
			findings[index] = operatorv1alpha1.DriftFindingStatus{
				Category: finding.Category,
				Count:    finding.Count,
				Severity: finding.Severity,
			}
		}
		schema.Status.Target = operatorv1alpha1.TargetStatus{
			Engine:             operatorv1alpha1.DatabaseEngine(family),
			CoordinationDigest: result.CoordinationDigest,
			IdentityDigest:     result.TargetIdentityDigest, DriftReportDigest: result.DriftReportDigest,
			LastObservedAt: &now, HighestDriftSeverity: result.HighestDriftSeverity,
			DriftFindingCount: result.DriftFindingCount, DriftFindings: findings,
			Inventory:        objectInventory(result.DriftInventory),
			UnmatchedExclude: keptUnmatchedExclude(schema.Status.Target, result, operation.ObservationExclude),
		}
		if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
			return ctrl.Result{}, err
		}
		schema.Status.Plan = nil
		setSchemaTargetObserved(schema)
		setCondition(schema, operatorv1alpha1.ConditionDriftDetected, metav1.ConditionUnknown, operatorv1alpha1.ReasonScopedPlanPending, "Raw drift was recorded; the authoritative managed scope is being planned")
		setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonScopedPlanPending, "Convergence is unknown until scoped planning completes")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonScopedPlanPending, "A read-only scoped plan is required")
		schema.Status.NextReconciliationTime = handoffDeadline(schema.Status.NextReconciliationTime, now)
		if pending == nil {
			schema.Status.Phase = operatorv1alpha1.PhasePlanning
		} else {
			pending.PlanRequired = true
			schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
		}
	case operationType == operatorv1alpha1.OperationPlan:
		pending := schema.Status.PendingObservation
		if pending == nil {
			if policyErr := r.verifiedSourcePolicyError(ctx, schema); policyErr != nil {
				return r.verificationPolicyChanged(ctx, schema, policyErr)
			}
		} else {
			if policyErr := pendingProofPolicyBindingError(schema, pending); policyErr != nil {
				return r.retryOperation(ctx, schema, nil, policyErr)
			}
			// A newer selector or a delete-and-recreate policy must not abandon
			// post-Apply proof or release its Lease. Record the current-policy
			// result now, finish proof against the immutable snapshot, then make
			// the verified source stale in the same status transition.
			completedProofPolicyErr = r.verifiedSourcePolicyError(ctx, schema)
			completedProofExecutionBindingErr = r.ensureCurrentStatusExecutionBinding(schema, &pending.Plan)
		}
		engine := schema.Spec.Target.Engine
		expectedCoordination := schema.Status.Target.CoordinationDigest
		expectedTarget := schema.Status.Target.IdentityDigest
		expectedExclude := schema.Spec.Policy.Exclude
		if pending != nil {
			engine = pending.Target.Engine
			expectedCoordination = pending.CoordinationDigest
			expectedTarget = pending.Plan.TargetIdentityDigest
			expectedExclude = pending.Exclude
		}
		if result.CoordinationDigest == "" || result.TargetIdentityDigest == "" {
			return r.retryOperation(ctx, schema, nil, fmt.Errorf("planning target does not match the persisted observation binding"))
		}
		if result.CoordinationDigest != expectedCoordination || result.TargetIdentityDigest != expectedTarget {
			return r.reobserveAfterStalePlan(ctx, schema, fmt.Errorf("planning target changed after observation"))
		}
		if err := unmatchedWithin(result.UnmatchedExclude, operation.ObservationExclude); err != nil {
			return r.retryOperation(ctx, schema, nil, err)
		}
		end, ended := planEndFor(operation.Type, result.Error)
		if !ended && result.PlanOutcome != runner.PlanOutcomeChanges && result.PlanOutcome != runner.PlanOutcomeNoChanges &&
			result.PlanOutcome != runner.PlanOutcomeUndecided {
			return r.retryOperation(ctx, schema, nil, fmt.Errorf("plan result has no explicit managed-scope outcome"))
		}
		if ended {
			// The read after the Apply found the database differing from the
			// artifact in a way no plan here may change: a fenced table, or a
			// difference Ptah cannot plan. The Apply did not converge, and a
			// read of the same database within the second would find the same,
			// so the proof ends here without an Applied record and the next
			// read is a whole interval away. The journal records it Verified
			// DriftRemains, or Superseded where a newer generation, policy or
			// execution binding decides what follows. Only a proof's read
			// reaches here with an end (endRefusedPlan).
			if pending == nil || result.Stdout != "" || result.PlanContentDigest != "" || result.PlanOutcome != "" {
				return r.retryOperation(ctx, schema, nil, fmt.Errorf("refused plan result carries content or serves no proof"))
			}
			planEnded = &end
			setPlanEndConditions(schema, end)
			if pending.ApplyGeneration == schema.Generation &&
				completedProofPolicyErr == nil && completedProofExecutionBindingErr == nil {
				schema.Status.Phase = operatorv1alpha1.PhaseBlocked
				next := cycleDeadline(schema.Status.NextReconciliationTime, r.now(), interval(schema))
				schema.Status.NextReconciliationTime = &next
				setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, end.reason, end.inSync)
				setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, end.reason, end.ready)
				setPlanEndBlocked(schema, end)
			} else {
				schema.Status.Phase = operatorv1alpha1.PhasePending
				schema.Status.NextReconciliationTime = nil
				setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonDesiredStateChanged, "The applied generation left a difference no plan here may change, and newer desired inputs must be reconciled")
				setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonDesiredStateChanged, "A newer resource generation is pending")
			}
		} else if result.PlanOutcome == runner.PlanOutcomeUndecided {
			// The plan changes nothing, and that proves nothing: Ptah could not
			// decide some declared objects, so it neither created them nor showed
			// they exist. Drift is unknown, the resource is not in sync, and
			// there is nothing to approve. A proof ends here without an Applied
			// record, which only convergence writes, and the journal records it
			// Verified Undecided. The next read is a whole interval away: the
			// same read would decide nothing new within the second.
			if result.Stdout != "" || result.PlanContentDigest != "" || result.Undecided == "" {
				return r.retryOperation(ctx, schema, nil, fmt.Errorf("undecided plan result carries executable content or names nothing"))
			}
			undecided = result.Undecided
			schema.Status.Plan = nil
			setCondition(schema, operatorv1alpha1.ConditionDriftDetected, metav1.ConditionUnknown, operatorv1alpha1.ReasonDriftUndecided, "Ptah could not decide whether some declared objects exist, so whether the database differs is unknown")
			setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonDriftUndecided, "Ptah planned nothing for the declared objects it could not decide")
			if outstandingPlan, _ := lifecyclejournal.OutstandingPlan(schema.Status.Journal); outstandingPlan != "" ||
				meta.IsStatusConditionTrue(schema.Status.Conditions, operatorv1alpha1.ConditionApprovalRequired) {
				setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonDriftUndecided, "No plan is waiting: Ptah planned nothing")
			}
			if (pending == nil || pending.ApplyGeneration == schema.Generation) &&
				completedProofPolicyErr == nil && completedProofExecutionBindingErr == nil {
				schema.Status.Phase = operatorv1alpha1.PhaseBlocked
				next := cycleDeadline(schema.Status.NextReconciliationTime, r.now(), interval(schema))
				schema.Status.NextReconciliationTime = &next
				setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonDriftUndecided, "The declared objects Ptah could not decide may be missing from the database")
				setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonDriftUndecided, undecidedReadyMessage(undecided))
			} else {
				schema.Status.Phase = operatorv1alpha1.PhasePending
				schema.Status.NextReconciliationTime = nil
				setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonDesiredStateChanged, "The applied generation left objects Ptah could not decide, and newer desired inputs must be reconciled")
				setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonDesiredStateChanged, "A newer resource generation is pending")
			}
			liftSchemaPlanRefusal(schema)
		} else if result.PlanOutcome == runner.PlanOutcomeNoChanges {
			if result.Stdout != "" || result.PlanContentDigest != "" {
				return r.retryOperation(ctx, schema, nil, fmt.Errorf("no-change plan result contains executable content"))
			}
			observedDrift = ptr(false)
			schema.Status.Plan = nil
			setCondition(schema, operatorv1alpha1.ConditionDriftDetected, metav1.ConditionFalse, operatorv1alpha1.ReasonScopedConverged, "The authoritative managed scope has no changes")
			setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonNoChanges, "No executable plan is required")
			// The database converged without an Apply, so the plan that was waiting
			// went away and nobody can approve it. Left standing, the condition
			// would keep asking for an approval and a later plan would read as
			// having replaced this one.
			if outstandingPlan, _ := lifecyclejournal.OutstandingPlan(schema.Status.Journal); outstandingPlan != "" ||
				meta.IsStatusConditionTrue(schema.Status.Conditions, operatorv1alpha1.ConditionApprovalRequired) {
				setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonNoChanges, "No plan is waiting: the managed scope has no changes")
			}
			if pending != nil && pending.Outcome == operatorv1alpha1.PendingObservationApplySucceeded && pending.Plan.Fingerprint != "" {
				schema.Status.Applied = appliedStatusFor(pending.Plan, now)
				schema.Status.Applied.DispatchedBy = pending.DispatchedBy.DeepCopy()
			}
			if (pending == nil || pending.ApplyGeneration == schema.Generation) &&
				completedProofPolicyErr == nil && completedProofExecutionBindingErr == nil {
				schema.Status.Phase = operatorv1alpha1.PhaseInSync
				schema.Status.LastSuccessfulReconciliation = &now
				next := cycleDeadline(schema.Status.NextReconciliationTime, r.now(), interval(schema))
				schema.Status.NextReconciliationTime = &next
				convergenceReason := operatorv1alpha1.ReasonScopedConverged
				convergenceMessage := "A stable scoped plan proves convergence"
				if pending != nil && pending.Outcome == operatorv1alpha1.PendingObservationOutcomeUnknown {
					convergenceReason = operatorv1alpha1.ReasonConvergedAfterUnknownOutcome
					convergenceMessage = "The managed scope converged, but no Apply attribution is recorded because execution or lock continuity was uncertain"
				}
				setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionTrue, convergenceReason, convergenceMessage)
				setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionTrue, operatorv1alpha1.ReasonInSync, "Schema is in sync")
			} else {
				schema.Status.Phase = operatorv1alpha1.PhasePending
				schema.Status.NextReconciliationTime = nil
				setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonDesiredStateChanged, "The applied generation converged, but newer desired inputs must be reconciled")
				setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonDesiredStateChanged, "A newer resource generation is pending")
			}
			liftSchemaPlanRefusal(schema)
		} else {
			var planDocument []byte
			var err error
			if durable {
				planDocument = []byte(result.Stdout)
			} else {
				// The claim recorded, at dispatch, the digest of the key this Job
				// was sealed to. A mismatch means this process cannot be the one
				// that dispatched it -- most likely a restart generated a new key
				// in between -- so the payload is unreadable by construction, not
				// merely rejected. Plan is read-only: retrying costs a fresh Job
				// sealed to the current key, which is exactly what harvesting the
				// old one would have cost anyway.
				if operation.PlanSealPublicKeyDigest == "" ||
					operation.PlanSealPublicKeyDigest != planSealPublicKeyDigest(r.SealKey.PublicKey()) {
					return r.retryOperation(ctx, schema, nil,
						fmt.Errorf("plan was sealed to a manager key this process does not hold"))
				}
				// The envelope inside the sealed payload names the exact operation
				// and Job it was sealed for. A NaCl sealed box carries no
				// associated data, so opening successfully proves only that this
				// process's key sealed it, never that it was sealed for this
				// harvest -- a validly sealed plan from another operation, or
				// another attempt of this one, would otherwise open and validate
				// just as well.
				planDocument, err = r.SealKey.OpenPlan(result.Stdout, planseal.Envelope{
					OperationID: operation.ID, JobName: operation.JobName,
				})
				if err != nil {
					return r.retryOperation(ctx, schema, nil, fmt.Errorf("open sealed plan payload: %w", err))
				}
			}

			if result.PlanContentDigest == "" || result.PlanContentDigest != fingerprint.DigestBytes(planDocument) {
				return r.retryOperation(ctx, schema, nil, fmt.Errorf("plan result content digest is missing or mismatched"))
			}
			decoded, err := dataplane.DecodePlan(planDocument, fingerprint.DatabaseEngineName(string(engine)))
			if err != nil {
				return r.retryOperation(ctx, schema, nil, err)
			}
			if !reflect.DeepEqual(fingerprint.NormalizeSet(decoded.Exclude), fingerprint.NormalizeSet(expectedExclude)) {
				return r.retryOperation(ctx, schema, nil, fmt.Errorf("plan exclusion scope does not match the persisted policy"))
			}
			count, severity := planDriftSummary(decoded)
			observedDrift = ptr(true)
			setCondition(schema, operatorv1alpha1.ConditionDriftDetected, metav1.ConditionTrue, operatorv1alpha1.ReasonScopedChanges, fmt.Sprintf("Managed scope requires %d schema statements; highest severity %s", count, severity))
			setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonScopedChanges, "The authoritative managed scope differs from the verified artifact")
			if pending != nil && (!pendingMatchesCurrentSchema(schema, pending) ||
				completedProofPolicyErr != nil || completedProofExecutionBindingErr != nil) {
				schema.Status.Plan = nil
				schema.Status.Phase = operatorv1alpha1.PhasePending
				schema.Status.NextReconciliationTime = nil
				setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonDesiredStateChanged, "The proof plan belongs to an older desired generation")
				setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonDesiredStateChanged, "A newer resource generation is pending")
			} else {
				published, err := r.publishPlan(ctx, schema, decoded, planDocument, result.UnmatchedExclude)
				if err != nil {
					if !planPublicationRefused(err) {
						return ctrl.Result{}, err
					}
					// The Job was harvested at the top of the pass. Holding the
					// claim against a refusal would meet it on every pass until
					// the Job's cleanup took the result, and the retry after that
					// would name a missing Job instead of the refusal. The Plan is
					// retried as a failed one, with the refusal on the resource.
					failure := fmt.Errorf("publish the plan: %w", err)
					r.event(schema, corev1.EventTypeWarning, "PlanPublicationRefused", "%s", bounded(failure.Error(), 512))
					return r.retryOperationAs(ctx, schema, nil, operatorv1alpha1.ReasonPlanPublicationRefused, failure, setSchemaTargetObserved)
				}
				schema.Status.Plan = currentPlanStatus(published)
				setPlanPolicyStatus(schema, published)
				// A published plan waits a full interval for its approval before
				// the next refresh, so the window an approver has is not shortened
				// by how long the cycle took.
				next := metav1.NewTime(now.Add(interval(schema)))
				schema.Status.NextReconciliationTime = &next
				setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionTrue, operatorv1alpha1.ReasonPublished, "Exact plan bytes are stored in immutable chunks")
			}
		}
		if !ended {
			// The Job was given operation.ObservationExclude, which on a proof
			// is the policy the applied plan was computed with. The status
			// shows the selectors the spec still holds.
			recorded, _ := unmatchedInSpec(result.UnmatchedExclude, schema.Spec.Policy.Exclude)
			if unmatchedExcludeChanged(schema.Status.Target.UnmatchedExclude, recorded) {
				unmatched, unmatchedOmitted = recorded, result.UnmatchedExcludeOmitted
				unmatchedField = "spec.policy.exclude"
				if pending != nil {
					unmatchedField = "status.pendingObservation.exclude"
				}
			}
			schema.Status.Target.UnmatchedExclude = recorded
		}
		// A Plan retried after the database came back is the first operation to
		// open it, and the next Observe may be a whole interval away. It goes
		// ahead of the proof below, whose retired binding makes this Unknown.
		setSchemaTargetObserved(schema)
		if pending != nil {
			if err := r.settleProofInputs(ctx, schema, pending, completedProofPolicyErr, completedProofExecutionBindingErr); err != nil {
				return ctrl.Result{}, err
			}
			schema.Status.PendingObservation = nil
		}
	case operationType == operatorv1alpha1.OperationApply:
		// A successful process is evidence only. Convergence is established by
		// a new read-only observation, never by the Job exit code.
		pending, err := pendingObservationFor(
			schema, operation, job, operatorv1alpha1.PendingObservationApplySucceeded, nil, podUIDs, podCount,
		)
		if err != nil {
			return ctrl.Result{}, err
		}
		schema.Status.PendingObservation = pending
		schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
		setCondition(schema, operatorv1alpha1.ConditionDatabaseReachable, metav1.ConditionTrue, operatorv1alpha1.ReasonObserved, "The Apply opened the database")
		setCondition(schema, operatorv1alpha1.ConditionApplying, metav1.ConditionFalse, operatorv1alpha1.ReasonJobCompleted, "Apply Job completed; convergence observation is pending")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonVerifyingConvergence, "Apply completion has not yet been independently observed")
	}

	// A completed Apply hands the realm to the pending observation it wrote,
	// which inherited its epoch, so it releases nothing. A Plan that settled
	// the proof it was carrying out releases the proof's epoch, and one that
	// had no proof to settle releases its own.
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionAccounted); err != nil {
		return ctrl.Result{}, err
	}
	if operation != nil && operation.Type == operatorv1alpha1.OperationResolve {
		// A Git or OCI resolution names no snapshot, so one a ConfigMap
		// source left goes now that the status no longer names it.
		r.retireSchemaSnapshots(ctx, schema)
	}
	if r.Telemetry != nil {
		if observedDrift != nil {
			outcome := telemetry.DriftInSync
			if *observedDrift {
				outcome = telemetry.DriftDetected
			}
			r.Telemetry.ObserveDrift(schema.Spec.Target.Engine, outcome)
		}
		if schemaOperation(operation).Mutating {
			r.Telemetry.ObserveApply(telemetry.FamilySchema, telemetry.ApplyCompleted)
		}
	}
	r.observeOperation(operation, telemetry.OperationSucceeded)
	if operation != nil {
		ctrl.LoggerFrom(ctx).Info(
			"operation completed",
			"operation", operation.Type,
			"attempt", operation.Attempt,
			"phase", schema.Status.Phase,
		)
	}
	if schema.Status.PendingObservation == nil {
		if err := r.removeActiveFinalizer(ctx, schema); err != nil {
			return ctrl.Result{}, err
		}
	}
	if refusalMessage == "" {
		r.event(schema, corev1.EventTypeNormal, "OperationCompleted", "%s operation completed", result.Operation)
	} else {
		r.warnSchemaRefused(schema, refusal, refusalMessage)
	}
	if undecided != "" {
		r.event(schema, corev1.EventTypeWarning, "DriftUndecided", "%s", bounded(undecided, 512))
	}
	if len(unmatched) != 0 {
		r.event(schema, corev1.EventTypeWarning, "ExcludeMatchedNothing", "%s",
			unmatchedExcludeMessage(unmatchedField, unmatched, unmatchedOmitted))
	}
	if planEnded != nil {
		r.warnPlanEnd(schema, *planEnded)
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// settleProofInputs records what follows a proof that ends in this status
// write, where the verification policy or the execution binding moved while
// it ran: policyErr and bindingErr are what each said when the read's result
// was harvested. The read settled the Apply under the old one, and what
// follows is read under the new one. The caller clears the pending
// observation in the same write.
func (r *SchemaReconciler) settleProofInputs(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	pending *operatorv1alpha1.PendingObservationStatus,
	policyErr, bindingErr error,
) error {
	if bindingErr != nil {
		// Proof and historical Apply attribution are committed, but the
		// applied plan belongs to an epoch a rotation has since retired. An
		// approval CREATE that passed admission before the Apply claim can
		// commit after that rotation's own sweep, so the applied plan's
		// approvals are swept once more. The approval boundary closed at the
		// rotation, so the sweep needs no record of its own: a pass that
		// stops before the write below reads this Job again and sweeps again.
		if err := r.markPlanApprovalsStaleWithReason(
			ctx,
			schema,
			&pending.Plan,
			operatorv1alpha1.ReasonExecutionBindingChanged,
			"The approved plan uses an execution binding that is no longer configured",
		); err != nil {
			return err
		}
		schema.Status.Plan = nil
		schema.Status.Phase = operatorv1alpha1.PhasePending
		schema.Status.NextReconciliationTime = nil
		markExecutionBindingRefreshRequired(schema)
	} else if policyErr != nil {
		schema.Status.Source.Verified = false
		schema.Status.Source.VerifiedAt = nil
		schema.Status.Source.VerificationPolicyUID = ""
		schema.Status.Source.VerificationPolicyDigest = ""
		schema.Status.Plan = nil
		schema.Status.NextReconciliationTime = nil
		if pending.ApplyGeneration == schema.Generation {
			schema.Status.Phase = operatorv1alpha1.PhaseVerifying
		} else {
			schema.Status.Phase = operatorv1alpha1.PhasePending
		}
		setCondition(schema, operatorv1alpha1.ConditionArtifactVerified, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged, bounded(policyErr.Error(), 512))
		setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged, "Any plan for the previous verification policy is stale")
		setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged, "Post-Apply proof completed, but the artifact requires verification against the current policy")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged, "Artifact verification against the current policy is pending")
	}
	return nil
}

// undecidedReadyMessage is Ready's message for a Plan that could not decide
// some declared objects: the runner's sentence, which names each object and
// Ptah's reason, and what lets Ptah decide them.
func undecidedReadyMessage(undecided string) string {
	return strings.TrimSuffix(bounded(undecided, 512), ".") +
		". Nothing is planned for them: use a URL that reads the whole database, with a login that may read what each reason names"
}

func (r *SchemaReconciler) expectedJob(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	operation *operatorv1alpha1.ActiveOperationStatus,
) (*batchv1.Job, error) {
	if r.Jobs == nil || operation == nil {
		return nil, fmt.Errorf("Job builder or active operation is missing")
	}
	var plan *operatorv1alpha1.PtahSchemaPlan
	var err error
	if schemaOperation(operation).Mutating {
		plan, err = r.currentPlan(ctx, schema)
		if err != nil {
			return nil, err
		}
	}
	// A claim meets another configured binding here only while a rotation
	// waits for its Apply, and its Job is the one built under the binding it
	// was made under. This manager would build another executor into a new
	// Job, and refuses to build one under the recorded binding for dispatch.
	rotating, err := r.schemaBindingRotating(schema)
	if err != nil {
		return nil, err
	}
	if rotating {
		return r.Jobs.BuildUnderBinding(schema.Status.ExecutionBinding, schema, *operation, plan)
	}
	return r.Jobs.Build(schema, *operation, plan)
}

// refreshAdmissionSnapshot drops the admission snapshot of a claim whose Job
// does not exist, so the next pass resolves it again from the Pod template
// this manager builds. It does so once per claim, and records that it did in
// the same write: the refresh ends only because the builder builds the same
// Job for the same claim every time, and a claim whose template moves again
// is retired by the caller rather than refreshed forever.
//
// Its only caller has already established that nothing ran: the claim is
// read-only with no committed Job UID, or an Apply that never crossed its
// dispatch boundary, and no Job stands under the claimed name. The claim's
// inputs are unchanged too, because a changed input retires the claim before
// the template is rebuilt. What is left to differ is the manager that built
// the template: its recorded identity -- the manager annotations and the
// runner image -- and anything else the new release changed in the Job it
// builds. Neither binds the claim, the plan or the approval, and nothing was
// dispatched from the old template, so the snapshot is resolved again rather
// than the claim retired; retiring a read-only claim here would also retire
// the plan it refreshes.
func (r *SchemaReconciler) refreshAdmissionSnapshot(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
) (ctrl.Result, error) {
	before := schema.DeepCopy()
	schema.Status.ActiveOperation.AdmissionSnapshot = nil
	schema.Status.ActiveOperation.AdmissionSnapshotRefreshed = true
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return ctrl.Result{}, err
	}
	r.event(schema, corev1.EventTypeNormal, "AdmissionSnapshotRefreshed",
		"%s Job Pod template changed before dispatch; resolving its admission snapshot again",
		schema.Status.ActiveOperation.Type)
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// validateAdoptedJobIntent checks a live Job against the Job its claim
// authorizes, where an earlier manager of the same execution binding may have
// built it.
//
// The manager's recorded identity -- the controller image and revision
// annotations and the runner image -- binds nothing, so the rebuild takes it
// from the live Pod template and compares everything else exactly. The live
// Pod template must still be the one the claim's admission snapshot recorded
// before dispatch, as every Job a claim accepts must, which pins what was
// taken to the claim rather than to the object being checked.
//
// A Plan Job's seal key is taken from the live Job the same way, and pinned
// by the digest the claim recorded at dispatch rather than by the snapshot.
// Every process generates its own key, so the rebuild carries this process's
// key while the live Job carries the dispatching process's: after a
// leadership change or a restart mid-Plan the two differ on every pass, and
// a byte-for-byte comparison would refuse a Job the claim authorized.
//
// A Job 0.2.10 dispatched reads its credentials from its environment, where
// this release mounts them as files, and the rebuild is given that shape back
// (workload.CarryCredentialDelivery). The snapshot pins it the same way: only
// a claim made by a release that built that shape recorded its template.
//
// Adoption holds only when the two releases build the same Job apart from
// that identity and that delivery. A release that also changed the Job or its
// Pod template fails here, and the caller treats the Job as one it cannot
// confirm: a dispatched Apply is settled as outcome unknown and the database
// is observed before anything else runs, and a read-only Job is run again
// under a new attempt.
func validateAdoptedJobIntent(
	actual, expected *batchv1.Job,
	schema *operatorv1alpha1.PtahSchema,
	operation *operatorv1alpha1.ActiveOperationStatus,
) error {
	if operation == nil {
		return fmt.Errorf("no active operation claims the Job")
	}
	workload.CarryManagerIdentity(expected, actual)
	workload.CarryCredentialDelivery(expected, actual)
	if err := workload.CarrySealedPlanKey(expected, actual, *operation); err != nil {
		return fmt.Errorf("adopted Job seal key is invalid: %w", err)
	}
	if schema == nil {
		return fmt.Errorf("no schema claims the Job")
	}
	return jobclaim.Match(actual, builtSchemaJobClaim(schema, operation, expected))
}

// validateJobEnvelope holds a live Job to its claim where the claim can no
// longer rebuild it, because the inputs it was made from have moved since
// dispatch. The Job is held to what the claim fixes without a rebuild: its
// name, owner and recorded UID, the epoch the claim was made under, the labels
// and annotations the claim fixes, and the Pod template its admission snapshot
// recorded. It is the match the controller-write webhook applies when it
// admits the Job's cleanup TTL. The binding in force is named, as the webhook
// names it for a claim of the current epoch; reconcileExecutionBinding has
// already retired a claim of any other.
func validateJobEnvelope(
	actual *batchv1.Job,
	schema *operatorv1alpha1.PtahSchema,
	operation *operatorv1alpha1.ActiveOperationStatus,
) error {
	if schema == nil || operation == nil {
		return fmt.Errorf("no active operation claims the Job")
	}
	claim := jobclaim.SchemaOperation(schema, operation)
	claim.Binding = schema.Status.ExecutionBinding
	return jobclaim.Match(actual, claim)
}

func (r *SchemaReconciler) reconcileApproval(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (ctrl.Result, error) {
	if schema.Status.Plan == nil {
		return r.claim(ctx, schema, operatorv1alpha1.OperationObserve)
	}
	// reconcile sends a resource here with its refresh deadline due only when
	// an approval is recorded, so that the Apply the approval authorizes runs
	// before the read. Where the approval cannot authorize one, because the plan
	// stopped being current or its source authority no longer holds, it wins
	// nothing: the read the deadline owes runs on this pass, as it did before a
	// recorded approval could win, and its Observe retires the plan and the
	// approval. Going through Observing or Verifying instead would skip the
	// Resolve and move the next one an interval later.
	plan, err := r.currentPlan(ctx, schema)
	if err != nil {
		if due(schema.Status.NextReconciliationTime, r.now()) {
			return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
		}
		return r.applyBecameStale(ctx, schema, err)
	}
	if err := r.ensureCurrentExecutionBinding(schema, plan); err != nil {
		return r.executionBindingChanged(ctx, schema, err)
	}
	if err := r.planPolicyError(ctx, schema, plan); err != nil {
		if due(schema.Status.NextReconciliationTime, r.now()) {
			return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
		}
		return r.verificationPolicyChanged(ctx, schema, err)
	}
	if plan.Spec.Destructive && !schema.Spec.Policy.AllowDestructive {
		return r.waitBlocked(ctx, schema, operatorv1alpha1.ReasonDestructiveChangesDisabled, schemaDestructiveRefusalText)
	}
	if schema.Spec.Policy.Apply == operatorv1alpha1.ApplyPolicyNever {
		return r.waitBlocked(ctx, schema, operatorv1alpha1.ReasonApplyDisabled, "Policy records plans but does not apply them")
	}

	requiresApproval := planRequiresApproval(schema, plan)
	if requiresApproval && schema.Status.Plan.Approval == nil {
		approval, err := r.findApproval(ctx, schema, plan)
		if err != nil {
			return ctrl.Result{}, err
		}
		now := r.now()
		if schema.Status.Phase == operatorv1alpha1.PhaseAwaitingApproval &&
			due(schema.Status.NextReconciliationTime, now) {
			return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
		}
		if approval == nil {
			before := schema.DeepCopy()
			if schema.Status.NextReconciliationTime == nil {
				next := metav1.NewTime(now.Add(interval(schema)))
				schema.Status.NextReconciliationTime = &next
			}
			schema.Status.Phase = operatorv1alpha1.PhaseAwaitingApproval
			if privilegesRequireApproval(schema, plan) {
				// The reason stays the one that says why an Always resource is
				// waiting at all, rather than giving way to the generic one.
				setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionTrue, operatorv1alpha1.ReasonPrivilegeChanges, privilegeApprovalMessage(plan))
			} else {
				setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionTrue, operatorv1alpha1.ReasonWaiting, "Create an approval bound to the current plan fingerprint")
			}
			if err := r.patchStatus(ctx, before, schema); err != nil {
				return ctrl.Result{}, err
			}
			return requeueAtDeadline(schema.Status.NextReconciliationTime, r.now()), nil
		}
		before := schema.DeepCopy()
		schema.Status.Plan.Approval = &operatorv1alpha1.ConsumedApprovalStatus{
			Name: approval.Name, UID: approval.UID, Approver: approval.Spec.Approver, ApprovedAt: approval.Spec.ApprovedAt,
		}
		if err := r.patchStatus(ctx, before, schema); err != nil {
			return ctrl.Result{}, err
		}
		// Approval reservation and Apply claim are separate reconciliation
		// boundaries. A fresh pass must re-enter the generation gate and validate
		// the plan against one current resource snapshot before any mutation.
		return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
	}
	if requiresApproval {
		valid, err := r.ensureCurrentApproval(ctx, schema, plan, false)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !valid {
			return r.approvalBecameInvalid(ctx, schema)
		}
	}
	claimedAt := r.now()
	// An automatic Apply checks the instant it is claimed at against the
	// refresh deadline, and gives way to the read once it is due. An approval
	// this pass found recorded and current does not give way: it wins over
	// the read, as at the phase gate in reconcile.
	if !requiresApproval && (schema.Status.Phase == operatorv1alpha1.PhaseReadyToApply ||
		schema.Status.Phase == operatorv1alpha1.PhaseAwaitingApproval) &&
		due(schema.Status.NextReconciliationTime, claimedAt) {
		return r.claim(ctx, schema, operatorv1alpha1.OperationResolve)
	}
	return r.claimAt(ctx, schema, operatorv1alpha1.OperationApply, claimedAt)
}

// approvalPrecedesRead reports whether a due read waits for the Apply of an
// approval: the resource waits on its plan, and status.plan records an
// approval of it. It says nothing about whether that approval still
// authorizes the plan: reconcileApproval decides that, and once it finds that
// the approval does not, the read runs on that pass or the next.
func approvalPrecedesRead(schema *operatorv1alpha1.PtahSchema) bool {
	return (schema.Status.Phase == operatorv1alpha1.PhaseReadyToApply ||
		schema.Status.Phase == operatorv1alpha1.PhaseAwaitingApproval) &&
		schema.Status.Plan != nil && schema.Status.Plan.Approval != nil
}

func (r *SchemaReconciler) claim(ctx context.Context, schema *operatorv1alpha1.PtahSchema, operation operatorv1alpha1.OperationType) (ctrl.Result, error) {
	return r.claimAt(ctx, schema, operation, time.Time{})
}

func (r *SchemaReconciler) claimAt(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.OperationType,
	claimedAt time.Time,
) (ctrl.Result, error) {
	if schema.Status.ActiveOperation != nil {
		// Unreachable in the normal dispatch: reconcile's own ActiveOperation
		// check sends a resource carrying one to reconcileActive before this
		// function is ever called. Requeuing rather than erroring keeps that
		// true if it ever stops being true.
		return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
	}
	if operation == operatorv1alpha1.OperationResolve && schema.Spec.Desired.ConfigMap != nil {
		// A ConfigMap source is read by the manager itself: there is no
		// registry to reach and no credential to keep apart, so Resolve is a
		// read and a write here rather than a Job.
		return r.resolveConfigMapSource(ctx, schema)
	}
	if operation == operatorv1alpha1.OperationResolve &&
		(schema.Spec.Desired.Git != nil || schema.Spec.Desired.HTTPS != nil || schema.Spec.Desired.S3 != nil) {
		// A host or a bucket the source policy does not allow gets no Job:
		// the credential is never sent there.
		policy, _, err := sourcePolicyFor(ctx, r.directReader(), schema.Namespace, schema.Spec.Desired)
		if err == nil {
			switch {
			case schema.Spec.Desired.Git != nil:
				err = checkGitSource(policy, schema.Spec.Desired.Git, 0)
			case schema.Spec.Desired.HTTPS != nil:
				err = checkHTTPSSource(policy, schema.Spec.Desired.HTTPS, 0)
			default:
				err = checkS3Source(policy, schema.Spec.Desired.S3, 0)
			}
		}
		if err != nil {
			if errors.Is(err, errSourceRefused) {
				return r.configMapSourceRefused(ctx, schema, err)
			}
			return ctrl.Result{}, err
		}
	}
	kind := mutationlifecycle.SchemaOperation(operation)
	inputs, err := operationInputs(schema, operation)
	if err != nil {
		return r.operationFailure(ctx, schema, err)
	}
	var verificationPolicy policy.Binding
	if operation == operatorv1alpha1.OperationVerify {
		verificationPolicy, err = policy.ConfigMapBinding(ctx, r.directReader(), schema.Namespace, schema.Spec.Desired.VerificationPolicyFrom)
		if err != nil {
			// An API server that could not answer is no verdict on the
			// policy. The error requeues the pass with the handoff to Verify
			// still in status, so a Blocked schema keeps the date of its block.
			if transientAPIError(err) {
				return ctrl.Result{}, fmt.Errorf("read the verification policy for the Verify claim: %w", err)
			}
			return r.operationFailure(ctx, schema, err)
		}
		inputs["verification_policy_uid"] = string(verificationPolicy.UID)
		inputs["verification_policy_digest"] = verificationPolicy.Digest
	}
	inputFingerprint, err := fingerprint.DigestCanonicalJSON(inputs)
	if err != nil {
		return ctrl.Result{}, err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return ctrl.Result{}, fmt.Errorf("create operation nonce: %w", err)
	}
	id, err := fingerprint.DigestCanonicalJSON(map[string]string{"input": inputFingerprint, "nonce": hex.EncodeToString(nonce)})
	if err != nil {
		return ctrl.Result{}, err
	}
	if claimedAt.IsZero() {
		claimedAt = r.now()
	}
	active := &operatorv1alpha1.ActiveOperationStatus{
		Type: operation, ID: id, InputFingerprint: inputFingerprint,
		StartedAt: metav1.NewTime(claimedAt), Attempt: 1,
		ExecutionBindingID: schema.Status.ExecutionBinding.Epoch,
	}
	if operation == operatorv1alpha1.OperationVerify {
		active.VerificationPolicyUID = verificationPolicy.UID
		active.VerificationPolicyDigest = verificationPolicy.Digest
	}
	if kind.HoldsLock(schema.Status.PendingObservation != nil) {
		active.LeaseEpoch = "v1-" + strings.TrimPrefix(id, "sha256:")[:32]
	}
	if operation == operatorv1alpha1.OperationObserve {
		if pending := schema.Status.PendingObservation; pending != nil {
			active.CoordinationDigest = pending.CoordinationDigest
			active.TargetIdentityDigest = pending.Plan.TargetIdentityDigest
			active.LeaseDurationSeconds = pending.LeaseDurationSeconds
			active.LeaseEpoch = pending.LeaseEpoch
			target := pending.Target
			active.Target = &target
			active.Source = pending.Source.DeepCopy()
			active.ObservationExclude = append([]string(nil), pending.Exclude...)
			active.ObservationProtectedTables = append([]string(nil), pending.ProtectedTables...)
			active.ObservationSeverity = pending.DriftSeverity
			active.ObservationDev = pending.Dev.DeepCopy()
			active.ObservationConnectTimeout = pending.ConnectTimeout
			active.ObservationLockTimeout = pending.LockTimeout
		} else {
			coordinationDigest, digestErr := coordination.Digest(schema.Namespace, schema.Spec.Target)
			if digestErr != nil {
				return r.operationFailure(ctx, schema, fmt.Errorf("derive observation coordination digest: %w", digestErr))
			}
			active.CoordinationDigest = coordinationDigest
			target := databaseTargetBinding(schema.Spec.Target)
			active.Target = &target
			active.Source = artifactAccessBinding(schema)
			active.ObservationExclude = append([]string(nil), schema.Spec.Policy.Exclude...)
			active.ObservationProtectedTables = append([]string(nil), schema.Spec.Policy.ProtectedTables...)
			active.ObservationSeverity = schema.Spec.Policy.DriftSeverity
			active.ObservationDev = schema.Spec.Dev.DeepCopy()
			active.ObservationConnectTimeout = schema.Spec.Execution.ConnectTimeout
			active.ObservationLockTimeout = schema.Spec.Policy.LockTimeout
		}
	}
	if operation == operatorv1alpha1.OperationApply {
		if schema.Status.Plan == nil || schema.Status.Plan.CoordinationDigest == "" || schema.Status.Plan.TargetIdentityDigest == "" {
			return r.operationFailure(ctx, schema, fmt.Errorf("apply plan target identity is missing"))
		}
		active.CoordinationDigest = schema.Status.Plan.CoordinationDigest
		active.TargetIdentityDigest = schema.Status.Plan.TargetIdentityDigest
		active.LeaseDurationSeconds = int32(leaseDuration(schema) / time.Second)
		dispatchNotAfter := metav1.NewTime(active.StartedAt.Add(applyWindow(schema)))
		active.DispatchNotAfter = &dispatchNotAfter
		executionNotAfter := dispatchNotAfter.DeepCopy()
		active.ExecutionNotAfter = executionNotAfter
		active.TerminationGracePeriodSeconds = int64(applyTerminationGrace / time.Second)
		target := databaseTargetBinding(schema.Spec.Target)
		active.Target = &target
		active.Source = artifactAccessBinding(schema)
		active.ObservationExclude = append([]string(nil), schema.Spec.Policy.Exclude...)
		active.ObservationProtectedTables = append([]string(nil), schema.Spec.Policy.ProtectedTables...)
		active.ObservationSeverity = schema.Spec.Policy.DriftSeverity
		active.ObservationDev = schema.Spec.Dev.DeepCopy()
		active.ObservationConnectTimeout = schema.Spec.Execution.ConnectTimeout
		active.ObservationLockTimeout = schema.Spec.Policy.LockTimeout
	}
	if operation == operatorv1alpha1.OperationPlan {
		pending := schema.Status.PendingObservation
		if pending != nil {
			active.CoordinationDigest = pending.CoordinationDigest
			active.TargetIdentityDigest = pending.Plan.TargetIdentityDigest
			active.LeaseDurationSeconds = pending.LeaseDurationSeconds
			active.LeaseEpoch = pending.LeaseEpoch
			target := pending.Target
			active.Target = &target
			active.Source = pending.Source.DeepCopy()
			active.ObservationExclude = append([]string(nil), pending.Exclude...)
			active.ObservationProtectedTables = append([]string(nil), pending.ProtectedTables...)
			active.ObservationSeverity = pending.DriftSeverity
			active.ObservationDev = pending.Dev.DeepCopy()
			active.ObservationConnectTimeout = pending.ConnectTimeout
			active.ObservationLockTimeout = pending.LockTimeout
		} else {
			if schema.Status.Target.CoordinationDigest == "" || schema.Status.Target.IdentityDigest == "" {
				return r.operationFailure(ctx, schema, fmt.Errorf("planning target identity is missing"))
			}
			active.CoordinationDigest = schema.Status.Target.CoordinationDigest
			active.TargetIdentityDigest = schema.Status.Target.IdentityDigest
			active.LeaseDurationSeconds = int32(leaseDuration(schema) / time.Second)
			target := databaseTargetBinding(schema.Spec.Target)
			active.Target = &target
			active.Source = artifactAccessBinding(schema)
			active.ObservationExclude = append([]string(nil), schema.Spec.Policy.Exclude...)
			active.ObservationProtectedTables = append([]string(nil), schema.Spec.Policy.ProtectedTables...)
			active.ObservationSeverity = schema.Spec.Policy.DriftSeverity
			active.ObservationDev = schema.Spec.Dev.DeepCopy()
			active.ObservationConnectTimeout = schema.Spec.Execution.ConnectTimeout
			active.ObservationLockTimeout = schema.Spec.Policy.LockTimeout
		}
	}
	if r.Jobs == nil {
		return r.operationFailure(ctx, schema, fmt.Errorf("Job builder is not configured"))
	}
	active.JobName, err = r.Jobs.NameFor(schema, *active)
	if err != nil {
		return r.operationFailure(ctx, schema, fmt.Errorf("name %s Job: %w", operation, err))
	}
	if !controllerutil.ContainsFinalizer(schema, activeOperationFinalizer) {
		beforeMeta := schema.DeepCopy()
		controllerutil.AddFinalizer(schema, activeOperationFinalizer)
		if err := r.Client.Patch(ctx, schema, client.MergeFromWithOptions(beforeMeta, client.MergeFromWithOptimisticLock{})); err != nil {
			return ctrl.Result{}, fmt.Errorf("add active-operation finalizer: %w", err)
		}
	}
	before := schema.DeepCopy()
	schema.Status.ActiveOperation = active
	schema.Status.LastAttemptTime = ptrTime(active.StartedAt)
	schema.Status.ObservedGeneration = schema.Generation
	if pending := schema.Status.PendingObservation; pending != nil && kind.ServesProof {
		schema.Status.ObservedGeneration = pending.ApplyGeneration
	}
	slot, slotted := refreshSlot(ctx, r.Client, schema.UID, interval(schema))
	schema.Status.NextReconciliationTime = claimDeadline(schema.Status.NextReconciliationTime,
		operation == operatorv1alpha1.OperationResolve, kind.Mutating, active.StartedAt.Time, interval(schema), slot, slotted)
	schema.Status.Phase = schemaClaimPhase(schema, operation)
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonOperationInProgress, fmt.Sprintf("%s operation is in progress", operation))
	if operation == operatorv1alpha1.OperationResolve {
		markSourceRefreshPending(schema)
	}
	if operation == operatorv1alpha1.OperationApply {
		setCondition(schema, operatorv1alpha1.ConditionApplying, metav1.ConditionTrue, operatorv1alpha1.ReasonApprovedPlan, "Applying the exact current plan")
		setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonSatisfied, "Current plan approval requirements are satisfied")
	}
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return ctrl.Result{}, err
	}
	ctrl.LoggerFrom(ctx).Info(
		"operation claimed",
		"operation", operation,
		"attempt", active.Attempt,
		"phase", schema.Status.Phase,
	)
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

func (r *SchemaReconciler) retryOperation(ctx context.Context, schema *operatorv1alpha1.PtahSchema, job *batchv1.Job, failure error) (ctrl.Result, error) {
	return r.retryOperationAs(ctx, schema, job, operatorv1alpha1.ReasonOperationFailed, failure, nil)
}

// retryOperationAs is retryOperation with the failure named, and with a chance
// to record what else the failure means before the status is patched. A caller
// that knows why an operation failed can say so on the conditions a reader
// looks at, without a second path for releasing the lock and renaming the Job.
func (r *SchemaReconciler) retryOperationAs(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	reason operatorv1alpha1.ConditionReason,
	failure error,
	record func(*operatorv1alpha1.PtahSchema),
) (ctrl.Result, error) {
	return r.retryOperationReporting(ctx, schema, job, reason, failure, bounded(failure.Error(), 512), record)
}

// retryOperationReporting is retryOperationAs with the Event's text the caller's,
// for a failure whose sentence does not survive an Event's bound.
func (r *SchemaReconciler) retryOperationReporting(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	reason operatorv1alpha1.ConditionReason,
	failure error,
	eventText string,
	record func(*operatorv1alpha1.PtahSchema),
) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	if !isReadOnlyOperation(operation) {
		operationType := operatorv1alpha1.OperationType("")
		if operation != nil {
			operationType = operation.Type
		}
		return ctrl.Result{}, fmt.Errorf("retry requires an active read-only operation, got %q", operationType)
	}
	if err := r.harvestJob(ctx, schema, job); err != nil {
		return ctrl.Result{}, err
	}
	before := schema.DeepCopy()
	operation.Attempt++
	operation.JobUID = ""
	operation.DispatchStarted = false
	// A new read-only attempt is a fresh admission boundary. Re-resolve the
	// cluster objects and admission configuration that shape its Pod instead of
	// pinning the new dispatch to the retired attempt's snapshot. Apply never
	// enters this retry path because its dispatch outcome may be ambiguous.
	operation.AdmissionSnapshot = nil
	// The failed attempt is retired and the claim goes on: what the attempt
	// held goes back in this write, and the next attempt takes the realm
	// again under an epoch of its own.
	released, err := stageRetirementRelease(before, schema, mutationlifecycle.DispositionDiscard)
	if err != nil {
		return ctrl.Result{}, err
	}
	if released == mutationlifecycle.OwnerClaim {
		operation.LeaseEpoch = ""
		operation.LeaseContinuityLost = false
	}
	name, err := r.Jobs.NameFor(schema, *operation)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("name retry Job after %v: %w", failure, err)
	}
	operation.JobName = name
	// The read goes on, so the phase stays the claim's, as a migration's
	// retried read does: Failed is for an operation nothing is trying again.
	// The failure is on ReconciliationFailed and Ready, and the attempt count
	// says the claim is past one (schemaReadRetried).
	schema.Status.Phase = schemaClaimPhase(schema, operation.Type)
	next := metav1.NewTime(r.now().Add(failureRetry(schema)))
	schema.Status.NextReconciliationTime = &next
	setFailure(schema, reason, failure)
	// After the failure is recorded, so a caller reporting a refusal rather
	// than a fault can replace what it says.
	if record != nil {
		record(schema)
	}
	if operation.Type == operatorv1alpha1.OperationResolve {
		markSourceRefreshFailed(schema)
	}
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return ctrl.Result{}, err
	}
	if schema.Status.PendingLockRelease != nil {
		if err := r.completePendingLockRelease(ctx, schema); err != nil {
			return ctrl.Result{}, err
		}
	}
	if r.Telemetry != nil {
		r.Telemetry.ObserveFailure(telemetry.FamilySchema, telemetry.StageForOperation(operation.Type), telemetry.FailureOperation)
	}
	r.event(schema, corev1.EventTypeWarning, "OperationFailed", "%s", eventText)
	return ctrl.Result{RequeueAfter: failureRetry(schema)}, nil
}

func (r *SchemaReconciler) finishUncertainApply(ctx context.Context, schema *operatorv1alpha1.PtahSchema, job *batchv1.Job, failure error) (ctrl.Result, error) {
	return r.finishUncertainApplyWithReport(ctx, schema, job, job, failure, lastPodReport{})
}

// finishUncertainApplyWithReport is finishUncertainApply for an ending that
// carries the schema's last Pod report. The report is decided once the Job's
// Pods are listed (withPodsRead), so a Pod that started since the last look
// takes it off, as it does on the endings that read the terminal Pod.
//
// The Pods are listed by the Job UID the claim recorded. A claim that recorded
// none has them listed under listed: the Job the ending found under the claim's
// name and holds to be the claim's, or nil. It is apart from job because a
// deleted schema's finisher is not given the Job, while its Pods are still the
// ones that may have started. The pending observation names the Job they were
// listed under, so a deletion that waits on it lists the same Pods
// (applyPodsActive).
func (r *SchemaReconciler) finishUncertainApplyWithReport(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	listed *batchv1.Job,
	ending error,
	report lastPodReport,
) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	jobName := ""
	var jobUID types.UID
	if operation != nil {
		jobName = operation.JobName
		jobUID = operation.JobUID
	}
	if jobUID == "" && listed != nil {
		jobName = listed.Name
		jobUID = listed.UID
	}
	pods, err := r.podsOwnedByJob(ctx, schema.Namespace, jobName, jobUID)
	if err != nil {
		return ctrl.Result{}, err
	}
	evidence := podIdentityEvidence(pods)
	failure := withLastPodReport(ending, report.withPodsRead(evidence))
	return r.finishUncertainApplyWithEvidenceAndBinding(ctx, schema, job, failure, evidence.PodUIDs, evidence.PodCount, true, nil, jobUID, nil)
}

func (r *SchemaReconciler) finishUncertainApplyForExecutionBindingChange(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	configured *operatorv1alpha1.ExecutionBindingStatus,
	failure error,
) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	if operation == nil {
		return ctrl.Result{}, fmt.Errorf("cannot retire a dispatched Apply without its active operation")
	}
	pods, err := r.podsOwnedByJob(ctx, schema.Namespace, operation.JobName, operation.JobUID)
	if err != nil {
		return ctrl.Result{}, err
	}
	binding, err := newExecutionBinding(configured)
	if err != nil {
		return ctrl.Result{}, err
	}
	// The Job is read only to ask whether its Pod ran since the last look. The
	// finisher still gets none: the retired-Job record the rotation writes
	// schedules its cleanup once it stops. A read that fails does not hold the
	// retirement back: the words then stay as the last report, which is what
	// they were before the read. The Pods listed above answer it as well: one
	// whose executor started since the last look takes the words off, as it does
	// on the other endings that list them (withPodsRead).
	job := &batchv1.Job{}
	if err := r.directReader().Get(ctx, types.NamespacedName{Namespace: schema.Namespace, Name: operation.JobName}, job); err != nil {
		if !apierrors.IsNotFound(err) {
			ctrl.LoggerFrom(ctx).Info("could not read the dispatched Apply Job to ask whether its Pod ran", "job", operation.JobName, "error", err.Error())
		}
		job = nil
	}
	evidence := podIdentityEvidence(pods)
	return r.finishUncertainApplyWithEvidenceAndBinding(
		ctx,
		schema,
		nil,
		withLastPodReport(failure, schemaPodReport(schema, job).withPodsRead(evidence)),
		evidence.PodUIDs,
		evidence.PodCount,
		true,
		binding,
		"",
		nil,
	)
}

func (r *SchemaReconciler) finishUncertainApplyWithEvidence(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	failure error,
	podUIDs []types.UID,
	podCount int32,
	waitForDispatchDeadline bool,
) (ctrl.Result, error) {
	return r.finishUncertainApplyWithEvidenceAndBinding(
		ctx,
		schema,
		job,
		failure,
		podUIDs,
		podCount,
		waitForDispatchDeadline,
		nil,
		"",
		nil,
	)
}

// finishReportedApplyFailure is finishUncertainApplyWithEvidence for an Apply
// whose own result reported the failure, and records where the run said it
// stopped. The outcome is unknown all the same: the result speaks for one Pod.
func (r *SchemaReconciler) finishReportedApplyFailure(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	failure error,
	stopped *dataplane.SchemaApplyFailure,
	podUIDs []types.UID,
	podCount int32,
	waitForDispatchDeadline bool,
) (ctrl.Result, error) {
	return r.finishUncertainApplyWithEvidenceAndBinding(
		ctx, schema, job, failure, podUIDs, podCount, waitForDispatchDeadline, nil, "", schemaApplyFailureStatus(stopped),
	)
}

// schemaApplyFailureStatus is where the run's report said the Apply stopped, in
// the terms status keeps. The frame's validation already held the position,
// the SQLSTATE and the error number to the forms the API schema admits.
//
// A failed commit, and a run that stopped with every statement confirmed, name
// no statement, and the schema's position counts from one, so neither reaches
// status: the outcome is unknown and the proof that follows reads the database.
func schemaApplyFailureStatus(failure *dataplane.SchemaApplyFailure) *operatorv1alpha1.SchemaApplyFailureStatus {
	if failure == nil || !failure.Failed() {
		return nil
	}
	return &operatorv1alpha1.SchemaApplyFailureStatus{
		Statement:   int32(failure.Statement),  // At most the statement count, which fits an int32.
		Statements:  int32(failure.Statements), // Bounded by the frame's validation.
		SQLState:    failure.SQLState,
		ErrorNumber: int32(failure.ErrorNumber), // At most 65535.
	}
}

func (r *SchemaReconciler) finishUncertainApplyWithEvidenceAndBinding(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	failure error,
	podUIDs []types.UID,
	podCount int32,
	waitForDispatchDeadline bool,
	replacementBinding *operatorv1alpha1.ExecutionBindingStatus,
	listedJobUID types.UID,
	stopped *operatorv1alpha1.SchemaApplyFailureStatus,
) (ctrl.Result, error) {
	approved := schema.Status.Plan != nil && schema.Status.Plan.Approval != nil
	// The claim still names the Job here, and the record below is read-only
	// observation, so a refused cleanup leaves the Job in place and the record is
	// still written, pointing at the log for as long as the Job stays.
	stays, err := r.settleSchemaJobCleanup(ctx, schema, job, retainFailedApplyJob(ctx, r.Client, job, approved, func(message string) {
		r.event(schema, corev1.EventTypeWarning, "FailedApplyLogShortened", "%s", message)
	}))
	if err != nil {
		return ctrl.Result{}, err
	}
	reading := failedApplyLogReading(ctx, r.directReader(), job, failure)
	before := schema.DeepCopy()
	operation := schema.Status.ActiveOperation
	var observeAfter *metav1.Time
	if waitForDispatchDeadline {
		if operation == nil || operation.ExecutionNotAfter == nil || operation.ExecutionNotAfter.IsZero() ||
			operation.TerminationGracePeriodSeconds < 1 ||
			!operation.ExecutionNotAfter.After(operation.StartedAt.Time) {
			return ctrl.Result{}, fmt.Errorf("cannot persist outcome-unknown proof without the immutable Apply execution horizon")
		}
		proofTime := metav1.NewTime(operation.ExecutionNotAfter.Add(
			time.Duration(operation.TerminationGracePeriodSeconds) * time.Second,
		))
		observeAfter = &proofTime
	}
	pending, err := pendingObservationFor(
		schema, operation, job, operatorv1alpha1.PendingObservationOutcomeUnknown, observeAfter, podUIDs, podCount,
	)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pending.ApplyJobUID == "" {
		// listedJobUID is the Job the ending listed the Pods of a claim that
		// recorded no UID under (finishUncertainApplyWithReport), or empty.
		pending.ApplyJobUID = listedJobUID
	}
	pending.ApplyFailure = stopped
	schema.Status.PendingObservation = pending
	if replacementBinding != nil {
		schema.Status.PendingObservation.PlanRequired = false
		// The Apply's Job may still be running. The record names it, so its
		// cleanup is scheduled once it stops and before fresh proof can clear
		// the pending observation that authorizes that write.
		if err := rotateExecutionBinding(schema, replacementBinding, &operatorv1alpha1.RetiredJobStatus{
			Operation: operatorv1alpha1.OperationApply, Name: pending.ApplyJobName, UID: pending.ApplyJobUID,
		}); err != nil {
			return ctrl.Result{}, err
		}
	} else {
		schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
	}
	// Applying is what stays once the observation has settled the record, so it
	// is where a person arriving later finds the log.
	setCondition(schema, operatorv1alpha1.ConditionApplying, metav1.ConditionFalse, operatorv1alpha1.ReasonOutcomeUnknown,
		withLogPointer("Apply outcome is uncertain; only read-only observation is permitted", job, reading, stays))
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonOutcomeUnknown, "Database state must be observed before any next action")
	setFailure(schema, operatorv1alpha1.ReasonApplyOutcomeUnknown, failure)
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionUnaccounted); err != nil {
		return ctrl.Result{}, err
	}
	if r.Telemetry != nil {
		r.Telemetry.ObserveApply(telemetry.FamilySchema, telemetry.ApplyUncertain)
		r.Telemetry.ObserveFailure(telemetry.FamilySchema, telemetry.FailureStageApply, telemetry.FailureUncertain)
	}
	r.observeOperation(operation, telemetry.OperationUncertain)
	r.event(schema, corev1.EventTypeWarning, "ApplyOutcomeUnknown", "%s",
		withLogPointer(uncertainApplyEvent(failure, schema.DeletionTimestamp != nil), job, reading, stays))
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

func (r *SchemaReconciler) finishUnknownRunningApply(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	failure error,
) (ctrl.Result, error) {
	acquired, requeue, err := r.acquireApplyLock(ctx, schema)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !acquired {
		return ctrl.Result{RequeueAfter: requeue}, nil
	}
	return r.finishUncertainApply(ctx, schema, nil, failure)
}

func pendingObservationFor(
	schema *operatorv1alpha1.PtahSchema,
	operation *operatorv1alpha1.ActiveOperationStatus,
	job *batchv1.Job,
	outcome operatorv1alpha1.PendingObservationOutcome,
	observeAfter *metav1.Time,
	podUIDs []types.UID,
	podCount int32,
) (*operatorv1alpha1.PendingObservationStatus, error) {
	if operation == nil || operation.Type != operatorv1alpha1.OperationApply || operation.JobName == "" || operation.Target == nil || operation.Source == nil ||
		operation.CoordinationDigest == "" || operation.TargetIdentityDigest == "" || operation.LeaseDurationSeconds == 0 || operation.LeaseEpoch == "" {
		return nil, fmt.Errorf("cannot persist post-apply proof without the immutable Apply binding")
	}
	if schema.Status.Plan == nil || schema.Status.Plan.CoordinationDigest != operation.CoordinationDigest ||
		schema.Status.Plan.TargetIdentityDigest != operation.TargetIdentityDigest {
		return nil, fmt.Errorf("cannot persist post-apply proof without the immutable current plan")
	}
	if !sourcebinding.AccessGives(*operation.Source, schema.Status.Plan.ArtifactDigest, schema.Status.Plan.Source) ||
		(operation.Source.Snapshot == nil && operation.Source.Git == nil && operation.Source.HTTPS == nil &&
			operation.Source.S3 == nil && !strings.Contains(operation.Source.ResolvedReference, "@"+operation.Source.Digest)) {
		return nil, fmt.Errorf("cannot persist post-apply proof without immutable artifact access")
	}
	plan := *schema.Status.Plan
	if schema.Status.Plan.Approval != nil {
		approval := *schema.Status.Plan.Approval
		plan.Approval = &approval
	}
	jobUID := operation.JobUID
	if job != nil && job.UID != "" {
		jobUID = job.UID
	}
	if podCount < int32(len(podUIDs)) || len(podUIDs) > 8 {
		return nil, fmt.Errorf("cannot persist post-apply proof with invalid Pod evidence")
	}
	target := *operation.Target
	return &operatorv1alpha1.PendingObservationStatus{
		Outcome: outcome, ApplyOperationID: operation.ID, ApplyJobName: operation.JobName, ApplyJobUID: jobUID,
		DispatchedBy:      dispatcherRecord(job),
		AdmissionSnapshot: operation.AdmissionSnapshot.DeepCopy(),
		ApplyPodUIDs:      append([]types.UID(nil), podUIDs...), ApplyPodCount: podCount,
		ApplyGeneration: schema.Status.ObservedGeneration, ObserveAfter: observeAfter, Plan: plan, Target: target,
		CoordinationDigest:   operation.CoordinationDigest,
		Source:               *operation.Source.DeepCopy(),
		Dev:                  operation.ObservationDev.DeepCopy(),
		Exclude:              append([]string(nil), operation.ObservationExclude...),
		ProtectedTables:      append([]string(nil), operation.ObservationProtectedTables...),
		DriftSeverity:        operation.ObservationSeverity,
		ConnectTimeout:       operation.ObservationConnectTimeout,
		LockTimeout:          operation.ObservationLockTimeout,
		LeaseDurationSeconds: operation.LeaseDurationSeconds,
		LeaseEpoch:           operation.LeaseEpoch,
	}, nil
}

func (r *SchemaReconciler) applyBecameStale(ctx context.Context, schema *operatorv1alpha1.PtahSchema, failure error) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	before := schema.DeepCopy()
	schema.Status.Plan = nil
	if schema.Status.PendingObservation != nil {
		schema.Status.PendingObservation.PlanRequired = false
		schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
	} else {
		schema.Status.Phase = operatorv1alpha1.PhaseObserving
	}
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonStale, bounded(failure.Error(), 512))
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonStalePlan, "The plan became stale before apply")
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard); err != nil {
		return ctrl.Result{}, err
	}
	if r.Telemetry != nil {
		stage := telemetry.FailureStagePlan
		if schemaOperation(operation).Mutating {
			stage = telemetry.FailureStageApply
			r.Telemetry.ObserveApply(telemetry.FamilySchema, telemetry.ApplyStale)
		}
		r.Telemetry.ObserveFailure(telemetry.FamilySchema, stage, telemetry.FailureStaleInput)
	}
	r.observeOperation(operation, telemetry.OperationStale)
	if schema.Status.PendingObservation == nil {
		if err := r.removeActiveFinalizer(ctx, schema); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// executionBindingChanged retires every claim and plan of the stored epoch and
// installs a fresh one. A dispatched Apply becomes outcome-unknown proof in
// the same write; anything else is rotated here, and what the retired epoch
// still owes goes into status.pendingBindingRetirement.
func (r *SchemaReconciler) executionBindingChanged(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	failure error,
) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	failureStage := telemetry.FailureStageController
	if operation != nil {
		failureStage = telemetry.StageForOperation(operation.Type)
	} else if schema.Status.Plan != nil {
		failureStage = telemetry.FailureStagePlan
	} else {
		switch schema.Status.Phase {
		case operatorv1alpha1.PhaseVerifying:
			failureStage = telemetry.FailureStageVerify
		case operatorv1alpha1.PhaseObserving, operatorv1alpha1.PhaseVerifyingConvergence:
			failureStage = telemetry.FailureStageObserve
		case operatorv1alpha1.PhasePlanning:
			failureStage = telemetry.FailureStagePlan
		}
	}
	configured, err := r.configuredExecutionBinding()
	if err != nil {
		return ctrl.Result{}, err
	}
	if schemaOperation(operation).Mutating && schemaMayHaveDispatched(operation) {
		return r.finishUncertainApplyForExecutionBindingChange(
			ctx,
			schema,
			configured,
			fmt.Errorf("execution binding changed after Apply dispatch: %w", failure),
		)
	}
	binding, err := newExecutionBinding(configured)
	if err != nil {
		return ctrl.Result{}, err
	}
	before := schema.DeepCopy()
	// A read-only claim is kept, and goes on holding whatever it took, until
	// the Job it dispatched has stopped; the record names that Job, and
	// cleanupRetiredReadOnlyJob retires the claim. Anything else is retired
	// in this write: an Apply that never dispatched, since one that may have
	// became an outcome nobody established above, or a claim of a type this
	// binary has never heard of, which a stored object written by a newer
	// operator supplies. The first hands its Lease back in the write; the
	// second holds nothing this binary can hand back, because a type that is
	// neither mutating nor serving a proof owns no realm in its own right, and
	// releasing its epoch would hand back a database under work this binary
	// cannot reason about.
	var retainedJob *operatorv1alpha1.RetiredJobStatus
	retiring := false
	if isReadOnlyOperation(operation) {
		retainedJob = &operatorv1alpha1.RetiredJobStatus{
			Operation: operation.Type, Name: operation.JobName, UID: operation.JobUID,
		}
	} else if operation != nil {
		retiring = true
	} else if pending := schema.Status.PendingObservation; pending != nil &&
		pending.Outcome == operatorv1alpha1.PendingObservationOutcomeUnknown && pending.ApplyJobName != "" &&
		schema.Status.ExecutionBinding != nil && pending.Plan.ExecutionBindingID == schema.Status.ExecutionBinding.Epoch {
		// An Apply of the epoch being retired, settled as outcome-unknown
		// without its Job in hand -- a create whose result was uncertain, a Job
		// that could not be read -- can leave a Job no pass has harvested. The
		// record names it, so it is adopted and cleaned up before the proof. One
		// that was harvested already settles at once.
		retainedJob = &operatorv1alpha1.RetiredJobStatus{
			Operation: operatorv1alpha1.OperationApply, Name: pending.ApplyJobName, UID: pending.ApplyJobUID,
		}
	}
	if schema.Status.PendingObservation != nil {
		// Any Observe/Plan evidence produced by the retired components is
		// unprovable. Keep the immutable Apply evidence and Lease, but restart
		// its read-only proof from Observe under the new epoch.
		schema.Status.PendingObservation.PlanRequired = false
	}
	// This write closes the approval boundary: approval admission reads
	// PtahSchema directly from the API server, so a request that starts after
	// it cannot authorize the retired plan. Marking that plan's approvals stale
	// waits for the next pass, which reads the plan from the record.
	if err := rotateExecutionBinding(schema, binding, retainedJob); err != nil {
		return ctrl.Result{}, err
	}
	if retiring {
		err = r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard)
	} else {
		err = r.patchStatus(ctx, before, schema)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if r.Telemetry != nil {
		r.Telemetry.ObserveFailure(telemetry.FamilySchema, failureStage, telemetry.FailureStaleInput)
		if schemaOperation(operation).Mutating {
			r.Telemetry.ObserveApply(telemetry.FamilySchema, telemetry.ApplyStale)
		}
	}
	r.observeOperation(operation, telemetry.OperationStale)
	r.event(schema, corev1.EventTypeWarning, "ExecutionBindingChanged", "The previous execution binding was retired; closing its approval boundary before starting a complete read-only refresh")
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// isReadOnlyOperation reports whether the claim is known not to change the
// database. It is not the negation of Mutating: a claim of a type this binary
// does not define is neither.
func isReadOnlyOperation(operation *operatorv1alpha1.ActiveOperationStatus) bool {
	return schemaOperation(operation).ReadOnly()
}

func (r *SchemaReconciler) markRecordedApprovalStale(ctx context.Context, schema *operatorv1alpha1.PtahSchema) error {
	return r.markRecordedApprovalStaleWithReason(
		ctx,
		schema,
		operatorv1alpha1.ReasonPlanNoLongerCurrent,
		"The approved plan no longer matches the current database state",
	)
}

func (r *SchemaReconciler) markRecordedApprovalStaleWithReason(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	reason operatorv1alpha1.ConditionReason,
	message string,
) error {
	if schema.Status.Plan == nil || schema.Status.Plan.Approval == nil {
		return nil
	}
	recorded := schema.Status.Plan.Approval
	approval := &operatorv1alpha1.PtahSchemaApproval{}
	if err := r.directReader().Get(ctx, types.NamespacedName{Namespace: schema.Namespace, Name: recorded.Name}, approval); err != nil {
		return client.IgnoreNotFound(err)
	}
	if approval.UID != recorded.UID {
		return nil
	}
	return r.markApprovalStaleWithReason(
		ctx,
		approval,
		reason,
		message,
	)
}

func (r *SchemaReconciler) markPlanApprovalsStaleWithReason(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	plan *operatorv1alpha1.CurrentPlanStatus,
	reason operatorv1alpha1.ConditionReason,
	message string,
) error {
	if schema == nil || plan == nil {
		return nil
	}
	list := &operatorv1alpha1.PtahSchemaApprovalList{}
	// The durable schema epoch already closes the authorization boundary. Use a
	// namespace-wide direct read here only for best-effort audit cleanup of
	// approvals visible after that fence; correctness does not depend on LIST
	// quiescence.
	if err := r.directReader().List(ctx, list, client.InNamespace(schema.Namespace)); err != nil {
		return fmt.Errorf("list plan approvals for invalidation: %w", err)
	}
	for i := range list.Items {
		if list.Items[i].Spec.SchemaRef.Name != schema.Name {
			continue
		}
		approval := &operatorv1alpha1.PtahSchemaApproval{}
		if err := r.directReader().Get(ctx, client.ObjectKeyFromObject(&list.Items[i]), approval); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("read plan approval for invalidation: %w", err)
		}
		if approval.DeletionTimestamp != nil ||
			meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalStale) ||
			!approvalMatchesPlanStatus(approval, schema, plan) {
			continue
		}
		if err := r.markApprovalStaleWithReason(ctx, approval, reason, message); err != nil {
			return err
		}
	}
	return nil
}

// markOneSchemaApprovalStaleWithReason bounds status writes to one approval per
// reconciliation. Unlike plan-scoped cleanup, it deliberately needs no current
// plan pointer: an approval CREATE that crossed the durable unsupported-engine
// fence will enqueue another pass and is still retired as historical evidence.
func (r *SchemaReconciler) markOneSchemaApprovalStaleWithReason(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	reason operatorv1alpha1.ConditionReason,
	message string,
) (bool, error) {
	if schema == nil {
		return false, nil
	}
	list := &operatorv1alpha1.PtahSchemaApprovalList{}
	if err := r.directReader().List(ctx, list, client.InNamespace(schema.Namespace)); err != nil {
		return false, fmt.Errorf("list schema approvals for invalidation: %w", err)
	}
	for i := range list.Items {
		item := &list.Items[i]
		if item.Spec.SchemaRef.Name != schema.Name || item.Spec.SchemaRef.UID != schema.UID ||
			item.DeletionTimestamp != nil ||
			meta.IsStatusConditionTrue(item.Status.Conditions, operatorv1alpha1.ConditionApprovalStale) {
			continue
		}
		approval := &operatorv1alpha1.PtahSchemaApproval{}
		if err := r.directReader().Get(ctx, client.ObjectKeyFromObject(item), approval); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return false, fmt.Errorf("read schema approval for invalidation: %w", err)
		}
		if approval.Spec.SchemaRef.Name != schema.Name || approval.Spec.SchemaRef.UID != schema.UID ||
			approval.DeletionTimestamp != nil ||
			meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalStale) {
			continue
		}
		if err := r.markApprovalStaleWithReason(ctx, approval, reason, message); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// reobserveAfterStalePlan discards a Plan whose target moved while it ran. Its
// one caller, consumeResultWithTransport, has harvested the Job already.
func (r *SchemaReconciler) reobserveAfterStalePlan(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	failure error,
) (ctrl.Result, error) {
	if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	operation := schema.Status.ActiveOperation
	before := schema.DeepCopy()
	schema.Status.Plan = nil
	if schema.Status.PendingObservation != nil {
		schema.Status.PendingObservation.PlanRequired = false
		schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
	} else {
		schema.Status.Phase = operatorv1alpha1.PhaseObserving
	}
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonStaleObservation, bounded(failure.Error(), 512))
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonStaleObservation, "Database state must be observed again before planning")
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard); err != nil {
		return ctrl.Result{}, err
	}
	if r.Telemetry != nil {
		r.Telemetry.ObserveFailure(telemetry.FamilySchema, telemetry.FailureStagePlan, telemetry.FailureStaleInput)
	}
	r.observeOperation(operation, telemetry.OperationStale)
	if schema.Status.PendingObservation == nil {
		if err := r.removeActiveFinalizer(ctx, schema); err != nil {
			return ctrl.Result{}, err
		}
	}
	r.event(schema, corev1.EventTypeWarning, "PlanTargetChanged", "The database target changed while the plan was generated, so the plan was not published; observing again")
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

func (r *SchemaReconciler) verificationPolicyChanged(ctx context.Context, schema *operatorv1alpha1.PtahSchema, failure error) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	before := schema.DeepCopy()
	if operation != nil && operation.Type == operatorv1alpha1.OperationPlan {
		schema.Status.PendingObservation = nil
	}
	schema.Status.Plan = nil
	schema.Status.Source.Verified = false
	schema.Status.Source.VerificationPolicyUID = ""
	schema.Status.Source.VerificationPolicyDigest = ""
	schema.Status.Phase = operatorv1alpha1.PhaseVerifying
	setCondition(schema, operatorv1alpha1.ConditionArtifactVerified, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged, bounded(failure.Error(), 512))
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged, "The plan is stale because verification policy bytes changed")
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged, "In-sync status requires verification against the current policy bytes")
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyChanged, "Artifact verification must run again")
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard); err != nil {
		return ctrl.Result{}, err
	}
	if r.Telemetry != nil {
		r.Telemetry.ObserveFailure(telemetry.FamilySchema, telemetry.FailureStageVerify, telemetry.FailurePolicyChanged)
		if schemaOperation(operation).Mutating {
			r.Telemetry.ObserveApply(telemetry.FamilySchema, telemetry.ApplyStale)
		}
	}
	r.observeOperation(operation, telemetry.OperationStale)
	if err := r.removeActiveFinalizer(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

func (r *SchemaReconciler) operationFailure(ctx context.Context, schema *operatorv1alpha1.PtahSchema, failure error) (ctrl.Result, error) {
	before := schema.DeepCopy()
	schema.Status.Phase = operatorv1alpha1.PhaseFailed
	next := metav1.NewTime(r.now().Add(failureRetry(schema)))
	schema.Status.NextReconciliationTime = &next
	if schema.Status.ActiveOperation != nil && schema.Status.ActiveOperation.Type == operatorv1alpha1.OperationResolve {
		markSourceRefreshFailed(schema)
	}
	setFailure(schema, operatorv1alpha1.ReasonConfigurationError, failure)
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return ctrl.Result{}, err
	}
	if r.Telemetry != nil {
		stage := telemetry.FailureStageController
		if schema.Status.ActiveOperation != nil {
			stage = telemetry.StageForOperation(schema.Status.ActiveOperation.Type)
		}
		r.Telemetry.ObserveFailure(telemetry.FamilySchema, stage, telemetry.FailureConfiguration)
	}
	return ctrl.Result{RequeueAfter: failureRetry(schema)}, nil
}

func (r *SchemaReconciler) discardStaleOperation(ctx context.Context, schema *operatorv1alpha1.PtahSchema, failure error) (ctrl.Result, error) {
	before := schema.DeepCopy()
	operation := schema.Status.ActiveOperation
	if schemaClaimServesProof(schema) {
		schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
		schema.Status.NextReconciliationTime = nil
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonProofInputsChanged, "Post-apply observation will restart from its durable binding")
		// The proof keeps the realm it holds.
		if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard); err != nil {
			return ctrl.Result{}, err
		}
		if r.Telemetry != nil {
			r.Telemetry.ObserveFailure(telemetry.FamilySchema, telemetry.StageForOperation(operation.Type), telemetry.FailureStaleInput)
		}
		r.observeOperation(operation, telemetry.OperationStale)
		// PendingObservation still owns the database-realm Lease and deletion
		// safety boundary. Only its terminal proof transition may remove the
		// finalizer.
		return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
	}
	if err := r.markRecordedApprovalStale(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	schema.Status.Plan = nil
	schema.Status.Source.Verified = false
	schema.Status.Phase = operatorv1alpha1.PhasePending
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonInputsChanged, "Operation result was discarded because desired inputs changed")
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonInputsChanged, bounded(failure.Error(), 512))
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard); err != nil {
		return ctrl.Result{}, err
	}
	if r.Telemetry != nil {
		stage := telemetry.FailureStageController
		if operation != nil {
			stage = telemetry.StageForOperation(operation.Type)
			if schemaOperation(operation).Mutating {
				r.Telemetry.ObserveApply(telemetry.FamilySchema, telemetry.ApplyStale)
			}
		}
		r.Telemetry.ObserveFailure(telemetry.FamilySchema, stage, telemetry.FailureStaleInput)
	}
	r.observeOperation(operation, telemetry.OperationStale)
	if err := r.removeActiveFinalizer(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

// planPublicationRefused reports whether the API server refused to store a
// plan, rather than failed to answer: an admission policy or webhook, a quota,
// RBAC, or the object's size or shape. Asking again gets the same answer until
// whatever refused changes, so the refusal belongs on the resource. Anything
// else, a conflict, a timeout, an unavailable server or an error of the store's
// own, is not one.
func planPublicationRefused(err error) bool {
	return apierrors.IsForbidden(err) || apierrors.IsInvalid(err) ||
		apierrors.IsRequestEntityTooLargeError(err) || apierrors.IsBadRequest(err)
}

func (r *SchemaReconciler) publishPlan(
	ctx context.Context, schema *operatorv1alpha1.PtahSchema, decoded dataplane.PlanFile, content []byte, unmatched []string,
) (*operatorv1alpha1.PtahSchemaPlan, error) {
	policyFingerprint, err := policyFingerprint(schema)
	if err != nil {
		return nil, err
	}
	contentDigest := fingerprint.DigestBytes(content)
	configured, err := r.configuredExecutionBinding()
	if err != nil {
		return nil, err
	}
	executionBinding := schema.Status.ExecutionBinding
	if executionBinding == nil || !validExecutionBindingID(executionBinding.Epoch) ||
		!executionBindingComponentsEqual(executionBinding, configured) {
		return nil, fmt.Errorf("durable execution binding is not current")
	}
	controllerImage, controllerRevision, runnerImage, err := r.managerIdentity()
	if err != nil {
		return nil, err
	}
	artifactDigest, source := sourcebinding.SchemaPlanSource(schema.Status.Source)
	spec := operatorv1alpha1.PtahSchemaPlanSpec{
		ContractVersion: sourcebinding.ContractVersion(source), SchemaRef: operatorv1alpha1.ImmutableObjectReference{Name: schema.Name, UID: schema.UID},
		ContentDigest:  contentDigest,
		ArtifactDigest: artifactDigest, Source: source, CoordinationDigest: schema.Status.Target.CoordinationDigest,
		TargetIdentityDigest:   schema.Status.Target.IdentityDigest,
		ActualStateFingerprint: decoded.FromFingerprint, DesiredStateFingerprint: decoded.ToFingerprint,
		PolicyFingerprint: policyFingerprint, VerificationPolicyUID: schema.Status.Source.VerificationPolicyUID,
		VerificationPolicyDigest: schema.Status.Source.VerificationPolicyDigest,
		ExecutionBindingID:       executionBinding.Epoch,
		ControllerImage:          controllerImage,
		ControllerRevision:       controllerRevision,
		ControllerStateVersion:   executionBinding.ControllerStateVersion,
		PtahVersion:              executionBinding.PtahVersion, ExecutorImage: executionBinding.ExecutorImage,
		RunnerImage: runnerImage, RunnerProtocolVersion: executionBinding.RunnerProtocolVersion,
		Dialect: decoded.Dialect, Destructive: decoded.Destructive, PrivilegeChanges: planPrivilegeChanges(decoded),
		StatementCount: int32(len(decoded.Statements)), UnmatchedExclude: slices.Clone(unmatched),
	}
	// The fingerprint is computed from the spec as it will be published, the
	// way the controller-write webhook recomputes it.
	spec.Fingerprint, err = planstore.Binding(schema.UID, spec).Fingerprint()
	if err != nil {
		return nil, err
	}
	desired, chunks, err := planstore.Prepare(schema, spec, content)
	if err != nil {
		return nil, err
	}
	return r.Plans.Publish(ctx, desired, chunks)
}

func (r *SchemaReconciler) currentPlan(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (*operatorv1alpha1.PtahSchemaPlan, error) {
	if schema.Status.Plan == nil {
		return nil, fmt.Errorf("schema has no current plan")
	}
	plan := &operatorv1alpha1.PtahSchemaPlan{}
	if err := r.directReader().Get(ctx, types.NamespacedName{Namespace: schema.Namespace, Name: schema.Status.Plan.Name}, plan); err != nil {
		return nil, fmt.Errorf("read current plan: %w", err)
	}
	if err := fingerprint.ValidatePlanContractVersion(plan.Spec.ContractVersion); err != nil {
		return nil, fmt.Errorf("current plan contract is not supported: %w", err)
	}
	if plan.UID != schema.Status.Plan.UID || plan.DeletionTimestamp != nil || plan.Spec.SchemaRef.UID != schema.UID ||
		plan.Spec.Fingerprint != schema.Status.Plan.Fingerprint || !planSourceIsCurrent(schema, plan.Spec.ArtifactDigest, plan.Spec.Source) ||
		plan.Spec.ExecutionBindingID == "" || plan.Spec.ExecutionBindingID != schema.Status.Plan.ExecutionBindingID ||
		schema.Status.ExecutionBinding == nil || plan.Spec.ExecutionBindingID != schema.Status.ExecutionBinding.Epoch ||
		plan.Spec.CoordinationDigest != schema.Status.Plan.CoordinationDigest ||
		plan.Spec.CoordinationDigest != schema.Status.Target.CoordinationDigest ||
		plan.Spec.TargetIdentityDigest != schema.Status.Plan.TargetIdentityDigest ||
		plan.Spec.TargetIdentityDigest != schema.Status.Target.IdentityDigest ||
		plan.Spec.VerificationPolicyUID != schema.Status.Plan.VerificationPolicyUID ||
		plan.Spec.VerificationPolicyUID != schema.Status.Source.VerificationPolicyUID ||
		plan.Spec.VerificationPolicyDigest != schema.Status.Source.VerificationPolicyDigest ||
		plan.Spec.ControllerImage == "" || plan.Spec.ControllerImage != schema.Status.Plan.ControllerImage ||
		plan.Spec.ControllerRevision == "" || plan.Spec.ControllerRevision != schema.Status.Plan.ControllerRevision ||
		plan.Spec.ControllerStateVersion < 1 || plan.Spec.ControllerStateVersion != schema.Status.Plan.ControllerStateVersion ||
		plan.Spec.ControllerStateVersion != schema.Status.ExecutionBinding.ControllerStateVersion {
		return nil, fmt.Errorf("current plan binding is stale")
	}
	currentPolicyFingerprint, err := policyFingerprint(schema)
	if err != nil || currentPolicyFingerprint != plan.Spec.PolicyFingerprint {
		return nil, fmt.Errorf("current reconciliation policy no longer matches the plan")
	}
	return plan, nil
}

func (r *SchemaReconciler) ensureCurrentExecutionBinding(
	schema *operatorv1alpha1.PtahSchema,
	plan *operatorv1alpha1.PtahSchemaPlan,
) error {
	if schema == nil || schema.Status.Plan == nil || schema.Status.ExecutionBinding == nil || plan == nil {
		return fmt.Errorf("current plan execution binding is unavailable")
	}
	if !sourcebinding.WrittenContract(plan.Spec.ContractVersion, plan.Spec.Source) {
		return fmt.Errorf("current plan execution binding uses unsupported write contract %d", plan.Spec.ContractVersion)
	}
	status := schema.Status.Plan
	if status.ExecutionBindingID == "" || status.ExecutionBindingID != plan.Spec.ExecutionBindingID ||
		status.ExecutionBindingID != schema.Status.ExecutionBinding.Epoch ||
		status.ControllerImage == "" || status.ControllerImage != plan.Spec.ControllerImage ||
		status.ControllerRevision == "" || status.ControllerRevision != plan.Spec.ControllerRevision ||
		status.ControllerStateVersion < 1 || status.ControllerStateVersion != plan.Spec.ControllerStateVersion ||
		status.PtahVersion != plan.Spec.PtahVersion ||
		status.ExecutorImage != plan.Spec.ExecutorImage ||
		status.RunnerImage != plan.Spec.RunnerImage ||
		status.RunnerProtocolVersion != plan.Spec.RunnerProtocolVersion {
		return fmt.Errorf("current plan execution binding is stale")
	}
	return r.ensureCurrentStatusExecutionBinding(schema, status)
}

func (r *SchemaReconciler) ensureCurrentStatusExecutionBinding(
	schema *operatorv1alpha1.PtahSchema,
	plan *operatorv1alpha1.CurrentPlanStatus,
) error {
	if schema == nil || schema.Status.ExecutionBinding == nil || plan == nil {
		return fmt.Errorf("current plan execution binding is unavailable")
	}
	configured, err := r.configuredExecutionBinding()
	if err != nil {
		return err
	}
	status := schema.Status.ExecutionBinding
	if !validExecutionBindingID(status.Epoch) || !executionBindingComponentsEqual(status, configured) ||
		plan.ExecutionBindingID == "" || plan.ExecutionBindingID != status.Epoch ||
		plan.ControllerStateVersion < 1 || plan.ControllerStateVersion != status.ControllerStateVersion ||
		plan.PtahVersion != status.PtahVersion || plan.ExecutorImage != status.ExecutorImage ||
		plan.RunnerProtocolVersion != status.RunnerProtocolVersion {
		return fmt.Errorf("current plan execution binding is stale")
	}
	return nil
}

func (r *SchemaReconciler) findApproval(ctx context.Context, schema *operatorv1alpha1.PtahSchema, plan *operatorv1alpha1.PtahSchemaPlan) (*operatorv1alpha1.PtahSchemaApproval, error) {
	list := &operatorv1alpha1.PtahSchemaApprovalList{}
	if err := r.Client.List(ctx, list, client.InNamespace(schema.Namespace), client.MatchingFields{approvalSchemaIndex: schema.Name}); err != nil {
		return nil, fmt.Errorf("list plan approvals: %w", err)
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].CreationTimestamp.Before(&list.Items[j].CreationTimestamp) })
	var staleCandidate *operatorv1alpha1.PtahSchemaApproval
	var validCandidate *operatorv1alpha1.PtahSchemaApproval
	for i := range list.Items {
		candidate := &operatorv1alpha1.PtahSchemaApproval{}
		if err := r.directReader().Get(ctx, client.ObjectKeyFromObject(&list.Items[i]), candidate); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		if meta.IsStatusConditionTrue(candidate.Status.Conditions, operatorv1alpha1.ConditionApprovalStale) || candidate.DeletionTimestamp != nil {
			continue
		}
		if meta.IsStatusConditionTrue(candidate.Status.Conditions, operatorv1alpha1.ConditionApprovalConsumed) {
			// Consumed is durable historical evidence, not permission that can
			// authorize another dispatch. Once a different plan is current, retain
			// Consumed=True and additionally mark the old decision stale.
			if staleCandidate == nil && !approvalMatches(candidate, schema, plan) {
				staleCandidate = candidate
			}
			continue
		}
		if approvalMatches(candidate, schema, plan) {
			if validCandidate == nil {
				validCandidate = candidate
				continue
			}
			// Admission prevents queued approvals in normal operation, but two
			// concurrent CREATE requests can both pass their read boundary. Retire
			// duplicates one at a time before reserving the sole decision.
			if err := r.markApprovalStaleWithReason(
				ctx,
				candidate,
				operatorv1alpha1.ReasonSupersededApproval,
				"Another approval already reserves this exact immutable plan",
			); err != nil {
				return nil, err
			}
			return nil, nil
		}
		if staleCandidate == nil {
			staleCandidate = candidate
		}
	}
	if validCandidate != nil {
		return validCandidate, nil
	}
	// A valid approval always wins regardless of historical backlog. Clean up
	// at most one stale object per reconciliation to bound API writes and Events.
	if staleCandidate != nil {
		if err := r.markApprovalStale(ctx, staleCandidate); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (r *SchemaReconciler) markApprovalStale(ctx context.Context, approval *operatorv1alpha1.PtahSchemaApproval) error {
	return r.markApprovalStaleWithReason(ctx, approval, operatorv1alpha1.ReasonPlanNoLongerCurrent, "The approval does not match the current immutable plan")
}

func (r *SchemaReconciler) markApprovalStaleWithReason(
	ctx context.Context,
	approval *operatorv1alpha1.PtahSchemaApproval,
	reason operatorv1alpha1.ConditionReason,
	message string,
) error {
	if meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalStale) {
		return nil
	}
	before := approval.DeepCopy()
	approval.Status.ObservedGeneration = approval.Generation
	meta.SetStatusCondition(&approval.Status.Conditions, metav1.Condition{
		Type: operatorv1alpha1.ConditionApprovalAccepted, Status: metav1.ConditionFalse,
		Reason: string(reason), Message: message,
		ObservedGeneration: approval.Generation, LastTransitionTime: metav1.NewTime(r.now()),
	})
	meta.SetStatusCondition(&approval.Status.Conditions, metav1.Condition{
		Type: operatorv1alpha1.ConditionApprovalStale, Status: metav1.ConditionTrue,
		Reason: string(reason), Message: message,
		ObservedGeneration: approval.Generation, LastTransitionTime: metav1.NewTime(r.now()),
	})
	if err := r.Client.Status().Patch(ctx, approval, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("mark approval stale: %w", err)
	}
	r.event(approval, corev1.EventTypeWarning, "ApprovalStale", "%s", message)
	if r.Telemetry != nil {
		r.Telemetry.ObserveApproval(telemetry.FamilySchema, telemetry.ApprovalStale)
	}
	return nil
}

func (r *SchemaReconciler) markApprovalConsumed(ctx context.Context, approval *operatorv1alpha1.PtahSchemaApproval) error {
	stale := meta.FindStatusCondition(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalStale)
	if meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalAccepted) &&
		meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalConsumed) &&
		stale != nil && stale.Status == metav1.ConditionFalse {
		return nil
	}
	before := approval.DeepCopy()
	approval.Status.ObservedGeneration = approval.Generation
	meta.SetStatusCondition(&approval.Status.Conditions, metav1.Condition{
		Type: operatorv1alpha1.ConditionApprovalAccepted, Status: metav1.ConditionTrue,
		Reason: string(operatorv1alpha1.ReasonCurrentPlan), Message: "The approval exactly matches the current immutable plan",
		ObservedGeneration: approval.Generation, LastTransitionTime: metav1.NewTime(r.now()),
	})
	meta.SetStatusCondition(&approval.Status.Conditions, metav1.Condition{
		Type: operatorv1alpha1.ConditionApprovalStale, Status: metav1.ConditionFalse,
		Reason: string(operatorv1alpha1.ReasonCurrentPlan), Message: "The approved plan is current",
		ObservedGeneration: approval.Generation, LastTransitionTime: metav1.NewTime(r.now()),
	})
	meta.SetStatusCondition(&approval.Status.Conditions, metav1.Condition{
		Type: operatorv1alpha1.ConditionApprovalConsumed, Status: metav1.ConditionTrue,
		Reason: string(operatorv1alpha1.ReasonDispatchCommitted), Message: "The exact plan was committed to one Apply Job dispatch",
		ObservedGeneration: approval.Generation, LastTransitionTime: metav1.NewTime(r.now()),
	})
	if err := r.Client.Status().Patch(ctx, approval, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("mark approval consumed: %w", err)
	}
	return nil
}

func (r *SchemaReconciler) ensureCurrentApproval(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	plan *operatorv1alpha1.PtahSchemaPlan,
	consume bool,
) (bool, error) {
	if schema.Status.Plan == nil || schema.Status.Plan.Approval == nil {
		return false, nil
	}
	recorded := schema.Status.Plan.Approval
	approval := &operatorv1alpha1.PtahSchemaApproval{}
	if err := r.directReader().Get(ctx, types.NamespacedName{Namespace: schema.Namespace, Name: recorded.Name}, approval); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("read accepted approval: %w", err)
	}
	if approval.UID != recorded.UID || approval.DeletionTimestamp != nil ||
		meta.IsStatusConditionTrue(approval.Status.Conditions, operatorv1alpha1.ConditionApprovalStale) ||
		!approvalMatches(approval, schema, plan) || !recordedApprovalMatches(recorded, approval) {
		return false, nil
	}
	if consume {
		if err := r.markApprovalConsumed(ctx, approval); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (r *SchemaReconciler) approvalBecameInvalid(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (ctrl.Result, error) {
	operation := schema.Status.ActiveOperation
	before := schema.DeepCopy()
	if schema.Status.Plan != nil {
		schema.Status.Plan.Approval = nil
	}
	schema.Status.Phase = operatorv1alpha1.PhaseAwaitingApproval
	setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionTrue, operatorv1alpha1.ReasonApprovalRevoked, "The recorded approval is missing, replaced, or no longer matches the current plan")
	setCondition(schema, operatorv1alpha1.ConditionApplying, metav1.ConditionFalse, operatorv1alpha1.ReasonApprovalRevoked, "No Apply Job was started with the invalid approval")
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonAwaitingApproval, "The current plan requires a new approval")
	// No Apply Job was created under the approval, so an Apply claim hands its
	// Lease back in the write.
	if err := r.retireClaim(ctx, before, schema, mutationlifecycle.DispositionDiscard); err != nil {
		return ctrl.Result{}, err
	}
	if r.Telemetry != nil {
		if schemaOperation(operation).Mutating {
			r.Telemetry.ObserveApply(telemetry.FamilySchema, telemetry.ApplyStale)
			r.Telemetry.ObserveFailure(telemetry.FamilySchema, telemetry.FailureStageApply, telemetry.FailureStaleInput)
		}
	}
	r.observeOperation(operation, telemetry.OperationStale)
	if err := r.removeActiveFinalizer(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	r.event(schema, corev1.EventTypeWarning, "ApprovalRevoked", "The recorded approval became invalid before the Apply Job was created")
	return requeueAtDeadline(schema.Status.NextReconciliationTime, r.now()), nil
}

func (r *SchemaReconciler) waitBlocked(ctx context.Context, schema *operatorv1alpha1.PtahSchema, reason operatorv1alpha1.ConditionReason, message string) (ctrl.Result, error) {
	before := schema.DeepCopy()
	now := r.now()
	next := cycleDeadline(schema.Status.NextReconciliationTime, now, interval(schema))
	schema.Status.Phase = operatorv1alpha1.PhaseBlocked
	schema.Status.NextReconciliationTime = &next
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, reason, message)
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return ctrl.Result{}, err
	}
	return requeueAtDeadline(&next, r.now()), nil
}

var (
	errTerminalPodPending      = errors.New("terminal Job pod is not yet available")
	errTerminalPodMultiplicity = errors.New("terminal Job has multiple executor Pods")
	errTerminalPodIntent       = errors.New("terminal Job pod does not match immutable intent")
)

type terminalEvidence struct {
	Durable     bool
	Result      *runner.Result
	ResultError error
	Logs        []byte
	PodUIDs     []types.UID
	PodCount    int32
	Trusted     bool
	// TerminationMessage is the executor container's termination message as
	// the kubelet recorded it in Pod status. It is set only where Trusted is:
	// a container that never terminated wrote none.
	TerminationMessage string
	// LogLost is set, and Logs empty, when the executor's log will not be read
	// again (readResultLog), or not at all because the kubelet lost the
	// executor (lostExecutorLog). It stands in for the parse error of a log
	// that holds no frame.
	LogLost *resultLogLost
	// ExecutorStarted is set when any listed Pod's executor shows it started
	// (executorStarted), whether or not that Pod is the one a result is read
	// from.
	ExecutorStarted bool
	// Stopped is set when the one Pod a result may be read from shows its
	// executor ran and stopped (executorRanAndStopped). Trusted without it is a
	// ContainerStatusUnknown termination: the kubelet recorded no container, so
	// it serves no log for it, and the termination proves no stop.
	Stopped bool
}

func (r *SchemaReconciler) collectTerminalPodEvidence(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
) (terminalEvidence, *corev1.Pod, error) {
	var snapshot *operatorv1alpha1.PodAdmissionSnapshot
	if schema.Status.ActiveOperation != nil {
		snapshot = schema.Status.ActiveOperation.AdmissionSnapshot
	}
	return collectTerminalPodEvidence(ctx, r.directReader(), schema.Namespace, job, snapshot)
}

// collectTerminalPodEvidence selects the one Pod a result may be attributed to
// and records what the Job produced. A second Pod, a Pod outside the persisted
// admission envelope, or a missing snapshot is refused rather than read: a
// terminal result belongs to one attempt.
func collectTerminalPodEvidence(
	ctx context.Context,
	reader client.Reader,
	namespace string,
	job *batchv1.Job,
	snapshot *operatorv1alpha1.PodAdmissionSnapshot,
) (terminalEvidence, *corev1.Pod, error) {
	if job == nil || job.Name == "" || job.UID == "" {
		return terminalEvidence{}, nil, fmt.Errorf("terminal Job lacks immutable identity")
	}
	pods, err := podsOwnedByJob(ctx, reader, namespace, job.Name, job.UID)
	if err != nil {
		return terminalEvidence{}, nil, err
	}
	evidence := podIdentityEvidence(pods)
	if len(pods) == 0 {
		return evidence, nil, nil
	}
	if len(pods) != 1 {
		return evidence, nil, errTerminalPodMultiplicity
	}
	selected := pods[0]
	if selected.UID == "" {
		return evidence, nil, fmt.Errorf("%w: Pod UID is empty", errTerminalPodIntent)
	}
	if snapshot == nil {
		return evidence, nil, fmt.Errorf("%w: active operation admission binding is missing", errTerminalPodIntent)
	}
	if err := validatePodIntent(selected, job, snapshot); err != nil {
		return evidence, nil, fmt.Errorf("%w: %v", errTerminalPodIntent, err)
	}
	for _, status := range selected.Status.ContainerStatuses {
		if status.Name == executorContainerName && status.State.Terminated != nil {
			evidence.Trusted = true
			evidence.TerminationMessage = status.State.Terminated.Message
			evidence.Stopped = executorRanAndStopped(evidence, selected)
			return evidence, selected, nil
		}
	}
	return evidence, selected, nil
}

func (r *SchemaReconciler) podsOwnedByJob(
	ctx context.Context,
	namespace string,
	jobName string,
	jobUID types.UID,
) ([]*corev1.Pod, error) {
	return podsOwnedByJob(ctx, r.directReader(), namespace, jobName, jobUID)
}

// podsOwnedByJob returns the Pods one exact Job owns, in a stable order. Both
// reconcilers attribute a result to a Pod this way, so it reads through a
// reader rather than through either of them.
func podsOwnedByJob(
	ctx context.Context,
	reader client.Reader,
	namespace string,
	jobName string,
	jobUID types.UID,
) ([]*corev1.Pod, error) {
	if jobName == "" || jobUID == "" {
		return nil, nil
	}
	list := &corev1.PodList{}
	if err := reader.List(ctx, list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list exact-owner Job pods: %w", err)
	}
	pods := make([]*corev1.Pod, 0, len(list.Items))
	for i := range list.Items {
		pod := &list.Items[i]
		if exactControllerOwner(pod.OwnerReferences, batchv1.SchemeGroupVersion.String(), "Job", jobName, jobUID) {
			pods = append(pods, pod)
		}
	}
	sort.Slice(pods, func(i, j int) bool {
		left := string(pods[i].UID) + "\x00" + pods[i].Name
		right := string(pods[j].UID) + "\x00" + pods[j].Name
		return left < right
	})
	return pods, nil
}

func podIdentityEvidence(pods []*corev1.Pod) terminalEvidence {
	evidence := terminalEvidence{PodCount: int32(len(pods))}
	for _, pod := range pods {
		evidence.ExecutorStarted = evidence.ExecutorStarted || executorStarted(pod)
		if len(evidence.PodUIDs) < 8 && pod.UID != "" {
			evidence.PodUIDs = append(evidence.PodUIDs, pod.UID)
		}
	}
	return evidence
}

// executorStarted is a Pod whose executor container is running or terminated.
// ContainerStatusUnknown is the one terminated state that says nothing about a
// start: the kubelet writes it when it ends a Pod and has no status for the
// container, and it does so for a container that was still waiting, as one
// blocked on a missing Secret is, as well as for one that ran.
func executorStarted(pod *corev1.Pod) bool {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != executorContainerName {
			continue
		}
		if status.State.Running != nil {
			return true
		}
		terminated := status.State.Terminated
		return terminated != nil && terminated.Reason != "ContainerStatusUnknown"
	}
	return false
}

// executorRanAndStopped is a terminal Pod read that proves the executor ran and
// stopped: the one Pod's executor terminated (Trusted), and the termination is
// one a started container gets (executorStarted). A ContainerStatusUnknown
// termination is Trusted and proves neither.
func executorRanAndStopped(evidence terminalEvidence, selected *corev1.Pod) bool {
	return evidence.Trusted && selected != nil && executorStarted(selected)
}

func mergePodEvidence(pending *operatorv1alpha1.PendingObservationStatus, current terminalEvidence) bool {
	if pending == nil {
		return false
	}
	seen := make(map[types.UID]struct{}, len(pending.ApplyPodUIDs)+len(current.PodUIDs))
	all := make([]types.UID, 0, len(pending.ApplyPodUIDs)+len(current.PodUIDs))
	for _, uid := range append(append([]types.UID(nil), pending.ApplyPodUIDs...), current.PodUIDs...) {
		if uid == "" {
			continue
		}
		if _, ok := seen[uid]; ok {
			continue
		}
		seen[uid] = struct{}{}
		all = append(all, uid)
	}
	sort.Slice(all, func(i, j int) bool { return string(all[i]) < string(all[j]) })
	distinctCount := int32(len(all))
	if len(all) > 8 {
		all = all[:8]
	}
	count := pending.ApplyPodCount
	if current.PodCount > count {
		count = current.PodCount
	}
	if distinctCount > count {
		count = distinctCount
	}
	outcome := pending.Outcome
	if count > 1 {
		outcome = operatorv1alpha1.PendingObservationOutcomeUnknown
	}
	if count == pending.ApplyPodCount && outcome == pending.Outcome && reflect.DeepEqual(all, pending.ApplyPodUIDs) {
		return false
	}
	pending.ApplyPodCount = count
	pending.ApplyPodUIDs = all
	pending.Outcome = outcome
	return true
}

func (r *SchemaReconciler) terminalLogs(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
) (terminalEvidence, error) {
	if durableDeliveryRequested(job) {
		operation := schema.Status.ActiveOperation
		if operation == nil {
			return terminalEvidence{}, errors.New("active schema operation is missing")
		}
		engine := ""
		if operation.Target != nil {
			engine = fingerprint.DatabaseEngineFamily(string(operation.Target.Engine))
		}
		return durableTerminalResult(ctx, r.directReader(), r.Results, schema, "PtahSchema", job, operation.AdmissionSnapshot, resultconsumer.Request{ExecutionBindingID: operation.ExecutionBindingID, InputFingerprint: operation.InputFingerprint, Operation: string(schemaOperation(operation).Runner), OperationID: operation.ID, JobUID: operation.JobUID, Engine: engine})
	}
	evidence, selected, err := r.collectTerminalPodEvidence(ctx, schema, job)
	if err != nil {
		return evidence, err
	}
	if selected == nil {
		if r.now().Sub(schema.Status.ActiveOperation.StartedAt.Time) < terminalPodGrace {
			return evidence, errTerminalPodPending
		}
		// An empty byte slice is deliberately parsed as an uncertain/missing
		// frame after the grace period.
		return evidence, nil
	}
	if !evidence.Trusted {
		// A failed init container means the executor has no log stream. Treat it
		// as a missing frame so read-only operations retry and apply remains
		// uncertain, instead of looping forever on pod/log BadRequest.
		return evidence, nil
	}
	if executorLogsLost([]*corev1.Pod{selected}) {
		// The kubelet recorded no container for this executor, so its log is
		// gone without a read: nothing arrives in it later, a read-only
		// operation retries at once, and an Apply is uncertain. The termination
		// proves no stop, so an Apply waits for its horizon (waitForHorizon in
		// reconcileActive).
		evidence.LogLost = lostExecutorLog(selected)
		return evidence, nil
	}
	if r.Logs == nil {
		return evidence, fmt.Errorf("pod log reader is not configured")
	}
	logs, err := readResultLog(ctx, r.Logs, resultLogFailuresOf(&r.resultLogs), r.now(), r.ResultReadTimeout,
		schemaResultReadBudget(schema), selected)
	var lost *resultLogLost
	if errors.As(err, &lost) {
		evidence.LogLost = lost
		return evidence, nil
	}
	if err != nil {
		return evidence, err
	}
	evidence.Logs = logs
	return evidence, nil
}

// schemaResultReadBudget is the Lease this read has to stay inside.
//
// A post-Apply Observe renews the Lease at the duration the Apply recorded in
// status.pendingObservation, not at whatever the spec says now, so that is the
// one to read when it is there. Otherwise the claim's own duration applies, and
// a read-only operation holding no Lease has no budget to derive.
func schemaResultReadBudget(schema *operatorv1alpha1.PtahSchema) time.Duration {
	if pending := schema.Status.PendingObservation; pending != nil {
		if budget := leaseReadBudget(pending.LeaseDurationSeconds); budget > 0 {
			return budget
		}
	}
	if operation := schema.Status.ActiveOperation; operation != nil {
		return leaseReadBudget(operation.LeaseDurationSeconds)
	}
	return 0
}

func (r *SchemaReconciler) markJobHarvested(ctx context.Context, job *batchv1.Job) error {
	return scheduleJobCleanup(ctx, r.Client, job, jobCleanupTTLSeconds)
}

// harvestJob asks for the cleanup TTL of the finished Job the active claim
// supervised, at a harvest: before the pass consumes the result the Job's Pods
// reported, retries the operation, or discards the claim because its inputs
// moved. Every caller runs after the claim recorded the Job's UID and held the
// Job to what the claim fixes, and a caller that consumes a result read it from
// that Job's Pods first, so going on after a refusal acts on nothing the claim
// did not prove. A refusal names the Job in a SchemaJobCleanupDeferred Warning,
// and the Job stays until it is deleted by hand or with its owner. The pass goes
// on only while the stored claim still names the Job (settleHarvestedJobCleanup).
func (r *SchemaReconciler) harvestJob(ctx context.Context, schema *operatorv1alpha1.PtahSchema, job *batchv1.Job) error {
	_, err := r.settleSchemaJobCleanup(ctx, schema, job, r.markJobHarvested(ctx, job))
	return err
}

// settleSchemaJobCleanup settles written, the answer to a cleanup TTL write on
// job, the Job the active claim names, made before the pass acts for that claim:
// a harvest's (harvestJob), or an uncertain Apply's by the rule its Pod log is
// kept by (retainFailedApplyJob). A refusal names the Job in a
// SchemaJobCleanupDeferred Warning and the pass goes on, while the stored claim
// still names the Job (settleHarvestedJobCleanup). stays reports that refusal:
// nothing collects the Job, so it and its Pod log stay until someone deletes it.
func (r *SchemaReconciler) settleSchemaJobCleanup(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
	written error,
) (stays bool, err error) {
	operation := schema.Status.ActiveOperation
	err = settleHarvestedJobCleanup(written, func() (bool, error) {
		if operation == nil {
			return false, nil
		}
		return r.storedSchemaClaimNamesJob(ctx, schema, job)
	}, func(refusal error) {
		stays = true
		r.schemaJobCleanupNotScheduled(schema, operation, job, refusal)
	})
	return stays, err
}

// storedSchemaClaimNamesJob reports whether the PtahSchema as stored holds a
// claim that names job by the name and UID admission holds the Job's cleanup to.
// A Job's UID is recorded once, by the attempt that made the Job, so that claim is
// the attempt the pass acts for. It reads the API server, as the admission that
// refused the Job's cleanup did: the cache can trail a claim another manager just
// moved.
func (r *SchemaReconciler) storedSchemaClaimNamesJob(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
) (bool, error) {
	stored := &operatorv1alpha1.PtahSchema{}
	if err := r.directReader().Get(ctx, client.ObjectKeyFromObject(schema), stored); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	active := stored.Status.ActiveOperation
	return active != nil && active.JobName == job.Name && active.JobUID == job.UID, nil
}

func (r *SchemaReconciler) removeActiveFinalizer(ctx context.Context, schema *operatorv1alpha1.PtahSchema) error {
	latest := &operatorv1alpha1.PtahSchema{}
	if err := r.directReader().Get(ctx, client.ObjectKeyFromObject(schema), latest); err != nil {
		return client.IgnoreNotFound(err)
	}
	if err := r.rejectUnsupportedStoredControllerState(latest); err != nil {
		return fmt.Errorf("recheck stored controller state before finalizer removal: %w", err)
	}
	if !controllerutil.ContainsFinalizer(latest, activeOperationFinalizer) {
		return nil
	}
	if latest.Status.ActiveOperation != nil || latest.Status.PendingObservation != nil ||
		latest.Status.PendingLockRelease != nil {
		return fmt.Errorf("active-operation finalizer still protects durable safety work")
	}
	before := latest.DeepCopy()
	controllerutil.RemoveFinalizer(latest, activeOperationFinalizer)
	if err := r.Client.Patch(ctx, latest, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("remove active-operation finalizer: %w", err)
	}
	return nil
}

func (r *SchemaReconciler) acquireApplyLock(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (bool, time.Duration, error) {
	if !schemaOperation(schema.Status.ActiveOperation).Mutating {
		return false, 0, fmt.Errorf("apply target lock inputs are incomplete")
	}
	return r.acquireClaimLock(ctx, schema)
}

// acquireClaimLock takes the realm under the active claim's own identity, the
// way a claim holds it when no proof is outstanding.
func (r *SchemaReconciler) acquireClaimLock(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (bool, time.Duration, error) {
	request, err := r.claimLockRequest(schema)
	if err != nil {
		return false, 0, err
	}
	return r.acquireActiveLock(ctx, schema, request)
}

func (r *SchemaReconciler) claimLockRequest(schema *operatorv1alpha1.PtahSchema) (targetlock.Request, error) {
	operation := schema.Status.ActiveOperation
	if operation == nil {
		return targetlock.Request{}, fmt.Errorf("active operation is missing")
	}
	if operation.CoordinationDigest == "" || operation.LeaseDurationSeconds == 0 {
		return targetlock.Request{}, fmt.Errorf("%s target lock inputs are incomplete", strings.ToLower(string(operation.Type)))
	}
	return targetlock.Request{
		CoordinationNamespace: r.LockNamespace, CoordinationDigest: operation.CoordinationDigest,
		Holder:   targetlock.Holder{SchemaUID: schema.UID, OperationID: operation.ID},
		Duration: time.Duration(operation.LeaseDurationSeconds) * time.Second,
	}, nil
}

// acquireOperationLock takes the realm the way the active claim holds it: on
// behalf of the proof it carries out, under its own identity, or not at all.
// The operation type's descriptor answers which, as it does when the claim is
// retired.
func (r *SchemaReconciler) acquireOperationLock(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (bool, time.Duration, error) {
	acquired, _, requeue, err := r.tryOperationLock(ctx, schema)
	return acquired, requeue, err
}

// tryOperationLock is one attempt at the Lease acquireOperationLock takes.
// contended is a Lease another operation holds, as apart from the write this
// pass makes to record an epoch, which also ends the pass without the Lease in
// hand.
func (r *SchemaReconciler) tryOperationLock(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
) (acquired, contended bool, requeue time.Duration, err error) {
	if schema.Status.ActiveOperation == nil {
		return false, false, 0, fmt.Errorf("active operation is missing")
	}
	var request targetlock.Request
	switch {
	case schemaClaimServesProof(schema):
		request, err = r.proofLockRequest(schema)
	case schemaClaimHoldsLock(schema):
		request, err = r.claimLockRequest(schema)
	default:
		return true, false, 0, nil
	}
	if err != nil {
		return false, false, 0, err
	}
	return r.tryActiveLock(ctx, schema, request)
}

// planSealPublicKeyDigest is the digest recorded on a Plan claim and compared
// against at harvest, over the exact bytes the Job's environment carries so
// the two are computed the same way wherever either is read.
func planSealPublicKeyDigest(key planseal.PublicKey) string {
	return fingerprint.DigestBytes([]byte(key.Encode()))
}

func (r *SchemaReconciler) acquirePendingObservationLock(ctx context.Context, schema *operatorv1alpha1.PtahSchema) (bool, time.Duration, error) {
	request, err := r.proofLockRequest(schema)
	if err != nil {
		return false, 0, err
	}
	return r.acquireActiveLock(ctx, schema, request)
}

// proofLockRequest is the Lease request of a claim that carries out the proof
// a pending observation owes: the Apply's, under the Apply's identity.
func (r *SchemaReconciler) proofLockRequest(schema *operatorv1alpha1.PtahSchema) (targetlock.Request, error) {
	pending := schema.Status.PendingObservation
	operation := schema.Status.ActiveOperation
	if pending == nil || operation == nil || !schemaOperation(operation).ServesProof {
		return targetlock.Request{}, fmt.Errorf("pending observation lock inputs are incomplete")
	}
	return r.pendingLockRequest(schema, pending), nil
}

func (r *SchemaReconciler) acquirePendingLock(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	pending *operatorv1alpha1.PendingObservationStatus,
) (bool, time.Duration, error) {
	if pending == nil || pending.CoordinationDigest == "" || pending.Plan.CoordinationDigest != pending.CoordinationDigest ||
		pending.ApplyOperationID == "" || pending.LeaseDurationSeconds == 0 {
		return false, 0, fmt.Errorf("pending observation lock inputs are incomplete")
	}
	request := r.pendingLockRequest(schema, pending)
	request.ExpectedEpoch = pending.LeaseEpoch
	acquired, requeue, epoch, continuityLost, err := r.acquireLockEpoch(ctx, request)
	if err != nil || !acquired {
		return acquired, requeue, err
	}
	if pending.LeaseEpoch == epoch && !continuityLost {
		return true, 0, nil
	}
	before := schema.DeepCopy()
	if pending.LeaseEpoch == "" || pending.LeaseEpoch != epoch || continuityLost {
		pending.Outcome = operatorv1alpha1.PendingObservationOutcomeUnknown
		pending.PlanRequired = false
		setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonLeaseContinuityLost, "Convergence proof restarted after the database lock epoch changed")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonLeaseContinuityLost, "A fresh observation is required after lock continuity was lost")
	}
	pending.LeaseEpoch = epoch
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return false, 0, err
	}
	if before.Status.PendingObservation != nil && before.Status.PendingObservation.LeaseEpoch != "" {
		r.event(schema, corev1.EventTypeWarning, "LeaseContinuityLost", "Database lock continuity was lost; restarting read-only convergence proof")
	}
	return false, statusPatchRequeue, nil
}

func (r *SchemaReconciler) acquireActiveLock(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	request targetlock.Request,
) (bool, time.Duration, error) {
	acquired, _, requeue, err := r.tryActiveLock(ctx, schema, request)
	return acquired, requeue, err
}

// tryActiveLock is acquireActiveLock, and says whether a pass that ends without
// the Lease ends there because another operation holds it.
func (r *SchemaReconciler) tryActiveLock(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	request targetlock.Request,
) (acquired, contended bool, requeue time.Duration, err error) {
	operation := schema.Status.ActiveOperation
	if operation == nil {
		return false, false, 0, fmt.Errorf("active operation is required for database lock acquisition")
	}
	request.ExpectedEpoch = operation.LeaseEpoch
	acquired, requeue, epoch, reportedContinuityLoss, err := r.acquireLockEpoch(ctx, request)
	if err != nil {
		return false, false, 0, err
	}
	if !acquired {
		// acquireLockEpoch ends without the Lease and without an error only
		// when another operation holds it.
		return false, true, requeue, nil
	}
	expected := operation.LeaseEpoch
	pending := schema.Status.PendingObservation
	if pending != nil && schemaOperation(operation).ServesProof {
		if expected == "" {
			expected = pending.LeaseEpoch
		}
		if pending.LeaseEpoch != "" && operation.LeaseEpoch != "" && pending.LeaseEpoch != operation.LeaseEpoch {
			expected = operation.LeaseEpoch
		}
	}
	if expected == epoch && operation.LeaseEpoch == epoch {
		return true, false, 0, nil
	}

	before := schema.DeepCopy()
	// A wait ends here: taking the Lease from anybody else rotates its epoch,
	// so a claim that was waiting always reaches this write.
	endLockWait(schema)
	continuityLost := expected == "" || reportedContinuityLoss || expected != epoch
	if continuityLost && !schemaMayHaveDispatched(operation) && (expected != "" || !schemaClaimServesProof(schema)) {
		// The first Lease creation necessarily has a new epoch. Because the
		// operation claim persisted its expected token before any dispatch
		// boundary, adopting the API-assigned epoch here cannot validate stale
		// work. Every later locked Job sets DispatchStarted before Create.
		//
		// A Plan retried under its next attempt has handed its Lease back
		// and expects nothing (retryOperationReporting), and has dispatched
		// nothing under that attempt, so the epoch it takes is its own as
		// well (#1007). A proof is the exception: it reads under the epoch of
		// the Apply it accounts for, so a proof with no epoch to compare has
		// lost that epoch before it dispatches anything.
		continuityLost = false
	}
	operation.LeaseEpoch = epoch
	operation.LeaseContinuityLost = continuityLost
	if pending != nil && schemaOperation(operation).ServesProof {
		if pending.LeaseEpoch != "" && pending.LeaseEpoch != epoch {
			continuityLost = true
			operation.LeaseContinuityLost = true
			pending.Outcome = operatorv1alpha1.PendingObservationOutcomeUnknown
			pending.PlanRequired = false
		}
		pending.LeaseEpoch = epoch
	}
	if continuityLost {
		setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonLeaseContinuityLost, "The operation result is invalid because the database lock epoch changed")
		// Ready keeps a report about a mutating claim's Pod: the next pass
		// settles the claim (recoverLeaseContinuity), and an Apply's record
		// carries the report from Ready. A PtahMigration keeps it the same
		// way, on Progressing, which its continuity write does not touch. A
		// read-only claim's report goes: the pass that waits on a read-only
		// Job does not look at its Pod again, so the words would outlive what
		// they describe. InSync and the Event below say the lock changed.
		if !schemaOperation(operation).Mutating || !schemaPodReport(schema, nil).standing() {
			setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonLeaseContinuityLost, "A fresh observation is required after lock continuity was lost")
		}
	}
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return false, false, 0, err
	}
	if continuityLost {
		r.event(schema, corev1.EventTypeWarning, "LeaseContinuityLost", "Database lock continuity changed; the active result will be discarded")
	}
	return false, false, statusPatchRequeue, nil
}

func (r *SchemaReconciler) acquireLockEpoch(ctx context.Context, request targetlock.Request) (bool, time.Duration, string, bool, error) {
	if r.Locks == nil {
		return false, 0, "", false, fmt.Errorf("database target locker is not configured")
	}
	result, err := r.Locks.Acquire(ctx, request)
	if err != nil {
		return false, 0, "", false, fmt.Errorf("acquire database target lock: %w", err)
	}
	if result.Acquired {
		if result.Epoch == "" {
			return false, 0, "", false, fmt.Errorf("database target lock returned an empty epoch")
		}
		return true, 0, result.Epoch, result.ContinuityLost, nil
	}
	if result.Contention == nil {
		return false, 0, "", false, fmt.Errorf("database target lock returned no acquisition result")
	}
	return false, lockContentionRequeue(result.Contention), "", false, nil
}

// lockContentionRequeue is how long a claim that lost a realm Lease waits before
// it asks again. The time a Lease has left is the longest its holder can keep it
// without renewing, and not how long it will: a holder that finishes clears the
// Lease at once, and nothing wakes the waiter, because Leases are not watched.
// So a claim asks every few seconds rather than sleeping through the five minutes
// a sibling's short Plan left on the clock. Each look reads four or five objects
// straight from the API server, the resource, its plan, its Job and the Lease, and
// for a migration a ConfigMap, so a waiting claim costs about one GET a second of
// the manager's allowance, which is 80 a second by default (see package apipace).
func lockContentionRequeue(contention *targetlock.Contention) time.Duration {
	if contention == nil {
		return maxLockContentionPoll
	}
	return min(max(contention.RequeueAfter, time.Second), maxLockContentionPoll)
}

func targetLockReleaseForOperation(
	operation *operatorv1alpha1.ActiveOperationStatus,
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

func targetLockReleaseForPending(
	pending *operatorv1alpha1.PendingObservationStatus,
) (*operatorv1alpha1.TargetLockReleaseStatus, error) {
	if pending == nil {
		return nil, fmt.Errorf("persist target lock release: post-apply %w", mutationlifecycle.ErrIncompleteBinding)
	}
	return mutationlifecycle.OwedRelease(mutationlifecycle.LockBinding{
		CoordinationDigest:   pending.CoordinationDigest,
		OperationID:          pending.ApplyOperationID,
		LeaseEpoch:           pending.LeaseEpoch,
		LeaseDurationSeconds: pending.LeaseDurationSeconds,
	})
}

// schemaRealmClaim describes the active claim to the shared realm-ownership
// decision. A Plan or an Observe is the sort of claim a pending observation
// carries out; an Apply holds the realm in its own right.
func schemaRealmClaim(schema *operatorv1alpha1.PtahSchema) mutationlifecycle.RealmClaim {
	operation := schema.Status.ActiveOperation
	if operation == nil {
		return mutationlifecycle.RealmClaim{ProofOutstanding: schema.Status.PendingObservation != nil}
	}
	return mutationlifecycle.RealmClaim{
		Mutating:         schemaOperation(operation).Mutating,
		ServesProof:      schemaOperation(operation).ServesProof,
		Locked:           operation.LeaseEpoch != "",
		ProofOutstanding: schema.Status.PendingObservation != nil,
	}
}

// retireClaim drops the active claim in one status write. The write carries
// everything the caller recorded on schema since before -- the phase, the
// conditions, the pending observation an Apply leaves -- and the database
// release the retirement owes, which mutationlifecycle.Retirement decides from
// the claim as it stood and why it is going. The release itself follows the
// write, and one that fails keeps its record for the top of the next pass.
//
// A schema keeps the realm with the pending observation an Apply leaves, so a
// run that may have changed the database hands nothing back here; the write
// that removes a pending observation ends the proof that held it, and hands
// back the proof's epoch.
func (r *SchemaReconciler) retireClaim(
	ctx context.Context,
	before, schema *operatorv1alpha1.PtahSchema,
	disposition mutationlifecycle.Disposition,
) error {
	if _, err := stageRetirementRelease(before, schema, disposition); err != nil {
		return err
	}
	schema.Status.ActiveOperation = nil
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return err
	}
	if schema.Status.PendingLockRelease == nil {
		return nil
	}
	return r.completePendingLockRelease(ctx, schema)
}

// stageRetirementRelease records on schema the release that retiring the claim
// in before owes, and reports whose epoch that was. It is retireClaim's
// decision on its own, for the one caller that retires an attempt and keeps
// the claim: a read-only retry, which hands back what the failed attempt held
// and takes the realm again for the next.
func stageRetirementRelease(
	before, schema *operatorv1alpha1.PtahSchema,
	disposition mutationlifecycle.Disposition,
) (mutationlifecycle.RealmOwner, error) {
	retirement := mutationlifecycle.Retirement{
		Claim:            schemaRealmClaim(before),
		Disposition:      disposition,
		RecordHoldsRealm: true,
		EndsProof:        before.Status.PendingObservation != nil && schema.Status.PendingObservation == nil,
	}
	released := retirement.Releases()
	switch released {
	case mutationlifecycle.OwnerClaim:
		return released, stageOperationLockRelease(schema, before.Status.ActiveOperation)
	case mutationlifecycle.OwnerProof:
		return released, stagePendingLockRelease(schema, before.Status.PendingObservation)
	}
	return released, nil
}

func stageOperationLockRelease(
	schema *operatorv1alpha1.PtahSchema,
	operation *operatorv1alpha1.ActiveOperationStatus,
) error {
	if operation == nil || operation.LeaseEpoch == "" {
		return nil
	}
	release, err := targetLockReleaseForOperation(operation)
	if err != nil {
		return err
	}
	return stageTargetLockRelease(schema, release)
}

func stagePendingLockRelease(
	schema *operatorv1alpha1.PtahSchema,
	pending *operatorv1alpha1.PendingObservationStatus,
) error {
	release, err := targetLockReleaseForPending(pending)
	if err != nil {
		return err
	}
	return stageTargetLockRelease(schema, release)
}

func stageTargetLockRelease(
	schema *operatorv1alpha1.PtahSchema,
	release *operatorv1alpha1.TargetLockReleaseStatus,
) error {
	if schema == nil || release == nil {
		return fmt.Errorf("persist target lock release: schema and release are required")
	}
	if schema.Status.PendingLockRelease != nil {
		return fmt.Errorf("persist target lock release: another release is already pending")
	}
	schema.Status.PendingLockRelease = release
	return nil
}

func (r *SchemaReconciler) reconcilePendingLockRelease(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
) (ctrl.Result, error) {
	if err := r.completePendingLockRelease(ctx, schema); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: statusPatchRequeue}, nil
}

func (r *SchemaReconciler) completePendingLockRelease(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
) error {
	before := schema.DeepCopy()
	return mutationlifecycle.CompleteRelease(ctx, r.Locks, r.LockNamespace, schemaLockOwner{schema},
		func(ctx context.Context) error { return r.patchStatus(ctx, before, schema) })
}

func (r *SchemaReconciler) pendingLockRequest(schema *operatorv1alpha1.PtahSchema, pending *operatorv1alpha1.PendingObservationStatus) targetlock.Request {
	return targetlock.Request{
		CoordinationNamespace: r.LockNamespace,
		CoordinationDigest:    pending.CoordinationDigest,
		Holder: targetlock.Holder{
			SchemaUID:   schema.UID,
			OperationID: pending.ApplyOperationID,
		},
		Duration: time.Duration(pending.LeaseDurationSeconds) * time.Second,
	}
}

func (r *SchemaReconciler) patchStatus(ctx context.Context, before, after *operatorv1alpha1.PtahSchema) error {
	if databaseEngineSupported(after.Spec.Target.Engine) {
		setCondition(
			after,
			operatorv1alpha1.ConditionEngineSupported,
			metav1.ConditionTrue,
			operatorv1alpha1.ReasonSupportedEngine,
			engineSupportedMessage(after.Spec.Target.Engine),
		)
	}
	// Every write of this schema's status passes here, so the date of a block
	// is kept or cleared by what the write says about its pass, and no write
	// on the way back to Blocked can drop it.
	after.Status.BlockedSince = blockedsince.Next(after.Status.BlockedSince, blockedsince.Schema(after), r.now)
	if reflect.DeepEqual(before.Status, after.Status) {
		return nil
	}
	// The journal is stamped by the wall clock, as conditions are: the
	// injected clock decides deadlines, and a journal entry decides nothing.
	now := metav1.Now().Time
	entries := lifecyclejournal.SchemaEntries(&before.Status, &after.Status, before.Status.Journal, now)
	journal, written := lifecyclejournal.Record(after.Status.Journal, entries, now)
	after.Status.Journal = journal
	if err := r.Client.Status().Patch(ctx, after, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("update PtahSchema status: %w", err)
	}
	// The patch decoded the API server's answer into after.
	logStoredEntries(r.JournalLog, "PtahSchema", after, after.Status.Journal, written)
	r.observeStatusTransitions(before, after, entries)
	return nil
}

// observeStatusTransitions reports what a stored status write changed, given the
// journal entries that write recorded.
//
// A plan is new to the write that records its publication in the journal.
// status.plan goes nil on every read of the database, and the next Plan
// publishes the same plan again when nothing changed, so a plan told apart by
// comparing the two statuses was counted, and announced as needing an
// approval, once per read. The journal names the plan it is waiting on across
// those writes.
func (r *SchemaReconciler) observeStatusTransitions(before, after *operatorv1alpha1.PtahSchema, recorded []operatorv1alpha1.JournalEntry) {
	newPlan := slices.ContainsFunc(recorded, func(entry operatorv1alpha1.JournalEntry) bool {
		return entry.Type == operatorv1alpha1.JournalPlanPublished
	})
	if newPlan && after.Status.Plan != nil && r.Telemetry != nil {
		r.Telemetry.ObservePlan(telemetry.FamilySchema, after.Spec.Target.Engine,
			telemetry.DestructivePlan(after.Status.Plan.Destructive))
	}
	approvalRequired := meta.IsStatusConditionTrue(after.Status.Conditions, operatorv1alpha1.ConditionApprovalRequired)
	if conditionBecame(before.Status.Conditions, after.Status.Conditions, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionTrue, "") ||
		newPlan && approvalRequired {
		message := "The current immutable plan requires approval"
		if plan := after.Status.Plan; plan != nil && len(plan.PrivilegeChanges) > 0 &&
			after.Spec.Policy.Apply == operatorv1alpha1.ApplyPolicyAlways {
			message = "The current immutable plan changes privileges (" + privilegeKindList(plan.PrivilegeChanges) +
				") and requires approval under apply policy Always"
		}
		r.event(after, corev1.EventTypeNormal, "ApprovalRequired", "%s", message)
		if r.Telemetry != nil {
			r.Telemetry.ObserveApproval(telemetry.FamilySchema, telemetry.ApprovalRequired)
		}
	}
	if approvalChanged(before.Status.Plan, after.Status.Plan) {
		r.event(after, corev1.EventTypeNormal, "ApprovalAccepted", "An authenticated approval was accepted for the current immutable plan")
		if r.Telemetry != nil {
			r.Telemetry.ObserveApproval(telemetry.FamilySchema, telemetry.ApprovalAccepted)
		}
	}
	// This Event fires once per replacement, and the recorder's spam filter or a
	// restart can lose it. The journal entry is the record.
	for _, entry := range recorded {
		if entry.Type == operatorv1alpha1.JournalPlanPublished && entry.Replaced != "" {
			r.event(after, corev1.EventTypeWarning, "PlanStale",
				"Plan %s will not be applied: plan %s replaced it before it ran, so an approval of %s no longer counts",
				entry.Replaced, entry.Plan, entry.Replaced)
		}
	}
	if conditionBecame(before.Status.Conditions, after.Status.Conditions, operatorv1alpha1.ConditionArtifactVerified, metav1.ConditionFalse, string(operatorv1alpha1.ReasonPolicyChanged)) {
		r.event(after, corev1.EventTypeWarning, "VerificationPolicyInvalidated", "Verification policy no longer matches the plan; artifact and plan verification were invalidated")
	}
}

func (r *SchemaReconciler) observeOperation(operation *operatorv1alpha1.ActiveOperationStatus, outcome telemetry.OperationOutcome) {
	if r.Telemetry == nil || operation == nil || operation.StartedAt.IsZero() {
		return
	}
	r.Telemetry.ObserveOperation(telemetry.FamilySchema, telemetry.OperationForSchema(operation.Type),
		outcome, r.now().Sub(operation.StartedAt.Time))
}

func approvalChanged(before, after *operatorv1alpha1.CurrentPlanStatus) bool {
	if after == nil || after.Approval == nil {
		return false
	}
	return before == nil || before.Approval == nil || before.Approval.UID != after.Approval.UID
}

func conditionBecame(before, after []metav1.Condition, conditionType string, status metav1.ConditionStatus, reason string) bool {
	afterCondition := meta.FindStatusCondition(after, conditionType)
	if afterCondition == nil || afterCondition.Status != status || reason != "" && afterCondition.Reason != reason {
		return false
	}
	beforeCondition := meta.FindStatusCondition(before, conditionType)
	if beforeCondition == nil {
		return true
	}
	if beforeCondition.Status != status {
		return true
	}
	return reason != "" && beforeCondition.Reason != reason
}

func (r *SchemaReconciler) operationInputFingerprint(schema *operatorv1alpha1.PtahSchema, operation operatorv1alpha1.OperationType) (string, error) {
	inputs, err := operationInputs(schema, operation)
	if err != nil {
		return "", err
	}
	if operation == operatorv1alpha1.OperationVerify && schema.Status.ActiveOperation != nil &&
		schema.Status.ActiveOperation.Type == operatorv1alpha1.OperationVerify {
		inputs["verification_policy_uid"] = string(schema.Status.ActiveOperation.VerificationPolicyUID)
		inputs["verification_policy_digest"] = schema.Status.ActiveOperation.VerificationPolicyDigest
	}
	return fingerprint.DigestCanonicalJSON(inputs)
}

func (r *SchemaReconciler) directReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func (r *SchemaReconciler) cachedReader() client.Reader {
	if r.CachedReader != nil {
		return r.CachedReader
	}
	return r.Client
}

// jobVerdict is mutationlifecycle.VerdictFor for the schema's active claim,
// with the wait for a create another manager may still be landing.
func (r *SchemaReconciler) jobVerdict(
	schema *operatorv1alpha1.PtahSchema,
	claim mutationlifecycle.JobClaim,
) (mutationlifecycle.JobVerdict, mutationlifecycle.JobCause, time.Duration) {
	return missingJobsOf(&r.missingJobs).Verdict(client.ObjectKeyFromObject(schema),
		schema.Status.ActiveOperation.ID, claim, monotonicNow(r.Clock))
}

func (r *SchemaReconciler) now() time.Time {
	if r.Clock != nil {
		return r.Clock().UTC()
	}
	return time.Now().UTC()
}

func (r *SchemaReconciler) event(object client.Object, eventType, reason, message string, arguments ...any) {
	if r.Recorder != nil {
		r.Recorder.Eventf(object, eventType, reason, message, arguments...)
	}
}

func (r *SchemaReconciler) SetupWithManager(manager ctrl.Manager) error {
	if problems := k8svalidation.IsDNS1123Label(r.LockNamespace); len(problems) != 0 {
		return fmt.Errorf("target lock namespace is invalid: %s", problems[0])
	}
	if err := r.AdmissionOptions.Validate(); err != nil {
		return fmt.Errorf("Pod admission configuration is invalid: %w", err)
	}
	if r.Client == nil {
		r.Client = manager.GetClient()
	}
	if r.APIReader == nil {
		r.APIReader = manager.GetAPIReader()
	}
	if r.CachedReader == nil {
		r.CachedReader = manager.GetCache()
	}
	if r.Scheme == nil {
		r.Scheme = manager.GetScheme()
	}
	if r.Recorder == nil {
		r.Recorder = manager.GetEventRecorderFor("ptah-schema-controller")
	}
	if err := manager.GetFieldIndexer().IndexField(context.Background(), &operatorv1alpha1.PtahSchemaApproval{}, approvalSchemaIndex, func(object client.Object) []string {
		approval := object.(*operatorv1alpha1.PtahSchemaApproval)
		if approval.Spec.SchemaRef.Name == "" {
			return nil
		}
		return []string{approval.Spec.SchemaRef.Name}
	}); err != nil {
		return fmt.Errorf("index approvals by schema: %w", err)
	}
	if err := manager.GetFieldIndexer().IndexField(context.Background(), &operatorv1alpha1.PtahSchema{}, schemaPolicyIndex, func(object client.Object) []string {
		return sourceConfigMapNames(object.(*operatorv1alpha1.PtahSchema).Spec.Desired)
	}); err != nil {
		return fmt.Errorf("index schemas by the ConfigMaps their source reads: %w", err)
	}
	mapApproval := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, object client.Object) []reconcile.Request {
		approval, ok := object.(*operatorv1alpha1.PtahSchemaApproval)
		if !ok || approval.Spec.SchemaRef.Name == "" {
			return nil
		}
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: approval.Namespace, Name: approval.Spec.SchemaRef.Name}}}
	})
	mapVerificationPolicy := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object client.Object) []reconcile.Request {
		configMap, ok := object.(*corev1.ConfigMap)
		if !ok || configMap.Name == "" {
			return nil
		}
		schemas := &operatorv1alpha1.PtahSchemaList{}
		if err := r.Client.List(
			ctx,
			schemas,
			client.InNamespace(configMap.Namespace),
			client.MatchingFields{schemaPolicyIndex: configMap.Name},
		); err != nil {
			return nil
		}
		requests := make([]reconcile.Request, 0, len(schemas.Items))
		for i := range schemas.Items {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&schemas.Items[i])})
		}
		return requests
	})
	primaryEvents := predicate.Or(predicate.GenerationChangedPredicate{}, predicate.Funcs{
		UpdateFunc: func(update event.UpdateEvent) bool {
			return update.ObjectOld.GetDeletionTimestamp() == nil && update.ObjectNew.GetDeletionTimestamp() != nil
		},
	}, readRequestChanged())
	return ctrl.NewControllerManagedBy(manager).
		WithOptions(queueOptions()).
		For(&operatorv1alpha1.PtahSchema{}, builder.WithPredicates(primaryEvents)).
		Owns(&batchv1.Job{}, builder.WithPredicates(operationJobEvents())).
		Watches(&operatorv1alpha1.PtahSchemaApproval{}, mapApproval).
		Watches(&corev1.ConfigMap{}, mapVerificationPolicy).
		Watches(&operatorv1alpha1.PtahRealm{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, object client.Object) []reconcile.Request {
				return realmClaimantRequests(ctx, r.Client,
					func() client.ObjectList { return &operatorv1alpha1.PtahSchemaList{} }, object)
			})).
		Complete(r)
}

// databaseTargetBinding is the key-free copy of target an operation claim
// binds: the engine and where the URL comes from. A Secret target encodes as
// it did before SecretProviderClass sources, so the operation IDs and input
// fingerprints derived from it stay what they were.
func databaseTargetBinding(target operatorv1alpha1.DatabaseTargetSpec) operatorv1alpha1.DatabaseTargetBinding {
	return operatorv1alpha1.DatabaseTargetBinding{
		Engine:                     target.Engine,
		URLFrom:                    target.URLFrom.DeepCopy(),
		URLFromSecretProviderClass: target.URLFromSecretProviderClass.DeepCopy(),
	}
}

func operationInputs(schema *operatorv1alpha1.PtahSchema, operation operatorv1alpha1.OperationType) (map[string]any, error) {
	if schema == nil || schema.Status.ExecutionBinding == nil ||
		!validExecutionBindingID(schema.Status.ExecutionBinding.Epoch) {
		return nil, fmt.Errorf("durable execution binding is required before claiming %s", operation)
	}
	base := map[string]any{"generation": schema.Generation, "operation": operation, "schema_uid": schema.UID}
	base["execution_binding"] = *schema.Status.ExecutionBinding.DeepCopy()
	switch operation {
	case operatorv1alpha1.OperationResolve:
		if git := schema.Spec.Desired.Git; git != nil {
			// An OCI source's inputs stay the ones a manager without Git
			// sources computed.
			base["git_source"] = git
			break
		}
		if download := schema.Spec.Desired.HTTPS; download != nil {
			base["https_source"] = download
			break
		}
		if object := schema.Spec.Desired.S3; object != nil {
			base["s3_source"] = object
			break
		}
		base["requested_reference"] = schema.Spec.Desired.OCIRef
		base["registry_auth"] = schema.Spec.Desired.RegistryAuthFrom
		base["transport"] = schema.Spec.Desired.Transport
	case operatorv1alpha1.OperationVerify:
		if schema.Status.Source.Digest == "" || schema.Status.Source.ResolvedReference == "" {
			return nil, fmt.Errorf("resolved artifact is required before verification")
		}
		base["requested_reference"] = schema.Spec.Desired.OCIRef
		base["resolved_reference"] = schema.Status.Source.ResolvedReference
		base["digest"] = schema.Status.Source.Digest
		base["verification_policy"] = schema.Spec.Desired.VerificationPolicyFrom
	case operatorv1alpha1.OperationObserve:
		target := databaseTargetBinding(schema.Spec.Target)
		exclude := schema.Spec.Policy.Exclude
		severity := schema.Spec.Policy.DriftSeverity
		connectTimeout := schema.Spec.Execution.ConnectTimeout
		lockTimeout := schema.Spec.Policy.LockTimeout
		var coordinationDigest string
		if pending := schema.Status.PendingObservation; pending != nil {
			base["generation"] = pending.ApplyGeneration
			target = pending.Target
			exclude = pending.Exclude
			severity = pending.DriftSeverity
			connectTimeout = pending.ConnectTimeout
			lockTimeout = pending.LockTimeout
			coordinationDigest = pending.CoordinationDigest
			base["pending_observation"] = pending
			base["resolved_reference"] = pending.Source.ResolvedReference
			base["artifact_digest"] = pending.Source.Digest
			base["source_access"] = pending.Source
		} else {
			var err error
			coordinationDigest, err = coordination.Digest(schema.Namespace, schema.Spec.Target)
			if err != nil {
				return nil, fmt.Errorf("derive database coordination digest: %w", err)
			}
			if !schemaSourceReady(schema) {
				return nil, fmt.Errorf("verified artifact is required before observation")
			}
			base["resolved_reference"] = schema.Status.Source.ResolvedReference
			base["artifact_digest"] = schema.Status.Source.Digest
			base["source_access"] = artifactAccessBinding(schema)
			addConfigMapSourceInput(base, schema.Status.Source.ConfigMap)
			if policy := schema.Status.Source.SourcePolicy; policy != nil {
				base["source_policy"] = policy
			}
		}
		base["target"] = target
		base["coordination_digest"] = coordinationDigest
		base["exclude"] = fingerprint.NormalizeSet(exclude)
		base["connect_timeout"] = connectTimeout
		base["lock_timeout"] = lockTimeout
		base["severity"] = severity
	case operatorv1alpha1.OperationPlan:
		if pending := schema.Status.PendingObservation; pending != nil {
			if !pending.PlanRequired {
				return nil, fmt.Errorf("post-apply observation is required before scoped planning")
			}
			base["generation"] = pending.ApplyGeneration
			base["pending_observation"] = pending
			base["resolved_reference"] = pending.Source.ResolvedReference
			base["artifact_digest"] = pending.Source.Digest
			base["source_access"] = pending.Source
			base["coordination_digest"] = pending.CoordinationDigest
			base["target_identity"] = pending.Plan.TargetIdentityDigest
			base["target"] = pending.Target
			base["exclude"] = fingerprint.NormalizeSet(pending.Exclude)
			base["protected_tables"] = fingerprint.NormalizeSet(pending.ProtectedTables)
			base["dev"] = pending.Dev
			base["connect_timeout"] = pending.ConnectTimeout
		} else {
			if !schemaSourceReady(schema) || schema.Status.Target.CoordinationDigest == "" ||
				schema.Status.Target.IdentityDigest == "" || schema.Status.Target.DriftReportDigest == "" {
				return nil, fmt.Errorf("verified source and target observation are required before planning")
			}
			base["resolved_reference"] = schema.Status.Source.ResolvedReference
			base["artifact_digest"] = schema.Status.Source.Digest
			base["source_access"] = artifactAccessBinding(schema)
			addConfigMapSourceInput(base, schema.Status.Source.ConfigMap)
			if policy := schema.Status.Source.SourcePolicy; policy != nil {
				base["source_policy"] = policy
			}
			base["coordination_digest"] = schema.Status.Target.CoordinationDigest
			base["target_identity"] = schema.Status.Target.IdentityDigest
			base["target"] = databaseTargetBinding(schema.Spec.Target)
			base["exclude"] = fingerprint.NormalizeSet(schema.Spec.Policy.Exclude)
			base["protected_tables"] = fingerprint.NormalizeSet(schema.Spec.Policy.ProtectedTables)
			base["dev"] = schema.Spec.Dev
			base["connect_timeout"] = schema.Spec.Execution.ConnectTimeout
		}
	case operatorv1alpha1.OperationApply:
		if schema.Status.Plan == nil {
			return nil, fmt.Errorf("current plan is required before apply")
		}
		base["plan_fingerprint"] = schema.Status.Plan.Fingerprint
		base["plan_content_digest"] = schema.Status.Plan.ContentDigest
		base["coordination_digest"] = schema.Status.Plan.CoordinationDigest
		base["approval"] = schema.Status.Plan.Approval
		base["source_access"] = artifactAccessBinding(schema)
	default:
		return nil, fmt.Errorf("unsupported operation %q", operation)
	}
	return base, nil
}

func artifactAccessBinding(schema *operatorv1alpha1.PtahSchema) *operatorv1alpha1.SourceAccessBinding {
	if schema == nil {
		return nil
	}
	if access := sourcebinding.SchemaAccess(schema.Spec.Desired, schema.Status.Source); access != nil {
		return access
	}
	binding := &operatorv1alpha1.SourceAccessBinding{
		ResolvedReference: schema.Status.Source.ResolvedReference,
		Digest:            schema.Status.Source.Digest,
	}
	if schema.Spec.Desired.RegistryAuthFrom != nil {
		binding.RegistryAuthFrom = schema.Spec.Desired.RegistryAuthFrom.DeepCopy()
	}
	schema.Spec.Desired.Transport.DeepCopyInto(&binding.Transport)
	return binding
}

func currentPlanStatus(plan *operatorv1alpha1.PtahSchemaPlan) *operatorv1alpha1.CurrentPlanStatus {
	return &operatorv1alpha1.CurrentPlanStatus{
		Name: plan.Name, UID: plan.UID, Fingerprint: plan.Spec.Fingerprint, ContentDigest: plan.Spec.ContentDigest,
		ArtifactDigest: plan.Spec.ArtifactDigest, Source: plan.Spec.Source.DeepCopy(), CoordinationDigest: plan.Spec.CoordinationDigest,
		TargetIdentityDigest:   plan.Spec.TargetIdentityDigest,
		ActualStateFingerprint: plan.Spec.ActualStateFingerprint, DesiredStateFingerprint: plan.Spec.DesiredStateFingerprint,
		PolicyFingerprint: plan.Spec.PolicyFingerprint, VerificationPolicyUID: plan.Spec.VerificationPolicyUID,
		VerificationPolicyDigest: plan.Spec.VerificationPolicyDigest,
		ExecutionBindingID:       plan.Spec.ExecutionBindingID,
		ControllerImage:          plan.Spec.ControllerImage,
		ControllerRevision:       plan.Spec.ControllerRevision,
		ControllerStateVersion:   plan.Spec.ControllerStateVersion,
		PtahVersion:              plan.Spec.PtahVersion, ExecutorImage: plan.Spec.ExecutorImage, RunnerImage: plan.Spec.RunnerImage,
		RunnerProtocolVersion: plan.Spec.RunnerProtocolVersion, Destructive: plan.Spec.Destructive,
		PrivilegeChanges: slices.Clone(plan.Spec.PrivilegeChanges),
		StatementCount:   plan.Spec.StatementCount, CreatedAt: plan.CreationTimestamp,
	}
}

// planPrivilegeChanges carries the kinds the plan decoder read into the API
// type. The decoder's vocabulary and the CRD enum are the same list, which a
// test of the generated CRD holds them to.
// dispatcherRecord reads the manager that built and dispatched a harvested
// Job, from its Pod template. A Job's template cannot change after it is
// created, and the claim's admission snapshot digested it before dispatch, so
// what is read is what that manager wrote. A Job that is absent, or whose
// template records no complete identity, yields no record: the record is
// audit evidence, and its absence must not stop the harvest it belongs to.
func dispatcherRecord(job *batchv1.Job) *operatorv1alpha1.ManagerRecord {
	controllerImage, controllerRevision, runnerImage := workload.ManagerIdentityOf(job)
	if len(controllerImage) > 512 || !controllerImagePattern.MatchString(controllerImage) ||
		controllerstate.ValidateRevision(controllerRevision) != nil ||
		len(runnerImage) > 512 || !controllerImagePattern.MatchString(runnerImage) {
		return nil
	}
	return &operatorv1alpha1.ManagerRecord{
		ControllerImage:    controllerImage,
		ControllerRevision: controllerRevision,
		RunnerImage:        runnerImage,
	}
}

// runnerProtocolRefusal reports a runner that refused its Job because the Job
// was built for another runner protocol: a runner of this protocol that
// answered in its own frame, or a runner of another protocol that answered in
// the one document every protocol writes and reads the same way. Either way
// the runner started no executor, and the cause is the runner image the
// installation names rather than anything the resource asked for, so it is
// reported as that rather than as a failed operation.
func runnerProtocolRefusal(result runner.Result, parseErr error) error {
	if mismatch := (*runner.ProtocolMismatchError)(nil); errors.As(parseErr, &mismatch) {
		return mismatch
	}
	if parseErr == nil && result.Error != nil && result.Error.Code == runner.CodeRunnerProtocolMismatch {
		return fmt.Errorf("%w: %s", runner.ErrRunnerProtocolMismatch, bounded(result.Error.Message, 512))
	}
	return nil
}

// planReadingMatches decodes the stored plan bytes with this manager's
// classifier and refuses when the result differs from what the plan records:
// its dialect, whether it is destructive, which privileges it changes and how
// many statements it holds.
func planReadingMatches(schema *operatorv1alpha1.PtahSchema, plan *operatorv1alpha1.PtahSchemaPlan, content []byte) error {
	decoded, err := dataplane.DecodePlan(content, fingerprint.DatabaseEngineName(string(schema.Spec.Target.Engine)))
	if err != nil {
		return fmt.Errorf("this manager cannot read the stored plan: %w", err)
	}
	recorded := make([]string, 0, len(plan.Spec.PrivilegeChanges))
	for _, kind := range plan.Spec.PrivilegeChanges {
		recorded = append(recorded, string(kind))
	}
	switch {
	case decoded.Dialect != plan.Spec.Dialect:
		return fmt.Errorf("this manager reads the plan dialect as %q; the plan records %q", decoded.Dialect, plan.Spec.Dialect)
	case decoded.Destructive != plan.Spec.Destructive:
		return fmt.Errorf("this manager reads the plan as destructive=%t; the plan records destructive=%t",
			decoded.Destructive, plan.Spec.Destructive)
	case !slices.Equal(fingerprint.NormalizeSet(decoded.PrivilegeChanges), fingerprint.NormalizeSet(recorded)):
		return fmt.Errorf("this manager reads privilege changes %v; the plan records %v",
			fingerprint.NormalizeSet(decoded.PrivilegeChanges), fingerprint.NormalizeSet(recorded))
	case int64(len(decoded.Statements)) != int64(plan.Spec.StatementCount):
		return fmt.Errorf("this manager reads %d statements; the plan records %d", len(decoded.Statements), plan.Spec.StatementCount)
	}
	return nil
}

func planPrivilegeChanges(plan dataplane.PlanFile) []operatorv1alpha1.PrivilegeChange {
	if len(plan.PrivilegeChanges) == 0 {
		return nil
	}
	kinds := make([]operatorv1alpha1.PrivilegeChange, 0, len(plan.PrivilegeChanges))
	for _, kind := range plan.PrivilegeChanges {
		kinds = append(kinds, operatorv1alpha1.PrivilegeChange(kind))
	}
	return kinds
}

func appliedStatusFor(plan operatorv1alpha1.CurrentPlanStatus, now metav1.Time) *operatorv1alpha1.AppliedStatus {
	// The reference comes from the same snapshot as everything else here.
	// Reading it off status.plan instead would name whichever plan the
	// controller has reached by now, which is not the plan this record is about.
	return &operatorv1alpha1.AppliedStatus{
		ArtifactDigest:     plan.ArtifactDigest,
		Source:             plan.Source.DeepCopy(),
		PlanRef:            operatorv1alpha1.ImmutableObjectReference{Name: plan.Name, UID: plan.UID},
		PlanFingerprint:    plan.Fingerprint,
		CoordinationDigest: plan.CoordinationDigest, TargetIdentityDigest: plan.TargetIdentityDigest,
		ExecutionBindingID: plan.ExecutionBindingID,
		ControllerImage:    plan.ControllerImage,
		ControllerRevision: plan.ControllerRevision, ControllerStateVersion: plan.ControllerStateVersion,
		PtahVersion: plan.PtahVersion, ExecutorImage: plan.ExecutorImage, RunnerImage: plan.RunnerImage,
		RunnerProtocolVersion: plan.RunnerProtocolVersion, CompletedAt: now,
	}
}

func pendingMatchesCurrentSchema(schema *operatorv1alpha1.PtahSchema, pending *operatorv1alpha1.PendingObservationStatus) bool {
	if schema == nil || pending == nil || pending.ApplyGeneration != schema.Generation || !schemaSourceReady(schema) ||
		schema.Status.Source.Digest != pending.Source.Digest || schema.Status.Source.ResolvedReference != pending.Source.ResolvedReference ||
		schema.Status.Source.VerificationPolicyUID != pending.Plan.VerificationPolicyUID ||
		schema.Status.Source.VerificationPolicyDigest != pending.Plan.VerificationPolicyDigest ||
		!reflect.DeepEqual(databaseTargetBinding(schema.Spec.Target), pending.Target) ||
		!reflect.DeepEqual(artifactAccessBinding(schema), pending.Source.DeepCopy()) ||
		!reflect.DeepEqual(schema.Spec.Dev, pending.Dev) ||
		!reflect.DeepEqual(fingerprint.NormalizeSet(schema.Spec.Policy.Exclude), fingerprint.NormalizeSet(pending.Exclude)) ||
		!reflect.DeepEqual(fingerprint.NormalizeSet(schema.Spec.Policy.ProtectedTables),
			fingerprint.NormalizeSet(pending.ProtectedTables)) ||
		schema.Spec.Policy.DriftSeverity != pending.DriftSeverity ||
		schema.Spec.Execution.ConnectTimeout != pending.ConnectTimeout || schema.Spec.Policy.LockTimeout != pending.LockTimeout {
		return false
	}
	coordinationDigest, err := coordination.Digest(schema.Namespace, schema.Spec.Target)
	if err != nil || coordinationDigest != pending.CoordinationDigest {
		return false
	}
	policyDigest, err := policyFingerprint(schema)
	return err == nil && policyDigest == pending.Plan.PolicyFingerprint
}

func planDriftSummary(plan dataplane.PlanFile) (int32, string) {
	const maxInt32 = int32(^uint32(0) >> 1)
	count := int32(len(plan.Statements))
	if len(plan.Statements) > int(maxInt32) {
		count = maxInt32
	}
	rank := map[string]int{"safe": 1, "info": 2, "warning": 3, "error": 4, "destructive": 5}
	severity := "safe"
	for _, statement := range plan.Statements {
		candidate := strings.ToLower(statement.Severity)
		if rank[candidate] > rank[severity] {
			severity = candidate
		}
	}
	return count, severity
}

func approvalMatches(approval *operatorv1alpha1.PtahSchemaApproval, schema *operatorv1alpha1.PtahSchema, plan *operatorv1alpha1.PtahSchemaPlan) bool {
	if plan == nil || !sourcebinding.WrittenContract(plan.Spec.ContractVersion, plan.Spec.Source) {
		return false
	}
	return approvalMatchesPlanStatus(approval, schema, currentPlanStatus(plan))
}

// approvalMatchesPlanStatus reports whether an approval names exactly this
// schema's current plan: the schema by name and UID, the plan by name and UID,
// and the plan by its fingerprint. The fingerprint binds every input the plan
// was decided from and a plan is immutable, so nothing else about the plan is
// compared here: a plan computed under another artifact, state, policy or
// execution binding is another plan, with another fingerprint and another
// UID, and an approval that named this one does not name it.
func approvalMatchesPlanStatus(
	approval *operatorv1alpha1.PtahSchemaApproval,
	schema *operatorv1alpha1.PtahSchema,
	plan *operatorv1alpha1.CurrentPlanStatus,
) bool {
	return approval != nil && schema != nil && plan != nil &&
		approval.Spec.SchemaRef.Name == schema.Name && approval.Spec.SchemaRef.UID == schema.UID &&
		approval.Spec.PlanRef.Name == plan.Name && approval.Spec.PlanRef.UID == plan.UID &&
		approval.Spec.PlanFingerprint != "" && approval.Spec.PlanFingerprint == plan.Fingerprint &&
		!approval.Spec.ApprovedAt.IsZero() && approval.Spec.Approver.Username != "" && approval.Spec.MutationRequestUID != ""
}

func recordedApprovalMatches(recorded *operatorv1alpha1.ConsumedApprovalStatus, approval *operatorv1alpha1.PtahSchemaApproval) bool {
	return recorded.Name == approval.Name && recorded.UID == approval.UID &&
		recorded.ApprovedAt.Time.Equal(approval.Spec.ApprovedAt.Time) && reflect.DeepEqual(recorded.Approver, approval.Spec.Approver)
}

func planRequiresApproval(schema *operatorv1alpha1.PtahSchema, plan *operatorv1alpha1.PtahSchemaPlan) bool {
	return schema.Spec.Policy.Apply != operatorv1alpha1.ApplyPolicyAlways || plan.Spec.Destructive ||
		len(plan.Spec.PrivilegeChanges) > 0
}

// privilegesRequireApproval reports whether the privilege class is what stands
// between this plan and an unattended apply. Under any other policy the plan
// waits for a person anyway, and the reason says that instead.
func privilegesRequireApproval(schema *operatorv1alpha1.PtahSchema, plan *operatorv1alpha1.PtahSchemaPlan) bool {
	return schema.Spec.Policy.Apply == operatorv1alpha1.ApplyPolicyAlways && len(plan.Spec.PrivilegeChanges) > 0
}

// privilegeApprovalMessage names the kinds of authority the plan changes and
// nothing the statements say: no object, no role, no text.
func privilegeApprovalMessage(plan *operatorv1alpha1.PtahSchemaPlan) string {
	return "The plan changes privileges (" + privilegeKindList(plan.Spec.PrivilegeChanges) + "), which apply policy " +
		"Always applies only with an approval bound to this plan; read them with kubectl ptah plan"
}

func privilegeKindList(changes []operatorv1alpha1.PrivilegeChange) string {
	kinds := make([]string, 0, len(changes))
	for _, kind := range changes {
		kinds = append(kinds, string(kind))
	}
	return strings.Join(kinds, ", ")
}

// setPlanPolicyStatus records what the policy makes of the plan a Plan just
// published. A destructive plan the policy disallows is a refusal, and Blocked
// holds it; any other outcome ends the refusal of an earlier plan.
func setPlanPolicyStatus(schema *operatorv1alpha1.PtahSchema, plan *operatorv1alpha1.PtahSchemaPlan) {
	switch {
	case plan.Spec.Destructive && !schema.Spec.Policy.AllowDestructive:
		schema.Status.Phase = operatorv1alpha1.PhaseBlocked
		setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonDestructiveChangesDisabled, schemaDestructiveRefusalText)
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonPolicyBlocked, "Plan is blocked by destructive-change policy")
		blockSchema(schema, operatorv1alpha1.ReasonDestructiveChangesDisabled, schemaDestructiveRefusalText)
		return
	case schema.Spec.Policy.Apply == operatorv1alpha1.ApplyPolicyNever:
		schema.Status.Phase = operatorv1alpha1.PhaseBlocked
		setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonApplyDisabled, "Policy records plans but does not apply them")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonApplyDisabled, "Plan is ready but apply is disabled")
	case privilegesRequireApproval(schema, plan):
		schema.Status.Phase = operatorv1alpha1.PhaseAwaitingApproval
		setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionTrue, operatorv1alpha1.ReasonPrivilegeChanges, privilegeApprovalMessage(plan))
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonAwaitingApproval, "Plan is waiting for approval")
	case planRequiresApproval(schema, plan):
		schema.Status.Phase = operatorv1alpha1.PhaseAwaitingApproval
		setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionTrue, operatorv1alpha1.ReasonPlanReady, "An exact immutable plan is ready for approval")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonAwaitingApproval, "Plan is waiting for approval")
	default:
		schema.Status.Phase = operatorv1alpha1.PhaseReadyToApply
		setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonNotRequired, "Policy permits this plan without a separate approval: it destroys nothing and changes no privilege")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonApplyPending, "The exact plan is ready to apply automatically")
	}
	liftSchemaPlanRefusal(schema)
}

// PolicyFingerprint is the policy binding a plan records, exported for the
// end-to-end fixture that stands up a plan this controller must accept. A
// second spelling of it there would be a fixture that agrees with nothing.
func PolicyFingerprint(schema *operatorv1alpha1.PtahSchema) (string, error) {
	return policyFingerprint(schema)
}

func policyFingerprint(schema *operatorv1alpha1.PtahSchema) (string, error) {
	return fingerprint.DigestCanonicalJSON(struct {
		Engine           operatorv1alpha1.DatabaseEngine `json:"engine"`
		AllowDestructive bool                            `json:"allow_destructive"`
		DriftSeverity    string                          `json:"drift_severity"`
		Exclude          []string                        `json:"exclude"`
		ProtectedTables  []string                        `json:"protected_tables"`
		LockTimeout      string                          `json:"lock_timeout"`
		TransactionMode  string                          `json:"transaction_mode"`
		ConnectTimeout   string                          `json:"connect_timeout"`
	}{
		Engine: schema.Spec.Target.Engine, AllowDestructive: schema.Spec.Policy.AllowDestructive,
		DriftSeverity: schema.Spec.Policy.DriftSeverity,
		Exclude:       fingerprint.NormalizeSet(schema.Spec.Policy.Exclude),
		// The fence is part of the policy a published plan was computed under:
		// editing it makes a pending plan and its approval stale, which is the
		// point. A plan computed without a fence must not execute under one.
		ProtectedTables: fingerprint.NormalizeSet(schema.Spec.Policy.ProtectedTables),
		LockTimeout:     schema.Spec.Policy.LockTimeout.Duration.String(),
		TransactionMode: schema.Spec.Policy.TransactionMode, ConnectTimeout: schema.Spec.Execution.ConnectTimeout.Duration.String(),
	})
}

func interval(schema *operatorv1alpha1.PtahSchema) time.Duration {
	if schema.Spec.Interval.Duration > 0 {
		return schema.Spec.Interval.Duration
	}
	return defaultInterval
}

func failureRetry(schema *operatorv1alpha1.PtahSchema) time.Duration {
	if schema.Spec.Execution.FailureRetryInterval.Duration > 0 {
		return schema.Spec.Execution.FailureRetryInterval.Duration
	}
	return defaultFailureRetry
}

func leaseDuration(schema *operatorv1alpha1.PtahSchema) time.Duration {
	return applyWindow(schema) + time.Minute
}

// applyWindow is how long an Apply is authorized for: the window the claim
// stamps into dispatchNotAfter, the child's own context deadline, and the Job's
// deadline. The Lease above outlives it by a minute, so nothing can still be
// running when the realm has moved on. A schema Apply takes none of the grace a
// migration Apply Job does; workload.JobDeadlineGrace says why.
func applyWindow(schema *operatorv1alpha1.PtahSchema) time.Duration {
	deadline := schema.Spec.Execution.ActiveDeadlineSeconds
	if deadline <= 0 {
		deadline = 900
	}
	return time.Duration(deadline) * time.Second
}

func due(next *metav1.Time, now time.Time) bool { return next == nil || !now.Before(next.Time) }

func until(next *metav1.Time, now time.Time) time.Duration {
	if next == nil || !now.Before(next.Time) {
		return 0
	}
	return next.Sub(now)
}

func requeueAtDeadline(next *metav1.Time, now time.Time) ctrl.Result {
	remaining := until(next, now)
	if remaining <= 0 {
		return ctrl.Result{RequeueAfter: dueRequeue}
	}
	return ctrl.Result{RequeueAfter: remaining}
}

func jobTerminal(job *batchv1.Job) bool {
	return conditionTrue(job.Status.Conditions, batchv1.JobComplete) || conditionTrue(job.Status.Conditions, batchv1.JobFailed)
}

func jobSucceeded(job *batchv1.Job) bool {
	return conditionTrue(job.Status.Conditions, batchv1.JobComplete)
}

func conditionTrue(conditions []batchv1.JobCondition, conditionType batchv1.JobConditionType) bool {
	for _, condition := range conditions {
		if condition.Type == conditionType && condition.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func ownedByUID(references []metav1.OwnerReference, uid types.UID) bool {
	for _, reference := range references {
		if reference.UID == uid {
			return true
		}
	}
	return false
}

func exactControllerOwner(
	references []metav1.OwnerReference,
	apiVersion, kind, name string,
	uid types.UID,
) bool {
	if len(references) != 1 {
		return false
	}
	reference := references[0]
	return reference.APIVersion == apiVersion && reference.Kind == kind && reference.Name == name && reference.UID == uid &&
		reference.Controller != nil && *reference.Controller && reference.BlockOwnerDeletion != nil && *reference.BlockOwnerDeletion
}

// validateJobIntent holds a Job the controller read back to the Job the
// schema's active claim builds, by the rule the controller-write webhook
// applied when the Job was created.
func validateJobIntent(actual, expected *batchv1.Job, schema *operatorv1alpha1.PtahSchema) error {
	if schema == nil {
		return fmt.Errorf("no schema claims the Job")
	}
	return jobclaim.Match(actual, builtSchemaJobClaim(schema, schema.Status.ActiveOperation, expected))
}

// builtSchemaJobClaim is the claim operation makes on a Job the controller
// reads back, held to the Job the claim builds under the binding in force.
func builtSchemaJobClaim(
	schema *operatorv1alpha1.PtahSchema,
	operation *operatorv1alpha1.ActiveOperationStatus,
	expected *batchv1.Job,
) jobclaim.Claim {
	claim := jobclaim.SchemaOperation(schema, operation)
	claim.Binding = schema.Status.ExecutionBinding
	claim.Built, claim.Stored = expected, true
	return claim
}

func validatePodIntent(pod *corev1.Pod, job *batchv1.Job, snapshot *operatorv1alpha1.PodAdmissionSnapshot) error {
	return podintent.ValidateStoredPod(pod, job, snapshot)
}

func setCondition(schema *operatorv1alpha1.PtahSchema, conditionType string, status metav1.ConditionStatus, reason operatorv1alpha1.ConditionReason, message string) {
	meta.SetStatusCondition(&schema.Status.Conditions, metav1.Condition{
		Type: conditionType, Status: status, Reason: string(reason), Message: bounded(message, 1024),
		ObservedGeneration: schema.Generation, LastTransitionTime: metav1.Now(),
	})
}

// refreshWording names what a refresh reads: the OCI reference, the Git ref,
// the HTTPS download or the S3 object. An OCI source keeps the words it
// always had.
func refreshWording(schema *operatorv1alpha1.PtahSchema, oci, git, https, s3 string) string {
	switch {
	case schema.Spec.Desired.Git != nil:
		return git
	case schema.Spec.Desired.HTTPS != nil:
		return https
	case schema.Spec.Desired.S3 != nil:
		return s3
	default:
		return oci
	}
}

func markSourceRefreshPending(schema *operatorv1alpha1.PtahSchema) {
	if !schemaSourceResolved(schema) {
		return
	}
	setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionUnknown, operatorv1alpha1.ReasonRefreshing, refreshWording(schema, "Refreshing the requested OCI reference; the retained digest remains historical evidence",
		"Refreshing the Git ref; the retained commit remains historical evidence",
		"Downloading the HTTPS source again; the retained content digest remains historical evidence",
		"Reading the S3 object again; the retained content digest remains historical evidence"))
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionUnknown, operatorv1alpha1.ReasonSourceRefreshPending, "Plan currentness is unknown until source refresh and read-only reconciliation complete")
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonSourceRefreshPending, "Convergence is unknown until source refresh and read-only reconciliation complete")
}

func markSourceRefreshFailed(schema *operatorv1alpha1.PtahSchema) {
	if !schemaSourceResolved(schema) {
		setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionFalse, operatorv1alpha1.ReasonResolveFailed, refreshWording(schema, "The requested OCI reference could not be resolved", "The Git ref could not be resolved",
			"The HTTPS download could not be read", "The S3 object could not be read"))
		setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonSourceUnresolved, refreshWording(schema, "No plan can be prepared until the requested OCI reference resolves",
			"No plan can be prepared until the Git ref resolves", "No plan can be prepared until the HTTPS download is read",
			"No plan can be prepared until the S3 object is read"))
		setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonSourceResolutionUnknown, "Convergence cannot be determined without a resolved source")
		return
	}
	setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionUnknown, operatorv1alpha1.ReasonRefreshFailed, refreshWording(schema, "The requested OCI reference could not be refreshed; the retained digest remains historical evidence",
		"The Git ref could not be resolved again; the retained commit remains historical evidence",
		"The HTTPS download could not be read again; the retained content digest remains historical evidence",
		"The S3 object could not be read again; the retained content digest remains historical evidence"))
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionUnknown, operatorv1alpha1.ReasonSourceFreshnessUnknown, "Plan currentness is unknown because source freshness could not be established")
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonSourceFreshnessUnknown, "Convergence is unknown because source freshness could not be established")
}

func markSourceRefreshSuspended(schema *operatorv1alpha1.PtahSchema) {
	if !schemaSourceResolved(schema) {
		return
	}
	setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionUnknown, operatorv1alpha1.ReasonRefreshSuspended, "Source refresh was suspended before dispatch; the retained digest remains historical evidence")
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionUnknown, operatorv1alpha1.ReasonSourceFreshnessUnknown, "Plan currentness is unknown because source refresh was suspended")
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonSourceFreshnessUnknown, "Convergence is unknown because source refresh was suspended")
}

func markExecutionBindingRefreshRequired(schema *operatorv1alpha1.PtahSchema) {
	schema.Status.Source.Verified = false
	schema.Status.Source.VerifiedAt = nil
	setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionUnknown, operatorv1alpha1.ReasonExecutionBindingChanged, "The retained digest must be refreshed under the current execution binding")
	setCondition(schema, operatorv1alpha1.ConditionArtifactVerified, metav1.ConditionUnknown, operatorv1alpha1.ReasonExecutionBindingChanged, "The retained verification is historical evidence from the previous execution binding")
	setCondition(schema, operatorv1alpha1.ConditionDatabaseReachable, metav1.ConditionUnknown, operatorv1alpha1.ReasonExecutionBindingChanged, "The retained target observation is historical evidence from the previous execution binding")
	setCondition(schema, operatorv1alpha1.ConditionDriftDetected, metav1.ConditionUnknown, operatorv1alpha1.ReasonExecutionBindingChanged, "Managed drift must be observed and planned under the current execution binding")
	setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, operatorv1alpha1.ReasonExecutionBindingChanged, "The previous plan is not valid under the current execution binding")
	setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionFalse, operatorv1alpha1.ReasonExecutionBindingChanged, "Any approval for the previous execution binding is stale")
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, operatorv1alpha1.ReasonExecutionBindingChanged, "Convergence must be verified under the current execution binding")
	setCondition(schema, operatorv1alpha1.ConditionApplying, metav1.ConditionFalse, operatorv1alpha1.ReasonExecutionBindingChanged, "No Apply operation is authorized under the previous execution binding")
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, operatorv1alpha1.ReasonExecutionBindingChanged, "A complete read-only reconciliation is required under the current execution binding")
}

// reconciliationIncomplete is what setFailure writes on Ready, with the
// failure's reason. ReconciliationFailed carries the failure itself.
const reconciliationIncomplete = "Reconciliation did not complete"

// setFailure records why an operation failed. reason answers whether the
// operation failed, and DatabaseReachable answers whether the target could be
// opened, so a failure that names a kind moves the second in the same write.
func setFailure(schema *operatorv1alpha1.PtahSchema, reason operatorv1alpha1.ConditionReason, failure error) {
	setCondition(schema, operatorv1alpha1.ConditionReconciliationFailed, metav1.ConditionTrue, reason, bounded(failure.Error(), 1024))
	setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, reason, reconciliationIncomplete)
	if unreached, message, named := databaseUnreached(failure); named {
		setCondition(schema, operatorv1alpha1.ConditionDatabaseReachable, metav1.ConditionFalse, unreached, message)
	}
}

// setSchemaTargetObserved records an Observe or a Plan that read the target.
func setSchemaTargetObserved(schema *operatorv1alpha1.PtahSchema) {
	setCondition(schema, operatorv1alpha1.ConditionDatabaseReachable, metav1.ConditionTrue, operatorv1alpha1.ReasonObserved, "Database schema was observed")
}

func clearFailure(schema *operatorv1alpha1.PtahSchema) {
	setCondition(schema, operatorv1alpha1.ConditionReconciliationFailed, metav1.ConditionFalse, operatorv1alpha1.ReasonSucceeded, "The latest operation completed")
}

func bounded(value string, limit int) string {
	value = strings.ToValidUTF8(value, "�")
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit] + "..."
}

func ptrTime(value metav1.Time) *metav1.Time { return &value }
func ptr[T any](value T) *T                  { return &value }

// unaccountedSchemaJobReason and retriedSchemaJobReason word what the verdict
// found, for a reader of the condition rather than for the decision.
func unaccountedSchemaJobReason(cause mutationlifecycle.JobCause) string {
	if cause == mutationlifecycle.CauseDisowned {
		return "dispatched Apply Job lost schema ownership"
	}
	return "dispatched Apply Job was replaced"
}

func retriedSchemaJobReason(cause mutationlifecycle.JobCause) string {
	if cause == mutationlifecycle.CauseDisowned {
		return "active Job is not owned by the schema UID"
	}
	return "active Job was replaced"
}

// reportPodAdmission writes the refusal condition for a schema whose Job has
// no Pod, or whose Apply has a Pod the operator cannot account for, or
// restores the in-progress condition once that no longer holds. Ready is the
// condition it moves: the operation is still claimed and still in flight, and
// Ready=False with this reason is what tells the reader why nothing happens.
func (r *SchemaReconciler) reportPodAdmission(
	ctx context.Context,
	schema *operatorv1alpha1.PtahSchema,
	job *batchv1.Job,
) error {
	operation := schema.Status.ActiveOperation
	if operation == nil {
		return nil
	}
	change, err := judgePodAdmission(ctx, r.directReader(), job, r.now(),
		meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionReady), schemaOperation(operation).Mutating)
	if err != nil || !change.changed {
		return err
	}
	before := schema.DeepCopy()
	if change.reported {
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, change.reason, change.message)
	} else {
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse,
			operatorv1alpha1.ReasonOperationInProgress, fmt.Sprintf("%s operation is in progress", operation.Type))
	}
	if err := r.patchStatus(ctx, before, schema); err != nil {
		return err
	}
	switch {
	case !change.reported:
	case change.reason == operatorv1alpha1.ReasonPodConfigurationError:
		r.event(schema, corev1.EventTypeWarning, "PodConfigurationError", "%s", change.message)
	case change.reason == operatorv1alpha1.ReasonPodImagePullError:
		r.event(schema, corev1.EventTypeWarning, "PodImagePullError", "%s", change.message)
	case change.reason == operatorv1alpha1.ReasonPodContainerCreateError:
		r.event(schema, corev1.EventTypeWarning, "PodContainerCreateError", "%s", change.message)
	case change.reason == operatorv1alpha1.ReasonApplyUnaccounted:
		r.event(schema, corev1.EventTypeWarning, "ApplyUnaccounted", "%s", change.message)
	default:
		r.event(schema, corev1.EventTypeWarning, "PodAdmissionRefused", "%s", change.message)
	}
	return nil
}
