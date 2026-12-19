package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/workload"
)

const (
	// eventInvolvedObjectUIDField is the field selector the core Events API
	// serves for the object an Event is about. The fake client in the unit
	// suites needs an index under the same name.
	eventInvolvedObjectUIDField = "involvedObject.uid"
	// failedCreateEventReason is what the Job controller records against a
	// Job whose Pod the API server refused to create.
	failedCreateEventReason = "FailedCreate"
	// podCreationRefusalGrace is how long a Job may stand without a Pod
	// before its Events are read. The Job controller creates the Pod within
	// a second of seeing the Job, so an earlier read is a read on the normal
	// path, and there the API server's answer is what the next pass sees.
	podCreationRefusalGrace = 10 * time.Second
	// podCreationRefusalMessageLimit bounds the refusal text the condition
	// carries; setCondition bounds the whole message after it.
	podCreationRefusalMessageLimit = 768
	// createContainerConfigError is the waiting reason the kubelet writes for a
	// container whose configuration it cannot build. It retries by itself.
	createContainerConfigError = "CreateContainerConfigError"
	// createContainerError is the waiting reason the kubelet writes for a
	// container the runtime refused to create, and errImagePull,
	// imagePullBackOff and invalidImageName the ones it writes for an image
	// the node cannot pull (pkg/kubelet/images). The kubelet retries each by
	// itself.
	createContainerError = "CreateContainerError"
	errImagePull         = "ErrImagePull"
	imagePullBackOff     = "ImagePullBackOff"
	invalidImageName     = "InvalidImageName"
	// failedMountEventReason is what the kubelet records against a Pod whose
	// volume it cannot set up, and mountSetUpFailure begins the message that
	// says which volume and why (pkg/volume/util/operationexecutor,
	// GenerateError). The kubelet records the same reason, in other words,
	// when its wait for every volume times out; those name no cause.
	failedMountEventReason = "FailedMount"
	mountSetUpFailure      = "MountVolume.SetUp failed for volume "
	// combinedEvents is what the kubelet's event aggregator puts in front of
	// a message once it has seen many similar ones.
	combinedEvents = "(combined from similar events): "
)

// podCreationRefusal says why a Job that has never had a Pod is not getting
// one, when the Job controller has said so. A Pod the API server refuses --
// a validating policy the namespace runs, a mutating webhook whose change the
// Pod-intent webhook then refuses, a quota, a LimitRange -- leaves the Job
// with nothing active and nothing terminal, and the only record is the
// FailedCreate Event the Job controller writes against it. The Job holds its
// own deadline whatever this reads, and a policy that stops refusing lets the
// controller's next attempt through; this only tells the reader why the
// operation stands still.
//
// The read goes to the API server rather than the cache, because Events are
// not watched: caching every Event in the cluster to answer this question for
// the rare stuck Job would cost more than the question.
func podCreationRefusal(
	ctx context.Context,
	reader client.Reader,
	job *batchv1.Job,
	now time.Time,
) (string, bool, error) {
	if job == nil || job.UID == "" || job.Status.Active > 0 || job.Status.Succeeded > 0 || job.Status.Failed > 0 {
		return "", false, nil
	}
	if !job.CreationTimestamp.IsZero() && now.Sub(job.CreationTimestamp.Time) < podCreationRefusalGrace {
		return "", false, nil
	}
	events := &corev1.EventList{}
	if err := reader.List(ctx, events, client.InNamespace(job.Namespace),
		client.MatchingFields{eventInvolvedObjectUIDField: string(job.UID)}); err != nil {
		return "", false, fmt.Errorf("read the Events recorded against Job %s: %w", job.Name, err)
	}
	var refusals []corev1.Event
	for _, event := range events.Items {
		if event.Reason != failedCreateEventReason || event.InvolvedObject.UID != job.UID ||
			event.InvolvedObject.Kind != "Job" || event.Message == "" {
			continue
		}
		refusals = append(refusals, event)
	}
	if len(refusals) == 0 {
		return "", false, nil
	}
	sort.SliceStable(refusals, func(i, j int) bool {
		return eventObservedAt(refusals[i]).After(eventObservedAt(refusals[j]))
	})
	return podCreationRefusalMessage(job, refusals[0].Message), true, nil
}

