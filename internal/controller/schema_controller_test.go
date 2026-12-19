package controller

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/mutationlifecycle"
	"github.com/stokaro/ptah-operator/internal/planseal"
	"github.com/stokaro/ptah-operator/internal/podintent"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/targetlock"
	"github.com/stokaro/ptah-operator/internal/workload"
)

const (
	testDigest                       = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testCoordinationKey              = "team-a/app-database"
	testLeaseEpoch                   = "v1-11111111111111111111111111111111"
	testLeaseEpochOther              = "v1-22222222222222222222222222222222"
	testExecutionBindingID           = "v1-33333333333333333333333333333333"
	testControllerImage              = "example.invalid/manager@sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
	testControllerRevision           = "controller-test-revision"
	testRunnerImage                  = "example.invalid/operator@" + testDigest
	testControllerStateVersion int32 = 1
	testPolicyUID                    = types.UID("verification-policy-v1-uid")
)

var testCoordinationDigest = mustTestCoordinationDigest()

type fakeJobs struct{}

type attemptNamedJobs struct{ fakeJobs }

type changedTemplateJobs struct{ fakeJobs }

type failingBuildJobs struct{ fakeJobs }

type executionBindingJobs struct {
	fakeJobs
	ptahVersion            string
	executorImage          string
	runnerImage            string
	protocol               int32
	controllerImage        string
	controllerRevision     string
	controllerStateVersion int32
}

func (changedTemplateJobs) Build(
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
	plan *operatorv1alpha1.PtahSchemaPlan,
) (*batchv1.Job, error) {
	job, err := (fakeJobs{}).Build(schema, operation, plan)
	if err != nil {
		return nil, err
	}
	if job.Spec.Template.Annotations == nil {
		job.Spec.Template.Annotations = map[string]string{}
	}
	job.Spec.Template.Annotations["operator.ptah.run/rebuilt-template"] = "changed"
	return job, nil
}

// unstableTemplateJobs builds a different Pod template every time it is asked,
// which no real builder may do. It is what a snapshot refresh has to survive
// without refreshing forever.
type unstableTemplateJobs struct {
	fakeJobs
	builds *atomic.Int64
}

func (jobs unstableTemplateJobs) Build(
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
	plan *operatorv1alpha1.PtahSchemaPlan,
) (*batchv1.Job, error) {
	job, err := (fakeJobs{}).Build(schema, operation, plan)
	if err != nil {
		return nil, err
	}
	if job.Spec.Template.Annotations == nil {
		job.Spec.Template.Annotations = map[string]string{}
	}
	job.Spec.Template.Annotations["operator.ptah.run/build"] = strconv.FormatInt(jobs.builds.Add(1), 10)
	return job, nil
}

func (failingBuildJobs) Build(
	*operatorv1alpha1.PtahSchema,
	operatorv1alpha1.ActiveOperationStatus,
	*operatorv1alpha1.PtahSchemaPlan,
) (*batchv1.Job, error) {
	return nil, errors.New("injected Job build failure")
}

func (fakeJobs) NameFor(_ *operatorv1alpha1.PtahSchema, operation operatorv1alpha1.ActiveOperationStatus) (string, error) {
	return "ptah-" + strings.ToLower(string(operation.Type)) + "-test", nil
}

func (fakeJobs) NameForMigration(
	migration *operatorv1alpha1.PtahMigration,
	operation operatorv1alpha1.MigrationOperationStatus,
) (string, error) {
	return workload.NameForMigration(migration, operation)
}

func (fakeJobs) BuildMigration(
	migration *operatorv1alpha1.PtahMigration,
	operation operatorv1alpha1.MigrationOperationStatus,
	_ *operatorv1alpha1.PtahMigrationPlan,
) (*batchv1.Job, error) {
	annotations := map[string]string{workload.AnnotationExecutionBindingID: operation.ExecutionBindingID}
	if operation.AdmissionSnapshot != nil {
		annotations[workload.AnnotationAdmissionSnapshotDigest] = operation.AdmissionSnapshot.Digest
	}
	controller := true
	blockDeletion := true
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Namespace: migration.Namespace, Name: operation.JobName,
		Annotations: annotations,
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: operatorv1alpha1.GroupVersion.String(), Kind: "PtahMigration",
			Name: migration.Name, UID: migration.UID,
			Controller: &controller, BlockOwnerDeletion: &blockDeletion,
		}},
	}, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: annotations}}}}, nil
}

func (attemptNamedJobs) NameFor(
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
) (string, error) {
	return workload.NameFor(schema, operation)
}

func (fakeJobs) Build(schema *operatorv1alpha1.PtahSchema, operation operatorv1alpha1.ActiveOperationStatus, _ *operatorv1alpha1.PtahSchemaPlan) (*batchv1.Job, error) {
	annotations := map[string]string{workload.AnnotationExecutionBindingID: operation.ExecutionBindingID}
	if operation.AdmissionSnapshot != nil {
		annotations[workload.AnnotationAdmissionSnapshotDigest] = operation.AdmissionSnapshot.Digest
	}
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: annotations}}
	// Matches terminalWorkload's container exactly: CarrySealedPlanKey
	// requires a container carrying this env var on the rebuild it is asked
	// to overwrite, the same way a real Plan Job's rebuild always has one to
	// overwrite.
	template.Spec.Containers = testPlanSealKeyContainers(operation.Type)
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Namespace: schema.Namespace, Name: operation.JobName,
		Annotations:     annotations,
		OwnerReferences: []metav1.OwnerReference{schemaControllerReference(schema)},
	}, Spec: batchv1.JobSpec{Template: template}}, nil
}

// BuildUnderBinding builds what Build builds: the fake writes no executor or
// Ptah version into its Jobs, so there is nothing to rebind.
func (jobs fakeJobs) BuildUnderBinding(
	_ *operatorv1alpha1.ExecutionBindingStatus,
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
	plan *operatorv1alpha1.PtahSchemaPlan,
) (*batchv1.Job, error) {
	return jobs.Build(schema, operation, plan)
}

// BuildMigrationUnderBinding builds what BuildMigration builds, for the same
// reason.
func (jobs fakeJobs) BuildMigrationUnderBinding(
	_ *operatorv1alpha1.ExecutionBindingStatus,
	migration *operatorv1alpha1.PtahMigration,
	operation operatorv1alpha1.MigrationOperationStatus,
	plan *operatorv1alpha1.PtahMigrationPlan,
) (*batchv1.Job, error) {
	return jobs.BuildMigration(migration, operation, plan)
}

func (fakeJobs) ExecutionBinding() (int32, string, string, int32) {
	return testControllerStateVersion, "v0.3.0", "example.invalid/ptah@" + testDigest, int32(runner.ProtocolVersion)
}

func (fakeJobs) ManagerIdentity() (string, string, string) {
	return testControllerImage, testControllerRevision, testRunnerImage
}

func (jobs executionBindingJobs) ExecutionBinding() (int32, string, string, int32) {
	return stateVersionOrDefault(jobs.controllerStateVersion), jobs.ptahVersion, jobs.executorImage, jobs.protocol
}

func (jobs executionBindingJobs) ManagerIdentity() (string, string, string) {
	runnerImage := jobs.runnerImage
	if runnerImage == "" {
		runnerImage = testRunnerImage
	}
	return controllerImageOrDefault(jobs.controllerImage), revisionOrDefault(jobs.controllerRevision), runnerImage
}

func (jobs executionBindingJobs) Build(
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
	plan *operatorv1alpha1.PtahSchemaPlan,
) (*batchv1.Job, error) {
	// The real builder refuses a plan under another execution binding and
	// takes no notice of the manager that published it.
	if operation.Type == operatorv1alpha1.OperationApply && plan != nil &&
		(plan.Spec.ControllerStateVersion != stateVersionOrDefault(jobs.controllerStateVersion) ||
			plan.Spec.PtahVersion != jobs.ptahVersion || plan.Spec.ExecutorImage != jobs.executorImage ||
			plan.Spec.RunnerProtocolVersion != jobs.protocol) {
		return nil, errors.New("plan execution binding does not match the Job builder")
	}
	return (fakeJobs{}).Build(schema, operation, plan)
}

// BuildUnderBinding refuses what the real builder refuses under binding: a
// binding of another controller-state version or runner protocol, and a plan
// of another binding.
func (jobs executionBindingJobs) BuildUnderBinding(
	binding *operatorv1alpha1.ExecutionBindingStatus,
	schema *operatorv1alpha1.PtahSchema,
	operation operatorv1alpha1.ActiveOperationStatus,
	plan *operatorv1alpha1.PtahSchemaPlan,
) (*batchv1.Job, error) {
	if binding == nil || binding.ControllerStateVersion != stateVersionOrDefault(jobs.controllerStateVersion) ||
		binding.RunnerProtocolVersion != jobs.protocol {
		return nil, errors.New("execution binding is not one the Job builder can rebuild under")
	}
	rebound := jobs
	rebound.ptahVersion, rebound.executorImage = binding.PtahVersion, binding.ExecutorImage
	return rebound.Build(schema, operation, plan)
}

func controllerImageOrDefault(image string) string {
	if image == "" {
		return testControllerImage
	}
	return image
}

func revisionOrDefault(revision string) string {
	if revision == "" {
		return testControllerRevision
	}
	return revision
}

func stateVersionOrDefault(version int32) int32 {
	if version == 0 {
		return testControllerStateVersion
	}
	return version
}

type staticLogs struct{ content []byte }

func (l staticLogs) Read(context.Context, string, string, string) ([]byte, error) {
	return append([]byte(nil), l.content...), nil
}

type failFirstJobCleanupPatchClient struct {
	client.Client
	failed bool
}

type futureStateOnSecondSchemaGetReader struct {
	client.Reader
	writer     client.Client
	key        client.ObjectKey
	schemaGets int
	injected   *operatorv1alpha1.PtahSchema
}

func (r *futureStateOnSecondSchemaGetReader) Get(
	ctx context.Context,
	key client.ObjectKey,
	object client.Object,
	options ...client.GetOption,
) error {
	if _, isSchema := object.(*operatorv1alpha1.PtahSchema); isSchema && key == r.key {
		r.schemaGets++
		if r.schemaGets == 2 {
			latest := &operatorv1alpha1.PtahSchema{}
			if err := r.Reader.Get(ctx, key, latest, options...); err != nil {
				return err
			}
			latest.Status.ExecutionBinding.ControllerStateVersion = testControllerStateVersion + 1
			latest.Status.Phase = operatorv1alpha1.PhaseApplying
			latest.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
				Type: operatorv1alpha1.OperationApply, ID: "future-apply",
				JobName: "future-apply", JobUID: "future-job-uid", DispatchStarted: true,
			}
			if err := r.writer.Status().Update(ctx, latest); err != nil {
				return err
			}
			r.injected = latest.DeepCopy()
		}
	}
	return r.Reader.Get(ctx, key, object, options...)
}

func (c *failFirstJobCleanupPatchClient) Patch(
	ctx context.Context,
	object client.Object,
	patch client.Patch,
	options ...client.PatchOption,
) error {
	if job, ok := object.(*batchv1.Job); ok && job.Spec.TTLSecondsAfterFinished != nil && !c.failed {
		c.failed = true
		return errors.New("injected Job cleanup patch failure")
	}
	return c.Client.Patch(ctx, object, patch, options...)
}

func TestSetupRejectsInvalidLockNamespace(t *testing.T) {
	t.Parallel()

	reconciler := &SchemaReconciler{LockNamespace: ""}
	if err := reconciler.SetupWithManager(nil); err == nil {
		t.Fatal("SetupWithManager() accepted an empty target lock namespace")
	}
}

func TestPendingSchemaClaimsResolveBeforeCreatingJob(t *testing.T) {
	t.Parallel()
	schema := schemaFixture()
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter != statusPatchRequeue {
		t.Fatalf("Reconcile() result = %#v, want the next pass after %s", result, statusPatchRequeue)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.ActiveOperation == nil || actual.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve {
		t.Fatalf("active operation = %#v, want Resolve", actual.Status.ActiveOperation)
	}
	if actual.Status.Phase != operatorv1alpha1.PhaseResolving {
		t.Fatalf("phase = %s, want Resolving", actual.Status.Phase)
	}
	if !contains(actual.Finalizers, activeOperationFinalizer) {
		t.Fatal("operation claim lacks deletion-safe finalizer")
	}
	jobs := &batchv1.JobList{}
	if err := api.List(context.Background(), jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatal("claim reconciliation created a Job before persisting status")
	}
}

func TestInitialExecutionBindingIsDurableBeforeOperationClaim(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Status = operatorv1alpha1.PtahSchemaStatus{}
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}

	result, err := reconciler.Reconcile(context.Background(), request)
	if err != nil {
		t.Fatalf("persist initial execution binding: %v", err)
	}
	if result.RequeueAfter != statusPatchRequeue {
		t.Fatalf("initial execution-binding result = %#v, want the next pass after %s", result, statusPatchRequeue)
	}
	bound := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), bound); err != nil {
		t.Fatal(err)
	}
	if bound.Status.ExecutionBinding == nil || !validExecutionBindingID(bound.Status.ExecutionBinding.Epoch) ||
		bound.Status.ExecutionBinding.ControllerStateVersion != testControllerStateVersion ||
		bound.Status.ActiveOperation != nil || len(bound.Finalizers) != 0 {
		t.Fatalf("initial execution binding was not isolated from the operation claim: %#v", bound)
	}
	epoch := bound.Status.ExecutionBinding.Epoch

	restarted := *reconciler
	if _, err := restarted.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("claim operation after restart: %v", err)
	}
	claimed := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.Status.ExecutionBinding == nil || claimed.Status.ExecutionBinding.Epoch != epoch ||
		claimed.Status.ActiveOperation == nil || claimed.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
		claimed.Status.ActiveOperation.ExecutionBindingID != epoch {
		t.Fatalf("restart did not reuse the durable epoch for Resolve: %#v", claimed.Status)
	}
}

func TestUnsupportedEnginePersistsExplicitStatusWithoutCreatingWork(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Spec.Target.Engine = "SQLite"
	schema.Generation++
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}

	result, err := reconciler.Reconcile(context.Background(), request)
	if err != nil {
		t.Fatalf("reconcile unsupported engine: %v", err)
	}
	if result.RequeueAfter != statusPatchRequeue {
		t.Fatalf("unsupported-engine fence result = %#v, want the next pass after %s", result, statusPatchRequeue)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, actual); err != nil {
		t.Fatal(err)
	}
	engine := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionEngineSupported)
	ready := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionReady)
	if actual.Status.Phase != operatorv1alpha1.PhaseBlocked ||
		actual.Status.ObservedGeneration != actual.Generation ||
		actual.Status.ActiveOperation != nil || actual.Status.Plan != nil ||
		engine == nil || engine.Status != metav1.ConditionFalse ||
		engine.Reason != string(operatorv1alpha1.ReasonUnsupportedEngine) ||
		engine.ObservedGeneration != actual.Generation ||
		ready == nil || ready.Status != metav1.ConditionFalse ||
		ready.Reason != string(operatorv1alpha1.ReasonUnsupportedEngine) ||
		ready.ObservedGeneration != actual.Generation {
		t.Fatalf("unsupported-engine status = %#v", actual.Status)
	}
	if len(actual.Finalizers) != 0 {
		t.Fatalf("unsupported engine acquired operation finalizers: %#v", actual.Finalizers)
	}
	assertNoSchemaWork(t, api, actual)

	result, err = reconciler.Reconcile(context.Background(), request)
	if err != nil {
		t.Fatalf("reconcile stable unsupported engine: %v", err)
	}
	if result.RequeueAfter != 0 {
		t.Fatalf("stable unsupported-engine result = %#v, want event-driven wait", result)
	}
	assertNoSchemaWork(t, api, actual)
}

