package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// A node that stops reporting has its Pods marked not Ready by the node
// lifecycle controller, and nothing more: the Job stays active, and the Apply's
// claim renews the database Lease, since a node cut off from the API server may
// still reach the database. The fake client runs no node lifecycle controller,
// so each row writes what it leaves: the executor Running as last reported, and
// Ready False since the moment the node was marked.

const applyUnaccountedEvent = "Warning ApplyUnaccounted "

// applyUnaccountedEvents is every ApplyUnaccounted Event recorded since the
// last call.
func applyUnaccountedEvents(recorder *record.FakeRecorder) []string {
	var found []string
	for {
		select {
		case event := <-recorder.Events:
			if strings.HasPrefix(event, applyUnaccountedEvent) {
				found = append(found, event)
			}
		default:
			return found
		}
	}
}

// cutOffApplyPod leaves the stored pod Running on node node-cut-off and not
// Ready since since, and the stored job with that Pod active and none Ready.
func cutOffApplyPod(t *testing.T, api client.Client, job *batchv1.Job, dispatched *corev1.Pod, since time.Time) *corev1.Pod {
	t.Helper()

	ctx := context.Background()
	pod := &corev1.Pod{}
	if err := api.Get(ctx, client.ObjectKeyFromObject(dispatched), pod); err != nil {
		t.Fatal(err)
	}
	pod.Spec.NodeName = "node-cut-off"
	if err := api.Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	runningExecutorPod(pod)
	pod.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(since),
	}}
	if err := api.Status().Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	stored := &batchv1.Job{}
	if err := api.Get(ctx, client.ObjectKeyFromObject(job), stored); err != nil {
		t.Fatal(err)
	}
	stored.Status.Active, stored.Status.Ready = 1, nil
	if err := api.Status().Update(ctx, stored); err != nil {
		t.Fatal(err)
	}
	return pod
}

// readyApplyJob has the job count its Pod Ready again.
func readyApplyJob(t *testing.T, api client.Client, job *batchv1.Job) {
	t.Helper()

	stored := &batchv1.Job{}
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(job), stored); err != nil {
		t.Fatal(err)
	}
	stored.Status.Ready = new(int32(1))
	if err := api.Status().Update(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
}

func applyUnaccountedWords(pod *corev1.Pod, job *batchv1.Job, since time.Time) string {
	return fmt.Sprintf("Pod %s of Job %s on node node-cut-off has not been Ready since %s, so the operator cannot account for the Apply. "+
		"The database Lease stays held until the Pod is proven stopped. "+
		"Once node node-cut-off is known to be shut down, taint it node.kubernetes.io/out-of-service=nodeshutdown:NoExecute, and Kubernetes fails the Pod",
		pod.Name, job.Name, since.UTC().Format(time.RFC3339))
}

