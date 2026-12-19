package statusview_test

import (
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
			want: "Not checked: the check was still running at its bound, before half the read's Job deadline, and was stopped. " +
				"The shadow database may still hold what it replayed: Ptah gives its own cleanup 30 seconds, " +
				"and emptying a large shadow can take minutes. An Apply's check refuses a shadow that holds anything, " +
				"with ShadowDatabaseUnavailable, until a person empties it.",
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

// A later read's advice is shown beside a plan only when it is about that plan
// and newer than the advice the plan was published with. The read that
// published the plan recorded its check before the plan existed, so its own
// record is never shown twice.
func TestLaterDriftAdviceIsTheNewerCheckOfTheSamePlan(t *testing.T) {
	t.Parallel()
	published := metav1.NewTime(time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC))
	record := func(planName string, checkedAt time.Time) *operatorv1alpha1.MigrationDriftAdviceRecord {
		return &operatorv1alpha1.MigrationDriftAdviceRecord{
			CheckedAt: metav1.NewTime(checkedAt), PlanName: planName,
			Advice: operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceDrifted, Findings: 1},
		}
	}
	for _, test := range []struct {
		name   string
		record *operatorv1alpha1.MigrationDriftAdviceRecord
		shown  bool
	}{
		{name: "none recorded"},
		{name: "a later check of the plan", record: record("plan-a", published.Add(time.Hour)), shown: true},
		{name: "the check of the read that published the plan", record: record("plan-a", published.Add(-time.Second))},
		{name: "a check in the same second", record: record("plan-a", published.Time)},
		{name: "a later check of another plan", record: record("plan-b", published.Add(time.Hour))},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := statusview.LaterDriftAdvice(test.record, "plan-a", published)
			if (got != nil) != test.shown || got != nil && got != test.record {
				t.Fatalf("LaterDriftAdvice() = %#v, want shown %t", got, test.shown)
			}
		})
	}
}

// The plan's advice is dated by the plan's createdAt, a later read's by the
// time it read, and the notice follows them. A plan with no advice and no later
// read prints nothing.
func TestDriftAdviceLinesDateEachCheck(t *testing.T) {
	t.Parallel()
	published := metav1.NewTime(time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC))
	clean := &operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceClean}
	later := &operatorv1alpha1.MigrationDriftAdviceRecord{
		CheckedAt: metav1.NewTime(published.Add(90 * time.Minute)), PlanName: "plan-a",
		Advice: operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceDrifted, Findings: 2},
	}
	for _, test := range []struct {
		name      string
		published *operatorv1alpha1.MigrationDriftAdvice
		later     *operatorv1alpha1.MigrationDriftAdviceRecord
		want      []string
	}{
		{name: "neither"},
		{name: "the plan's alone", published: clean, want: []string{
			"Drift check when the plan was published, 2026-08-30T12:00:00Z: " + statusview.DriftAdvice(clean),
			statusview.DriftAdviceNotice,
		}},
		{name: "the plan's and a later read's", published: clean, later: later, want: []string{
			"Drift check when the plan was published, 2026-08-30T12:00:00Z: " + statusview.DriftAdvice(clean),
			"Drift check of a later read, 2026-08-30T13:30:00Z: " + statusview.DriftAdvice(&later.Advice),
			statusview.DriftAdviceNotice,
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := statusview.DriftAdviceLines(test.published, published, test.later); !slices.Equal(got, test.want) {
				t.Fatalf("DriftAdviceLines() = %q, want %q", got, test.want)
			}
		})
	}
}