func TestUnsupportedEngineFencesApprovalThenResumesWithFreshResolution(t *testing.T) {
	t.Parallel()

	schema, plan, approval, policyConfig := safetyApprovalFixture(t)
	schema.Spec.Target.Engine = "SQLite"
	schema.Generation++
	reconciler, api := fakeReconciler(t, staticLogs{}, schema, plan, approval, policyConfig)
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("persist unsupported-engine approval fence: %v", err)
	}
	fenced := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, fenced); err != nil {
		t.Fatal(err)
	}
	if fenced.Status.Plan == nil || fenced.Status.Phase != operatorv1alpha1.PhaseBlocked ||
		!conditionMatches(
			fenced.Status.Conditions,
			operatorv1alpha1.ConditionApprovalRequired,
			metav1.ConditionFalse,
			operatorv1alpha1.ReasonUnsupportedEngine,
		) {
		t.Fatalf("unsupported engine did not close approval admission before cleanup: %#v", fenced.Status)
	}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("retire approval for unsupported engine: %v", err)
	}
	staleApproval := &operatorv1alpha1.PtahSchemaApproval{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(approval), staleApproval); err != nil {
		t.Fatal(err)
	}
	if !conditionMatches(
		staleApproval.Status.Conditions,
		operatorv1alpha1.ConditionApprovalStale,
		metav1.ConditionTrue,
		operatorv1alpha1.ReasonUnsupportedEngine,
	) || !conditionMatches(
		staleApproval.Status.Conditions,
		operatorv1alpha1.ConditionApprovalAccepted,
		metav1.ConditionFalse,
		operatorv1alpha1.ReasonUnsupportedEngine,
	) {
		t.Fatalf("unsupported engine did not retire matching approval: %#v", staleApproval.Status)
	}
	cleanupPending := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, cleanupPending); err != nil {
		t.Fatal(err)
	}
	if cleanupPending.Status.Plan == nil {
		t.Fatal("unsupported engine cleared the plan identity before bounded approval cleanup completed")
	}
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("clear retired plan for unsupported engine: %v", err)
	}
	retired := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, retired); err != nil {
		t.Fatal(err)
	}
	if retired.Status.Plan != nil || retired.Status.ActiveOperation != nil {
		t.Fatalf("unsupported engine retained executable state: %#v", retired.Status)
	}
	assertNoSchemaJobs(t, api, retired)

	lateApproval := approval.DeepCopy()
	lateApproval.Name = "late-old-plan-approval"
	lateApproval.UID = "late-old-plan-approval-uid"
	lateApproval.ResourceVersion = ""
	lateApproval.Status = operatorv1alpha1.PtahSchemaApprovalStatus{}
	if err := api.Create(context.Background(), lateApproval); err != nil {
		t.Fatalf("create approval that crossed the engine fence: %v", err)
	}
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("retire approval committed after plan cleanup: %v", err)
	}
	staleLateApproval := &operatorv1alpha1.PtahSchemaApproval{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(lateApproval), staleLateApproval); err != nil {
		t.Fatal(err)
	}
	if !conditionMatches(
		staleLateApproval.Status.Conditions,
		operatorv1alpha1.ConditionApprovalStale,
		metav1.ConditionTrue,
		operatorv1alpha1.ReasonUnsupportedEngine,
	) {
		t.Fatalf("late old-plan approval was not retired without a plan pointer: %#v", staleLateApproval.Status)
	}
	if err := api.Get(context.Background(), request.NamespacedName, retired); err != nil {
		t.Fatal(err)
	}

	retired.Spec.Target.Engine = operatorv1alpha1.DatabaseEngineMySQL
	retired.Generation++
	if err := api.Update(context.Background(), retired); err != nil {
		t.Fatalf("restore a supported engine: %v", err)
	}
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("persist restored engine support: %v", err)
	}
	restored := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, restored); err != nil {
		t.Fatal(err)
	}
	if restored.Status.ActiveOperation != nil || !conditionMatches(
		restored.Status.Conditions,
		operatorv1alpha1.ConditionEngineSupported,
		metav1.ConditionTrue,
		operatorv1alpha1.ReasonSupportedEngine,
	) {
		t.Fatalf("restored engine support was not a durable boundary: %#v", restored.Status)
	}
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("start fresh reconciliation after restoring engine support: %v", err)
	}
	refreshing := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, refreshing); err != nil {
		t.Fatal(err)
	}
	if refreshing.Status.ActiveOperation == nil ||
		refreshing.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
		refreshing.Status.Plan != nil {
		t.Fatalf("restored engine did not restart from Resolve: %#v", refreshing.Status)
	}
	assertNoSchemaJobs(t, api, refreshing)
}

func TestUnsupportedEngineCannotDispatchClaimedApply(t *testing.T) {
	t.Parallel()

	schema, plan, approval, policyConfig := safetyApprovalFixture(t)
	schema.Status.Plan.Approval = &operatorv1alpha1.ConsumedApprovalStatus{
		Name: approval.Name, UID: approval.UID,
		Approver: approval.Spec.Approver, ApprovedAt: approval.Spec.ApprovedAt,
	}
	schema.Status.Phase = operatorv1alpha1.PhaseApplying
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationApply, ID: "claimed-apply", JobName: "claimed-apply-job",
		StartedAt: metav1.NewTime(time.Date(2026, 8, 30, 11, 59, 0, 0, time.UTC)), Attempt: 1,
	}
	controllerutil.AddFinalizer(schema, activeOperationFinalizer)
	bindActiveInput(t, schema)
	reconciler, api := fakeReconciler(t, staticLogs{}, schema, plan, approval, policyConfig)
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}

	changed := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, changed); err != nil {
		t.Fatal(err)
	}
	changed.Spec.Target.Engine = "SQLite"
	changed.Generation++
	if err := api.Update(context.Background(), changed); err != nil {
		t.Fatalf("change target engine after Apply claim: %v", err)
	}
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("retire Apply claim after engine change: %v", err)
	}
	retired := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, retired); err != nil {
		t.Fatal(err)
	}
	if retired.Status.ActiveOperation != nil || retired.Status.Plan != nil {
		t.Fatalf("engine change retained an undispatched Apply authorization: %#v", retired.Status)
	}
	assertNoSchemaJobs(t, api, retired)
	staleApproval := &operatorv1alpha1.PtahSchemaApproval{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(approval), staleApproval); err != nil {
		t.Fatal(err)
	}
	if !conditionMatches(
		staleApproval.Status.Conditions,
		operatorv1alpha1.ConditionApprovalStale,
		metav1.ConditionTrue,
		operatorv1alpha1.ReasonPlanNoLongerCurrent,
	) {
		t.Fatalf("engine change retained a dispatchable approval: %#v", staleApproval.Status)
	}
}

func TestStoredExecutionBindingWithoutControllerStateFailsClosed(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	oldEpoch := schema.Status.ExecutionBinding.Epoch
	schema.Status.ExecutionBinding.ControllerStateVersion = 0
	schema.Status.Phase = operatorv1alpha1.PhaseInSync
	schema.Status.Source.Verified = true
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("fence execution binding without controller state: %v", err)
	}
	fenced := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, fenced); err != nil {
		t.Fatal(err)
	}
	if fenced.Status.ExecutionBinding == nil || fenced.Status.ExecutionBinding.Epoch == oldEpoch ||
		fenced.Status.ExecutionBinding.ControllerStateVersion != testControllerStateVersion ||
		fenced.Status.ActiveOperation != nil || fenced.Status.Phase != operatorv1alpha1.PhasePending ||
		fenced.Status.Source.Verified {
		t.Fatalf("execution binding without controller state was not fenced before work: %#v", fenced.Status)
	}

	restarted := *reconciler
	if _, err := restarted.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("start fresh read-only chain: %v", err)
	}
	refreshing := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), request.NamespacedName, refreshing); err != nil {
		t.Fatal(err)
	}
	if refreshing.Status.ActiveOperation == nil ||
		refreshing.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
		refreshing.Status.ActiveOperation.ExecutionBindingID != fenced.Status.ExecutionBinding.Epoch {
		t.Fatalf("execution binding without manager identity did not restart at Resolve: %#v", refreshing.Status)
	}
}

func TestFutureControllerStateFailsBeforeAnyReconciliationMutation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		storedLocation func(*operatorv1alpha1.PtahSchema)
		operationState func(*operatorv1alpha1.PtahSchema)
	}{
		{name: "idle execution binding", storedLocation: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.ExecutionBinding.ControllerStateVersion = testControllerStateVersion + 1
		}, operationState: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.Phase = operatorv1alpha1.PhaseInSync
		}},
		{name: "read-only operation current plan", storedLocation: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.Plan = &operatorv1alpha1.CurrentPlanStatus{ControllerStateVersion: testControllerStateVersion + 1}
		}, operationState: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.Phase = operatorv1alpha1.PhaseResolving
			schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{Type: operatorv1alpha1.OperationResolve}
			controllerutil.AddFinalizer(schema, activeOperationFinalizer)
		}},
		{name: "undispatched Apply applied evidence", storedLocation: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.Applied = &operatorv1alpha1.AppliedStatus{ControllerStateVersion: testControllerStateVersion + 1}
		}, operationState: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.Phase = operatorv1alpha1.PhaseApplying
			schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{Type: operatorv1alpha1.OperationApply}
			controllerutil.AddFinalizer(schema, activeOperationFinalizer)
		}},
		{name: "dispatched Apply execution binding", storedLocation: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.ExecutionBinding.ControllerStateVersion = testControllerStateVersion + 1
		}, operationState: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.Phase = operatorv1alpha1.PhaseApplying
			schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
				Type: operatorv1alpha1.OperationApply, DispatchStarted: true, JobUID: "future-job-uid",
			}
			controllerutil.AddFinalizer(schema, activeOperationFinalizer)
		}},
		{name: "pending observation plan", storedLocation: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.PendingObservation = &operatorv1alpha1.PendingObservationStatus{
				Plan: operatorv1alpha1.CurrentPlanStatus{ControllerStateVersion: testControllerStateVersion + 1},
			}
		}, operationState: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
			controllerutil.AddFinalizer(schema, activeOperationFinalizer)
		}},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			schema := schemaFixture()
			test.storedLocation(schema)
			test.operationState(schema)
			reconciler, api := fakeReconciler(t, staticLogs{}, schema)
			key := client.ObjectKeyFromObject(schema)
			before := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), key, before); err != nil {
				t.Fatal(err)
			}

			if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err == nil ||
				!strings.Contains(err.Error(), "exceeds supported version") {
				t.Fatalf("Reconcile() error = %v, want future-state refusal", err)
			}
			after := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), key, after); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(after, before) {
				t.Fatalf("future-state refusal rewrote PtahSchema:\nbefore: %#v\n after: %#v", before, after)
			}
			jobs := &batchv1.JobList{}
			if err := api.List(context.Background(), jobs, client.InNamespace(schema.Namespace)); err != nil {
				t.Fatal(err)
			}
			if len(jobs.Items) != 0 {
				t.Fatalf("future-state refusal created %d Jobs", len(jobs.Items))
			}
		})
	}
}

func TestDanglingFinalizerCleanupRejectsConcurrentFutureState(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Status.Phase = operatorv1alpha1.PhaseInSync
	controllerutil.AddFinalizer(schema, activeOperationFinalizer)
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	key := client.ObjectKeyFromObject(schema)
	reader := &futureStateOnSecondSchemaGetReader{Reader: api, writer: api, key: key}
	reconciler.APIReader = reader

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err == nil ||
		!strings.Contains(err.Error(), "recheck stored controller state before finalizer removal") ||
		!strings.Contains(err.Error(), "exceeds supported version") {
		t.Fatalf("Reconcile() error = %v, want concurrent future-state refusal", err)
	}
	if reader.injected == nil {
		t.Fatal("test reader did not inject future state between the initial and finalizer reads")
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), key, actual); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual.Spec, reader.injected.Spec) ||
		!reflect.DeepEqual(actual.Status, reader.injected.Status) ||
		!reflect.DeepEqual(actual.Finalizers, reader.injected.Finalizers) {
		t.Fatalf("old manager mutated concurrently injected future state:\ninjected: %#v\n  actual: %#v", reader.injected, actual)
	}
	if !contains(actual.Finalizers, activeOperationFinalizer) || actual.Status.ActiveOperation == nil ||
		actual.Status.ExecutionBinding.ControllerStateVersion != testControllerStateVersion+1 {
		t.Fatalf("future safety state lost its protection: %#v", actual)
	}
	jobs := &batchv1.JobList{}
	if err := api.List(context.Background(), jobs, client.InNamespace(schema.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("concurrent future-state refusal created %d Jobs", len(jobs.Items))
	}
	leases := &coordinationv1.LeaseList{}
	if err := api.List(context.Background(), leases); err != nil {
		t.Fatal(err)
	}
	if len(leases.Items) != 0 {
		t.Fatalf("concurrent future-state refusal mutated %d Leases", len(leases.Items))
	}
}

func TestRemoveActiveFinalizerRetainsDurableSafetyWork(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*operatorv1alpha1.PtahSchema)
	}{
		{name: "active operation", mutate: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{Type: operatorv1alpha1.OperationApply}
		}},
		{name: "pending observation", mutate: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.PendingObservation = &operatorv1alpha1.PendingObservationStatus{}
		}},
		{name: "pending lock release", mutate: func(schema *operatorv1alpha1.PtahSchema) {
			schema.Status.PendingLockRelease = &operatorv1alpha1.TargetLockReleaseStatus{}
		}},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			schema := schemaFixture()
			controllerutil.AddFinalizer(schema, activeOperationFinalizer)
			test.mutate(schema)
			reconciler, api := fakeReconciler(t, staticLogs{}, schema)
			if err := reconciler.removeActiveFinalizer(context.Background(), schema); err == nil ||
				!strings.Contains(err.Error(), "still protects durable safety work") {
				t.Fatalf("removeActiveFinalizer() error = %v, want protected-work refusal", err)
			}
			actual := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
				t.Fatal(err)
			}
			if !contains(actual.Finalizers, activeOperationFinalizer) || !reflect.DeepEqual(actual.Status, schema.Status) {
				t.Fatalf("protected safety state was mutated: %#v", actual)
			}
		})
	}
}

func TestNegativeStoredControllerStateFailsBeforeAnyReconciliationMutation(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Status.Phase = operatorv1alpha1.PhaseInSync
	schema.Status.Applied = &operatorv1alpha1.AppliedStatus{ControllerStateVersion: -1}
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	key := client.ObjectKeyFromObject(schema)
	before := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), key, before); err != nil {
		t.Fatal(err)
	}

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err == nil ||
		!strings.Contains(err.Error(), "controller state version -1 is invalid") {
		t.Fatalf("Reconcile() error = %v, want invalid stored-state refusal", err)
	}
	after := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), key, after); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("invalid-state refusal rewrote PtahSchema:\nbefore: %#v\n after: %#v", before, after)
	}
	jobs := &batchv1.JobList{}
	if err := api.List(context.Background(), jobs, client.InNamespace(schema.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("invalid-state refusal created %d Jobs", len(jobs.Items))
	}
}

// TestManagerIdentityRejectsControlCharacterControllerRevision keeps the record
// a plan carries well formed. The revision binds nothing, so the execution
// binding is still configured; publishing a plan that records it is refused.
func TestManagerIdentityRejectsControlCharacterControllerRevision(t *testing.T) {
	t.Parallel()

	reconciler := &SchemaReconciler{Jobs: executionBindingJobs{
		controllerRevision: "release\ncandidate",
		ptahVersion:        "v0.3.0",
		executorImage:      "example.invalid/ptah@" + testDigest,
		runnerImage:        "example.invalid/operator@" + testDigest,
		protocol:           int32(runner.ProtocolVersion),
	}}
	if _, err := reconciler.configuredExecutionBinding(); err != nil {
		t.Fatalf("configuredExecutionBinding() error = %v, want the binding without the manager's revision", err)
	}
	if _, _, _, err := reconciler.managerIdentity(); err == nil ||
		!strings.Contains(err.Error(), "manager identity is incomplete") {
		t.Fatalf("managerIdentity() error = %v, want revision refusal", err)
	}
}

func TestExecutionBindingIDValidationMatchesStatusSchema(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		id   string
		want bool
	}{
		{id: testExecutionBindingID, want: true},
		{id: "v1-3333333333333333333333333333333A"},
		{id: "v2-33333333333333333333333333333333"},
		{id: "v1-3333"},
		{id: ""},
	} {
		if got := validExecutionBindingID(test.id); got != test.want {
			t.Fatalf("validExecutionBindingID(%q) = %t, want %t", test.id, got, test.want)
		}
	}
}

