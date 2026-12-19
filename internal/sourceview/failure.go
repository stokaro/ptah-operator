package sourceview

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/sourcerefusal"
	"github.com/stokaro/ptah-operator/internal/statusview"
	"github.com/stokaro/ptah-operator/internal/workload"
)

// Failure is why the last read or verification of a source failed, as the
// resource's conditions record it.
type Failure struct {
	// Condition and Reason name the condition that says the source failed.
	Condition string `json:"condition"`
	Reason    string `json:"reason"`
	// Message is the failure itself, from the condition that carries it.
	Message string `json:"message"`
	// Retained reports that the source the view prints is the one resolved
	// before the failure.
	Retained bool `json:"retained,omitempty"`
}

// Text is the failure on one line.
func (f *Failure) Text() string {
	if f == nil {
		return ""
	}
	text := statusview.Clean(f.Reason) + ": " + statusview.Clean(f.Message)
	if f.Retained {
		text += "; the source above is the one resolved before"
	}
	return text
}

// SchemaFailure is the failure a schema's conditions record about its source,
// or nil when they record none.
//
// A Resolve that failed sets ArtifactResolved to False with ResolveFailed
// when nothing was resolved before, and to Unknown with RefreshFailed when a
// source was, whatever stopped it. The cause is on ReconciliationFailed,
// written in the same status update, and only some causes are the source's:
// the reason is OperationFailed or ConfigurationError, and an init container
// the message names is one that reads the source. A runner of another
// protocol (RunnerProtocolMismatch) or a failed install-runner step is not.
// While ReconciliationFailed does not hold, the cause is unknown, and
// ArtifactResolved's own message is printed.
//
// An operation after the Resolve fetches the resolved content again in an
// init container, and one that failed there leaves ArtifactResolved as it
// was: ReconciliationFailed names the container, and a container that reads
// the source makes it the source's failure. A verification policy that
// refused an OCI artifact sets ArtifactVerified to False with PolicyRefused,
// and that message is the refusal.
func SchemaFailure(conditions []statusview.Condition) *Failure {
	why := statusview.Find(conditions, operatorv1alpha1.ConditionReconciliationFailed)
	holds := why != nil && why.Status == string(metav1.ConditionTrue) && why.Message != ""
	if resolved := statusview.Find(conditions, operatorv1alpha1.ConditionArtifactResolved); resolved != nil {
		failed := resolved.Status == string(metav1.ConditionFalse) && resolved.Reason == string(operatorv1alpha1.ReasonResolveFailed)
		retained := resolved.Status == string(metav1.ConditionUnknown) && resolved.Reason == string(operatorv1alpha1.ReasonRefreshFailed)
		switch {
		case (failed || retained) && !holds:
			return &Failure{Condition: resolved.Type, Reason: resolved.Reason, Message: resolved.Message, Retained: retained}
		case (failed || retained) && sourceReason(why.Reason) && !otherStepFailed(why.Message):
			return &Failure{Condition: resolved.Type, Reason: resolved.Reason, Message: why.Message, Retained: retained}
		}
	}
	if holds && sourceStepFailed(why.Message) {
		return &Failure{Condition: why.Type, Reason: why.Reason, Message: why.Message}
	}
	return refusedVerification(conditions, operatorv1alpha1.ConditionArtifactVerified)
}

// sourceReason reports a ReconciliationFailed reason a failed read of the
// source writes: OperationFailed for what the Resolve reported or met, and
// ConfigurationError for a source the controller refused.
func sourceReason(reason string) bool {
	return reason == string(operatorv1alpha1.ReasonOperationFailed) || reason == string(operatorv1alpha1.ReasonConfigurationError)
}

// MigrationFailure is the failure a migration's conditions record about its
// source, or nil when they record none.
//
// A migration has no ArtifactResolved condition. An operation that failed
// stays claimed and is tried again, and Progressing carries the failure with
// OperationFailed; a runner of another protocol writes RunnerProtocolMismatch
// instead, which is not the source's. It is the source's when the operation
// is a Resolve, which activeOperation names, unless the message names an init
// container that does not read the source, such as install-runner; and in
// any operation when an init container that reads the source ended the Pod.
// A source the controller refused before it claimed an
// operation, such as a ConfigMap that does not exist or a source its source
// policy refuses, sets Progressing to False with OperationFailed, and the
// message says the source was refused. retained reports that the status
// still holds a source resolved before. A verification policy that refused
// an OCI artifact sets ArtifactVerified to False with PolicyRefused.
func MigrationFailure(conditions []statusview.Condition, activeOperation string, retained bool) *Failure {
	if progressing := statusview.Find(conditions, operatorv1alpha1.ConditionMigrationProgressing); progressing != nil &&
		progressing.Reason == string(operatorv1alpha1.ReasonOperationFailed) {
		failure := &Failure{Condition: progressing.Type, Reason: progressing.Reason, Message: progressing.Message}
		switch claimed := progressing.Status == string(metav1.ConditionTrue); {
		case claimed && activeOperation == string(operatorv1alpha1.MigrationOperationResolve) && !otherStepFailed(progressing.Message):
			failure.Retained = retained
			return failure
		case claimed && sourceStepFailed(progressing.Message):
			return failure
		case !claimed && sourcerefusal.In(progressing.Message):
			failure.Retained = retained
			return failure
		}
	}
	return refusedVerification(conditions, operatorv1alpha1.ConditionMigrationArtifactVerified)
}

// sourceStepFailed reports a failure the controller recorded for an init
// container that reads, checks or copies the source.
func sourceStepFailed(message string) bool {
	step, named := workload.FailedInitStep(message)
	return named && workload.SourceStep(step)
}

// otherStepFailed reports a failure the controller recorded for an init
// container that does not read the source, such as the one that installs the
// runner.
func otherStepFailed(message string) bool {
	step, named := workload.FailedInitStep(message)
	return named && !workload.SourceStep(step)
}

func refusedVerification(conditions []statusview.Condition, conditionType string) *Failure {
	verified := statusview.Find(conditions, conditionType)
	if verified == nil || verified.Status != string(metav1.ConditionFalse) || verified.Reason != string(operatorv1alpha1.ReasonPolicyRefused) {
		return nil
	}
	return &Failure{Condition: verified.Type, Reason: verified.Reason, Message: verified.Message}
}
