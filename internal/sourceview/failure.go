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
// A read of the source that failed sets ArtifactResolved to False with
// ResolveFailed when nothing was resolved before, and to Unknown with
// RefreshFailed when a source was. Its message names the kind of source; the
// failure itself is on ReconciliationFailed, which the same status write
// sets, so its message is the one printed while it holds. An operation after
// the read fetches the resolved content again, in an init container, and one
// that failed there leaves ArtifactResolved as it was: ReconciliationFailed
// names the container, and a container that reads the source makes it the
// source's failure. A verification policy that refused an OCI artifact sets
// ArtifactVerified to False with PolicyRefused, and that message is the
// refusal.
func SchemaFailure(conditions []statusview.Condition) *Failure {
	why := statusview.Find(conditions, operatorv1alpha1.ConditionReconciliationFailed)
	holds := why != nil && why.Status == string(metav1.ConditionTrue) && why.Message != ""
	if resolved := statusview.Find(conditions, operatorv1alpha1.ConditionArtifactResolved); resolved != nil {
		failed := resolved.Status == string(metav1.ConditionFalse) && resolved.Reason == string(operatorv1alpha1.ReasonResolveFailed)
		retained := resolved.Status == string(metav1.ConditionUnknown) && resolved.Reason == string(operatorv1alpha1.ReasonRefreshFailed)
		if failed || retained {
			message := resolved.Message
			if holds {
				message = why.Message
			}
			return &Failure{Condition: resolved.Type, Reason: resolved.Reason, Message: message, Retained: retained}
		}
	}
	if holds && sourceStepFailed(why.Message) {
		return &Failure{Condition: why.Type, Reason: why.Reason, Message: why.Message}
	}
	return refusedVerification(conditions, operatorv1alpha1.ConditionArtifactVerified)
}

// MigrationFailure is the failure a migration's conditions record about its
// source, or nil when they record none.
//
// A migration has no ArtifactResolved condition. An operation that failed
// stays claimed and is tried again, and Progressing carries the failure with
// OperationFailed. It is the source's when the operation is a Resolve, which
// activeOperation names, or when an init container that reads the source
// ended the Pod. A source the controller refused before it claimed an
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
		case claimed && activeOperation == string(operatorv1alpha1.MigrationOperationResolve):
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

func refusedVerification(conditions []statusview.Condition, conditionType string) *Failure {
	verified := statusview.Find(conditions, conditionType)
	if verified == nil || verified.Status != string(metav1.ConditionFalse) || verified.Reason != string(operatorv1alpha1.ReasonPolicyRefused) {
		return nil
	}
	return &Failure{Condition: verified.Type, Reason: verified.Reason, Message: verified.Message}
}