// eventObservedAt is when an Event was last seen, from whichever of the
// three timestamps the recorder filled.
func eventObservedAt(event corev1.Event) time.Time {
	if event.Series != nil && !event.Series.LastObservedTime.IsZero() {
		return event.Series.LastObservedTime.Time
	}
	if !event.LastTimestamp.IsZero() {
		return event.LastTimestamp.Time
	}
	if !event.EventTime.IsZero() {
		return event.EventTime.Time
	}
	return event.CreationTimestamp.Time
}

// podCreationRefusalMessage is the condition message for a refused Pod: the
// API server's own refusal, which is what names the policy and what it wants,
// with control characters removed and a bound on its length. The text comes
// from the cluster's admission chain and carries no credential of the
// operation's -- the Pod spec it describes references its Secrets by name.
func podCreationRefusalMessage(job *batchv1.Job, refusal string) string {
	return fmt.Sprintf("Job %s cannot create its Pod; the API server refused it: %s", job.Name, boundedClusterText(refusal))
}

// boundedClusterText is text another component of the cluster wrote, with
// control characters removed and a bound on its length.
func boundedClusterText(text string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if len(cleaned) > podCreationRefusalMessageLimit {
		cleaned = cleaned[:podCreationRefusalMessageLimit] + "..."
	}
	return cleaned
}

// podConfiguration is what the kubelet said about a Job's Pods.
type podConfiguration struct {
	// reason is the condition reason the message goes under.
	reason operatorv1alpha1.ConditionReason
	// message is why a Pod cannot start, empty when no Pod says so.
	message string
	// alive is a Pod that is not on its way out, and so can answer for the
	// Job now. With none, nothing here contradicts what was reported earlier.
	alive bool
}

// podConfigurationError says why a Job's Pod exists and its container does not
// start, when the kubelet has said so. A missing Secret or a missing key leaves
// the Job with one active Pod and nothing terminal until its deadline, and the
// resource read as an operation in progress while the kubelet retried. An
// external secret store that has not synced yet looks like this.
//
// The kubelet says it in one of two places. A value a container reads from a
// Secret into its environment -- a registry, Git, HTTPS or S3 grant -- that the kubelet
// cannot resolve leaves the container waiting as CreateContainerConfigError,
// with the reason in its status. A credential is a file in a Secret volume, and
// a volume the kubelet cannot set up stops the whole Pod before any container:
// every container waits in the kubelet's default state, and the reason is only
// in a FailedMount Event against the Pod (podMountFailure).
//
// The kubelet builds this text from names and never from a value it resolved:
// `secret "x" not found` from the API, `couldn't find key url in Secret ns/x`
// (pkg/kubelet/kubelet_pods.go, makeEnvironmentVariables, v1.36),
// `references non-existent secret key: url` (pkg/volume/secret), and the image
// user check in pkg/kubelet/kuberuntime. Each name in it is one the Job already
// holds, and an acceptance row reads a Secret's value against what this reports.
//
// An image the node cannot pull (ErrImagePull, ImagePullBackOff,
// InvalidImageName) or a container the runtime cannot create
// (CreateContainerError) stalls the Pod the same way, and gets a reason of its
// own (podWaitingMessage). The kubelet's words are not copied there: they come
// from the image service and the runtime rather than from names the Job holds,
// they can name a registry, and nothing here can show they never carry a
// credential.
//
// The read goes to the API server for the reason podCreationRefusal's does, and
// a Job with a ready Pod does not make it. The Job controller's writes do not
// report this state, so the Job's poll is what finds it.
func podConfigurationError(ctx context.Context, reader client.Reader, job *batchv1.Job) (podConfiguration, error) {
	if job == nil || job.UID == "" || job.Status.Active == 0 {
		return podConfiguration{}, nil
	}
	if job.Status.Ready != nil && *job.Status.Ready > 0 {
		return podConfiguration{alive: true}, nil
	}
	pods := &corev1.PodList{}
	if err := reader.List(ctx, pods, client.InNamespace(job.Namespace),
		client.MatchingLabels{batchv1.ControllerUidLabel: string(job.UID)}); err != nil {
		return podConfiguration{}, fmt.Errorf("read the Pods of Job %s: %w", job.Name, err)
	}
	var reading podConfiguration
	var unmounted []*corev1.Pod
	for index := range pods.Items {
		pod := &pods.Items[index]
		if pod.DeletionTimestamp != nil || !exactControllerOwner(pod.OwnerReferences, batchv1.SchemeGroupVersion.String(), "Job", job.Name, job.UID) {
			continue
		}
		reading.alive = true
		for _, status := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
			waiting := status.State.Waiting
			if waiting == nil {
				continue
			}
			switch waiting.Reason {
			case createContainerConfigError:
				if waiting.Message == "" {
					continue
				}
				reading.reason = operatorv1alpha1.ReasonPodConfigurationError
				reading.message = fmt.Sprintf("Job %s cannot start its Pod: %s", job.Name, boundedClusterText(waiting.Message))
			case errImagePull, imagePullBackOff, invalidImageName:
				reading.reason = operatorv1alpha1.ReasonPodImagePullError
				reading.message = podWaitingMessage(job, pod,
					fmt.Sprintf("the node cannot pull the image of container %s in Pod %s", status.Name, pod.Name))
			case createContainerError:
				reading.reason = operatorv1alpha1.ReasonPodContainerCreateError
				reading.message = podWaitingMessage(job, pod,
					fmt.Sprintf("the container runtime cannot create container %s in Pod %s", status.Name, pod.Name))
			default:
				continue
			}
			return reading, nil
		}
		if mountPending(pod) {
			unmounted = append(unmounted, pod)
		}
	}
	for _, pod := range unmounted {
		failure, err := podMountFailure(ctx, reader, pod)
		if err != nil {
			return podConfiguration{}, err
		}
		if failure != "" {
			reading.reason = operatorv1alpha1.ReasonPodConfigurationError
			reading.message = fmt.Sprintf("Job %s cannot start its Pod: %s", job.Name, failure)
			return reading, nil
		}
	}
	return reading, nil
}