func TestSourceRefreshConditionsPreserveLastKnownEvidence(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	fixture := func() (*operatorv1alpha1.PtahSchema, *corev1.ConfigMap) {
		schema := schemaFixture()
		resolvedAt := metav1.NewTime(now.Add(-20 * time.Minute))
		verifiedAt := metav1.NewTime(now.Add(-19 * time.Minute))
		observedAt := metav1.NewTime(now.Add(-18 * time.Minute))
		appliedAt := metav1.NewTime(now.Add(-17 * time.Minute))
		succeededAt := metav1.NewTime(now.Add(-16 * time.Minute))
		dueAt := metav1.NewTime(now)
		policyBytes := []byte("policy")
		schema.Status.Phase = operatorv1alpha1.PhaseAwaitingApproval
		schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{
			RequestedReference:       schema.Spec.Desired.OCIRef,
			ResolvedReference:        "oci://registry.example/team/schema@" + testDigest,
			Digest:                   testDigest,
			MediaType:                "application/vnd.oci.image.manifest.v1+json",
			ArtifactType:             dataplane.SchemaArtifactType,
			Size:                     321,
			Verified:                 true,
			VerificationPolicyUID:    testPolicyUID,
			VerificationPolicyDigest: fingerprint.DigestBytes(policyBytes),
			ResolvedAt:               &resolvedAt,
			VerifiedAt:               &verifiedAt,
		}
		schema.Status.Target = operatorv1alpha1.TargetStatus{
			Engine:               schema.Spec.Target.Engine,
			CoordinationDigest:   testCoordinationDigest,
			IdentityDigest:       testDigest,
			DriftReportDigest:    testDigest,
			LastObservedAt:       &observedAt,
			HighestDriftSeverity: "none",
		}
		schema.Status.Plan = &operatorv1alpha1.CurrentPlanStatus{
			Name: "retained-plan", UID: "retained-plan-uid", Fingerprint: testDigest,
			ContentDigest: testDigest, ArtifactDigest: testDigest,
			CoordinationDigest: testCoordinationDigest, TargetIdentityDigest: testDigest,
			ExecutionBindingID: testExecutionBindingID,
			ControllerImage:    testControllerImage,
			ControllerRevision: testControllerRevision, ControllerStateVersion: testControllerStateVersion,
			PtahVersion: "v0.3.0", ExecutorImage: "example.invalid/ptah@" + testDigest,
			RunnerImage:           "example.invalid/operator@" + testDigest,
			RunnerProtocolVersion: int32(runner.ProtocolVersion), CreatedAt: observedAt,
		}
		schema.Status.Applied = &operatorv1alpha1.AppliedStatus{
			ArtifactDigest: testDigest, PlanFingerprint: testDigest,
			CoordinationDigest: testCoordinationDigest, TargetIdentityDigest: testDigest,
			ExecutionBindingID: testExecutionBindingID,
			ControllerImage:    testControllerImage,
			ControllerRevision: testControllerRevision, ControllerStateVersion: testControllerStateVersion,
			PtahVersion: "v0.3.0", ExecutorImage: "example.invalid/ptah@" + testDigest,
			RunnerImage:           "example.invalid/operator@" + testDigest,
			RunnerProtocolVersion: int32(runner.ProtocolVersion), CompletedAt: appliedAt,
		}
		schema.Status.LastSuccessfulReconciliation = &succeededAt
		schema.Status.NextReconciliationTime = &dueAt
		setCondition(schema, operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionTrue, "DigestPinned", "Resolved")
		setCondition(schema, operatorv1alpha1.ConditionArtifactVerified, metav1.ConditionTrue, "PolicySatisfied", "Verified")
		setCondition(schema, operatorv1alpha1.ConditionDatabaseReachable, metav1.ConditionTrue, "Observed", "Database observed")
		setCondition(schema, operatorv1alpha1.ConditionDriftDetected, metav1.ConditionTrue, "ScopedChanges", "Managed scope differs")
		setCondition(schema, operatorv1alpha1.ConditionPlanReady, metav1.ConditionTrue, "ChangesPlanned", "Plan is ready")
		setCondition(schema, operatorv1alpha1.ConditionApprovalRequired, metav1.ConditionTrue, "Waiting", "Approval is required")
		setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionFalse, "ScopedChanges", "Managed scope differs")
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "AwaitingApproval", "Waiting for approval")
		immutable := true
		return schema, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: schema.Namespace, Name: schema.Spec.Desired.VerificationPolicyFrom.Name, UID: testPolicyUID},
			Immutable:  &immutable,
			Data:       map[string]string{schema.Spec.Desired.VerificationPolicyFrom.Key: string(policyBytes)},
		}
	}
	assertEvidence := func(t *testing.T, want, actual *operatorv1alpha1.PtahSchema) {
		t.Helper()
		normalizeEvidenceTimes := func(schema *operatorv1alpha1.PtahSchema) {
			for _, timestamp := range []*metav1.Time{
				schema.Status.Source.ResolvedAt,
				schema.Status.Source.VerifiedAt,
				schema.Status.Target.LastObservedAt,
				schema.Status.LastSuccessfulReconciliation,
			} {
				if timestamp != nil {
					timestamp.Time = timestamp.Time.UTC()
				}
			}
			if schema.Status.Plan != nil {
				schema.Status.Plan.CreatedAt.Time = schema.Status.Plan.CreatedAt.Time.UTC()
			}
			if schema.Status.Applied != nil {
				schema.Status.Applied.CompletedAt.Time = schema.Status.Applied.CompletedAt.Time.UTC()
			}
		}
		want = want.DeepCopy()
		actual = actual.DeepCopy()
		normalizeEvidenceTimes(want)
		normalizeEvidenceTimes(actual)
		if !reflect.DeepEqual(actual.Status.Source, want.Status.Source) ||
			!reflect.DeepEqual(actual.Status.Target, want.Status.Target) ||
			!reflect.DeepEqual(actual.Status.Plan, want.Status.Plan) ||
			!reflect.DeepEqual(actual.Status.Applied, want.Status.Applied) ||
			!reflect.DeepEqual(actual.Status.LastSuccessfulReconciliation, want.Status.LastSuccessfulReconciliation) {
			t.Fatalf("source refresh changed retained evidence:\nwant %#v\n got %#v", want.Status, actual.Status)
		}
		verified := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionArtifactVerified)
		if verified == nil || verified.Status != metav1.ConditionTrue || verified.Reason != "PolicySatisfied" {
			t.Fatalf("ArtifactVerified = %#v, want retained historical verification", verified)
		}
		for _, conditionType := range []string{
			operatorv1alpha1.ConditionDatabaseReachable,
			operatorv1alpha1.ConditionDriftDetected,
			operatorv1alpha1.ConditionApprovalRequired,
		} {
			before := findCondition(want.Status.Conditions, conditionType)
			after := findCondition(actual.Status.Conditions, conditionType)
			if before == nil || after == nil || before.Status != after.Status || before.Reason != after.Reason || before.Message != after.Message {
				t.Fatalf("%s = %#v, want retained condition %#v", conditionType, after, before)
			}
		}
	}
	assertFreshnessUnknown := func(t *testing.T, schema *operatorv1alpha1.PtahSchema, artifactReason, dependentReason string) {
		t.Helper()
		for _, check := range []struct {
			conditionType string
			reason        string
		}{
			{conditionType: operatorv1alpha1.ConditionArtifactResolved, reason: artifactReason},
			{conditionType: operatorv1alpha1.ConditionPlanReady, reason: dependentReason},
			{conditionType: operatorv1alpha1.ConditionInSync, reason: dependentReason},
		} {
			condition := findCondition(schema.Status.Conditions, check.conditionType)
			if condition == nil || condition.Status != metav1.ConditionUnknown || condition.Reason != check.reason {
				t.Fatalf("%s = %#v, want Unknown/%s", check.conditionType, condition, check.reason)
			}
		}
	}

	t.Run("claim", func(t *testing.T) {
		schema, policyConfig := fixture()
		want := schema.DeepCopy()
		reconciler, api := fakeReconciler(t, staticLogs{}, schema, policyConfig)
		result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)})
		if err != nil {
			t.Fatalf("Reconcile() error = %v", err)
		}
		if result.RequeueAfter != statusPatchRequeue {
			t.Fatalf("Reconcile() result = %#v, want the next pass after %s", result, statusPatchRequeue)
		}
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
			t.Fatal(err)
		}
		if actual.Status.ActiveOperation == nil || actual.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
			actual.Status.Phase != operatorv1alpha1.PhaseResolving {
			t.Fatalf("refresh claim status = %#v", actual.Status)
		}
		assertEvidence(t, want, actual)
		assertFreshnessUnknown(t, actual, "Refreshing", "SourceRefreshPending")
	})

	t.Run("failure", func(t *testing.T) {
		schema, policyConfig := fixture()
		want := schema.DeepCopy()
		reconciler, api := fakeReconciler(t, staticLogs{}, schema, policyConfig)
		request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
		if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
			t.Fatalf("claim Reconcile() error = %v", err)
		}
		claimed := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), claimed); err != nil {
			t.Fatal(err)
		}
		result, err := reconciler.retryOperation(context.Background(), claimed, nil, errors.New("registry unavailable"))
		if err != nil {
			t.Fatalf("retryOperation() error = %v", err)
		}
		if result.RequeueAfter != failureRetry(claimed) {
			t.Fatalf("retryOperation() result = %#v", result)
		}
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
			t.Fatal(err)
		}
		if actual.Status.ActiveOperation == nil || actual.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
			actual.Status.ActiveOperation.Attempt != 2 || actual.Status.Phase != operatorv1alpha1.PhaseResolving ||
			actual.Status.NextReconciliationTime == nil {
			t.Fatalf("failed refresh status = %#v", actual.Status)
		}
		assertEvidence(t, want, actual)
		assertFreshnessUnknown(t, actual, "RefreshFailed", "SourceFreshnessUnknown")
	})

	t.Run("terminal runner failure", func(t *testing.T) {
		schema, policyConfig := fixture()
		want := schema.DeepCopy()
		schema.Finalizers = []string{activeOperationFinalizer}
		schema.Status.Phase = operatorv1alpha1.PhaseResolving
		schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
			Type: operatorv1alpha1.OperationResolve, ID: "refresh-resolve", JobName: "refresh-resolve",
			JobUID: "job-uid", StartedAt: metav1.NewTime(now), Attempt: 1,
		}
		bindActiveInput(t, schema)
		job, pod := terminalWorkload(schema, batchv1.JobComplete)
		frame, err := runner.MarshalFrame(runner.Result{
			ProtocolVersion: runner.ProtocolVersion,
			Operation:       runner.OperationResolve,
			OperationID:     schema.Status.ActiveOperation.ID,
			ChildExitCode:   1,
			Error: &runner.ResultError{
				Code: "registry_unavailable", Message: "registry is unavailable",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		reconciler, api := fakeReconciler(t, staticLogs{content: frame}, schema, policyConfig, job, pod)
		result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)})
		if err != nil {
			t.Fatalf("Reconcile() error = %v", err)
		}
		if result.RequeueAfter != failureRetry(schema) {
			t.Fatalf("Reconcile() result = %#v", result)
		}
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
			t.Fatal(err)
		}
		if actual.Status.ActiveOperation == nil || actual.Status.ActiveOperation.Attempt != 2 ||
			actual.Status.Phase != operatorv1alpha1.PhaseResolving {
			t.Fatalf("terminal refresh failure status = %#v", actual.Status)
		}
		assertEvidence(t, want, actual)
		assertFreshnessUnknown(t, actual, "RefreshFailed", "SourceFreshnessUnknown")
	})

	t.Run("configuration failure", func(t *testing.T) {
		schema, policyConfig := fixture()
		want := schema.DeepCopy()
		reconciler, api := fakeReconciler(t, staticLogs{}, schema, policyConfig)
		request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
		if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
			t.Fatalf("claim Reconcile() error = %v", err)
		}
		claimed := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), claimed); err != nil {
			t.Fatal(err)
		}
		result, err := reconciler.operationFailure(context.Background(), claimed, errors.New("invalid resolver configuration"))
		if err != nil {
			t.Fatalf("operationFailure() error = %v", err)
		}
		if result.RequeueAfter != failureRetry(claimed) {
			t.Fatalf("operationFailure() result = %#v", result)
		}
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
			t.Fatal(err)
		}
		assertEvidence(t, want, actual)
		assertFreshnessUnknown(t, actual, "RefreshFailed", "SourceFreshnessUnknown")
	})

	t.Run("persisted claim build failure", func(t *testing.T) {
		schema, policyConfig := fixture()
		want := schema.DeepCopy()
		reconciler, api := fakeReconciler(t, staticLogs{}, schema, policyConfig)
		request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
		if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
			t.Fatalf("claim Reconcile() error = %v", err)
		}
		reconciler.Jobs = failingBuildJobs{}
		result, err := reconciler.Reconcile(context.Background(), request)
		if err != nil {
			t.Fatalf("build-failure Reconcile() error = %v", err)
		}
		if result.RequeueAfter != failureRetry(schema) {
			t.Fatalf("build-failure Reconcile() result = %#v", result)
		}
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
			t.Fatal(err)
		}
		if actual.Status.ActiveOperation == nil || actual.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
			actual.Status.Phase != operatorv1alpha1.PhaseFailed {
			t.Fatalf("build-failure refresh status = %#v", actual.Status)
		}
		assertEvidence(t, want, actual)
		assertFreshnessUnknown(t, actual, "RefreshFailed", "SourceFreshnessUnknown")
	})

	t.Run("suspended before dispatch", func(t *testing.T) {
		schema, policyConfig := fixture()
		want := schema.DeepCopy()
		reconciler, api := fakeReconciler(t, staticLogs{}, schema, policyConfig)
		request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
		if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
			t.Fatalf("claim Reconcile() error = %v", err)
		}
		claimed := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), claimed); err != nil {
			t.Fatal(err)
		}
		claimed.Spec.Suspend = true
		if err := api.Update(context.Background(), claimed); err != nil {
			t.Fatal(err)
		}
		result, err := reconciler.Reconcile(context.Background(), request)
		if err != nil {
			t.Fatalf("suspend Reconcile() error = %v", err)
		}
		if result.RequeueAfter != 0 {
			t.Fatalf("suspend Reconcile() result = %#v", result)
		}
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
			t.Fatal(err)
		}
		if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.PhaseSuspended {
			t.Fatalf("suspended refresh status = %#v", actual.Status)
		}
		assertEvidence(t, want, actual)
		assertFreshnessUnknown(t, actual, "RefreshSuspended", "SourceFreshnessUnknown")
	})

	// A dispatched read-only Job can outlive the request to stop: it holds its
	// own active deadline, a quarter of an hour by default, and nothing about a
	// read of the database has to survive. Suspension has to reach the schema
	// while that Job is still running.
	t.Run("suspended after dispatch", func(t *testing.T) {
		schema, policyConfig := fixture()
		want := schema.DeepCopy()
		reconciler, api := fakeReconciler(t, staticLogs{}, schema, policyConfig)
		request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
		dispatched := false
		for pass := 0; pass < 8 && !dispatched; pass++ {
			if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
				t.Fatalf("dispatch Reconcile() error = %v", err)
			}
			jobs := &batchv1.JobList{}
			if err := api.List(context.Background(), jobs, client.InNamespace(schema.Namespace)); err != nil {
				t.Fatal(err)
			}
			dispatched = len(jobs.Items) == 1 && !jobTerminal(&jobs.Items[0])
		}
		if !dispatched {
			t.Fatal("read-only Job was never dispatched")
		}
		claimed := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), claimed); err != nil {
			t.Fatal(err)
		}
		if claimed.Status.ActiveOperation == nil {
			t.Fatal("dispatched read-only operation is missing")
		}
		claimed.Spec.Suspend = true
		if err := api.Update(context.Background(), claimed); err != nil {
			t.Fatal(err)
		}
		if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
			t.Fatalf("suspend Reconcile() error = %v", err)
		}
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
			t.Fatal(err)
		}
		if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.PhaseSuspended {
			t.Fatalf("suspended dispatched status = %#v", actual.Status)
		}
		assertEvidence(t, want, actual)
	})
}

// readClaimPhases is the phase each read shows while its claim stands, retries
// included, when it carries out no proof.
var readClaimPhases = map[operatorv1alpha1.OperationType]operatorv1alpha1.ReconciliationPhase{
	operatorv1alpha1.OperationResolve: operatorv1alpha1.PhaseResolving,
	operatorv1alpha1.OperationVerify:  operatorv1alpha1.PhaseVerifying,
	operatorv1alpha1.OperationObserve: operatorv1alpha1.PhaseObserving,
	operatorv1alpha1.OperationPlan:    operatorv1alpha1.PhasePlanning,
}

func TestMissingReadOnlyJobWithPersistedUIDAdvancesAttemptBeforeRecreate(t *testing.T) {
	t.Parallel()

	for _, operationType := range []operatorv1alpha1.OperationType{
		operatorv1alpha1.OperationResolve,
		operatorv1alpha1.OperationVerify,
		operatorv1alpha1.OperationObserve,
		operatorv1alpha1.OperationPlan,
	} {
		operationType := operationType
		t.Run(string(operationType), func(t *testing.T) {
			t.Parallel()

			policyBytes := []byte("policy")
			schema := schemaFixture()
			schema.Finalizers = []string{activeOperationFinalizer}
			schema.Status.Phase = mutationlifecycle.SchemaOperation(operationType).Phase
			schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
				Type:      operationType,
				ID:        "missing-" + strings.ToLower(string(operationType)),
				JobUID:    "missing-job-uid",
				StartedAt: metav1.NewTime(time.Date(2026, 8, 30, 11, 59, 0, 0, time.UTC)),
				Attempt:   1,
			}

			objects := []client.Object{schema}
			switch operationType {
			case operatorv1alpha1.OperationVerify:
				schema.Status.Source.ResolvedReference = "oci://registry.example/team/schema@" + testDigest
				schema.Status.Source.Digest = testDigest
				schema.Status.ActiveOperation.VerificationPolicyUID = testPolicyUID
				schema.Status.ActiveOperation.VerificationPolicyDigest = fingerprint.DigestBytes(policyBytes)
				objects = append(objects, &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: schema.Namespace,
						Name:      schema.Spec.Desired.VerificationPolicyFrom.Name,
						UID:       testPolicyUID,
					},
					Immutable: ptr(true),
					Data:      map[string]string{schema.Spec.Desired.VerificationPolicyFrom.Key: string(policyBytes)},
				})
			case operatorv1alpha1.OperationObserve, operatorv1alpha1.OperationPlan:
				schema.Status.Source.ResolvedReference = "oci://registry.example/team/schema@" + testDigest
				schema.Status.Source.Digest = testDigest
				schema.Status.Source.ArtifactType = dataplane.SchemaArtifactType
				schema.Status.Source.Verified = true
				if operationType == operatorv1alpha1.OperationPlan {
					schema.Status.Target = operatorv1alpha1.TargetStatus{
						Engine:             schema.Spec.Target.Engine,
						CoordinationDigest: testCoordinationDigest,
						IdentityDigest:     testDigest,
						DriftReportDigest:  testDigest,
					}
					schema.Status.ActiveOperation.LeaseEpoch = testLeaseEpoch
				}
			}

			bindActiveInput(t, schema)
			ensureTestAdmissionSnapshot(schema)
			oldName, err := workload.NameFor(schema, *schema.Status.ActiveOperation)
			if err != nil {
				t.Fatal(err)
			}
			schema.Status.ActiveOperation.JobName = oldName

			reconciler, api := fakeReconciler(t, staticLogs{}, objects...)
			reconciler.Jobs = attemptNamedJobs{}
			request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
			result, err := reconciler.Reconcile(context.Background(), request)
			if err != nil {
				t.Fatalf("Reconcile() missing %s Job error = %v", operationType, err)
			}
			if result.RequeueAfter != failureRetry(schema) {
				t.Fatalf("Reconcile() missing %s Job result = %#v", operationType, result)
			}

			persisted := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), persisted); err != nil {
				t.Fatal(err)
			}
			if persisted.Status.ActiveOperation == nil || persisted.Status.ActiveOperation.Attempt != 2 ||
				persisted.Status.ActiveOperation.JobUID != "" || persisted.Status.ActiveOperation.DispatchStarted ||
				persisted.Status.ActiveOperation.AdmissionSnapshot != nil ||
				persisted.Status.ActiveOperation.JobName == oldName || persisted.Status.Phase != readClaimPhases[operationType] ||
				persisted.Status.NextReconciliationTime == nil {
				t.Fatalf("missing %s Job retry boundary = %#v", operationType, persisted.Status)
			}
			wantName, err := workload.NameFor(persisted, *persisted.Status.ActiveOperation)
			if err != nil {
				t.Fatal(err)
			}
			if persisted.Status.ActiveOperation.JobName != wantName {
				t.Fatalf("retry Job name = %q, want %q", persisted.Status.ActiveOperation.JobName, wantName)
			}
			jobs := &batchv1.JobList{}
			if err := api.List(context.Background(), jobs, client.InNamespace(schema.Namespace)); err != nil {
				t.Fatal(err)
			}
			if len(jobs.Items) != 0 {
				t.Fatalf("missing %s Job retry created work before its status boundary: %#v", operationType, jobs.Items)
			}
		})
	}
}

