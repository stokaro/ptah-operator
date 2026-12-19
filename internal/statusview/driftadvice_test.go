package statusview_test

import (
	"testing"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/statusview"
)

// Each drift advice reads as one sentence that says what the check found, or
// why the read reports no finding, with Ptah's codes where it gave them. A
// plan without advice says nothing.
func TestDriftAdviceSaysWhatTheCheckFound(t *testing.T) {
	t.Parallel()
	notChecked := func(reason operatorv1alpha1.MigrationDriftAdviceReason) *operatorv1alpha1.MigrationDriftAdvice {
		return &operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: reason}
	}
	for _, test := range []struct {
		name   string
		advice *operatorv1alpha1.MigrationDriftAdvice
		want   string
	}{
		{name: "no advice"},
		{
			name:   "clean, with nothing counted",
			advice: &operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceClean},
			want:   "Clean: the database's schema matched the one its applied migrations produce.",
		},
		{
			name: "clean, with what it replayed",
			advice: &operatorv1alpha1.MigrationDriftAdvice{
				Outcome: operatorv1alpha1.MigrationDriftAdviceClean, Replayed: 12, ReplayedRepeatables: 1,
			},
			want: "Clean: the database's schema matched the one its applied migrations produce " +
				"(12 applied migrations and 1 applied repeatable migration replayed).",
		},
		{
			name: "drifted",
			advice: &operatorv1alpha1.MigrationDriftAdvice{
				Outcome: operatorv1alpha1.MigrationDriftAdviceDrifted, Findings: 1, Replayed: 1,
			},
			want: "Drifted: 1 difference between the database's schema and the one its applied migrations produce " +
				"(1 applied migration replayed). An Apply that meets this schema stops before it runs anything.",
		},
		{
			name:   "not requested",
			advice: notChecked(operatorv1alpha1.MigrationDriftAdviceNotRequested),
			want:   "Not checked: the read that published this plan did not run the check.",
		},
		{
			name:   "out of time",
			advice: notChecked(operatorv1alpha1.MigrationDriftAdviceTimedOut),
			want:   "Not checked: the check was not over within its bound, which ends before half the read's Job deadline.",
		},
		{
			name:   "failed",
			advice: notChecked(operatorv1alpha1.MigrationDriftAdviceCheckFailed),
			want:   "Not checked: the check ended without a report the operator accepts.",
		},
		{
			name:   "a history that moved",
			advice: notChecked(operatorv1alpha1.MigrationDriftAdviceHistoryMoved),
			want:   "Not checked: the revision table changed between the read and the check.",
		},
		{
			name: "an unusable shadow",
			advice: &operatorv1alpha1.MigrationDriftAdvice{
				Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: operatorv1alpha1.MigrationDriftAdviceShadowDatabaseUnavailable,
				CheckStage: "claim", CheckReason: "not_clean",
			},
			want: "Not checked: Ptah could not use the shadow database (stage claim, reason not_clean). " +
				"An Apply that meets the same shadow stops with ShadowDatabaseUnavailable.",
		},
		{
			name: "a check Ptah could not decide",
			advice: &operatorv1alpha1.MigrationDriftAdvice{
				Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: operatorv1alpha1.MigrationDriftAdviceDriftCheckUnsupported,
				CheckStage: "replay", CheckReason: "replay_failed",
			},
			want: "Not checked: Ptah could not decide the check (stage replay, reason replay_failed). " +
				"An Apply that meets the same database stops with DriftCheckUnsupported.",
		},
		{
			name: "a reason a newer operator wrote",
			advice: &operatorv1alpha1.MigrationDriftAdvice{
				Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: "Skipped\x1b[2J",
			},
			want: "NotChecked, Skipped\\x1b[2J.",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := statusview.DriftAdvice(test.advice); got != test.want {
				t.Fatalf("DriftAdvice() = %q, want %q", got, test.want)
			}
		})
	}
}
