package crdschemahistory

import "strconv"

// A migration plan may carry the drift check its history read ran for the
// reviewer (#1094). Schema version 29 adds one rule to a plan's spec, that the
// advice comes with the shadow identity it was checked against, and the
// verifier cannot tell on its own that no stored plan fails it. None does: a
// version 28 plan had no driftAdvice, and the rule holds for every spec
// without one.
//
// TestMigrationDriftAdviceBreakHoldsForEveryVersion28Plan evaluates the rule
// against those shapes.
var migrationDriftAdviceBreak = declaredBreak{
	version: 29,
	reason: "a migration plan may carry drift advice; the spec rule that the advice comes with the shadow " +
		"identity it was checked against holds for every plan a version 28 schema admitted, none of which " +
		"had driftAdvice",
	transitions: []string{
		"ptahmigrationplans.operator.ptah.run: spec: x-kubernetes-validations gained or changed the rule " +
			strconv.Quote(ruleDriftAdviceNamesItsShadow),
	},
}

// The rule schema version 29 adds, as the API types declare it.
const ruleDriftAdviceNamesItsShadow = "!has(self.driftAdvice) || has(self.shadowIdentityDigest)"