func TestMissingReadOnlyJobWaitsForItsExactOwnerPod(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseResolving
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type:      operatorv1alpha1.OperationResolve,
		ID:        "missing-resolve-with-running-pod",
		JobUID:    "missing-resolve-job-uid",
		StartedAt: metav1.NewTime(time.Date(2026, 8, 30, 11, 59, 0, 0, time.UTC)),
		Attempt:   1,
	}
	bindActiveInput(t, schema)
	ensureTestAdmissionSnapshot(schema)
	oldSnapshotDigest := schema.Status.ActiveOperation.AdmissionSnapshot.Digest
	jobName, err := workload.NameFor(schema, *schema.Status.ActiveOperation)
	if err != nil {
		t.Fatal(err)
	}
	schema.Status.ActiveOperation.JobName = jobName
	missingJob := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Namespace: schema.Namespace,
		Name:      jobName,
		UID:       schema.Status.ActiveOperation.JobUID,
	}}
	// The Pod started with the operation, inside the deadline its Job gave it,
	// so the bound the wait ends at is not what the row measures.
	started := schema.Status.ActiveOperation.StartedAt
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       schema.Namespace,
			Name:            jobName + "-pod",
			UID:             "old-resolve-pod-uid",
			OwnerReferences: []metav1.OwnerReference{jobControllerReference(missingJob)},
		},
		Spec:   corev1.PodSpec{ActiveDeadlineSeconds: ptr(int64(900))},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &started},
	}
	reconciler, api := fakeReconciler(t, staticLogs{}, schema, pod)
	reconciler.Jobs = attemptNamedJobs{}
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
	if bound := podStopBound(pod); !reconciler.now().Before(bound) {
		t.Fatalf("the pass at %s is past the Pod's stop bound %s, so the row measures the bound", reconciler.now(), bound)
	}

	result, err := reconciler.Reconcile(context.Background(), request)
	if err != nil {
		t.Fatalf("Reconcile() running orphan Pod error = %v", err)
	}
	if result.RequeueAfter != maxLockContentionPoll {
		t.Fatalf("Reconcile() running orphan Pod result = %#v", result)
	}
	persisted := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Status.ActiveOperation == nil || persisted.Status.ActiveOperation.Attempt != 1 ||
		persisted.Status.ActiveOperation.JobUID != missingJob.UID || persisted.Status.ActiveOperation.JobName != jobName {
		t.Fatalf("running old Pod advanced the read-only attempt: %#v", persisted.Status.ActiveOperation)
	}

	storedPod := &corev1.Pod{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(pod), storedPod); err != nil {
		t.Fatal(err)
	}
	storedPod.Status.Phase = corev1.PodSucceeded
	if err := api.Status().Update(context.Background(), storedPod); err != nil {
		t.Fatalf("finish old read-only Pod: %v", err)
	}
	result, err = reconciler.Reconcile(context.Background(), request)
	if err != nil {
		t.Fatalf("Reconcile() terminal orphan Pod error = %v", err)
	}
	if result.RequeueAfter != failureRetry(schema) {
		t.Fatalf("Reconcile() terminal orphan Pod result = %#v", result)
	}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Status.ActiveOperation == nil || persisted.Status.ActiveOperation.Attempt != 2 ||
		persisted.Status.ActiveOperation.JobUID != "" || persisted.Status.ActiveOperation.JobName == jobName ||
		persisted.Status.ActiveOperation.AdmissionSnapshot != nil {
		t.Fatalf("terminal old Pod did not advance the read-only attempt: %#v", persisted.Status.ActiveOperation)
	}

	serviceAccount := &corev1.ServiceAccount{}
	serviceAccountKey := client.ObjectKey{Namespace: schema.Namespace, Name: "default"}
	if err := api.Get(context.Background(), serviceAccountKey, serviceAccount); err != nil {
		t.Fatal(err)
	}
	serviceAccount.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "registry-v2"}}
	if err := api.Update(context.Background(), serviceAccount); err != nil {
		t.Fatalf("change admission dependency before retry: %v", err)
	}
	reconciler.Clock = func() time.Time {
		return persisted.Status.NextReconciliationTime.Add(time.Second)
	}
	result, err = reconciler.Reconcile(context.Background(), request)
	if err != nil {
		t.Fatalf("Reconcile() resolve retry admission snapshot error = %v", err)
	}
	if result.RequeueAfter != statusPatchRequeue {
		t.Fatalf("Reconcile() resolve retry admission snapshot result = %#v, want explicit requeue %s", result, statusPatchRequeue)
	}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Status.ActiveOperation == nil || persisted.Status.ActiveOperation.Attempt != 2 ||
		persisted.Status.ActiveOperation.AdmissionSnapshot == nil {
		t.Fatalf("read-only retry did not persist a fresh admission snapshot: %#v", persisted.Status.ActiveOperation)
	}
	freshSnapshot := persisted.Status.ActiveOperation.AdmissionSnapshot
	if freshSnapshot.Digest == oldSnapshotDigest ||
		!reflect.DeepEqual(freshSnapshot.ServiceAccount.ImagePullSecrets, serviceAccount.ImagePullSecrets) {
		t.Fatalf("retry admission snapshot was not re-resolved: old digest=%q snapshot=%#v", oldSnapshotDigest, freshSnapshot)
	}
	jobs := &batchv1.JobList{}
	if err := api.List(context.Background(), jobs, client.InNamespace(schema.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("fresh admission snapshot boundary dispatched a Job: %#v", jobs.Items)
	}
}

func TestRetryOperationRejectsApplyBeforeCleanupOrStatusMutation(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Status.Phase = operatorv1alpha1.PhaseApplying
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationApply, ID: "ambiguous-apply", JobName: "ambiguous-apply-job",
		JobUID: "ambiguous-apply-job-uid", Attempt: 1, DispatchStarted: true,
	}
	ensureTestAdmissionSnapshot(schema)
	wantOperation := schema.Status.ActiveOperation.DeepCopy()
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: schema.Namespace, Name: schema.Status.ActiveOperation.JobName, UID: schema.Status.ActiveOperation.JobUID},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{
			Type: batchv1.JobComplete, Status: corev1.ConditionTrue,
		}}},
	}
	reconciler, api := fakeReconciler(t, staticLogs{}, schema, job)

	if _, err := reconciler.retryOperation(context.Background(), schema, job, errors.New("ambiguous Apply failure")); err == nil || !strings.Contains(err.Error(), "read-only operation") {
		t.Fatalf("retryOperation() error = %v, want read-only rejection", err)
	}
	if !reflect.DeepEqual(schema.Status.ActiveOperation, wantOperation) {
		t.Fatalf("rejected Apply retry mutated status:\nwant %#v\n got %#v", wantOperation, schema.Status.ActiveOperation)
	}
	persistedJob := &batchv1.Job{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(job), persistedJob); err != nil {
		t.Fatal(err)
	}
	if persistedJob.Spec.TTLSecondsAfterFinished != nil {
		t.Fatalf("rejected Apply retry scheduled cleanup: TTL=%d", *persistedJob.Spec.TTLSecondsAfterFinished)
	}
}

func TestInitialSourceResolutionFailureHasNoRefreshEvidence(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationResolve, ID: "initial-resolve", JobName: "initial-resolve", Attempt: 1,
	}
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	result, err := reconciler.operationFailure(context.Background(), schema, errors.New("resolver configuration is invalid"))
	if err != nil {
		t.Fatalf("operationFailure() error = %v", err)
	}
	if result.RequeueAfter != failureRetry(schema) {
		t.Fatalf("operationFailure() result = %#v", result)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		conditionType string
		status        metav1.ConditionStatus
		reason        string
	}{
		{operatorv1alpha1.ConditionArtifactResolved, metav1.ConditionFalse, "ResolveFailed"},
		{operatorv1alpha1.ConditionPlanReady, metav1.ConditionFalse, "SourceUnresolved"},
		{operatorv1alpha1.ConditionInSync, metav1.ConditionUnknown, "SourceResolutionUnknown"},
	}
	for _, check := range checks {
		condition := findCondition(actual.Status.Conditions, check.conditionType)
		if condition == nil || condition.Status != check.status || condition.Reason != check.reason {
			t.Fatalf("%s = %#v, want %s/%s", check.conditionType, condition, check.status, check.reason)
		}
	}
}

// TestChangedRebuiltTemplateBeforeDispatchRefreshesTheSnapshot is a manager
// release arriving between a claim's admission snapshot and its dispatch. The
// claim's inputs still hold and nothing ran, so what builds a different Pod
// template is the manager. The claim stands and keeps its identity; only its
// snapshot is resolved again, from the template this manager builds, and the
// Job that follows matches that snapshot.
func TestChangedRebuiltTemplateBeforeDispatchRefreshesTheSnapshot(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	// The fake API server stamps no UID, and the controller refuses a created
	// Job without one; this test follows the claim as far as its Job.
	reconciler.Client = assignCreatedJobUIDClient{Client: api, uid: "resolve-job-uid"}
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("claim Reconcile() error = %v", err)
	}
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("snapshot Reconcile() error = %v", err)
	}
	persisted := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.Status.ActiveOperation == nil || persisted.Status.ActiveOperation.AdmissionSnapshot == nil {
		t.Fatalf("snapshot was not persisted before dispatch: %#v", persisted.Status.ActiveOperation)
	}
	if persisted.Status.ActiveOperation.DispatchStarted {
		t.Fatal("snapshot reconciliation started dispatch")
	}

	claimed := persisted.Status.ActiveOperation.DeepCopy()

	reconciler.Jobs = changedTemplateJobs{}
	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("changed-template Reconcile() error = %v", err)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	operation := actual.Status.ActiveOperation
	if operation == nil || operation.ID != claimed.ID || operation.JobName != claimed.JobName ||
		operation.AdmissionSnapshot != nil || !operation.AdmissionSnapshotRefreshed {
		t.Fatalf("the claim after a template change = %#v, want claim %q with its snapshot dropped and the refresh recorded",
			operation, claimed.ID)
	}
	jobs := &batchv1.JobList{}
	if err := api.List(context.Background(), jobs); err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("changed rebuilt template created %d Jobs before its snapshot was resolved again", len(jobs.Items))
	}

	job := reconcileUntilASchemaJobExists(t, reconciler, api, schema)
	dispatched := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), dispatched); err != nil {
		t.Fatal(err)
	}
	operation = dispatched.Status.ActiveOperation
	if operation == nil || operation.ID != claimed.ID || job.Name != claimed.JobName || operation.AdmissionSnapshot == nil {
		t.Fatalf("dispatched claim %#v and Job %q, want claim %q", operation, job.Name, claimed.ID)
	}
	templateDigest, err := podintent.DigestTemplate(&job.Spec.Template)
	if err != nil {
		t.Fatal(err)
	}
	if templateDigest != operation.AdmissionSnapshot.TemplateDigest ||
		job.Spec.Template.Annotations["operator.ptah.run/rebuilt-template"] != "changed" {
		t.Fatal("the dispatched Job is not the template the refreshed snapshot recorded")
	}
}

// TestASnapshotIsRefreshedOnceForAClaim hands a snapshotted claim to a builder
// that never builds the same template twice. The first difference is what a
// manager release looks like, and refreshes the snapshot; the next one cannot
// be, and retires the claim rather than refreshing it again. Without the
// bound the claim would alternate between refreshing and resolving for as
// long as the builder kept moving.
func TestASnapshotIsRefreshedOnceForAClaim(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	reconciler.Client = assignCreatedJobUIDClient{Client: api, uid: "resolve-job-uid"}
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
	for pass := range 2 {
		if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
			t.Fatalf("Reconcile() pass %d error = %v", pass, err)
		}
	}
	claimed := safetyGetSchema(t, api, schema).Status.ActiveOperation
	if claimed == nil || claimed.AdmissionSnapshot == nil {
		t.Fatalf("no snapshotted claim to start from: %#v", claimed)
	}

	reconciler.Jobs = unstableTemplateJobs{builds: &atomic.Int64{}}
	refreshed := false
	for pass := range 6 {
		if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
			t.Fatalf("Reconcile() pass %d error = %v", pass, err)
		}
		operation := safetyGetSchema(t, api, schema).Status.ActiveOperation
		if operation == nil || operation.ID != claimed.ID {
			if !refreshed {
				t.Fatal("the claim was retired before its snapshot was refreshed once")
			}
			jobs := &batchv1.JobList{}
			if err := api.List(context.Background(), jobs); err != nil {
				t.Fatal(err)
			}
			if len(jobs.Items) != 0 {
				t.Fatalf("a claim with an unstable template dispatched %d Jobs", len(jobs.Items))
			}
			return
		}
		refreshed = refreshed || operation.AdmissionSnapshotRefreshed
	}
	t.Fatalf("the claim was still standing after six passes: %#v", safetyGetSchema(t, api, schema).Status.ActiveOperation)
}

func TestInvalidExcludeSelectorFailsBeforeCreatingJob(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		excludes []string
	}{
		{name: "whitespace", excludes: []string{" audit.*"}},
		{name: "overlong", excludes: []string{strings.Repeat("a", 257)}},
		{name: "duplicate", excludes: []string{"audit.*", "audit.*"}},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			schema := schemaFixture()
			schema.Spec.Policy.Exclude = test.excludes
			reconciler, api := fakeReconciler(t, staticLogs{}, schema)

			if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			actual := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
				t.Fatal(err)
			}
			if actual.Status.Phase != operatorv1alpha1.PhaseFailed || actual.Status.ActiveOperation != nil {
				t.Fatalf("invalid policy status = %#v", actual.Status)
			}
			jobs := &batchv1.JobList{}
			if err := api.List(context.Background(), jobs); err != nil {
				t.Fatal(err)
			}
			if len(jobs.Items) != 0 {
				t.Fatalf("invalid policy created %d Jobs", len(jobs.Items))
			}
		})
	}
}