// podWaitingMessage says that a container of pod waits for a reason whose words
// stay on the Pod: cause, which names the container and the Pod, and the command
// that shows the kubelet's words. The container name is one the Job's template
// holds and the Pod's name is the Job controller's, so nothing here is text the
// image service or the runtime wrote.
//
// The kubelet's own reason is left out: it writes ErrImagePull after each pull
// that fails and ImagePullBackOff while it waits to try again, and a message
// that followed it would change, write status and record an Event at every
// look that fell on the other one.
func podWaitingMessage(job *batchv1.Job, pod *corev1.Pod, cause string) string {
	return fmt.Sprintf("Job %s cannot start its Pod: %s. The kubelet says why: kubectl describe pod -n %s %s",
		job.Name, cause, pod.Namespace, pod.Name)
}

// mountPending is a Pod on a node that may still be waiting for its volumes.
// The kubelet mounts every volume before it creates the Pod's sandbox, and
// until it does, every container waits in the default state the kubelet gives
// one it has not started (pkg/kubelet/kubelet_pods.go,
// convertToAPIContainerStatuses). A sandbox that is ready
// (PodReadyToStartContainers) or a container past that state says the volumes
// were set up, and a FailedMount Event still standing against the Pod is about
// an earlier attempt.
//
// Between the mount and the first container's start -- the image pull -- an
// earlier attempt's Event is read as current where the kubelet does not report
// the sandbox. The next pass after the container starts takes it back.
func mountPending(pod *corev1.Pod) bool {
	if pod.Spec.NodeName == "" {
		return false
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReadyToStartContainers && condition.Status == corev1.ConditionTrue {
			return false
		}
	}
	for _, status := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		waiting := status.State.Waiting
		if waiting == nil || (waiting.Reason != "PodInitializing" && waiting.Reason != "ContainerCreating") {
			return false
		}
	}
	return true
}

