package crdschemahistory

import (
	"regexp"
	"strings"
	"testing"
)

// TestDriftCategoriesV0440BreakWidensTheCategory holds the declared break to
// what its reason says: the version 30 pattern admits every category, bare or
// with a kind, that the version 26 pattern admitted, admits the categories
// Ptah v0.44.0 adds, bare only, and still refuses near misses.
func TestDriftCategoriesV0440BreakWidensTheCategory(t *testing.T) {
	t.Parallel()

	before := regexp.MustCompile(driftCategoryPatternV0350)
	after := regexp.MustCompile(driftCategoryPatternV0440)
	admitted := append([]string{
		"undecided",
		"constraints_added",
		"constraints_removed",
		"materialized_views_removed",
		"feature_changes",
		"feature_access_unknown",
		"feature_changes:ptah.run/pgextension/extension-change",
		"feature_access_widened:ptah.run/pgdefaultprivilege/default-privilege",
	}, append(append(append(append(append([]string(nil), driftCategoriesBeforeFeatures...), driftCategoriesAddedInV016...),
		driftCategoriesAddedInV023...), driftCategoriesAddedInV0331...), driftCategoriesAddedInV0350...)...)
	for _, category := range admitted {
		if !before.MatchString(category) {
			t.Fatalf("the version 26 pattern refuses %q, so it is not what this test compares against", category)
		}
		if !after.MatchString(category) {
			t.Errorf("the version 30 pattern refuses %q, which version 26 admitted", category)
		}
	}
	for _, category := range driftCategoriesAddedInV0440 {
		if before.MatchString(category) {
			t.Errorf("the version 26 pattern already admitted %q", category)
		}
		if !after.MatchString(category) {
			t.Errorf("the version 30 pattern refuses %q", category)
		}
	}
	for _, category := range []string{
		"constraint_disabled", "constraints_enabled", "constraints_disabled:ptah.run/postgres/constraint",
		"denies", "denies_modified", "deny_added", "Denies_added", "removal_blocked", "removals_blocked:ptah.run/x/y",
		"removals-blocked", "tables_blocked",
	} {
		if after.MatchString(category) {
			t.Errorf("the version 30 pattern admits %q", category)
		}
	}
	if strings.Count(driftCategoryPatternV0440, "|")-strings.Count(driftCategoryPatternV0350, "|") != len(driftCategoriesAddedInV0440) {
		t.Errorf("the version 30 pattern adds something other than the %d categories", len(driftCategoriesAddedInV0440))
	}
	without := driftCategoryPatternV0440
	for _, category := range driftCategoriesAddedInV0440 {
		without = strings.Replace(without, category+"|", "", 1)
	}
	if without != driftCategoryPatternV0350 {
		t.Errorf("the version 30 pattern without the categories is\n%s\nwant the version 26 pattern\n%s", without, driftCategoryPatternV0350)
	}
}