func TestResolveResultAdvancesToVerification(t *testing.T) {
	t.Parallel()
	schema := schemaFixture()
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseResolving
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationResolve, ID: testDigest, InputFingerprint: testDigest,
		JobName: "resolve-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
	}
	bindActiveInput(t, schema)
	job, pod := terminalWorkload(schema, batchv1.JobComplete)
	frame, err := runner.MarshalFrame(runner.Result{
		ProtocolVersion: runner.ProtocolVersion, Operation: runner.OperationResolve,
		OperationID: testDigest, ChildExitCode: 0, ResolvedDigest: testDigest,
		ResolvedReference: "oci://registry.example/team/schema@" + testDigest,
		ResolvedMediaType: "application/vnd.oci.image.manifest.v1+json", ResolvedSize: 321,
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciler, api := fakeReconciler(t, staticLogs{content: frame}, schema, job, pod)

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.PhaseVerifying {
		t.Fatalf("status after resolve = %#v", actual.Status)
	}
	if actual.Status.Source.Digest != testDigest || actual.Status.Source.Verified {
		t.Fatalf("source status = %#v", actual.Status.Source)
	}
	if actual.Status.NextReconciliationTime == nil || !actual.Status.NextReconciliationTime.Time.Equal(reconciler.now()) {
		t.Fatalf("Resolve retired without a persisted deadline for Verify: next=%v", actual.Status.NextReconciliationTime)
	}
	if contains(actual.Finalizers, activeOperationFinalizer) {
		t.Fatal("completed operation retained the transient finalizer")
	}
}

func TestResolveResultAcceptsCanonicalDefaultTag(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Spec.Desired.OCIRef = "oci://registry.example/team/schema"
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseResolving
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationResolve, ID: testDigest, InputFingerprint: testDigest,
		JobName: "resolve-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
	}
	bindActiveInput(t, schema)
	job, pod := terminalWorkload(schema, batchv1.JobComplete)
	frame, err := runner.MarshalFrame(runner.Result{
		ProtocolVersion:   runner.ProtocolVersion,
		Operation:         runner.OperationResolve,
		OperationID:       testDigest,
		ChildExitCode:     0,
		ResolvedDigest:    testDigest,
		ResolvedReference: schema.Spec.Desired.OCIRef + "@" + testDigest,
		ResolvedMediaType: "application/vnd.oci.image.manifest.v1+json",
		ResolvedSize:      321,
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciler, api := fakeReconciler(t, staticLogs{content: frame}, schema, job, pod)

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.Phase != operatorv1alpha1.PhaseVerifying || actual.Status.Source.Digest != testDigest ||
		actual.Status.Source.RequestedReference != schema.Spec.Desired.OCIRef {
		t.Fatalf("status after selector-less resolve = %#v", actual.Status)
	}
}

func TestVerificationPolicyRefusalBlocksWithoutHotRetry(t *testing.T) {
	for _, test := range []struct {
		name        string
		childExit   int
		requirement string
	}{
		{name: "native refusal", childExit: 2, requirement: "require_signature"},
		{name: "runner digest pin refusal", childExit: 0, requirement: "require_digest_pin"},
	} {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			policyBytes := []byte("require_digest_pin: true\nrequire_signature: true\n")
			policyDigest := fingerprint.DigestBytes(policyBytes)
			schema := schemaFixture()
			schema.Finalizers = []string{activeOperationFinalizer}
			schema.Status.Phase = operatorv1alpha1.PhaseVerifying
			schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{
				RequestedReference: schema.Spec.Desired.OCIRef,
				ResolvedReference:  "oci://registry.example/team/schema@" + testDigest,
				Digest:             testDigest,
				MediaType:          "application/vnd.oci.image.manifest.v1+json",
				Size:               321,
			}
			schema.Status.Plan = &operatorv1alpha1.CurrentPlanStatus{Fingerprint: testDigest}
			setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionTrue, "ObservedConverged", "previously converged")
			schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
				Type: operatorv1alpha1.OperationVerify, ID: testDigest,
				JobName: "verify-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
				VerificationPolicyUID: testPolicyUID, VerificationPolicyDigest: policyDigest,
			}
			bindActiveInput(t, schema)
			job, pod := terminalWorkload(schema, batchv1.JobComplete)
			frame, err := runner.MarshalFrame(runner.Result{
				ProtocolVersion:          runner.ProtocolVersion,
				Operation:                runner.OperationVerify,
				OperationID:              testDigest,
				ChildExitCode:            test.childExit,
				ResolvedDigest:           testDigest,
				VerificationRequirements: []string{test.requirement},
				VerificationPolicyDigest: policyDigest,
				Error:                    &runner.ResultError{Code: "verification_refused", Message: "artifact does not satisfy the verification policy"},
			})
			if err != nil {
				t.Fatal(err)
			}
			policyConfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: schema.Namespace, Name: schema.Spec.Desired.VerificationPolicyFrom.Name, UID: testPolicyUID},
				Immutable:  ptr(true),
				Data:       map[string]string{schema.Spec.Desired.VerificationPolicyFrom.Key: string(policyBytes)},
			}
			reconciler, api := fakeReconciler(t, staticLogs{content: frame}, schema, job, pod, policyConfigMap)
			recorder := record.NewFakeRecorder(16)
			reconciler.Recorder = recorder
			request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
			result, err := reconciler.Reconcile(context.Background(), request)
			if err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			if result.RequeueAfter != 10*time.Minute {
				t.Fatalf("requeue = %s, want ordinary 10m interval", result.RequeueAfter)
			}
			if event := findEvent(recorder, "Warning ArtifactVerificationRefused"); !strings.Contains(event, test.requirement) {
				t.Fatalf("the Event %q does not name %s", event, test.requirement)
			}
			actual := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
				t.Fatal(err)
			}
			verified := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionArtifactVerified)
			inSync := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionInSync)
			if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.PhaseBlocked ||
				actual.Status.Source.Verified || actual.Status.Plan != nil || actual.Status.NextReconciliationTime == nil ||
				actual.Status.Source.RequestedReference != schema.Spec.Desired.OCIRef ||
				actual.Status.Source.ResolvedReference != "oci://registry.example/team/schema@"+testDigest ||
				actual.Status.Source.Digest != testDigest ||
				actual.Status.Source.MediaType != "application/vnd.oci.image.manifest.v1+json" ||
				actual.Status.Source.Size != 321 ||
				verified == nil || verified.Status != metav1.ConditionFalse || verified.Reason != "PolicyRefused" ||
				inSync == nil || inSync.Status != metav1.ConditionFalse || inSync.Reason != "PolicyRefused" ||
				!strings.Contains(verified.Message, test.requirement) {
				t.Fatalf("status after verification refusal = %#v", actual.Status)
			}
			blocked := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionBlocked)
			if blocked == nil || blocked.Status != metav1.ConditionTrue || blocked.Reason != "PolicyRefused" ||
				blocked.Message != verified.Message {
				t.Fatalf("Blocked = %#v, want True PolicyRefused with ArtifactVerified's words", blocked)
			}
			if contains(actual.Finalizers, activeOperationFinalizer) {
				t.Fatal("policy refusal retained the transient finalizer")
			}
			harvested := &batchv1.Job{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(job), harvested); err != nil {
				t.Fatal(err)
			}
			if harvested.Spec.TTLSecondsAfterFinished == nil || *harvested.Spec.TTLSecondsAfterFinished != jobCleanupTTLSeconds {
				t.Fatalf("Job cleanup TTL = %#v", harvested.Spec.TTLSecondsAfterFinished)
			}

			result, err = reconciler.Reconcile(context.Background(), request)
			if err != nil {
				t.Fatalf("blocked Reconcile() error = %v", err)
			}
			if result.RequeueAfter <= 0 {
				t.Fatalf("blocked refusal hot-looped: %#v", result)
			}
			unchanged := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), unchanged); err != nil {
				t.Fatal(err)
			}
			if unchanged.Status.ActiveOperation != nil {
				t.Fatalf("blocked refusal claimed work before interval: %#v", unchanged.Status.ActiveOperation)
			}

			reconciler.Clock = func() time.Time { return unchanged.Status.NextReconciliationTime.Time }
			result, err = reconciler.Reconcile(context.Background(), request)
			if err != nil {
				t.Fatalf("due blocked Reconcile() error = %v", err)
			}
			if result.RequeueAfter != statusPatchRequeue {
				t.Fatalf("due blocked Reconcile() result = %#v, want the next pass after %s", result, statusPatchRequeue)
			}
			refreshing := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), refreshing); err != nil {
				t.Fatal(err)
			}
			if refreshing.Status.ActiveOperation == nil ||
				refreshing.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
				refreshing.Status.Phase != operatorv1alpha1.PhaseResolving {
				t.Fatalf("due verification-refusal refresh status = %#v", refreshing.Status)
			}
			// The read the refusal waits for has not answered it yet.
			if !conditionMatches(refreshing.Status.Conditions, operatorv1alpha1.ConditionBlocked, metav1.ConditionTrue, operatorv1alpha1.ReasonPolicyRefused) {
				t.Fatalf("the Resolve claim moved Blocked: %#v", findCondition(refreshing.Status.Conditions, operatorv1alpha1.ConditionBlocked))
			}
		})
	}
}

// A verification refusal read after the policy was replaced is not the current
// policy's verdict, so the claim is discarded and Verify runs again, as it does
// for a result that satisfied the old policy (verificationPolicyChanged). The
// pass gives the finished Job its cleanup TTL before the claim goes: once no
// claim names the Job, admission admits no TTL for it.
func TestARefusalUnderAReplacedPolicyCollectsItsJob(t *testing.T) {
	t.Parallel()

	policyBytes := []byte("require_digest_pin: true\nrequire_signature: true\n")
	policyDigest := fingerprint.DigestBytes(policyBytes)
	schema := schemaFixture()
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseVerifying
	schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{
		RequestedReference: schema.Spec.Desired.OCIRef,
		ResolvedReference:  "oci://registry.example/team/schema@" + testDigest,
		Digest:             testDigest,
	}
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationVerify, ID: testDigest,
		JobName: "verify-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
		VerificationPolicyUID: testPolicyUID, VerificationPolicyDigest: policyDigest,
	}
	bindActiveInput(t, schema)
	job, pod := terminalWorkload(schema, batchv1.JobComplete)
	frame, err := runner.MarshalFrame(runner.Result{
		ProtocolVersion:          runner.ProtocolVersion,
		Operation:                runner.OperationVerify,
		OperationID:              testDigest,
		ChildExitCode:            2,
		ResolvedDigest:           testDigest,
		VerificationRequirements: []string{"require_signature"},
		VerificationPolicyDigest: policyDigest,
		Error:                    &runner.ResultError{Code: "verification_refused", Message: "artifact does not satisfy the verification policy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	replaced := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: schema.Namespace, Name: schema.Spec.Desired.VerificationPolicyFrom.Name, UID: "verification-policy-v2-uid"},
		Immutable:  ptr(true),
		Data:       map[string]string{schema.Spec.Desired.VerificationPolicyFrom.Key: "require_digest_pin: true\n"},
	}
	reconciler, api := fakeReconciler(t, staticLogs{content: frame}, schema, job, pod, replaced)

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	verified := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionArtifactVerified)
	if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.PhaseVerifying ||
		verified == nil || verified.Reason != "PolicyChanged" {
		t.Fatalf("status after a refusal under a replaced policy = %#v", actual.Status)
	}
	harvested := &batchv1.Job{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(job), harvested); err != nil {
		t.Fatal(err)
	}
	if harvested.Spec.TTLSecondsAfterFinished == nil || *harvested.Spec.TTLSecondsAfterFinished != jobCleanupTTLSeconds {
		t.Fatalf("Job cleanup TTL = %#v, want %d", harvested.Spec.TTLSecondsAfterFinished, jobCleanupTTLSeconds)
	}
}

func TestVerificationResultCannotOutrunPolicyConfigMapUpdate(t *testing.T) {
	t.Parallel()

	verifiedPolicy := []byte("require_digest_pin: true\n")
	currentPolicy := []byte("require_digest_pin: true\nrequire_signature: true\n")
	schema := schemaFixture()
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseVerifying
	schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{
		RequestedReference: schema.Spec.Desired.OCIRef,
		ResolvedReference:  "oci://registry.example/team/schema@" + testDigest,
		Digest:             testDigest,
	}
	schema.Status.Plan = &operatorv1alpha1.CurrentPlanStatus{Fingerprint: testDigest}
	setCondition(schema, operatorv1alpha1.ConditionInSync, metav1.ConditionTrue, "ObservedConverged", "previously converged")
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationVerify, ID: testDigest,
		JobName: "verify-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
		VerificationPolicyUID: testPolicyUID, VerificationPolicyDigest: fingerprint.DigestBytes(verifiedPolicy),
	}
	bindActiveInput(t, schema)
	job, pod := terminalWorkload(schema, batchv1.JobComplete)
	frame, err := runner.MarshalFrame(runner.Result{
		ProtocolVersion:          runner.ProtocolVersion,
		Operation:                runner.OperationVerify,
		OperationID:              testDigest,
		ChildExitCode:            0,
		ResolvedDigest:           testDigest,
		ObservedArtifactType:     dataplane.SchemaArtifactType,
		VerificationPolicyDigest: fingerprint.DigestBytes(verifiedPolicy),
	})
	if err != nil {
		t.Fatal(err)
	}
	policyConfigMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: schema.Namespace, Name: schema.Spec.Desired.VerificationPolicyFrom.Name, UID: "verification-policy-v2-uid"},
		Immutable:  ptr(true),
		Data:       map[string]string{schema.Spec.Desired.VerificationPolicyFrom.Key: string(currentPolicy)},
	}
	reconciler, api := fakeReconciler(t, staticLogs{content: frame}, schema, job, pod, policyConfigMap)

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter != statusPatchRequeue {
		t.Fatalf("changed-verification-policy result = %#v, want the next pass after %s", result, statusPatchRequeue)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	condition := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionArtifactVerified)
	inSync := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionInSync)
	if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.PhaseVerifying ||
		actual.Status.Source.Verified || actual.Status.Plan != nil || condition == nil || condition.Reason != "PolicyChanged" ||
		inSync == nil || inSync.Status != metav1.ConditionFalse || inSync.Reason != "PolicyChanged" {
		t.Fatalf("status after verification policy update = %#v", actual.Status)
	}
	harvested := &batchv1.Job{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(job), harvested); err != nil {
		t.Fatal(err)
	}
	if harvested.Spec.TTLSecondsAfterFinished == nil || *harvested.Spec.TTLSecondsAfterFinished != jobCleanupTTLSeconds {
		t.Fatalf("Job cleanup TTL = %#v", harvested.Spec.TTLSecondsAfterFinished)
	}
}

func TestCompletedJobCleanupPatchMustSucceedBeforeStatusAdvances(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseResolving
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationResolve, ID: testDigest,
		JobName: "resolve-cleanup-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
	}
	bindActiveInput(t, schema)
	job, pod := terminalWorkload(schema, batchv1.JobComplete)
	frame, err := runner.MarshalFrame(runner.Result{
		ProtocolVersion: runner.ProtocolVersion, Operation: runner.OperationResolve,
		OperationID: testDigest, ChildExitCode: 0, ResolvedDigest: testDigest,
		ResolvedReference: "oci://registry.example/team/schema@" + testDigest,
		ResolvedMediaType: "application/vnd.oci.image.manifest.v1+json", ResolvedSize: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciler, api := fakeReconciler(t, staticLogs{content: frame}, schema, job, pod)
	failing := &failFirstJobCleanupPatchClient{Client: api}
	reconciler.Client = failing

	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}
	if _, err := reconciler.Reconcile(context.Background(), request); err == nil {
		t.Fatal("Reconcile() advanced after an injected Job cleanup patch failure")
	}
	unchanged := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), unchanged); err != nil {
		t.Fatal(err)
	}
	if unchanged.Status.ActiveOperation == nil || unchanged.Status.Phase != operatorv1alpha1.PhaseResolving {
		t.Fatalf("status advanced before cleanup was scheduled: %#v", unchanged.Status)
	}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("retry Reconcile() error = %v", err)
	}
	completed := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), completed); err != nil {
		t.Fatal(err)
	}
	if completed.Status.ActiveOperation != nil || completed.Status.Phase != operatorv1alpha1.PhaseVerifying {
		t.Fatalf("retry did not consume result: %#v", completed.Status)
	}
	harvested := &batchv1.Job{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(job), harvested); err != nil {
		t.Fatal(err)
	}
	if harvested.Spec.TTLSecondsAfterFinished == nil || *harvested.Spec.TTLSecondsAfterFinished != jobCleanupTTLSeconds {
		t.Fatalf("Job cleanup TTL = %#v", harvested.Spec.TTLSecondsAfterFinished)
	}
}

func TestFailedApplyWithMissingFrameForcesReadOnlyObservation(t *testing.T) {
	t.Parallel()
	schema := schemaFixture()
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseApplying
	schema.Status.Target.CoordinationDigest = testCoordinationDigest
	schema.Status.Target.IdentityDigest = testDigest
	schema.Status.Plan = &operatorv1alpha1.CurrentPlanStatus{
		Fingerprint: testDigest, ContentDigest: testDigest, CoordinationDigest: testCoordinationDigest,
	}
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationApply, ID: testDigest, InputFingerprint: testDigest,
		JobName: "apply-job", JobUID: "job-uid", StartedAt: metav1.NewTime(time.Now().Add(-time.Minute)), Attempt: 1,
	}
	bindActiveInput(t, schema)
	job, pod := terminalWorkload(schema, batchv1.JobFailed)
	reconciler, api := fakeReconciler(t, staticLogs{}, schema, job, pod)
	reconciler.Locks = targetlock.New(api, api, nil)

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.PhaseVerifyingConvergence {
		t.Fatalf("uncertain apply status = %#v", actual.Status)
	}
	condition := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionApplying)
	if condition == nil || condition.Reason != "OutcomeUnknown" {
		t.Fatalf("Applying condition = %#v", condition)
	}
}

func TestApplyInputsChangedAfterDispatchRemainOutcomeUnknown(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseApplying
	schema.Status.Target.CoordinationDigest = testCoordinationDigest
	schema.Status.Target.IdentityDigest = testDigest
	schema.Status.Plan = &operatorv1alpha1.CurrentPlanStatus{
		Fingerprint: testDigest, ContentDigest: testDigest, CoordinationDigest: testCoordinationDigest,
	}
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationApply, ID: testDigest, InputFingerprint: testDigest,
		JobName: "apply-job", JobUID: "job-uid", StartedAt: metav1.NewTime(time.Now().Add(-time.Minute)), Attempt: 1,
	}
	bindActiveInput(t, schema)
	// A suspend request increments generation after the mutating Job already
	// exists. The stale claim must not be treated like an undispatched plan.
	schema.Generation++
	schema.Spec.Suspend = true
	job, pod := terminalWorkload(schema, batchv1.JobComplete)
	reconciler, api := fakeReconciler(t, staticLogs{}, schema, job, pod)
	reconciler.Locks = targetlock.New(api, api, nil)

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.ActiveOperation != nil || actual.Status.Phase != operatorv1alpha1.PhaseVerifyingConvergence {
		t.Fatalf("changed-input apply status = %#v", actual.Status)
	}
	condition := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionApplying)
	if condition == nil || condition.Reason != "OutcomeUnknown" {
		t.Fatalf("Applying condition = %#v", condition)
	}
}