// A live schema reports its Apply unaccounted for once the Pod has been not
// Ready for five minutes, says so once, and keeps the claim and the Lease. A
// Pod that is Ready again takes the report back.
func TestALiveSchemaApplyReportsAPodNotReadyForFiveMinutes(t *testing.T) {
	t.Parallel()

	run := admittedUnstartedSchemaApplyRun(t)
	claim := safetyGetSchema(t, run.api, run.schema).Status.ActiveOperation
	if claim == nil || claim.Type != operatorv1alpha1.OperationApply || claim.JobUID != run.job.UID {
		t.Fatalf("the run is not an Apply claim that recorded its Job: %#v", claim)
	}
	holder := leaseHolder(testDatabaseLease(t, run.api, run.reconciler.LockNamespace))
	if holder == "" {
		t.Fatal("the Apply holds no database Lease, so the row cannot show it kept one")
	}
	since := run.reconciler.now().Truncate(time.Second)
	pod := cutOffApplyPod(t, run.api, run.job, run.pod, since)
	want := applyUnaccountedWords(pod, run.job, since)
	applyUnaccountedEvents(run.recorder)

	written := ""
	for _, step := range []struct {
		at       time.Duration
		reason   operatorv1alpha1.ConditionReason
		recorded bool
	}{
		{at: applyUnaccountedAfter - time.Second, reason: operatorv1alpha1.ReasonOperationInProgress},
		{at: applyUnaccountedAfter, reason: operatorv1alpha1.ReasonApplyUnaccounted, recorded: true},
		{at: applyUnaccountedAfter + time.Minute, reason: operatorv1alpha1.ReasonApplyUnaccounted},
	} {
		at := since.Add(step.at)
		run.reconciler.Clock = func() time.Time { return at }
		run.reconcileOnce(t)
		stored := safetyGetSchema(t, run.api, run.schema)
		ready := meta.FindStatusCondition(stored.Status.Conditions, operatorv1alpha1.ConditionReady)
		if ready == nil || ready.Status != metav1.ConditionFalse || ready.Reason != string(step.reason) {
			t.Fatalf("Ready %s after the Pod stopped being Ready = %#v, want False/%s", step.at, ready, step.reason)
		}
		if step.reason == operatorv1alpha1.ReasonApplyUnaccounted && ready.Message != want {
			t.Fatalf("Ready %s after the Pod stopped being Ready says %q, want %q", step.at, ready.Message, want)
		}
		events := applyUnaccountedEvents(run.recorder)
		if step.recorded != (len(events) == 1) || len(events) > 1 || (step.recorded && events[0] != applyUnaccountedEvent+want) {
			t.Fatalf("a pass %s after the Pod stopped being Ready recorded %q, want one Warning: %t", step.at, events, step.recorded)
		}
		if step.at > applyUnaccountedAfter && stored.ResourceVersion != written {
			t.Fatalf("a pass with the same report wrote status: %s to %s", written, stored.ResourceVersion)
		}
		written = stored.ResourceVersion
		if stored.Status.ActiveOperation == nil || stored.Status.ActiveOperation.ID != claim.ID {
			t.Fatalf("the report retired the claim %s after the Pod stopped being Ready: %#v", step.at, stored.Status.ActiveOperation)
		}
		if held := leaseHolder(testDatabaseLease(t, run.api, run.reconciler.LockNamespace)); held != holder {
			t.Fatalf("the database Lease is held by %q %s after the Pod stopped being Ready, want the Apply's %q", held, step.at, holder)
		}
	}

	readyApplyJob(t, run.api, run.job)
	run.reconcileOnce(t)
	ready := meta.FindStatusCondition(safetyGetSchema(t, run.api, run.schema).Status.Conditions, operatorv1alpha1.ConditionReady)
	if ready == nil || ready.Reason != string(operatorv1alpha1.ReasonOperationInProgress) {
		t.Fatalf("Ready once the Pod is Ready again = %#v, want OperationInProgress", ready)
	}
	if events := applyUnaccountedEvents(run.recorder); len(events) != 0 {
		t.Fatalf("a Pod Ready again recorded %q", events)
	}
}

// A migration reports the same on Progressing, and keeps the claim and the
// Lease the same way.
func TestALiveMigrationApplyReportsAPodNotReadyForFiveMinutes(t *testing.T) {
	t.Parallel()

	run := unstartedMigrationApplyRun(t)
	claim := readMigration(t, run.api, run.migration).Status.ActiveOperation
	if claim == nil || claim.JobUID != run.job.UID {
		t.Fatalf("the run is not an Apply claim that recorded its Job: %#v", claim)
	}
	holder := leaseHolder(migrationDatabaseLease(t, run.api, run.reconciler.LockNamespace, claim.CoordinationDigest))
	if holder == "" {
		t.Fatal("the Apply holds no database Lease, so the row cannot show it kept one")
	}
	since := run.reconciler.now().Truncate(time.Second)
	pod := cutOffApplyPod(t, run.api, run.job, run.pod, since)
	want := applyUnaccountedWords(pod, run.job, since)
	applyUnaccountedEvents(run.recorder)

	for _, step := range []struct {
		at       time.Duration
		status   metav1.ConditionStatus
		reason   operatorv1alpha1.ConditionReason
		recorded bool
	}{
		{at: applyUnaccountedAfter - time.Second, status: metav1.ConditionTrue, reason: operatorv1alpha1.ReasonOperationInProgress},
		{at: applyUnaccountedAfter, status: metav1.ConditionFalse, reason: operatorv1alpha1.ReasonApplyUnaccounted, recorded: true},
		{at: applyUnaccountedAfter + time.Minute, status: metav1.ConditionFalse, reason: operatorv1alpha1.ReasonApplyUnaccounted},
	} {
		at := since.Add(step.at)
		run.reconciler.Clock = func() time.Time { return at }
		stored := reconcileMigration(t, run.reconciler, run.api, run.migration)
		progressing := meta.FindStatusCondition(stored.Status.Conditions, operatorv1alpha1.ConditionMigrationProgressing)
		if progressing == nil || progressing.Status != step.status || progressing.Reason != string(step.reason) {
			t.Fatalf("Progressing %s after the Pod stopped being Ready = %#v, want %s/%s", step.at, progressing, step.status, step.reason)
		}
		if step.reason == operatorv1alpha1.ReasonApplyUnaccounted && progressing.Message != want {
			t.Fatalf("Progressing %s after the Pod stopped being Ready says %q, want %q", step.at, progressing.Message, want)
		}
		events := applyUnaccountedEvents(run.recorder)
		if step.recorded != (len(events) == 1) || len(events) > 1 || (step.recorded && events[0] != applyUnaccountedEvent+want) {
			t.Fatalf("a pass %s after the Pod stopped being Ready recorded %q, want one Warning: %t", step.at, events, step.recorded)
		}
		if stored.Status.ActiveOperation == nil || stored.Status.ActiveOperation.ID != claim.ID {
			t.Fatalf("the report retired the claim %s after the Pod stopped being Ready: %#v", step.at, stored.Status.ActiveOperation)
		}
		lease := migrationDatabaseLease(t, run.api, run.reconciler.LockNamespace, claim.CoordinationDigest)
		if held := leaseHolder(lease); held != holder {
			t.Fatalf("the database Lease is held by %q %s after the Pod stopped being Ready, want the Apply's %q", held, step.at, holder)
		}
	}

	readyApplyJob(t, run.api, run.job)
	stored := reconcileMigration(t, run.reconciler, run.api, run.migration)
	progressing := meta.FindStatusCondition(stored.Status.Conditions, operatorv1alpha1.ConditionMigrationProgressing)
	if progressing == nil || progressing.Status != metav1.ConditionTrue || progressing.Reason != string(operatorv1alpha1.ReasonOperationInProgress) {
		t.Fatalf("Progressing once the Pod is Ready again = %#v, want True/OperationInProgress", progressing)
	}
}

