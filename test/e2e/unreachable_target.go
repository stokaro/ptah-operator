package e2e

import (
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// failedOnUnreachableTarget reports whether a schema's read failed only because
// its target database did not answer an operation of generation or later, a
// failure the operator retries by itself, and returns the DatabaseReachable
// condition that says so.
//
// A read-only operation that could not open its target keeps its claim and its
// phase with the next attempt scheduled (retryOperationReporting), and records
// the failure on ReconciliationFailed and its kind on DatabaseReachable in one
// write (setFailure). So the reading is a claim past its first attempt with
// nextReconciliationTime set (schemaReadRetried);
// DatabaseReachable is False with reason DatabaseUnreachable; and
// ReconciliationFailed is True with reason OperationFailed and a sentence that
// opens with the database_unreachable code. Both conditions are of generation or
// later. The sentence is what tells another failure beside it: a failure that
// names no kind rewrites ReconciliationFailed and leaves DatabaseReachable as an
// earlier attempt left it (databaseUnreached). An Apply that could not open its
// target reports ApplyOutcomeUnknown, which nothing retries, and stays refused.
//
// A PtahMigration reads Failed after a target failure only once an Apply stopped
// on it, which spent the approval the run carried: nothing but a new approval
// runs it again. Its retried read records the failure on Progressing, which
// this does not read.
func failedOnUnreachableTarget(status *ptahv1alpha1.PtahSchemaStatus, generation int64) (*metav1.Condition, bool) {
	if !schemaReadRetried(status) || status.NextReconciliationTime == nil {
		return nil, false
	}
	reachable := meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionDatabaseReachable)
	if reachable == nil || reachable.Status != metav1.ConditionFalse ||
		reachable.Reason != string(ptahv1alpha1.ReasonDatabaseUnreachable) || reachable.ObservedGeneration < generation {
		return nil, false
	}
	failed := meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionReconciliationFailed)
	if failed == nil || failed.Status != metav1.ConditionTrue ||
		failed.Reason != string(ptahv1alpha1.ReasonOperationFailed) || failed.ObservedGeneration < generation ||
		!strings.HasPrefix(failed.Message, string(dataplane.TargetDatabaseUnreachable)+":") {
		return nil, false
	}
	return reachable, true
}

// unreachableTargetWait is what a wait that ends on a failed attempt keeps to go
// on through the readings failedOnUnreachableTarget accepts: the scanner the
// line it logs passes through, and the last line, so each attempt is logged
// once however many polls read it.
type unreachableTargetWait struct {
	scanner credentialScanner
	logged  string
}

// retrying reports whether the wait goes on through a failed attempt of schema
// at or after generation. note is the line to log, and empty when the reading
// is an attempt the wait already logged or one it does not go on through.
func (w *unreachableTargetWait) retrying(schema *ptahv1alpha1.PtahSchema, generation int64) (note string, retrying bool) {
	reachable, unreachable := failedOnUnreachableTarget(&schema.Status, generation)
	if !unreachable {
		return "", false
	}
	note = unreachableTargetNote(w.scanner, schema.Name, generation, reachable, schema.Status.NextReconciliationTime)
	if note == w.logged {
		return "", true
	}
	w.logged = note
	return note, true
}

// unreachableTargetNote is the line a wait logs when it goes on through a
// reading failedOnUnreachableTarget accepted: the schema, the generation, when
// DatabaseReachable turned False and what it says, and when the operator tries
// again. The message is bounded as a failed wait bounds a condition's, and
// withheld when the scanner cannot clear it.
func unreachableTargetNote(scanner credentialScanner, name string, generation int64, reachable *metav1.Condition,
	next *metav1.Time,
) string {
	message := []rune(reachable.Message)
	if len(message) > conditionMessageBound {
		message = message[:conditionMessageBound]
	}
	said := string(message)
	if !scanner.ready() || scanner.leaks([]byte(said)) {
		said = "its message is withheld: it could not be cleared of protected credentials"
	}
	retry := "no time"
	if next != nil {
		retry = next.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s failed at generation %d only because its target database did not answer, and the operator "+
		"tries again at %s, so the wait goes on; DatabaseReachable is False since %s: %s",
		name, generation, retry, reachable.LastTransitionTime.UTC().Format(time.RFC3339), said)
}