// podMountFailure is the newest reason the kubelet recorded against pod for a
// volume it could not set up, bounded, with the object the volume reads when
// the kubelet's words do not name it: `references non-existent secret key:
// url` names the key and not the Secret, and a store's refusal through the
// Secrets Store CSI driver names the store and not the SecretProviderClass.
// Empty when the kubelet recorded none.
func podMountFailure(ctx context.Context, reader client.Reader, pod *corev1.Pod) (string, error) {
	events := &corev1.EventList{}
	if err := reader.List(ctx, events, client.InNamespace(pod.Namespace),
		client.MatchingFields{eventInvolvedObjectUIDField: string(pod.UID)}); err != nil {
		return "", fmt.Errorf("read the Events recorded against Pod %s: %w", pod.Name, err)
	}
	var failures []corev1.Event
	for _, event := range events.Items {
		if event.Reason != failedMountEventReason || event.InvolvedObject.Kind != "Pod" || event.InvolvedObject.UID != pod.UID ||
			!strings.HasPrefix(strings.TrimPrefix(event.Message, combinedEvents), mountSetUpFailure) {
			continue
		}
		failures = append(failures, event)
	}
	if len(failures) == 0 {
		return "", nil
	}
	sort.SliceStable(failures, func(i, j int) bool {
		return eventObservedAt(failures[i]).After(eventObservedAt(failures[j]))
	})
	message := strings.TrimPrefix(failures[0].Message, combinedEvents)
	failure := boundedClusterText(message)
	volumeName, cause, quoted := strings.Cut(strings.TrimPrefix(message, mountSetUpFailure+`"`), `"`)
	if !quoted {
		return failure, nil
	}
	for _, volume := range pod.Spec.Volumes {
		if volume.Name != volumeName {
			continue
		}
		kind, name := "", ""
		switch {
		case volume.Secret != nil:
			kind, name = "Secret", volume.Secret.SecretName
		case volume.ConfigMap != nil:
			kind, name = "ConfigMap", volume.ConfigMap.Name
		case volume.CSI != nil && volume.CSI.VolumeAttributes[workload.SecretProviderClassVolumeAttribute] != "":
			// The provider's words about a store that refused the Pod, such
			// as Vault's permission denied, name the store and not the class.
			kind, name = "SecretProviderClass", volume.CSI.VolumeAttributes[workload.SecretProviderClassVolumeAttribute]
		}
		if kind != "" && !strings.Contains(cause, `"`+name+`"`) {
			failure += fmt.Sprintf(" (volume %s reads %s %s/%s)", volumeName, kind, pod.Namespace, name)
		}
	}
	return failure, nil
}

// lastPodReport is what a resource last reported about the Pod of the Job its
// active claim names, and whether that Job has said since that the Pod ran.
type lastPodReport struct {
	// reported is the condition the resource reports a Pod that is not
	// running on: Progressing on a migration, Ready on a schema.
	reported *metav1.Condition
	// jobName is the Job the claim names. The report has to be about it.
	jobName string
	// ran is a Job with the claim's UID that reports a succeeded Pod or
	// Complete: the Pod started after the last look, and the report is wrong.
	ran bool
	// created is a Job with the claim's UID that counts a Pod in any state.
	// The API server created a Pod after all, so a refusal is out of date. It
	// says nothing of the kubelet's words, which are about a Pod that exists.
	created bool
	// started is a Pod the ending read whose executor shows it started
	// (withPodsRead): the report is out of date whatever it says.
	started bool
}

// migrationPodReport is a migration's report about its claim's Pod. job is the
// Job the ending pass holds, or nil; a Job that is not the claim's own by its
// recorded UID says nothing about the claim's Pod.
func migrationPodReport(migration *operatorv1alpha1.PtahMigration, job *batchv1.Job) lastPodReport {
	operation := migration.Status.ActiveOperation
	if operation == nil {
		return lastPodReport{}
	}
	return lastPodReport{
		reported: meta.FindStatusCondition(migration.Status.Conditions, operatorv1alpha1.ConditionMigrationProgressing),
		jobName:  operation.JobName,
		ran:      claimJobRan(job, operation.JobUID),
		created:  claimJobCreatedPod(job, operation.JobUID),
	}
}

// schemaPodReport is migrationPodReport for a schema.
func schemaPodReport(schema *operatorv1alpha1.PtahSchema, job *batchv1.Job) lastPodReport {
	operation := schema.Status.ActiveOperation
	if operation == nil {
		return lastPodReport{}
	}
	return lastPodReport{
		reported: meta.FindStatusCondition(schema.Status.Conditions, operatorv1alpha1.ConditionReady),
		jobName:  operation.JobName,
		ran:      claimJobRan(job, operation.JobUID),
		created:  claimJobCreatedPod(job, operation.JobUID),
	}
}

