package crd_test

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// driftAdvisedPlanBase is a plan that binds a shadow and carries the advice
// of a clean check.
func driftAdvisedPlanBase(namespace string) func() *unstructured.Unstructured {
	return func() *unstructured.Unstructured {
		plan := resource("PtahMigrationPlan", namespace, "ptah-mplan-19581e27de7ced00ff1ce50b", migrationPlanSpec())
		if err := unstructured.SetNestedField(plan.Object, "sha256:"+strings.Repeat("b", 64), "spec", "shadowIdentityDigest"); err != nil {
			panic(err)
		}
		if err := unstructured.SetNestedMap(plan.Object, map[string]any{"outcome": "Clean"}, "spec", "driftAdvice"); err != nil {
			panic(err)
		}
		return plan
	}
}

// A plan's drift advice holds each outcome to the fields it carries: a reason
// exactly when nothing was found, at least one difference for a Drifted check,
// Ptah's codes exactly for a check Ptah could not decide, and counts from a
// check that ran. It describes a check against a shadow, so a plan that binds
// none carries none.
func TestAPlansDriftAdviceRefusals(t *testing.T) {
	plane.Require(t)
	t.Parallel()

	namespace := newNamespace(t, "drift-advice-refusals")
	const (
		reasonRule   = "reason is set exactly when outcome is NotChecked"
		findingsRule = "a Drifted check found at least one difference"
		codesRule    = "checkStage and checkReason are set exactly when reason is ShadowDatabaseUnavailable or DriftCheckUnsupported"
		countedRule  = "findings are counted only by a Drifted check or one Ptah could not decide"
	)
	advice := func(value map[string]any) func(*testing.T, *unstructured.Unstructured) {
		return setting(value, "spec", "driftAdvice")
	}
	unable := func(reason string) map[string]any {
		return map[string]any{"outcome": "NotChecked", "reason": reason, "checkStage": "claim", "checkReason": "not_clean"}
	}
	assertRefusals(t, driftAdvisedPlanBase(namespace), []refusal{
		{
			name:   "advice beside no shadow",
			mutate: removing("spec", "shadowIdentityDigest"),
			want:   []cause{{"spec", "driftAdvice needs the shadowIdentityDigest of the shadow database the check replayed into"}},
		},
		{name: "no outcome", mutate: advice(map[string]any{}), want: []cause{{"spec.driftAdvice.outcome", "Required value"}}},
		{
			name: "an outcome this schema does not know", mutate: advice(map[string]any{"outcome": "Unknown"}),
			want: []cause{{"spec.driftAdvice.outcome", "Unsupported value"}},
		},
		{
			name: "a reason this schema does not know", mutate: advice(map[string]any{"outcome": "NotChecked", "reason": "Skipped"}),
			want: []cause{{"spec.driftAdvice.reason", "Unsupported value"}},
		},
		{name: "NotChecked with no reason", mutate: advice(map[string]any{"outcome": "NotChecked"}), want: []cause{{"spec.driftAdvice", reasonRule}}},
		{
			name: "Clean with a reason", mutate: advice(map[string]any{"outcome": "Clean", "reason": "TimedOut"}),
			want: []cause{{"spec.driftAdvice", reasonRule}},
		},
		{name: "Drifted with no finding", mutate: advice(map[string]any{"outcome": "Drifted"}), want: []cause{{"spec.driftAdvice", findingsRule}}},
		{
			name: "an unusable shadow with no codes", mutate: advice(map[string]any{"outcome": "NotChecked", "reason": "ShadowDatabaseUnavailable"}),
			want: []cause{{"spec.driftAdvice", codesRule}},
		},
		{
			name: "a check Ptah could not decide with a stage and no reason code",
			mutate: advice(map[string]any{
				"outcome": "NotChecked", "reason": "DriftCheckUnsupported", "checkStage": "replay",
			}),
			want: []cause{{"spec.driftAdvice", codesRule}},
		},
		{name: "codes on a check that ran out of time", mutate: advice(unable("TimedOut")), want: []cause{{"spec.driftAdvice", codesRule}}},
		{
			name: "findings from a clean check", mutate: advice(map[string]any{"outcome": "Clean", "findings": int64(2)}),
			want: []cause{{"spec.driftAdvice", countedRule}},
		},
		{
			name: "findings from a check that failed", mutate: advice(map[string]any{"outcome": "NotChecked", "reason": "CheckFailed", "findings": int64(2)}),
			want: []cause{{"spec.driftAdvice", countedRule}},
		},
		{
			name: "no finding counted as zero", mutate: advice(map[string]any{"outcome": "Drifted", "findings": int64(0)}),
			want: []cause{{"spec.driftAdvice.findings", "should be greater than or equal to 1"}},
		},
		{
			name: "findings past the bound", mutate: advice(map[string]any{"outcome": "Drifted", "findings": int64(1048577)}),
			want: []cause{{"spec.driftAdvice.findings", "should be less than or equal to 1048576"}},
		},
		{
			name: "replayed past the bound", mutate: advice(map[string]any{"outcome": "Clean", "replayed": int64(1048577)}),
			want: []cause{{"spec.driftAdvice.replayed", "should be less than or equal to 1048576"}},
		},
		{
			name: "replayed repeatables past the bound", mutate: advice(map[string]any{"outcome": "Clean", "replayedRepeatables": int64(1048577)}),
			want: []cause{{"spec.driftAdvice.replayedRepeatables", "should be less than or equal to 1048576"}},
		},
		{
			name: "a stage that is not a code",
			mutate: advice(map[string]any{
				"outcome": "NotChecked", "reason": "ShadowDatabaseUnavailable", "checkStage": "Claim stage", "checkReason": "not_clean",
			}),
			want: []cause{{"spec.driftAdvice.checkStage", "should match"}},
		},
		{
			name: "a reason code past its bound",
			mutate: advice(map[string]any{
				"outcome": "NotChecked", "reason": "ShadowDatabaseUnavailable", "checkStage": "claim", "checkReason": strings.Repeat("a", 65),
			}),
			want: []cause{{"spec.driftAdvice.checkReason", "Too long"}},
		},
	})
}

