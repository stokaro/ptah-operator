package dataplane_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// Ptah splits each given value on commas and lists the parts that matched
// nothing, a part as often as the values name it. The holder keeps each part
// once, in Ptah's order, and sets apart an entry that is no part of a given
// value, a whole comma-separated value included.
func TestHoldUnmatchedExcludeReadsTheListAgainstTheParts(t *testing.T) {
	t.Parallel()
	given := []string{"legacy,archive", "audit.*"}
	for _, row := range []struct {
		name          string
		listed        []string
		kept, foreign []string
	}{
		{name: "nothing listed"},
		{name: "parts", listed: []string{"audit.*", "archive"}, kept: []string{"audit.*", "archive"}},
		{name: "a part listed twice", listed: []string{"archive", "audit.*", "archive"}, kept: []string{"archive", "audit.*"}},
		{name: "a whole value", listed: []string{"legacy,archive"}, foreign: []string{"legacy,archive"}},
		{name: "a selector nobody gave", listed: []string{"other.*", "archive"}, kept: []string{"archive"}, foreign: []string{"other.*"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := dataplane.HoldUnmatchedExclude(row.listed, given)
			if !slices.Equal(held.Listed, row.kept) || !slices.Equal(held.Foreign, row.foreign) {
				t.Fatalf("HoldUnmatchedExclude(%q) = listed %q, foreign %q; want %q and %q", row.listed, held.Listed, held.Foreign, row.kept, row.foreign)
			}
		})
	}
}

// A list longer than an exclude list may be keeps its first 128 selectors and
// counts the rest; a shorter one is kept whole.
func TestBoundUnmatchedExcludeKeepsTheFirstSelectors(t *testing.T) {
	t.Parallel()
	listed := make([]string, 130)
	for index := range listed {
		listed[index] = fmt.Sprintf("x%d", index)
	}
	kept, omitted := dataplane.BoundUnmatchedExclude(listed)
	if !slices.Equal(kept, listed[:128]) || omitted != 2 {
		t.Fatalf("BoundUnmatchedExclude(130) = %d kept, %d omitted; want 128 and 2", len(kept), omitted)
	}
	if kept, omitted := dataplane.BoundUnmatchedExclude(listed[:3]); !slices.Equal(kept, listed[:3]) || omitted != 0 {
		t.Fatalf("BoundUnmatchedExclude(3) = %q, %d; want the list and none", kept, omitted)
	}
}

// A frame's list is what the holder and the bound give: each selector once,
// none with a comma, and a count of the rest only beside a full list.
func TestValidateUnmatchedExcludeHoldsTheFramesShape(t *testing.T) {
	t.Parallel()
	full := make([]string, 128)
	for index := range full {
		full[index] = fmt.Sprintf("x%d", index)
	}
	for _, row := range []struct {
		name    string
		listed  []string
		omitted int
		valid   bool
	}{
		{name: "none", valid: true},
		{name: "parts", listed: []string{"archive", "audit.*"}, valid: true},
		{name: "a full list and a count", listed: full, omitted: 5, valid: true},
		{name: "a selector twice", listed: []string{"archive", "archive"}},
		{name: "a selector with a comma", listed: []string{"legacy,archive"}},
		{name: "a count beside a list that is not full", listed: []string{"archive"}, omitted: 1},
		{name: "a negative count", omitted: -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if err := dataplane.ValidateUnmatchedExclude(row.listed, row.omitted); (err == nil) != row.valid {
				t.Fatalf("ValidateUnmatchedExclude() = %v, want valid %t", err, row.valid)
			}
		})
	}
}
