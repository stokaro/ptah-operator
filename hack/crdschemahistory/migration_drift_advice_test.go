package crdschemahistory

import "testing"

// TestMigrationDriftAdviceBreakHoldsForEveryVersion28Plan holds the declared
// break to its reason: the rule schema version 29 adds holds for each plan
// spec a version 28 schema admitted, with or without a shadow, and refuses the
// spec it exists to refuse, so the evaluation is not vacuous.
func TestMigrationDriftAdviceBreakHoldsForEveryVersion28Plan(t *testing.T) {
	t.Parallel()
	shadow := "sha256:" + "5555555555555555555555555555555555555555555555555555555555555555"
	advice := map[string]any{"outcome": "Clean"}
	for _, self := range []map[string]any{
		{"contractVersion": 1},
		{"contractVersion": 2, "shadowIdentityDigest": shadow},
		{"contractVersion": 2, "shadowIdentityDigest": shadow, "driftAdvice": advice},
	} {
		if !evaluateRule(t, ruleDriftAdviceNamesItsShadow, self) {
			t.Errorf("%q refuses %v", ruleDriftAdviceNamesItsShadow, self)
		}
	}
	if refused := map[string]any{"contractVersion": 2, "driftAdvice": advice}; evaluateRule(t, ruleDriftAdviceNamesItsShadow, refused) {
		t.Errorf("%q admits %v", ruleDriftAdviceNamesItsShadow, refused)
	}
}
