package dataplane

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/stokaro/ptah-operator/internal/schemaselector"
)

// UnmatchedSelectors is a document's unmatched_exclude held to the selectors
// the command was given. Ptah splits each given value on commas and lists the
// parts that matched no object, so the list is read against
// schemaselector.Parts of the given values.
type UnmatchedSelectors struct {
	// Listed is each listed selector that is a part of a given value, once,
	// in the order Ptah listed them. BoundUnmatchedExclude cuts it to what a
	// frame and a status carry.
	Listed []string
	// Foreign is each entry that is no part of a given value, in the order
	// Ptah listed them. Ptah names only selectors it was given, so such an
	// entry is not this command's account.
	Foreign []string
}

// HoldUnmatchedExclude reads listed, a document's unmatched_exclude, against
// given, the selector values the command was given. A part listed twice is
// kept once: Ptah lists a part as often as the values name it.
func HoldUnmatchedExclude(listed, given []string) UnmatchedSelectors {
	parts := make(map[string]struct{})
	for _, part := range schemaselector.Parts(given) {
		parts[part] = struct{}{}
	}
	seen := make(map[string]struct{})
	var held UnmatchedSelectors
	for _, selector := range listed {
		_, given := parts[selector]
		_, repeated := seen[selector]
		switch {
		case !given:
			held.Foreign = append(held.Foreign, selector)
		case !repeated:
			seen[selector] = struct{}{}
			held.Listed = append(held.Listed, selector)
		}
	}
	return held
}

// BoundUnmatchedExclude keeps the first schemaselector.MaxItems selectors of
// listed, as many as an exclude list may hold, and counts the rest. The values
// of one list may hold more parts than that.
func BoundUnmatchedExclude(listed []string) (kept []string, omitted int) {
	if len(listed) <= schemaselector.MaxItems {
		return listed, 0
	}
	return listed[:schemaselector.MaxItems], len(listed) - schemaselector.MaxItems
}

// ValidateUnmatchedExclude holds a list of exclude selectors that matched no
// object, as a frame carries it, to the shape HoldUnmatchedExclude and
// BoundUnmatchedExclude give it: at most schemaselector.MaxItems, each a
// selector the API would admit with no comma, since a comma separates parts,
// each once, and omitted counting what the list left out, which only a full
// list can do.
func ValidateUnmatchedExclude(listed []string, omitted int) error {
	if err := schemaselector.Validate(listed); err != nil {
		return fmt.Errorf("unmatched_exclude: %w", err)
	}
	if slices.ContainsFunc(listed, func(selector string) bool { return strings.Contains(selector, ",") }) {
		return errors.New("unmatched_exclude names a selector with a comma, which is no part Ptah lists")
	}
	if omitted < 0 || (omitted > 0 && len(listed) != schemaselector.MaxItems) {
		return fmt.Errorf("unmatched_exclude leaves out %d selectors beside %d it names", omitted, len(listed))
	}
	return nil
}