func TestApplyLockCoordinatesTheSameTargetAcrossSchemaNamespaces(t *testing.T) {
	t.Parallel()

	first := schemaFixture()
	first.Namespace = "team-a"
	first.UID = "schema-a-uid"
	first.Status.Target.CoordinationDigest = testCoordinationDigest
	first.Status.Target.IdentityDigest = testDigest
	first.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationApply, ID: "operation-a",
		CoordinationDigest: testCoordinationDigest, TargetIdentityDigest: testDigest,
		LeaseDurationSeconds: 960, LeaseEpoch: testLeaseEpoch,
	}
	second := first.DeepCopy()
	second.Namespace = "team-b"
	second.Name = "second"
	second.UID = "schema-b-uid"
	second.Status.ActiveOperation.ID = "operation-b"
	second.Status.ActiveOperation.LeaseEpoch = testLeaseEpochOther

	reconciler, api := fakeReconciler(t, staticLogs{}, first, second)
	reconciler.Locks = targetlock.New(api, api, nil)
	acquired, _, err := reconciler.acquireApplyLock(context.Background(), first)
	if err != nil {
		t.Fatalf("acquire first target lock: %v", err)
	}
	if !acquired {
		t.Fatal("first target lock was not acquired")
	}
	acquired, requeueAfter, err := reconciler.acquireApplyLock(context.Background(), second)
	if err != nil {
		t.Fatalf("acquire contending target lock: %v", err)
	}
	if acquired || requeueAfter <= 0 {
		t.Fatalf("cross-namespace target lock = acquired %t, requeue %s; want contention", acquired, requeueAfter)
	}

	leases := &coordinationv1.LeaseList{}
	if err := api.List(context.Background(), leases, client.InNamespace(reconciler.LockNamespace)); err != nil {
		t.Fatal(err)
	}
	if len(leases.Items) != 1 {
		t.Fatalf("coordination namespace contains %d target Leases, want 1", len(leases.Items))
	}
	for _, namespace := range []string{first.Namespace, second.Namespace} {
		local := &coordinationv1.LeaseList{}
		if err := api.List(context.Background(), local, client.InNamespace(namespace)); err != nil {
			t.Fatal(err)
		}
		if len(local.Items) != 0 {
			t.Fatalf("schema namespace %q contains target Leases", namespace)
		}
	}
}

func TestPostApplyObserveClaimPreservesConvergencePhase(t *testing.T) {
	t.Parallel()
	schema := schemaFixture()
	schema.Status.Phase = operatorv1alpha1.PhaseVerifyingConvergence
	schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{
		ResolvedReference: "oci://registry.example/team/schema@" + testDigest,
		Digest:            testDigest, Verified: true, ArtifactType: "application/vnd.stokaro.ptah.schema.v1",
	}
	schema.Status.PendingObservation = &operatorv1alpha1.PendingObservationStatus{
		Outcome: operatorv1alpha1.PendingObservationApplySucceeded, ApplyOperationID: "apply-operation",
		ApplyGeneration: 1,
		Plan: operatorv1alpha1.CurrentPlanStatus{
			ArtifactDigest: testDigest, CoordinationDigest: testCoordinationDigest, TargetIdentityDigest: testDigest,
		},
		Source: operatorv1alpha1.SourceAccessBinding{
			ResolvedReference: schema.Status.Source.ResolvedReference, Digest: testDigest,
		},
		Target: databaseTargetBinding(schema.Spec.Target), CoordinationDigest: testCoordinationDigest,
		LeaseDurationSeconds: 960, LeaseEpoch: testLeaseEpoch,
	}
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	reconciler.Locks = targetlock.New(api, api, nil)

	if _, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.Phase != operatorv1alpha1.PhaseVerifyingConvergence ||
		actual.Status.ActiveOperation == nil || actual.Status.ActiveOperation.Type != operatorv1alpha1.OperationObserve {
		t.Fatalf("post-apply observation claim = %#v", actual.Status)
	}
}

func TestObservePersistsCredentialFreeDriftFindings(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseObserving
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationObserve, ID: "observe-findings",
		JobName: "observe-findings-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
	}
	bindActiveInput(t, schema)
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	wantFindings := []operatorv1alpha1.DriftFindingStatus{
		{Category: "columns_modified", Count: 1, Severity: "error"},
		{Category: "tables_added", Count: 2, Severity: "safe"},
	}
	runnerFindings := []runner.DriftFindingSummary{
		{Category: "columns_modified", Count: 1, Severity: "error"},
		{Category: "tables_added", Count: 2, Severity: "safe"},
	}

	if _, err := reconciler.consumeResult(context.Background(), schema, nil, runner.Result{
		Operation:            runner.OperationObserve,
		CoordinationDigest:   testCoordinationDigest,
		TargetIdentityDigest: testDigest,
		DriftReportDigest:    testDigest,
		ObservedDialect:      "postgresql",
		ObservedDrift:        true,
		HighestDriftSeverity: "error",
		DriftFindingCount:    3,
		DriftFindings:        runnerFindings,
	}, nil, 0); err != nil {
		t.Fatalf("consumeResult() Observe error = %v", err)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.Target.HighestDriftSeverity != "error" || actual.Status.Target.DriftFindingCount != 3 ||
		!reflect.DeepEqual(actual.Status.Target.DriftFindings, wantFindings) {
		t.Fatalf("persisted drift summary = %#v", actual.Status.Target)
	}
	if actual.Status.ActiveOperation != nil || actual.Status.NextReconciliationTime == nil ||
		!actual.Status.NextReconciliationTime.Time.Equal(reconciler.now()) {
		t.Fatalf("Observe retired without a persisted deadline for Plan: active=%v next=%v", actual.Status.ActiveOperation, actual.Status.NextReconciliationTime)
	}
}

// An observation's inventory reaches status kind by kind, and the next
// observation replaces it: one whose Ptah counted nothing leaves none, rather
// than the counts of a database as it was before.
func TestObservePersistsTheInventoryAndReplacesIt(t *testing.T) {
	t.Parallel()

	observing := func(id string) *operatorv1alpha1.PtahSchema {
		schema := schemaFixture()
		schema.Finalizers = []string{activeOperationFinalizer}
		schema.Status.Phase = operatorv1alpha1.PhaseObserving
		schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
			Type: operatorv1alpha1.OperationObserve, ID: id,
			JobName: id + "-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
		}
		bindActiveInput(t, schema)
		return schema
	}
	observed := func(inventory []runner.DriftInventorySummary) runner.Result {
		return runner.Result{
			Operation: runner.OperationObserve, CoordinationDigest: testCoordinationDigest,
			TargetIdentityDigest: testDigest, DriftReportDigest: testDigest, ObservedDialect: "postgresql",
			ObservedDrift: true, HighestDriftSeverity: "safe", DriftFindingCount: 1,
			DriftFindings:  []runner.DriftFindingSummary{{Category: "tables_removed", Count: 1, Severity: "safe"}},
			DriftInventory: inventory,
		}
	}
	read := func(api client.Client, schema *operatorv1alpha1.PtahSchema) *operatorv1alpha1.PtahSchema {
		actual := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
			t.Fatal(err)
		}
		return actual
	}

	first := observing("observe-counted")
	reconciler, api := fakeReconciler(t, staticLogs{}, first)
	if _, err := reconciler.consumeResult(context.Background(), first, nil, observed([]runner.DriftInventorySummary{
		{Kind: "columns", Desired: 87, Observed: 87},
		{Kind: "ptah.run/pgextension/extension-change", Desired: 1, Observed: 0},
		{Kind: "tables", Desired: 11, Observed: 12},
	}), nil, 0); err != nil {
		t.Fatalf("consumeResult() Observe error = %v", err)
	}
	counted := read(api, first)
	if want := []operatorv1alpha1.ObjectInventoryStatus{
		{Kind: "columns", Desired: 87, Observed: 87},
		{Kind: "ptah.run/pgextension/extension-change", Desired: 1, Observed: 0},
		{Kind: "tables", Desired: 11, Observed: 12},
	}; !reflect.DeepEqual(counted.Status.Target.Inventory, want) {
		t.Fatalf("persisted inventory = %#v, want %#v", counted.Status.Target.Inventory, want)
	}

	second := observing("observe-uncounted")
	second.Status.Target = counted.Status.Target
	reconciler, api = fakeReconciler(t, staticLogs{}, second)
	if _, err := reconciler.consumeResult(context.Background(), second, nil, observed(nil), nil, 0); err != nil {
		t.Fatalf("consumeResult() Observe error = %v", err)
	}
	if uncounted := read(api, second); uncounted.Status.Target.Inventory != nil {
		t.Fatalf("an observation that counted nothing kept the inventory %#v", uncounted.Status.Target.Inventory)
	}
}

// Some drift has no category in the native report, as a grant had before
// Ptah v0.16.0: it says drift and lists no finding. The Observe frame arrives through the Pod log the way a
// runner writes it, and the schema has to move on to the Plan that decides
// what the grant needs, with status recording drift and a zero count. What a
// plan holding a GRANT does under Always is
// TestDeferredPlanConsumptionPersistsRefreshDeadlineAtomically's to show.
func TestGrantOnlyDriftGoesFromObserveToPlan(t *testing.T) {
	t.Parallel()

	policyBytes := "policy"
	schema := schemaFixture()
	schema.Spec.Policy.Apply = operatorv1alpha1.ApplyPolicyAlways
	schema.Finalizers = []string{activeOperationFinalizer}
	schema.Status.Phase = operatorv1alpha1.PhaseObserving
	schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{
		ResolvedReference:        "oci://registry.example/team/schema@" + testDigest,
		Digest:                   testDigest,
		ArtifactType:             dataplane.SchemaArtifactType,
		Verified:                 true,
		VerificationPolicyUID:    testPolicyUID,
		VerificationPolicyDigest: fingerprint.DigestBytes([]byte(policyBytes)),
	}
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationObserve, ID: "observe-grant-only",
		JobName: "observe-grant-only-job", JobUID: "job-uid", StartedAt: metav1.Now(), Attempt: 1,
	}
	bindActiveInput(t, schema)
	job, pod := terminalWorkload(schema, batchv1.JobComplete)
	frame := safetyRunnerFrame(t, runner.Result{
		ProtocolVersion:      runner.ProtocolVersion,
		Operation:            runner.OperationObserve,
		OperationID:          schema.Status.ActiveOperation.ID,
		ChildExitCode:        0,
		CoordinationDigest:   testCoordinationDigest,
		TargetIdentityDigest: testDigest,
		DriftReportDigest:    safetyOtherDigest,
		ObservedDialect:      "postgres",
		ObservedDrift:        true,
		HighestDriftSeverity: "safe",
	})
	policyConfigMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: schema.Namespace, Name: schema.Spec.Desired.VerificationPolicyFrom.Name, UID: testPolicyUID,
		},
		Immutable: ptr(true),
		Data:      map[string]string{schema.Spec.Desired.VerificationPolicyFrom.Key: policyBytes},
	}
	reconciler, api := fakeReconciler(t, staticLogs{content: frame}, schema, job, pod, policyConfigMap)
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("Reconcile() harvesting Observe error = %v", err)
	}
	observed := safetyGetSchema(t, api, schema)
	target := observed.Status.Target
	if observed.Status.ActiveOperation != nil || observed.Status.Phase != operatorv1alpha1.PhasePlanning {
		t.Fatalf("after Observe: phase %q, active operation %#v; want Planning with nothing claimed",
			observed.Status.Phase, observed.Status.ActiveOperation)
	}
	if target.LastObservedAt == nil || target.DriftReportDigest != safetyOtherDigest ||
		target.HighestDriftSeverity != "safe" || target.DriftFindingCount != 0 ||
		len(target.DriftFindings) != 0 {
		t.Fatalf("status.target = %#v, want drift recorded with a safe severity and no findings", target)
	}
	if !conditionMatches(observed.Status.Conditions, operatorv1alpha1.ConditionDriftDetected,
		metav1.ConditionUnknown, operatorv1alpha1.ReasonScopedPlanPending) {
		t.Fatalf("DriftDetected = %#v, want Unknown until the scoped plan decides",
			findCondition(observed.Status.Conditions, operatorv1alpha1.ConditionDriftDetected))
	}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("Reconcile() claiming Plan error = %v", err)
	}
	planning := safetyGetSchema(t, api, schema)
	if planning.Status.ActiveOperation == nil || planning.Status.ActiveOperation.Type != operatorv1alpha1.OperationPlan {
		t.Fatalf("after the next pass: phase %q, active operation %#v; want a Plan claim",
			planning.Status.Phase, planning.Status.ActiveOperation)
	}
}

func TestPostApplyProofUsesImmutableTargetBeforeBlockingUnsupportedEngine(t *testing.T) {
	t.Parallel()

	schema := safetyPostApplyObserveSchema(t)
	schema.Status.ActiveOperation = nil
	schema.Spec.Target.Engine = "SQLite"
	schema.Generation++
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("claim immutable post-Apply observation: %v", err)
	}
	observing := safetyGetSchema(t, api, schema)
	if observing.Status.ActiveOperation == nil ||
		observing.Status.ActiveOperation.Type != operatorv1alpha1.OperationObserve ||
		observing.Status.ActiveOperation.Target == nil ||
		observing.Status.ActiveOperation.Target.Engine != operatorv1alpha1.DatabaseEnginePostgreSQL {
		t.Fatalf("post-Apply observation did not retain its PostgreSQL target: %#v", observing.Status)
	}
	if _, err := reconciler.consumeResult(context.Background(), observing, nil, runner.Result{
		Operation:            runner.OperationObserve,
		CoordinationDigest:   observing.Status.PendingObservation.CoordinationDigest,
		TargetIdentityDigest: observing.Status.PendingObservation.Plan.TargetIdentityDigest,
		DriftReportDigest:    testDigest,
		ObservedDialect:      "postgresql",
	}, nil, 0); err != nil {
		t.Fatalf("complete immutable post-Apply observation: %v", err)
	}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("claim immutable post-Apply plan: %v", err)
	}
	planning := safetyGetSchema(t, api, schema)
	if planning.Status.ActiveOperation == nil ||
		planning.Status.ActiveOperation.Type != operatorv1alpha1.OperationPlan ||
		planning.Status.ActiveOperation.Target == nil ||
		planning.Status.ActiveOperation.Target.Engine != operatorv1alpha1.DatabaseEnginePostgreSQL {
		t.Fatalf("post-Apply plan did not retain its PostgreSQL target: %#v", planning.Status)
	}
	if _, err := reconciler.consumeResult(context.Background(), planning, nil, runner.Result{
		Operation:            runner.OperationPlan,
		CoordinationDigest:   planning.Status.PendingObservation.CoordinationDigest,
		TargetIdentityDigest: planning.Status.PendingObservation.Plan.TargetIdentityDigest,
		PlanOutcome:          runner.PlanOutcomeNoChanges,
	}, nil, 0); err != nil {
		t.Fatalf("complete immutable post-Apply plan: %v", err)
	}
	proved := safetyGetSchema(t, api, schema)
	if proved.Status.ActiveOperation != nil || proved.Status.PendingObservation != nil ||
		proved.Status.Applied == nil || proved.Status.Applied.PlanFingerprint != "plan-fingerprint" {
		t.Fatalf("post-Apply proof did not commit before the engine fence: %#v", proved.Status)
	}

	if _, err := reconciler.Reconcile(context.Background(), request); err != nil {
		t.Fatalf("persist unsupported-engine fence after proof: %v", err)
	}
	blocked := safetyGetSchema(t, api, schema)
	if blocked.Status.Phase != operatorv1alpha1.PhaseBlocked ||
		blocked.Status.ObservedGeneration != blocked.Generation ||
		!conditionMatches(
			blocked.Status.Conditions,
			operatorv1alpha1.ConditionEngineSupported,
			metav1.ConditionFalse,
			operatorv1alpha1.ReasonUnsupportedEngine,
		) {
		t.Fatalf("unsupported engine was not blocked after mandatory proof: %#v", blocked.Status)
	}
	assertNoSchemaJobs(t, api, blocked)
}

func TestAlwaysPolicyMakesSafePlanReadyWithoutClaimingApprovalIsRequired(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Spec.Policy.Apply = operatorv1alpha1.ApplyPolicyAlways
	plan := &operatorv1alpha1.PtahSchemaPlan{Spec: operatorv1alpha1.PtahSchemaPlanSpec{Destructive: false}}

	setPlanPolicyStatus(schema, plan)

	if schema.Status.Phase != operatorv1alpha1.PhaseReadyToApply {
		t.Fatalf("phase = %q, want ReadyToApply", schema.Status.Phase)
	}
	condition := findCondition(schema.Status.Conditions, operatorv1alpha1.ConditionApprovalRequired)
	if condition == nil || condition.Status != metav1.ConditionFalse || condition.Reason != "NotRequired" {
		t.Fatalf("ApprovalRequired condition = %#v", condition)
	}
}

func TestAlwaysPolicyStillRequiresApprovalForDestructivePlan(t *testing.T) {
	t.Parallel()

	schema := schemaFixture()
	schema.Spec.Policy.Apply = operatorv1alpha1.ApplyPolicyAlways
	schema.Spec.Policy.AllowDestructive = true
	plan := &operatorv1alpha1.PtahSchemaPlan{Spec: operatorv1alpha1.PtahSchemaPlanSpec{Destructive: true}}

	setPlanPolicyStatus(schema, plan)

	if schema.Status.Phase != operatorv1alpha1.PhaseAwaitingApproval {
		t.Fatalf("phase = %q, want AwaitingApproval", schema.Status.Phase)
	}
	condition := findCondition(schema.Status.Conditions, operatorv1alpha1.ConditionApprovalRequired)
	if condition == nil || condition.Status != metav1.ConditionTrue {
		t.Fatalf("ApprovalRequired condition = %#v", condition)
	}
}

