package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// An Apply Pod whose node cannot pull its image is also an Apply Pod that has
// not been Ready, and stays so past applyUnaccountedAfter. The waiting reason
// names the cause a person can fix, so the resource keeps saying
// PodImagePullError however long the Pod waits, and ApplyUnaccounted is never
// written or recorded for it.

// pullingApplyPod leaves the stored pod Pending on node node-pulling with its
// executor waiting in ImagePullBackOff and not Ready since since, and the
// stored job with that Pod active and none Ready.
func pullingApplyPod(t *testing.T, api client.Client, job *batchv1.Job, dispatched *corev1.Pod, since time.Time) *corev1.Pod {
	t.Helper()

	ctx := context.Background()
	pod := &corev1.Pod{}
	if err := api.Get(ctx, client.ObjectKeyFromObject(dispatched), pod); err != nil {
		t.Fatal(err)
	}
	pod.Spec.NodeName = "node-pulling"
	if err := api.Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	pod.Status.Phase = corev1.PodPending
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: executorContainerName,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
			Reason: imagePullBackOff, Message: `Back-off pulling image "registry.example/ptah:missing"`,
		}},
	}}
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

func imagePullWords(pod *corev1.Pod, job *batchv1.Job) string {
	return fmt.Sprintf("Job %s cannot start its Pod: the node cannot pull the image of container %s in Pod %s. "+
		"The kubelet says why: kubectl describe pod -n %s %s",
		job.Name, executorContainerName, pod.Name, pod.Namespace, pod.Name)
}

func TestASchemaApplyPodThatCannotPullItsImageIsNotReportedUnaccounted(t *testing.T) {
	t.Parallel()

	run := admittedUnstartedSchemaApplyRun(t)
	since := run.reconciler.now().Truncate(time.Second)
	pod := pullingApplyPod(t, run.api, run.job, run.pod, since)
	want := imagePullWords(pod, run.job)
	applyUnaccountedEvents(run.recorder)

	for _, at := range []time.Duration{time.Second, applyUnaccountedAfter, applyUnaccountedAfter + time.Minute} {
		now := since.Add(at)
		run.reconciler.Clock = func() time.Time { return now }
		run.reconcileOnce(t)
		ready := meta.FindStatusCondition(safetyGetSchema(t, run.api, run.schema).Status.Conditions, operatorv1alpha1.ConditionReady)
		if ready == nil || ready.Status != metav1.ConditionFalse ||
			ready.Reason != string(operatorv1alpha1.ReasonPodImagePullError) || ready.Message != want {
			t.Fatalf("Ready %s after the Pod stopped being Ready = %#v, want False/PodImagePullError saying %q", at, ready, want)
		}
		if events := applyUnaccountedEvents(run.recorder); len(events) != 0 {
			t.Fatalf("a Pod that cannot pull its image was recorded unaccounted %s after it stopped being Ready: %q", at, events)
		}
	}
}

func TestAMigrationApplyPodThatCannotPullItsImageIsNotReportedUnaccounted(t *testing.T) {
	t.Parallel()

	run := unstartedMigrationApplyRun(t)
	since := run.reconciler.now().Truncate(time.Second)
	pod := pullingApplyPod(t, run.api, run.job, run.pod, since)
	want := imagePullWords(pod, run.job)
	applyUnaccountedEvents(run.recorder)

	for _, at := range []time.Duration{time.Second, applyUnaccountedAfter, applyUnaccountedAfter + time.Minute} {
		now := since.Add(at)
		run.reconciler.Clock = func() time.Time { return now }
		stored := reconcileMigration(t, run.reconciler, run.api, run.migration)
		progressing := meta.FindStatusCondition(stored.Status.Conditions, operatorv1alpha1.ConditionMigrationProgressing)
		if progressing == nil || progressing.Reason != string(operatorv1alpha1.ReasonPodImagePullError) || progressing.Message != want {
			t.Fatalf("Progressing %s after the Pod stopped being Ready = %#v, want PodImagePullError saying %q", at, progressing, want)
		}
		if events := applyUnaccountedEvents(run.recorder); len(events) != 0 {
			t.Fatalf("a Pod that cannot pull its image was recorded unaccounted %s after it stopped being Ready: %q", at, events)
		}
	}
}