// withPodsRead is the report once the ending has listed the Job's Pods. A Pod
// whose executor shows it started took the report out of date between two looks,
// as a Pod that ran and lost its node does while a second Pod waits on a Secret.
func (report lastPodReport) withPodsRead(evidence terminalEvidence) lastPodReport {
	report.started = evidence.ExecutorStarted
	return report
}

// claimJobRan is a Job that is the claim's own and has run a Pod to success.
// A replacement under the same name, or any Job when the claim recorded no UID
// to compare, is not evidence about the claim's Pod. A failed Job is not
// evidence either way: the Job controller counts a Pod its deadline deleted as
// failed, whether or not that Pod ever started.
func claimJobRan(job *batchv1.Job, recorded types.UID) bool {
	return job != nil && job.UID == recorded && (job.Status.Succeeded > 0 || jobSucceeded(job))
}

// claimJobCreatedPod is a Job that is the claim's own and counts a Pod in any
// state: active, failed, succeeded, terminating, or terminated and not yet
// counted. A Pod the API server never created is in none of them, so any of
// them is direct evidence that one was.
func claimJobCreatedPod(job *batchv1.Job, recorded types.UID) bool {
	if job == nil || job.UID != recorded {
		return false
	}
	status := job.Status
	uncounted := status.UncountedTerminatedPods
	return status.Active > 0 || status.Failed > 0 || status.Succeeded > 0 ||
		(status.Terminating != nil && *status.Terminating > 0) ||
		(uncounted != nil && len(uncounted.Succeeded)+len(uncounted.Failed) > 0)
}

// withUnstartedPod adds what the resource last reported about a Pod that could
// not start, or could not be created, to a failure that says only that no
// result arrived. The Job's deadline removes the Pod, so what this operation
// reported is all that is left to say why. judgePodAdmission keeps a kubelet's
// report standing until this reads it, and the look that would clear a
// refusal does not run on a terminal Job.
//
// The report can be out of date, so the words say whose they are. The resource
// looks at a read-only operation's Pod every 30 seconds and at an Apply's every
// 5, and the terminal pass does not look at its waiting state at all, so a
// Secret that arrived and a Pod that then started and died without a result can
// fall between two looks.
func withUnstartedPod(failure error, report lastPodReport) error {
	if !errors.Is(failure, runner.ErrFrameNotFound) {
		return failure
	}
	return withLastPodReport(failure, report)
}

// podCannotStart is a reason judgePodAdmission writes for a Pod that exists and
// whose container the kubelet does not start: it cannot configure it
// (PodConfigurationError), the node cannot pull its image (PodImagePullError),
// or the runtime cannot create it (PodContainerCreateError).
func podCannotStart(reason string) bool {
	switch operatorv1alpha1.ConditionReason(reason) {
	case operatorv1alpha1.ReasonPodConfigurationError, operatorv1alpha1.ReasonPodImagePullError,
		operatorv1alpha1.ReasonPodContainerCreateError:
		return true
	}
	return false
}

// standing is a report that says why the claim's Pod is not running: the
// kubelet does not start its container (podCannotStart), or the API server
// refused to create it (PodAdmissionRefused). judgePodAdmission writes both
// from a look at the claim's Job, and both name that Job first.
//
// A refusal is kept for the same reason as the kubelet's words. The Job's
// deadline ends a Job whose Pod was never created, the run then ends with no
// result frame, and the API server's text is the only thing that says why. It
// is the cluster's own text, bounded and stripped of control characters, and it
// is already in the condition and in the PodAdmissionRefused Event. It stops
// standing once the Job counts a Pod: the refusal lifted between two looks.
func (report lastPodReport) standing() bool {
	reported := report.reported
	if reported == nil || !strings.HasPrefix(reported.Message, "Job "+report.jobName+" ") {
		return false
	}
	if podCannotStart(reported.Reason) {
		return true
	}
	return reported.Reason == string(operatorv1alpha1.ReasonPodAdmissionRefused) && !report.created
}

// lastPodReportError is a failure with the resource's last report about its
// claim's Pod after it. The ApplyOutcomeUnknown Event of a PtahSchema reads the
// report from it: the Event is otherwise fixed text, and on a deleted schema it
// is the only record left.
type lastPodReportError struct {
	failure  error
	reported string
}

