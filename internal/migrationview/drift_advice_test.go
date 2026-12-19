package migrationview_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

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
		"  Drift check: " + statusview.DriftAdvice(plan.Spec.DriftAdvice) + "\n" +
		"  " + statusview.DriftAdviceNotice + "\n"
	if !strings.Contains(text, want) {
		t.Fatalf("text does not say %q:\n%s", want, text)
	}

	var decoded struct {
		Plan struct {
			DriftAdvice *operatorv1alpha1.MigrationDriftAdvice `json:"driftAdvice"`
		} `json:"plan"`
	}
	if err := json.Unmarshal([]byte(render(t, view, migrationview.JSON)), &decoded); err != nil {
		t.Fatal(err)
	}
	if advice := decoded.Plan.DriftAdvice; advice == nil || *advice != *plan.Spec.DriftAdvice {
		t.Fatalf("JSON plan drift advice = %+v, want %+v", advice, plan.Spec.DriftAdvice)
	}
}