// Each outcome is stored with the fields it carries, so the refusals above are
// about the fields they name and not about the advice as a whole.
func TestAPlanStoresEachDriftAdvice(t *testing.T) {
	plane.Require(t)
	t.Parallel()

	namespace := newNamespace(t, "drift-advice-admitted")
	for _, test := range []struct {
		name   string
		advice map[string]any
	}{
		{name: "clean, with what it replayed", advice: map[string]any{"outcome": "Clean", "replayed": int64(12), "replayedRepeatables": int64(2)}},
		{name: "drifted", advice: map[string]any{"outcome": "Drifted", "findings": int64(3), "replayed": int64(12)}},
		{name: "not requested", advice: map[string]any{"outcome": "NotChecked", "reason": "NotRequested"}},
		{name: "out of time", advice: map[string]any{"outcome": "NotChecked", "reason": "TimedOut"}},
		{name: "failed", advice: map[string]any{"outcome": "NotChecked", "reason": "CheckFailed"}},
		{name: "a history that moved", advice: map[string]any{"outcome": "NotChecked", "reason": "HistoryMoved"}},
		{
			name: "an unusable shadow",
			advice: map[string]any{
				"outcome": "NotChecked", "reason": "ShadowDatabaseUnavailable", "checkStage": "claim", "checkReason": "not_clean",
			},
		},
		{
			name: "a check Ptah could not decide, with what it could not compare",
			advice: map[string]any{
				"outcome": "NotChecked", "reason": "DriftCheckUnsupported", "checkStage": "schema-match", "checkReason": "unsupported_object",
				"findings": int64(1), "replayed": int64(12),
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			plan := driftAdvisedPlanBase(namespace)()
			set(t, plan, test.advice, "spec", "driftAdvice")
			if err := dryRunCreate(plan); err != nil {
				t.Fatalf("the API server refused drift advice %v: %v", test.advice, err)
			}
		})
	}
}

// status.latestDriftAdvice holds the advice of the latest history read to run
// the check to the rules a plan's advice keeps, and names the plan and the
// time of the read. The controller writes it through the status subresource.
func TestAMigrationRecordsItsLatestDriftAdvice(t *testing.T) {
	plane.Require(t)
	t.Parallel()

	namespace := newNamespace(t, "latest-drift-advice")
	object := migrationBase(namespace)()
	if err := api.Create(context.Background(), object); err != nil {
		t.Fatalf("store PtahMigration %s: %v", object.GetName(), err)
	}
	record := func() map[string]any {
		return map[string]any{
			"checkedAt": "2026-11-20T10:00:00Z",
			"planName":  "ptah-mplan-19581e27de7ced00ff1ce50b",
			"advice":    map[string]any{"outcome": "Drifted", "findings": int64(2), "replayed": int64(12)},
		}
	}
	for _, test := range []struct {
		name   string
		mutate func(map[string]any)
		want   cause
	}{
		{name: "no time", mutate: func(r map[string]any) { delete(r, "checkedAt") }, want: cause{"status.latestDriftAdvice.checkedAt", "Required value"}},
		{name: "no plan", mutate: func(r map[string]any) { delete(r, "planName") }, want: cause{"status.latestDriftAdvice.planName", "Required value"}},
		{name: "an empty plan name", mutate: func(r map[string]any) { r["planName"] = "" }, want: cause{"status.latestDriftAdvice.planName", "at least 1"}},
		{
			name: "a plan name past its bound", mutate: func(r map[string]any) { r["planName"] = strings.Repeat("p", 254) },
			want: cause{"status.latestDriftAdvice.planName", "Too long"},
		},
		{name: "no advice", mutate: func(r map[string]any) { delete(r, "advice") }, want: cause{"status.latestDriftAdvice.advice", "Required value"}},
		{
			name: "advice a plan would refuse", mutate: func(r map[string]any) { r["advice"] = map[string]any{"outcome": "NotChecked"} },
			want: cause{"status.latestDriftAdvice.advice", "reason is set exactly when outcome is NotChecked"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			observed := reread(t, object)
			value := record()
			test.mutate(value)
			set(t, observed, value, "status", "latestDriftAdvice")
			if mismatch := refusalMismatch(api.Status().Update(context.Background(), observed, client.DryRunAll), test.want); mismatch != nil {
				t.Fatal(mismatch)
			}
		})
	}
	t.Run("a record the controller writes", func(t *testing.T) {
		t.Parallel()
		observed := reread(t, object)
		set(t, observed, record(), "status", "latestDriftAdvice")
		if err := api.Status().Update(context.Background(), observed, client.DryRunAll); err != nil {
			t.Fatalf("the API server refused the record: %v", err)
		}
	})
}
