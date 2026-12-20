package migrationview_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/migrationview"
	"github.com/stokaro/ptah-operator/internal/statusview"
)

// The view shows what the drift check the read that published the plan ran
// found, under the plan, with the reminder that it authorizes nothing, and its
// JSON carries the plan's advice as stored. The control is the fixture's plan,
// which carries none and shows no drift line.
func TestRenderShowsThePlansDriftAdvice(t *testing.T) {
	t.Parallel()

	migration, plan := fixture()
	control, err := migrationview.Load(context.Background(), readerWith(t, migration.DeepCopy(), plan.DeepCopy()), "team-a", "orders")
	if err != nil {
		t.Fatal(err)
	}
	if text := render(t, control, migrationview.Text); strings.Contains(text, "Drift check") {
		t.Fatalf("a plan without advice shows a drift line:\n%s", text)
	}

	plan.Spec.ShadowIdentityDigest = "sha256:" + strings.Repeat("5", 64)
	plan.Spec.DriftAdvice = &operatorv1alpha1.MigrationDriftAdvice{
		Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: operatorv1alpha1.MigrationDriftAdviceShadowDatabaseUnavailable,
		CheckStage: "claim", CheckReason: "not_clean",
	}
	view, err := migrationview.Load(context.Background(), readerWith(t, migration, plan), "team-a", "orders")
	if err != nil {
		t.Fatal(err)
	}
	text := render(t, view, migrationview.Text)
	want := "  3                    add the orders index\n" +
		"  Drift check when the plan was published, " + plan.Spec.CreatedAt.UTC().Format(time.RFC3339) + ": " +
		statusview.DriftAdvice(plan.Spec.DriftAdvice) + "\n" +
		"  " + statusview.DriftAdviceNotice + "\n"
	if !strings.Contains(text, want) {
		t.Fatalf("text does not say %q:\n%s", want, text)
	}
	if strings.Contains(text, "later read") {
		t.Fatalf("a resource with no later check shows one:\n%s", text)
	}

	var decoded struct {
		Plan struct {
			DriftAdvice *operatorv1alpha1.MigrationDriftAdvice `json:"driftAdvice"`
		} `json:"plan"`
	}
	if err := json.Unmarshal([]byte(render(t, view, migrationview.JSON)), &decoded); err != nil {
		t.Fatal(err)
	}
	if advice := decoded.Plan.DriftAdvice; advice == nil || !reflect.DeepEqual(*advice, *plan.Spec.DriftAdvice) {
		t.Fatalf("JSON plan drift advice = %+v, want %+v", advice, plan.Spec.DriftAdvice)
	}
}

// A later read's check that the resource's status records for this plan is
// shown under the plan's own advice, dated by the read, in text and in JSON.
// One older than the plan, or about another plan, is not shown.
func TestRenderShowsALaterReadsDriftAdvice(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		planName string
		after    time.Duration
		shown    bool
	}{
		{name: "a later check of this plan", after: time.Hour, shown: true},
		{name: "the check of the read that published it", after: -time.Second},
		{name: "a later check of another plan", planName: "ptah-mplan-another", after: time.Hour},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			migration, plan := fixture()
			plan.Spec.ShadowIdentityDigest = "sha256:" + strings.Repeat("5", 64)
			plan.Spec.DriftAdvice = &operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceClean, Replayed: 2}
			planName := plan.Name
			if test.planName != "" {
				planName = test.planName
			}
			migration.Status.LatestDriftAdvice = &operatorv1alpha1.MigrationDriftAdviceRecord{
				CheckedAt: metav1.NewTime(plan.Spec.CreatedAt.Add(test.after)), PlanName: planName,
				Advice: operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceDrifted, Findings: 3, Replayed: 2},
			}
			view, err := migrationview.Load(context.Background(), readerWith(t, migration, plan), "team-a", "orders")
			if err != nil {
				t.Fatal(err)
			}
			text := render(t, view, migrationview.Text)
			later := "  Drift check of a later read, " + migration.Status.LatestDriftAdvice.CheckedAt.UTC().Format(time.RFC3339) + ": " +
				statusview.DriftAdvice(&migration.Status.LatestDriftAdvice.Advice) + "\n" +
				"  " + statusview.DriftAdviceNotice + "\n"
			if strings.Contains(text, later) != test.shown {
				t.Fatalf("text shows %q: %t, want %t:\n%s", later, !test.shown, test.shown, text)
			}
			var decoded struct {
				Plan struct {
					LaterDriftAdvice *operatorv1alpha1.MigrationDriftAdviceRecord `json:"laterDriftAdvice"`
				} `json:"plan"`
			}
			if err := json.Unmarshal([]byte(render(t, view, migrationview.JSON)), &decoded); err != nil {
				t.Fatal(err)
			}
			if (decoded.Plan.LaterDriftAdvice != nil) != test.shown {
				t.Fatalf("JSON later drift advice = %+v, want shown %t", decoded.Plan.LaterDriftAdvice, test.shown)
			}
		})
	}
}