func TestBlockedPolicyWaitsUntilPersistedRefreshDeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)

	for _, test := range []struct {
		name        string
		apply       operatorv1alpha1.ApplyPolicy
		destructive bool
	}{
		{name: "destructive changes disabled", apply: operatorv1alpha1.ApplyPolicyAlways, destructive: true},
		{name: "apply disabled", apply: operatorv1alpha1.ApplyPolicyNever},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			schema := blockedPolicySchema(test.apply, test.destructive)
			next := metav1.NewTime(now.Add(4 * time.Minute))
			schema.Status.NextReconciliationTime = &next
			wantPlan := schema.Status.Plan.DeepCopy()
			reconciler, api := fakeReconciler(t, staticLogs{}, schema)

			result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)})
			if err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			if result.RequeueAfter != 4*time.Minute {
				t.Fatalf("Reconcile() result = %#v, want persisted-deadline wait", result)
			}
			actual := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
				t.Fatal(err)
			}
			if actual.Status.ActiveOperation != nil || actual.Status.NextReconciliationTime == nil ||
				!actual.Status.NextReconciliationTime.Time.Equal(next.Time) || !reflect.DeepEqual(actual.Status.Plan, wantPlan) {
				t.Fatalf("blocked status changed before deadline: %#v", actual.Status)
			}
		})
	}
}

func TestDueBlockedPolicyClaimsResolveWithoutClearingCurrentPlan(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)

	for _, test := range []struct {
		name        string
		apply       operatorv1alpha1.ApplyPolicy
		destructive bool
	}{
		{name: "destructive changes disabled", apply: operatorv1alpha1.ApplyPolicyAlways, destructive: true},
		{name: "apply disabled", apply: operatorv1alpha1.ApplyPolicyNever},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			schema := blockedPolicySchema(test.apply, test.destructive)
			dueAt := metav1.NewTime(now)
			schema.Status.NextReconciliationTime = &dueAt
			wantPlan := schema.Status.Plan.DeepCopy()
			reconciler, api := fakeReconciler(t, staticLogs{}, schema)

			result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)})
			if err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			if result.RequeueAfter != statusPatchRequeue {
				t.Fatalf("Reconcile() result = %#v, want the next pass after %s", result, statusPatchRequeue)
			}
			actual := &operatorv1alpha1.PtahSchema{}
			if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
				t.Fatal(err)
			}
			if actual.Status.ActiveOperation == nil || actual.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
				actual.Status.Phase != operatorv1alpha1.PhaseResolving || !schemaClaimDeadlineHeld(actual) ||
				!reflect.DeepEqual(actual.Status.Plan, wantPlan) {
				t.Fatalf("due blocked refresh status = %#v", actual.Status)
			}
		})
	}
}

func TestBlockedStatusWithoutDeadlineClaimsResolveImmediately(t *testing.T) {
	t.Parallel()
	schema := blockedPolicySchema(operatorv1alpha1.ApplyPolicyAlways, true)
	wantPlan := schema.Status.Plan.DeepCopy()
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)

	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if result.RequeueAfter != statusPatchRequeue {
		t.Fatalf("Reconcile() result = %#v, want the next pass after %s", result, statusPatchRequeue)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.ActiveOperation == nil || actual.Status.ActiveOperation.Type != operatorv1alpha1.OperationResolve ||
		!reflect.DeepEqual(actual.Status.Plan, wantPlan) {
		t.Fatalf("blocked refresh status without a deadline = %#v", actual.Status)
	}
}

func TestWaitBlockedPersistsFutureRefreshDeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	schema := schemaFixture()
	schema.Spec.Interval = metav1.Duration{Duration: 7 * time.Minute}
	reconciler, api := fakeReconciler(t, staticLogs{}, schema)
	current := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), current); err != nil {
		t.Fatal(err)
	}

	result, err := reconciler.waitBlocked(context.Background(), current, "ApplyDisabled", "Policy records plans but does not apply them")
	if err != nil {
		t.Fatalf("waitBlocked() error = %v", err)
	}
	if result.RequeueAfter != 7*time.Minute {
		t.Fatalf("waitBlocked() result = %#v", result)
	}
	actual := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), actual); err != nil {
		t.Fatal(err)
	}
	wantNext := now.Add(7 * time.Minute)
	if actual.Status.Phase != operatorv1alpha1.PhaseBlocked || actual.Status.NextReconciliationTime == nil ||
		!actual.Status.NextReconciliationTime.Time.Equal(wantNext) {
		t.Fatalf("persisted blocked status = %#v, want deadline %s", actual.Status, wantNext)
	}

	restartResult, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schema)})
	if err != nil {
		t.Fatalf("restart Reconcile() error = %v", err)
	}
	if restartResult.RequeueAfter != 7*time.Minute {
		t.Fatalf("restart Reconcile() result = %#v, want persisted-deadline wait", restartResult)
	}
	afterRestart := &operatorv1alpha1.PtahSchema{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), afterRestart); err != nil {
		t.Fatal(err)
	}
	if afterRestart.Status.ActiveOperation != nil || afterRestart.Status.NextReconciliationTime == nil ||
		!afterRestart.Status.NextReconciliationTime.Time.Equal(wantNext) {
		t.Fatalf("restart changed blocked deadline: %#v", afterRestart.Status)
	}
}

func blockedPolicySchema(apply operatorv1alpha1.ApplyPolicy, destructive bool) *operatorv1alpha1.PtahSchema {
	schema := schemaFixture()
	schema.Spec.Interval = metav1.Duration{Duration: 10 * time.Minute}
	schema.Spec.Policy.Apply = apply
	schema.Spec.Policy.AllowDestructive = !destructive
	schema.Status.Phase = operatorv1alpha1.PhaseBlocked
	schema.Status.Plan = &operatorv1alpha1.CurrentPlanStatus{
		Name: "blocked-plan", UID: "blocked-plan-uid", Fingerprint: testDigest,
		ContentDigest: testDigest, ArtifactDigest: testDigest, Destructive: destructive,
		ExecutionBindingID: testExecutionBindingID,
		ControllerImage:    testControllerImage,
		ControllerRevision: testControllerRevision, ControllerStateVersion: testControllerStateVersion,
		PtahVersion: "v0.3.0", ExecutorImage: "example.invalid/ptah@" + testDigest,
		RunnerImage: "example.invalid/operator@" + testDigest, RunnerProtocolVersion: int32(runner.ProtocolVersion),
	}
	if destructive {
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "PolicyBlocked", "Plan is blocked by destructive-change policy")
	} else {
		setCondition(schema, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, "ApplyDisabled", "Plan is ready but apply is disabled")
	}
	return schema
}

func schemaFixture() *operatorv1alpha1.PtahSchema {
	return &operatorv1alpha1.PtahSchema{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "app", UID: "schema-uid", Generation: 1},
		Spec: operatorv1alpha1.PtahSchemaSpec{
			Target: operatorv1alpha1.DatabaseTargetSpec{
				Engine: operatorv1alpha1.DatabaseEnginePostgreSQL, CoordinationKey: testCoordinationKey,
				URLFrom: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "database"}, Key: "url"},
			},
			Desired: operatorv1alpha1.SourceSpec{
				OCIRef:                 "oci://registry.example/team/schema:stable",
				VerificationPolicyFrom: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "policy"}, Key: "policy.yaml"},
			},
		},
		Status: operatorv1alpha1.PtahSchemaStatus{
			ObservedGeneration: 1,
			ExecutionBinding: &operatorv1alpha1.ExecutionBindingStatus{
				Epoch:                  testExecutionBindingID,
				ControllerStateVersion: testControllerStateVersion, PtahVersion: "v0.3.0",
				ExecutorImage:         "example.invalid/ptah@" + testDigest,
				RunnerProtocolVersion: int32(runner.ProtocolVersion),
			},
			Conditions: []metav1.Condition{{
				Type:               operatorv1alpha1.ConditionEngineSupported,
				Status:             metav1.ConditionTrue,
				Reason:             string(operatorv1alpha1.ReasonSupportedEngine),
				Message:            "Database engine \"PostgreSQL\" is supported",
				ObservedGeneration: 1,
			}},
		},
	}
}

func terminalWorkload(schema *operatorv1alpha1.PtahSchema, conditionType batchv1.JobConditionType) (*batchv1.Job, *corev1.Pod) {
	ensureTestAdmissionSnapshot(schema)
	ensureTestPlanSealKeyDigest(schema)
	annotations := map[string]string{
		workload.AnnotationAdmissionSnapshotDigest: schema.Status.ActiveOperation.AdmissionSnapshot.Digest,
		workload.AnnotationExecutionBindingID:      schema.Status.ActiveOperation.ExecutionBindingID,
	}
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: annotations}}
	template.Spec.Containers = testPlanSealKeyContainers(schema.Status.ActiveOperation.Type)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: schema.Namespace, Name: schema.Status.ActiveOperation.JobName, UID: "job-uid", Annotations: annotations, OwnerReferences: []metav1.OwnerReference{schemaControllerReference(schema)}},
		Spec:       batchv1.JobSpec{Template: template},
		Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: conditionType, Status: corev1.ConditionTrue}}},
	}
	priority := int32(0)
	preemption := corev1.PreemptLowerPriority
	seconds := int64(300)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: schema.Namespace, Name: generatedTerminalPodName(job.Name, "abc12"), GenerateName: job.Name + "-", UID: "pod-uid",
		Labels: map[string]string{"job-name": job.Name}, Annotations: annotations, OwnerReferences: []metav1.OwnerReference{jobControllerReference(job)},
	}, Spec: corev1.PodSpec{
		ServiceAccountName: "default", Priority: &priority, PreemptionPolicy: &preemption,
		// ValidatePodSpec accepts only the admission mutations its snapshot
		// declares and otherwise requires an exact match with the Job
		// template above, so a live Pod for a Plan operation carries the
		// same container that template does.
		Containers: template.Spec.Containers,
		Tolerations: []corev1.Toleration{
			{Key: "node.kubernetes.io/not-ready", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &seconds},
			{Key: "node.kubernetes.io/unreachable", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &seconds},
		},
	}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name: executorContainerName, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}},
	}}}}
	return job, pod
}

func generatedTerminalPodName(jobName, suffix string) string {
	prefix := jobName + "-"
	if len(prefix) > 58 {
		prefix = prefix[:58]
	}
	return prefix + suffix
}

// testPlanSealKeyContainers is the one container a Plan operation's Pod
// template carries in these fixtures, holding the seal key
// validateAdoptedJobIntent's CarrySealedPlanKey requires on a live Plan Job.
// Every other operation type carries none, matching the real Builder.
// ensureTestAdmissionSnapshot and terminalWorkload both build their template
// from this, so a Plan claim's persisted snapshot digest and its Job's own
// template digest agree exactly the way a real dispatch's always do.
func testPlanSealKeyContainers(operationType operatorv1alpha1.OperationType) []corev1.Container {
	return testPlanSealKeyContainersFor(operationType, testSchemaSealKey.PublicKey())
}

// testPlanSealKeyContainersFor is testPlanSealKeyContainers with an explicit
// key, for a fixture that simulates a Plan Job dispatched under a key other
// than testSchemaSealKey (a restart, before the current process's key).
func testPlanSealKeyContainersFor(operationType operatorv1alpha1.OperationType, key planseal.PublicKey) []corev1.Container {
	if operationType != operatorv1alpha1.OperationPlan {
		return nil
	}
	return []corev1.Container{{
		Name: executorContainerName,
		Env:  []corev1.EnvVar{{Name: runner.EnvPlanSealPublicKey, Value: key.Encode()}},
	}}
}

func ensureTestAdmissionSnapshot(schema *operatorv1alpha1.PtahSchema) {
	if schema.Status.ActiveOperation.AdmissionSnapshot != nil {
		return
	}
	schema.Status.ActiveOperation.AdmissionSnapshot = testAdmissionSnapshotFor(schema.Status.ActiveOperation, testSchemaSealKey.PublicKey())
}

// testAdmissionSnapshotFor computes the admission snapshot a real dispatch
// would have persisted for operation's Pod template, its Plan seal key
// container (if any) sealed to key. planSealMismatchFixture calls it
// directly, with the key a Plan Job was actually dispatched under, so a
// stale-restart fixture's persisted snapshot stays consistent with the Job
// it describes rather than with this package's default key.
func testAdmissionSnapshotFor(
	operation *operatorv1alpha1.ActiveOperationStatus, key planseal.PublicKey,
) *operatorv1alpha1.PodAdmissionSnapshot {
	return testAdmissionSnapshotOf(&corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				workload.AnnotationExecutionBindingID: operation.ExecutionBindingID,
			},
		},
		Spec: corev1.PodSpec{Containers: testPlanSealKeyContainersFor(operation.Type, key)},
	})
}

// testAdmissionSnapshotOf is the admission snapshot a real dispatch would
// have persisted for template.
func testAdmissionSnapshotOf(template *corev1.PodTemplateSpec) *operatorv1alpha1.PodAdmissionSnapshot {
	policy := corev1.PreemptLowerPriority
	templateDigest, err := podintent.DigestTemplate(template)
	if err != nil {
		panic(err)
	}
	snapshot := &operatorv1alpha1.PodAdmissionSnapshot{
		Version:        podintent.SnapshotVersion,
		TemplateDigest: templateDigest,
		ServiceAccount: operatorv1alpha1.ServiceAccountAdmissionSnapshot{Object: operatorv1alpha1.AdmissionObjectBinding{
			Name: "default", UID: "default-service-account-uid", ResourceVersion: "1",
		}},
		PriorityClass:                       operatorv1alpha1.PriorityClassAdmissionSnapshot{Value: 0, PreemptionPolicy: &policy},
		DefaultTolerationsEnabled:           true,
		DefaultNotReadyTolerationSeconds:    300,
		DefaultUnreachableTolerationSeconds: 300,
		ExtendedResourceTolerationEnabled:   false,
		AlwaysPullImagesEnabled:             false,
	}
	copy := *snapshot
	digest, err := fingerprint.DigestCanonicalJSON(copy)
	if err != nil {
		panic(err)
	}
	snapshot.Digest = digest
	return snapshot
}

// ensureTestPlanSealKeyDigest backfills the digest a real dispatch always
// records for a Plan claim, the same way ensureTestAdmissionSnapshot backfills
// the snapshot: a fixture that predates the seal key, or that never mentions
// it, gets the one every fakeReconciler can actually open (testSchemaSealKey)
// rather than an empty digest CarrySealedPlanKey refuses outright. A fixture
// proving a stale or mismatched key sets its own digest first, which this
// leaves alone.
func ensureTestPlanSealKeyDigest(schema *operatorv1alpha1.PtahSchema) {
	if schema.Status.ActiveOperation.Type != operatorv1alpha1.OperationPlan ||
		schema.Status.ActiveOperation.PlanSealPublicKeyDigest != "" {
		return
	}
	schema.Status.ActiveOperation.PlanSealPublicKeyDigest = planSealPublicKeyDigest(testSchemaSealKey.PublicKey())
}

func TestTerminalWorkloadFixtureMatchesImmutableIntent(t *testing.T) {
	t.Parallel()
	schema := schemaFixture()
	schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationResolve, ID: "fixture-operation", JobName: "fixture-job", Attempt: 1,
		ExecutionBindingID: schema.Status.ExecutionBinding.Epoch,
	}
	job, pod := terminalWorkload(schema, batchv1.JobComplete)
	expected, err := (fakeJobs{}).Build(schema, *schema.Status.ActiveOperation, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateJobIntent(job, expected, schema); err != nil {
		t.Fatalf("Job fixture: %v", err)
	}
	if err := validatePodIntent(pod, job, schema.Status.ActiveOperation.AdmissionSnapshot); err != nil {
		t.Fatalf("Pod fixture: %v", err)
	}
}

func TestValidatePodIntentRequiresAPIServerGeneratedName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		jobName string
		mutate  func(*corev1.Pod)
		wantErr bool
	}{
		{name: "normal name", jobName: "fixture-job"},
		{name: "truncated long name", jobName: strings.Repeat("a", 60)},
		{
			name:    "explicit clone",
			jobName: "fixture-job",
			mutate:  func(pod *corev1.Pod) { pod.GenerateName = "" },
			wantErr: true,
		},
		{
			name:    "malformed suffix",
			jobName: "fixture-job",
			mutate:  func(pod *corev1.Pod) { pod.Name = "fixture-job-ab-c1" },
			wantErr: true,
		},
		{
			name:    "untruncated long prefix",
			jobName: strings.Repeat("a", 60),
			mutate:  func(pod *corev1.Pod) { pod.Name = pod.GenerateName + "abc12" },
			wantErr: true,
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			schema := schemaFixture()
			schema.Status.ActiveOperation = &operatorv1alpha1.ActiveOperationStatus{
				Type: operatorv1alpha1.OperationResolve, ID: "fixture-operation", JobName: test.jobName, Attempt: 1,
			}
			job, pod := terminalWorkload(schema, batchv1.JobComplete)
			if test.mutate != nil {
				test.mutate(pod)
			}
			err := validatePodIntent(pod, job, schema.Status.ActiveOperation.AdmissionSnapshot)
			if test.wantErr {
				if err == nil {
					t.Fatal("validatePodIntent() accepted a Pod without the exact API-server generated-name chain")
				}
				if !strings.Contains(err.Error(), "exact Job-generated name") {
					t.Fatalf("validatePodIntent() error = %q, want generated-name failure", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("validatePodIntent() rejected a valid generated Pod name: %v", err)
			}
		})
	}
}

func schemaControllerReference(schema *operatorv1alpha1.PtahSchema) metav1.OwnerReference {
	return *metav1.NewControllerRef(schema, operatorv1alpha1.GroupVersion.WithKind("PtahSchema"))
}

func jobControllerReference(job *batchv1.Job) metav1.OwnerReference {
	return *metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job"))
}

// testSchemaSealKey is the one key pair every fakeReconciler is given, so a
// test that seals a fixture Plan result with it can rely on the reconciler
// under test being able to open it, and a test proving a restart -- a
// different key pair -- can prove it against this one specifically.
var testSchemaSealKey = mustGenerateTestSealKey()