func (e *lastPodReportError) Error() string {
	return e.failure.Error() + "; last reported before that: " + e.reported
}

func (e *lastPodReportError) Unwrap() error { return e.failure }

// withLastPodReport adds the same words to a failure that ended an Apply before
// anything read its result: its inputs changed, its Job went or stopped being
// its claim's, an execution component changed under it, its Job produced Pods
// the result cannot be attributed to, the database lock changed hands, or the
// resource was deleted. Such a failure says what ended the run and nothing
// about why its Pod never started, and by then the Pod is usually gone. A
// person who fixes urlFrom after reading `secret "x" not found` changes the
// inputs, and the record would say only that.
//
// No result was read on those paths, so the words are worded as the last
// report, as withUnstartedPod's are. Nothing is added when the report is about
// another Job, when a look found the Pod running and took the condition off
// the report, when the claim's Job says a Pod succeeded after the last look, or
// when a Pod the ending read shows its executor started.
func withLastPodReport(failure error, report lastPodReport) error {
	if !report.standing() || report.ran || report.started {
		return failure
	}
	return &lastPodReportError{failure: failure, reported: report.reported.Message}
}

// podAdmissionConditionChange is what one pass decided about a condition that
// says why a Job's Pod is not running, or why an Apply's Pod is not accounted
// for: whether it is set now, under which reason, and whether that is news.
type podAdmissionConditionChange struct {
	reported bool
	reason   operatorv1alpha1.ConditionReason
	message  string
	changed  bool
}

// judgePodAdmission reads the refusal for job and decides the condition
// transition against current, the condition the resource carries now. apply is
// a Job that runs an Apply, whose Pod is also judged by its readiness
// (unaccountedApplyPod). A refusal comes first, then a Pod that cannot start,
// since each says why the Pod is not Ready. ApplyUnaccounted is what is left
// when neither explains it, so a Pod that cannot pull its image keeps saying so
// past applyUnaccountedAfter.
func judgePodAdmission(
	ctx context.Context,
	reader client.Reader,
	job *batchv1.Job,
	now time.Time,
	current *metav1.Condition,
	apply bool,
) (podAdmissionConditionChange, error) {
	reason := operatorv1alpha1.ReasonPodAdmissionRefused
	message, reported, err := podCreationRefusal(ctx, reader, job, now)
	var pods podConfiguration
	if err == nil && !reported {
		pods, err = podConfigurationError(ctx, reader, job)
		if pods.message != "" {
			reason, message, reported = pods.reason, pods.message, true
		}
	}
	if err == nil && !reported && apply {
		message, err = unaccountedApplyPod(ctx, reader, job, now)
		if message != "" {
			reason, reported = operatorv1alpha1.ReasonApplyUnaccounted, true
		}
	}
	if err != nil {
		return podAdmissionConditionChange{}, err
	}
	admissionRefused := current != nil && current.Reason == string(operatorv1alpha1.ReasonPodAdmissionRefused)
	cannotStart := current != nil && podCannotStart(current.Reason)
	unaccounted := current != nil && current.Reason == string(operatorv1alpha1.ReasonApplyUnaccounted)
	switch {
	case reported:
		return podAdmissionConditionChange{
			reported: true, reason: reason, message: message,
			changed: !(admissionRefused || cannotStart || unaccounted) || current.Reason != string(reason) || current.Message != message,
		}, nil
	case admissionRefused:
		// The Pod is being created after all: the policy stopped refusing, or a
		// person changed what the Pod carries. The condition goes back to what
		// an operation in flight reports.
		return podAdmissionConditionChange{changed: true}, nil
	case cannotStart && pods.alive:
		// A Pod is past what stopped it: the Secret arrived, or the image
		// pulled.
		return podAdmissionConditionChange{changed: true}, nil
	case unaccounted:
		// The Pod is Ready again, or no Pod of the Job is left to be unsure
		// about. The Lease was held throughout, so nothing else changes.
		return podAdmissionConditionChange{changed: true}, nil
	}
	// A condition that says a Pod cannot start stands while no Pod is alive to
	// say otherwise. The Job's deadline deletes the Pod before the Job turns
	// terminal, and clearing the condition in that gap would leave the failure
	// that follows with nothing to say about why no result arrived.
	return podAdmissionConditionChange{}, nil
}

