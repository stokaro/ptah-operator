package statusview

import (
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// DriftAdviceNotice is what a reader is told beside a plan's drift advice: it
// describes a history read, and the Apply decides for itself.
const DriftAdviceNotice = "This is advice from a history read. It authorizes nothing: " +
	"the Apply runs the check again under the migration lock."

// LaterDriftAdvice is the drift advice the PtahMigration's status records when
// it is about the plan named planName and newer than the advice that plan was
// published with at createdAt, and nil otherwise. A plan is immutable, so a
// later history read that found it again, after an Apply refused for drift
// applied nothing for example, keeps its own check there.
//
// The read that published the plan recorded its history before it created the
// plan, so its own record is never newer than the plan.
func LaterDriftAdvice(
	record *operatorv1alpha1.MigrationDriftAdviceRecord,
	planName string,
	createdAt metav1.Time,
) *operatorv1alpha1.MigrationDriftAdviceRecord {
	if record == nil || record.PlanName != planName || !record.CheckedAt.After(createdAt.Time) {
		return nil
	}
	return record
}

// DriftAdviceLines is what `kubectl ptah migration` and `kubectl ptah approve`
// print about drift beside a plan, one line each: the advice the plan was
// published with and when, the advice of a later read when there is one
// (LaterDriftAdvice) and when it ran, and DriftAdviceNotice. A plan without
// advice and with no later read prints nothing.
func DriftAdviceLines(
	published *operatorv1alpha1.MigrationDriftAdvice,
	createdAt metav1.Time,
	later *operatorv1alpha1.MigrationDriftAdviceRecord,
) []string {
	var lines []string
	if advice := DriftAdvice(published); advice != "" {
		lines = append(lines, fmt.Sprintf("Drift check when the plan was published, %s: %s", instant(createdAt), advice))
	}
	if later != nil {
		lines = append(lines, fmt.Sprintf("Drift check of a later read, %s: %s", instant(later.CheckedAt), DriftAdvice(&later.Advice)))
	}
	if len(lines) == 0 {
		return nil
	}
	return append(lines, DriftAdviceNotice)
}

func instant(at metav1.Time) string {
	return at.UTC().Format(time.RFC3339)
}

// DriftAdvice says what the drift check a history read ran for the reviewer
// found, or why it reports no finding, in one sentence. A plan without advice
// says nothing, and the result is empty. `kubectl ptah migration` and
// `kubectl ptah approve` print the same words for the same plan.
func DriftAdvice(advice *operatorv1alpha1.MigrationDriftAdvice) string {
	if advice == nil {
		return ""
	}
	replayed := ""
	if advice.Replayed > 0 || advice.ReplayedRepeatables > 0 {
		var counted []string
		if advice.Replayed > 0 {
			counted = append(counted, countOf(advice.Replayed, "applied migration", "applied migrations"))
		}
		if advice.ReplayedRepeatables > 0 {
			counted = append(counted, countOf(advice.ReplayedRepeatables, "applied repeatable migration", "applied repeatable migrations"))
		}
		replayed = " (" + strings.Join(counted, " and ") + " replayed)"
	}
	switch advice.Outcome {
	case operatorv1alpha1.MigrationDriftAdviceClean:
		return "Clean: the database's schema matched the one its applied migrations produce" + replayed + "."
	case operatorv1alpha1.MigrationDriftAdviceDrifted:
		return fmt.Sprintf("Drifted: %s between the database's schema and the one its applied migrations produce%s. "+
			"An Apply that meets this schema stops before it runs anything.",
			countOf(advice.Findings, "difference", "differences"), replayed)
	}
	codes := fmt.Sprintf("stage %s, reason %s", Clean(advice.CheckStage), Clean(advice.CheckReason))
	switch advice.Reason {
	case operatorv1alpha1.MigrationDriftAdviceNotRequested:
		return "Not checked: the read that published this plan did not run the check."
	case operatorv1alpha1.MigrationDriftAdviceTimedOut:
		return "Not checked: the check was still running at its bound, before half the read's Job deadline, and was stopped. " +
			"The shadow database may still hold what it replayed: Ptah gives its own cleanup 30 seconds, " +
			"and emptying a large shadow can take minutes. An Apply's check refuses a shadow that holds anything, " +
			"with ShadowDatabaseUnavailable, until a person empties it."
	case operatorv1alpha1.MigrationDriftAdviceCheckFailed:
		return "Not checked: the check ended without a report the operator accepts."
	case operatorv1alpha1.MigrationDriftAdviceHistoryMoved:
		return "Not checked: the revision table changed between the read and the check."
	case operatorv1alpha1.MigrationDriftAdviceShadowDatabaseUnavailable:
		return "Not checked: Ptah could not use the shadow database (" + codes + "). " +
			"An Apply that meets the same shadow stops with ShadowDatabaseUnavailable."
	case operatorv1alpha1.MigrationDriftAdviceDriftCheckUnsupported:
		return "Not checked: Ptah could not decide the check (" + codes + "). " +
			"An Apply that meets the same database stops with DriftCheckUnsupported."
	}
	return fmt.Sprintf("%s, %s.", Clean(string(advice.Outcome)), Clean(string(advice.Reason)))
}

func countOf(count int32, singular, plural string) string {
	if count == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", count, plural)
}