func mustGenerateTestSealKey() planseal.KeyPair {
	key, err := planseal.Generate()
	if err != nil {
		panic(err)
	}
	return key
}

// stampJobCreation dates a Job the way the API server does when it accepts
// one, by now: the clock of the reconciler that creates it, which the fake API
// server shares. The fake client leaves a created object's creationTimestamp
// zero, and a Job's stop bound counts from its creation until the Job
// controller starts it (jobStopBound), so a Job dated nowhere would be past its
// bound the moment it is read back. Only a Job is dated: no other kind's
// creation reaches a decision these fixtures make.
func stampJobCreation(object client.Object, now func() time.Time) {
	if job, ok := object.(*batchv1.Job); ok && job.CreationTimestamp.IsZero() {
		job.CreationTimestamp = metav1.NewTime(now())
	}
}

func fakeReconciler(t *testing.T, logs PodLogReader, objects ...client.Object) (*SchemaReconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{operatorv1alpha1.AddToScheme, batchv1.AddToScheme, corev1.AddToScheme, coordinationv1.AddToScheme, nodev1.AddToScheme, schedulingv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	hasDefaultServiceAccount := false
	for _, object := range objects {
		if serviceAccount, ok := object.(*corev1.ServiceAccount); ok && serviceAccount.Namespace == "team-a" && serviceAccount.Name == "default" {
			hasDefaultServiceAccount = true
		}
	}
	if !hasDefaultServiceAccount {
		objects = append(objects, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a", Name: "default", UID: "default-service-account-uid", ResourceVersion: "1",
		}})
	}
	var reconciler *SchemaReconciler
	api := withEventIndex(withRealmIndexes(fake.NewClientBuilder().WithScheme(scheme))).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, writer client.WithWatch, object client.Object, options ...client.CreateOption) error {
				stampJobCreation(object, reconciler.now)
				return writer.Create(ctx, object, options...)
			},
		}).
		WithStatusSubresource(&operatorv1alpha1.PtahSchema{}, &operatorv1alpha1.PtahSchemaPlan{}, &operatorv1alpha1.PtahSchemaApproval{}, &batchv1.Job{}).
		WithIndex(&operatorv1alpha1.PtahSchemaApproval{}, approvalSchemaIndex, func(object client.Object) []string {
			approval := object.(*operatorv1alpha1.PtahSchemaApproval)
			return []string{approval.Spec.SchemaRef.Name}
		}).
		WithObjects(objects...).Build()
	clock := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	testClock := &safetyClock{now: clock}
	reconciler = &SchemaReconciler{
		Client: api, APIReader: api, Scheme: scheme, Logs: logs, Jobs: fakeJobs{},
		SealKey:          testSchemaSealKey,
		LockNamespace:    "ptah-system",
		Clock:            testClock.Now,
		AdmissionOptions: podintent.DefaultOptions(),
	}
	reconciler.Locks = targetlock.New(api, api, testClock)
	seedFixtureLocks(t, reconciler, api, objects)
	return reconciler, api
}

func seedFixtureLocks(t *testing.T, reconciler *SchemaReconciler, api client.Client, objects []client.Object) {
	t.Helper()
	for _, object := range objects {
		schema, ok := object.(*operatorv1alpha1.PtahSchema)
		if !ok {
			continue
		}
		var request targetlock.Request
		switch {
		case schema.Status.PendingObservation != nil && schema.Status.PendingObservation.LeaseEpoch != "":
			request = reconciler.pendingLockRequest(schema, schema.Status.PendingObservation)
		case schema.Status.ActiveOperation != nil && schema.Status.ActiveOperation.LeaseEpoch != "" &&
			(schema.Status.ActiveOperation.Type == operatorv1alpha1.OperationApply || schema.Status.ActiveOperation.Type == operatorv1alpha1.OperationPlan):
			operation := schema.Status.ActiveOperation
			request = targetlock.Request{
				CoordinationNamespace: reconciler.LockNamespace,
				CoordinationDigest:    operation.CoordinationDigest,
				Holder: targetlock.Holder{
					SchemaUID: schema.UID, OperationID: operation.ID,
				},
				Duration: time.Duration(operation.LeaseDurationSeconds) * time.Second,
			}
		default:
			continue
		}
		result, err := reconciler.Locks.Acquire(context.Background(), request)
		if err != nil {
			t.Fatalf("seed fixture target lock: %v", err)
		}
		if !result.Acquired {
			continue
		}
		stored := &operatorv1alpha1.PtahSchema{}
		if err := api.Get(context.Background(), client.ObjectKeyFromObject(schema), stored); err != nil {
			t.Fatalf("read schema for fixture target lock: %v", err)
		}
		if stored.Status.PendingObservation != nil {
			stored.Status.PendingObservation.LeaseEpoch = result.Epoch
			schema.Status.PendingObservation.LeaseEpoch = result.Epoch
		}
		if stored.Status.ActiveOperation != nil {
			stored.Status.ActiveOperation.LeaseEpoch = result.Epoch
			schema.Status.ActiveOperation.LeaseEpoch = result.Epoch
			if stored.Status.ActiveOperation.InputFingerprint != "" {
				inputs, inputErr := operationInputs(stored, stored.Status.ActiveOperation.Type)
				if inputErr != nil {
					t.Fatalf("rebind fixture operation after target lock acquisition: %v", inputErr)
				}
				digest, digestErr := fingerprint.DigestCanonicalJSON(inputs)
				if digestErr != nil {
					t.Fatalf("fingerprint rebound fixture operation: %v", digestErr)
				}
				stored.Status.ActiveOperation.InputFingerprint = digest
				schema.Status.ActiveOperation.InputFingerprint = digest
			}
		}
		if err := api.Status().Update(context.Background(), stored); err != nil {
			t.Fatalf("persist fixture target lock epoch: %v", err)
		}
	}
}

func contains(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func findCondition(conditions []metav1.Condition, conditionType string) *metav1.Condition {
	for i := range conditions {
		if conditions[i].Type == conditionType {
			return &conditions[i]
		}
	}
	return nil
}

func conditionMatches(
	conditions []metav1.Condition,
	conditionType string,
	status metav1.ConditionStatus,
	reason operatorv1alpha1.ConditionReason,
) bool {
	condition := findCondition(conditions, conditionType)
	return condition != nil && condition.Status == status && condition.Reason == string(reason)
}

func assertNoSchemaWork(t *testing.T, api client.Client, schema *operatorv1alpha1.PtahSchema) {
	t.Helper()
	assertNoSchemaJobs(t, api, schema)

	plans := &operatorv1alpha1.PtahSchemaPlanList{}
	if err := api.List(context.Background(), plans, client.InNamespace(schema.Namespace)); err != nil {
		t.Fatal(err)
	}
	for i := range plans.Items {
		if plans.Items[i].Spec.SchemaRef.UID == schema.UID {
			t.Fatalf("unsupported schema created plan %s", plans.Items[i].Name)
		}
	}
	approvals := &operatorv1alpha1.PtahSchemaApprovalList{}
	if err := api.List(context.Background(), approvals, client.InNamespace(schema.Namespace)); err != nil {
		t.Fatal(err)
	}
	for i := range approvals.Items {
		if approvals.Items[i].Spec.SchemaRef.UID == schema.UID {
			t.Fatalf("unsupported schema created approval %s", approvals.Items[i].Name)
		}
	}
}

func assertNoSchemaJobs(t *testing.T, api client.Client, schema *operatorv1alpha1.PtahSchema) {
	t.Helper()
	jobs := &batchv1.JobList{}
	if err := api.List(context.Background(), jobs, client.InNamespace(schema.Namespace)); err != nil {
		t.Fatal(err)
	}
	for i := range jobs.Items {
		if ownedByUID(jobs.Items[i].OwnerReferences, schema.UID) {
			t.Fatalf("schema owns unexpected Job %s", jobs.Items[i].Name)
		}
	}
}

func bindActiveInput(t *testing.T, schema *operatorv1alpha1.PtahSchema) {
	t.Helper()
	operation := schema.Status.ActiveOperation
	if operation == nil {
		t.Fatal("bindActiveInput requires an active operation")
	}
	if schema.Status.ExecutionBinding == nil {
		schema.Status.ExecutionBinding = &operatorv1alpha1.ExecutionBindingStatus{
			Epoch:                  testExecutionBindingID,
			ControllerStateVersion: testControllerStateVersion, PtahVersion: "v0.3.0",
			ExecutorImage:         "example.invalid/ptah@" + testDigest,
			RunnerProtocolVersion: int32(runner.ProtocolVersion),
		}
	}
	if operation.ExecutionBindingID == "" {
		operation.ExecutionBindingID = schema.Status.ExecutionBinding.Epoch
	}
	if schema.Status.Plan != nil && schema.Status.Plan.ExecutionBindingID == "" {
		schema.Status.Plan.ExecutionBindingID = schema.Status.ExecutionBinding.Epoch
	}
	if operation.Type == operatorv1alpha1.OperationVerify {
		if operation.VerificationPolicyUID == "" {
			operation.VerificationPolicyUID = schema.Status.Source.VerificationPolicyUID
			if operation.VerificationPolicyUID == "" {
				operation.VerificationPolicyUID = testPolicyUID
			}
		}
		if operation.VerificationPolicyDigest == "" {
			operation.VerificationPolicyDigest = schema.Status.Source.VerificationPolicyDigest
			if operation.VerificationPolicyDigest == "" {
				operation.VerificationPolicyDigest = testDigest
			}
		}
	}
	if operation.Type == operatorv1alpha1.OperationApply {
		artifactDigest := testDigest
		if schema.Status.Plan != nil && schema.Status.Plan.ArtifactDigest != "" {
			artifactDigest = schema.Status.Plan.ArtifactDigest
		}
		if schema.Status.Source.Digest == "" {
			schema.Status.Source.Digest = artifactDigest
		}
		if schema.Status.Source.ResolvedReference == "" {
			schema.Status.Source.ResolvedReference = "oci://registry.example/team/schema@" + schema.Status.Source.Digest
		}
		schema.Status.Source.Verified = true
		if schema.Status.Source.VerificationPolicyUID == "" {
			schema.Status.Source.VerificationPolicyUID = testPolicyUID
		}
		if schema.Status.Source.VerificationPolicyDigest == "" {
			schema.Status.Source.VerificationPolicyDigest = testDigest
		}
		if schema.Status.Plan != nil && schema.Status.Plan.ArtifactDigest == "" {
			schema.Status.Plan.ArtifactDigest = schema.Status.Source.Digest
		}
		if schema.Status.Plan != nil && schema.Status.Plan.VerificationPolicyUID == "" {
			schema.Status.Plan.VerificationPolicyUID = schema.Status.Source.VerificationPolicyUID
		}
		if schema.Status.Plan != nil && schema.Status.Plan.VerificationPolicyDigest == "" {
			schema.Status.Plan.VerificationPolicyDigest = schema.Status.Source.VerificationPolicyDigest
		}
		if schema.Status.ActiveOperation.CoordinationDigest == "" {
			schema.Status.ActiveOperation.CoordinationDigest = schema.Status.Target.CoordinationDigest
			if schema.Status.ActiveOperation.CoordinationDigest == "" {
				schema.Status.ActiveOperation.CoordinationDigest = testCoordinationDigest
			}
		}
		if schema.Status.ActiveOperation.TargetIdentityDigest == "" {
			schema.Status.ActiveOperation.TargetIdentityDigest = schema.Status.Target.IdentityDigest
		}
		if schema.Status.Plan != nil && schema.Status.Plan.CoordinationDigest == "" {
			schema.Status.Plan.CoordinationDigest = schema.Status.ActiveOperation.CoordinationDigest
		}
		if schema.Status.Plan != nil && schema.Status.Plan.TargetIdentityDigest == "" {
			schema.Status.Plan.TargetIdentityDigest = schema.Status.ActiveOperation.TargetIdentityDigest
		}
		if schema.Status.ActiveOperation.Target == nil {
			target := databaseTargetBinding(schema.Spec.Target)
			schema.Status.ActiveOperation.Target = &target
		}
		if schema.Status.ActiveOperation.Source == nil {
			schema.Status.ActiveOperation.Source = artifactAccessBinding(schema)
		}
		if schema.Status.ActiveOperation.LeaseDurationSeconds == 0 {
			schema.Status.ActiveOperation.LeaseDurationSeconds = 960
		}
		if schema.Status.ActiveOperation.DispatchNotAfter == nil {
			deadline := metav1.NewTime(schema.Status.ActiveOperation.StartedAt.Add(
				time.Duration(schema.Status.ActiveOperation.LeaseDurationSeconds)*time.Second - time.Minute,
			))
			schema.Status.ActiveOperation.DispatchNotAfter = &deadline
		}
		if schema.Status.ActiveOperation.ExecutionNotAfter == nil {
			schema.Status.ActiveOperation.ExecutionNotAfter = schema.Status.ActiveOperation.DispatchNotAfter.DeepCopy()
		}
		if schema.Status.ActiveOperation.TerminationGracePeriodSeconds == 0 {
			schema.Status.ActiveOperation.TerminationGracePeriodSeconds = 30
		}
	}
	if operation.Type == operatorv1alpha1.OperationObserve || operation.Type == operatorv1alpha1.OperationPlan {
		if schema.Status.Source.Digest == "" {
			schema.Status.Source.Digest = testDigest
		}
		if schema.Status.Source.ResolvedReference == "" {
			schema.Status.Source.ResolvedReference = "oci://registry.example/team/schema@" + schema.Status.Source.Digest
		}
		schema.Status.Source.Verified = true
		if schema.Status.Source.ArtifactType == "" {
			schema.Status.Source.ArtifactType = dataplane.SchemaArtifactType
		}
		if pending := schema.Status.PendingObservation; pending != nil {
			operation.CoordinationDigest = pending.CoordinationDigest
			operation.TargetIdentityDigest = pending.Plan.TargetIdentityDigest
			operation.LeaseDurationSeconds = pending.LeaseDurationSeconds
			operation.LeaseEpoch = pending.LeaseEpoch
			target := pending.Target
			operation.Target = &target
			operation.Source = pending.Source.DeepCopy()
			operation.ObservationExclude = append([]string(nil), pending.Exclude...)
			operation.ObservationSeverity = pending.DriftSeverity
			operation.ObservationDev = pending.Dev.DeepCopy()
			operation.ObservationConnectTimeout = pending.ConnectTimeout
			operation.ObservationLockTimeout = pending.LockTimeout
		} else {
			if operation.CoordinationDigest == "" {
				operation.CoordinationDigest = testCoordinationDigest
			}
			if operation.TargetIdentityDigest == "" {
				operation.TargetIdentityDigest = schema.Status.Target.IdentityDigest
			}
			if operation.Target == nil {
				target := databaseTargetBinding(schema.Spec.Target)
				operation.Target = &target
			}
			if operation.Source == nil {
				operation.Source = artifactAccessBinding(schema)
			}
			if operation.Type == operatorv1alpha1.OperationPlan {
				if operation.LeaseDurationSeconds == 0 {
					operation.LeaseDurationSeconds = 960
				}
				if operation.LeaseEpoch == "" {
					operation.LeaseEpoch = testLeaseEpoch
				}
			}
		}
	}
	if operation.Type == operatorv1alpha1.OperationApply && operation.LeaseEpoch == "" {
		operation.LeaseEpoch = testLeaseEpoch
	}
	if schemaClaimHoldsLock(schema) && operation.JobUID != "" {
		operation.DispatchStarted = true
	}
	inputs, err := operationInputs(schema, schema.Status.ActiveOperation.Type)
	if err != nil {
		t.Fatal(err)
	}
	if operation.Type == operatorv1alpha1.OperationVerify {
		inputs["verification_policy_uid"] = string(operation.VerificationPolicyUID)
		inputs["verification_policy_digest"] = operation.VerificationPolicyDigest
	}
	digest, err := fingerprint.DigestCanonicalJSON(inputs)
	if err != nil {
		t.Fatal(err)
	}
	schema.Status.ActiveOperation.InputFingerprint = digest
}

func mustTestCoordinationDigest() string {
	digest, err := fingerprint.DatabaseCoordinationDigest(string(operatorv1alpha1.DatabaseEnginePostgreSQL), "team-a", testCoordinationKey)
	if err != nil {
		panic(err)
	}
	return digest
}

// The applied record names the plan it ran, from the same snapshot as
// everything else in it. Reading the reference off status.plan instead would
// name whichever plan the controller had reached by then, which is not the plan
// the record is about.
func TestAppliedStatusForNamesThePlanItWasBuiltFrom(t *testing.T) {
	now := metav1.NewTime(time.Unix(1764000000, 0).UTC())
	snapshot := operatorv1alpha1.CurrentPlanStatus{
		Name:        "ptah-plan-0123456789abcdef01234567",
		UID:         types.UID("ba9f6a1e-7d6f-4f57-9e0c-1f0d7ec1a111"),
		Fingerprint: "sha256:" + strings.Repeat("a", 64),
	}

	applied := appliedStatusFor(snapshot, now)

	if applied.PlanRef.Name != snapshot.Name || applied.PlanRef.UID != snapshot.UID {
		t.Fatalf("the applied record names %+v, and the plan it was built from is %s/%s",
			applied.PlanRef, snapshot.Name, snapshot.UID)
	}
	// The fingerprint stays: the reference says which object to read, and the
	// fingerprint says whether the object read is the one this record is about.
	if applied.PlanFingerprint != snapshot.Fingerprint {
		t.Fatalf("the applied record carries the fingerprint %q, want %q", applied.PlanFingerprint, snapshot.Fingerprint)
	}
}