// applyUnaccountedAfter is how long an Apply's Pod may stay not Ready before
// the resource reports the Apply as unaccounted for. When a node stops
// reporting, the node lifecycle controller marks its Pods not Ready, and
// Kubernetes waits as long again before it evicts them: 300 seconds is the
// default not-ready and unreachable toleration a Pod is given. A node that
// comes back within Kubernetes' own patience is not reported.
const applyUnaccountedAfter = 5 * time.Minute

// unaccountedApplyPod says which Pod of an Apply's Job the operator cannot
// account for: a Pod bound to a node, neither Succeeded nor Failed, that has
// not been Ready for longer than applyUnaccountedAfter. Empty when there is
// none. A Pod that never became Ready counts too: one cut off while it fetched
// its source may have started its SQL after the last status its node sent.
//
// Such a Pod may still be running SQL: a node cut off from the API server can
// still reach the database, so readiness says nothing about whether the Pod
// writes. The report changes nothing else. The database Lease is renewed as
// before and held until the Pod is proven stopped, and the words say so, and
// how to prove it: once the node is known to be shut down, the
// node.kubernetes.io/out-of-service taint has Kubernetes fail the Pod.
//
// The Pod is dated by its own Ready condition, which the node lifecycle
// controller moves when it marks the Pod not Ready, so the words are the same
// on every pass and the condition is written once. A Pod with no Ready
// condition is dated from its creation. The oldest such Pod is named, then the
// first by name. A Job with a Ready Pod is not listed, and neither is one with
// no Pod that is active or terminating. The read goes to the API server for the
// reason podCreationRefusal's does.
func unaccountedApplyPod(ctx context.Context, reader client.Reader, job *batchv1.Job, now time.Time) (string, error) {
	if job == nil || job.UID == "" || (job.Status.Ready != nil && *job.Status.Ready > 0) {
		return "", nil
	}
	if job.Status.Active == 0 && (job.Status.Terminating == nil || *job.Status.Terminating == 0) {
		return "", nil
	}
	pods := &corev1.PodList{}
	if err := reader.List(ctx, pods, client.InNamespace(job.Namespace),
		client.MatchingLabels{batchv1.ControllerUidLabel: string(job.UID)}); err != nil {
		return "", fmt.Errorf("read the Pods of Job %s: %w", job.Name, err)
	}
	var named *corev1.Pod
	var namedSince time.Time
	for index := range pods.Items {
		pod := &pods.Items[index]
		if pod.Spec.NodeName == "" || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed ||
			!exactControllerOwner(pod.OwnerReferences, batchv1.SchemeGroupVersion.String(), "Job", job.Name, job.UID) {
			continue
		}
		since, ready := podNotReadySince(pod)
		if ready || now.Sub(since) < applyUnaccountedAfter {
			continue
		}
		if named == nil || since.Before(namedSince) || (since.Equal(namedSince) && pod.Name < named.Name) {
			named, namedSince = pod, since
		}
	}
	if named == nil {
		return "", nil
	}
	return fmt.Sprintf("Pod %s of Job %s on node %s has not been Ready since %s, so the operator cannot account for the Apply. "+
		"The database Lease stays held until the Pod is proven stopped. "+
		"Once node %s is known to be shut down, taint it node.kubernetes.io/out-of-service=nodeshutdown:NoExecute, and Kubernetes fails the Pod",
		named.Name, job.Name, named.Spec.NodeName, namedSince.UTC().Format(time.RFC3339), named.Spec.NodeName), nil
}

// podNotReadySince is when pod last stopped being Ready, and whether it is
// Ready now. A Pod with no Ready condition has not been Ready since it was
// created.
func podNotReadySince(pod *corev1.Pod) (time.Time, bool) {
	for _, condition := range pod.Status.Conditions {
		if condition.Type != corev1.PodReady {
			continue
		}
		if condition.Status == corev1.ConditionTrue {
			return time.Time{}, true
		}
		if !condition.LastTransitionTime.IsZero() {
			return condition.LastTransitionTime.Time, false
		}
	}
	return pod.CreationTimestamp.Time, false
}