// Each row is one Job and its Pods, read at a fixed instant. Only a Pod of the
// Job, on a node, not terminal, and not Ready for at least the bound is named,
// and of several the one not Ready the longest.
func TestUnaccountedApplyPodNamesOnlyAPodNotReadyPastTheBound(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	since := now.Add(-applyUnaccountedAfter)
	job := func(active, terminating, ready int32) *batchv1.Job {
		return &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "ptah-apply-app", UID: "job-uid"},
			Status:     batchv1.JobStatus{Active: active, Terminating: &terminating, Ready: &ready},
		}
	}
	pod := func(name string, notReadySince time.Time, change func(*corev1.Pod)) *corev1.Pod {
		owner := job(1, 0, 0)
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: owner.Namespace, Name: name, UID: types.UID("uid-" + name),
				Labels:            map[string]string{batchv1.ControllerUidLabel: string(owner.UID)},
				OwnerReferences:   []metav1.OwnerReference{jobControllerReference(owner)},
				CreationTimestamp: metav1.NewTime(notReadySince.Add(-time.Hour)),
			},
			Spec: corev1.PodSpec{NodeName: "node-cut-off"},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{
				Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(notReadySince),
			}}},
		}
		if change != nil {
			change(pod)
		}
		return pod
	}
	named := func(name string, at time.Time) string {
		return fmt.Sprintf("Pod %s of Job ptah-apply-app on node node-cut-off has not been Ready since %s,", name, at.Format(time.RFC3339))
	}
	for _, row := range []struct {
		name string
		job  *batchv1.Job
		pods []*corev1.Pod
		want string
	}{
		{name: "not Ready for the bound", job: job(1, 0, 0), pods: []*corev1.Pod{pod("a", since, nil)}, want: named("a", since)},
		{name: "not Ready a second short of the bound", job: job(1, 0, 0), pods: []*corev1.Pod{pod("a", since.Add(time.Second), nil)}},
		{name: "a terminating Pod not Ready for the bound", job: job(0, 1, 0), pods: []*corev1.Pod{pod("a", since, func(pod *corev1.Pod) {
			pod.DeletionTimestamp, pod.Finalizers = new(metav1.NewTime(since)), []string{"example.invalid/kubelet-confirmation"}
		})}, want: named("a", since)},
		{name: "no Ready condition, created before the bound", job: job(1, 0, 0), pods: []*corev1.Pod{pod("a", since, func(pod *corev1.Pod) {
			pod.Status.Conditions, pod.CreationTimestamp = nil, metav1.NewTime(since)
		})}, want: named("a", since)},
		{name: "Ready", job: job(1, 0, 0), pods: []*corev1.Pod{pod("a", since, func(pod *corev1.Pod) {
			pod.Status.Conditions[0].Status = corev1.ConditionTrue
		})}},
		{name: "a Job that counts a Ready Pod", job: job(1, 0, 1), pods: []*corev1.Pod{pod("a", since, nil)}},
		{name: "a Job with no Pod active or terminating", job: job(0, 0, 0), pods: []*corev1.Pod{pod("a", since, nil)}},
		{name: "a Pod that failed", job: job(1, 0, 0), pods: []*corev1.Pod{pod("a", since, func(pod *corev1.Pod) {
			pod.Status.Phase = corev1.PodFailed
		})}},
		{name: "a Pod that succeeded", job: job(1, 0, 0), pods: []*corev1.Pod{pod("a", since, func(pod *corev1.Pod) {
			pod.Status.Phase = corev1.PodSucceeded
		})}},
		{name: "a Pod on no node", job: job(1, 0, 0), pods: []*corev1.Pod{pod("a", since, func(pod *corev1.Pod) {
			pod.Spec.NodeName = ""
		})}},
		{name: "a Pod another Job owns", job: job(1, 0, 0), pods: []*corev1.Pod{pod("a", since, func(pod *corev1.Pod) {
			pod.OwnerReferences[0].UID = "another-job-uid"
		})}},
		{name: "the Pod not Ready longest", job: job(2, 0, 0), pods: []*corev1.Pod{
			pod("a", since, nil), pod("b", since.Add(-time.Minute), nil),
		}, want: named("b", since.Add(-time.Minute))},
		{name: "of two not Ready as long, the first by name", job: job(2, 0, 0), pods: []*corev1.Pod{
			pod("b", since, nil), pod("a", since, nil),
		}, want: named("a", since)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			builder := fake.NewClientBuilder().WithScheme(scheme.Scheme)
			for _, pod := range row.pods {
				builder = builder.WithObjects(pod)
			}
			got, err := unaccountedApplyPod(context.Background(), builder.Build(), row.job, now)
			if err != nil {
				t.Fatalf("unaccountedApplyPod() error = %v", err)
			}
			if !strings.HasPrefix(got, row.want) || (row.want == "") != (got == "") {
				t.Fatalf("unaccountedApplyPod() = %q, want it to begin %q", got, row.want)
			}
		})
	}
}

