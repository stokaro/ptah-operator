package statusview

import (
	"fmt"
	"strings"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// DriftAdviceNotice is what a reader is told beside a plan's drift advice: it
// describes the read that published the plan, and the Apply decides for
// itself.
const DriftAdviceNotice = "This is advice from the read that published the plan. It authorizes nothing: " +
	"the Apply runs the check again under the migration lock."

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
		return "Not checked: the check was not over within its bound, which ends before half the read's Job deadline."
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