// A read holds the database Lease too, but writes nothing, and its Job is let
// go of at its stop bound. Only an Apply's Pod is reported unaccounted for. A
// refusal or a Pod that cannot start says why the Pod is not Ready, and comes
// first.
func TestOnlyAnApplysPodIsReportedUnaccounted(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "ptah-apply-app", UID: "job-uid", CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
		Status:     batchv1.JobStatus{Active: 1},
	}
	cutOff := func() *corev1.Pod {
		pod := configurationErrorPod(job, "", "")
		pod.Spec.NodeName = "node-cut-off"
		runningExecutorPod(pod)
		pod.Status.Conditions = []corev1.PodCondition{{
			Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-applyUnaccountedAfter)),
		}}
		return pod
	}
	cannotStart := func() *corev1.Pod {
		pod := cutOff()
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: executorContainerName, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
				Reason: createContainerConfigError, Message: missingSecretText,
			}},
		}}
		return pod
	}
	unaccounted := &metav1.Condition{Reason: string(operatorv1alpha1.ReasonApplyUnaccounted), Message: "reported earlier"}
	for _, row := range []struct {
		name        string
		pod         func() *corev1.Pod
		apply       bool
		current     *metav1.Condition
		wantReason  operatorv1alpha1.ConditionReason
		wantChanged bool
	}{
		{name: "an Apply", pod: cutOff, apply: true, wantReason: operatorv1alpha1.ReasonApplyUnaccounted, wantChanged: true},
		{name: "a read", pod: cutOff},
		{name: "an Apply whose Pod cannot start", pod: cannotStart, apply: true, wantReason: operatorv1alpha1.ReasonPodConfigurationError, wantChanged: true},
		{name: "an Apply reported earlier, Ready again", pod: func() *corev1.Pod {
			pod := cutOff()
			pod.Status.Conditions[0].Status = corev1.ConditionTrue
			return pod
		}, apply: true, current: unaccounted, wantChanged: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reader := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(row.pod()).Build()
			change, err := judgePodAdmission(context.Background(), reader, job, now, row.current, row.apply)
			if err != nil {
				t.Fatalf("judgePodAdmission() error = %v", err)
			}
			if change.reason != row.wantReason || change.reported != (row.wantReason != "") || change.changed != row.wantChanged {
				t.Fatalf("judgePodAdmission() = %#v, want reason %q, changed=%t", change, row.wantReason, row.wantChanged)
			}
		})
	}
}
