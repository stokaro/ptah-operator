package dataplane

import (
	"fmt"
	"slices"

	"github.com/stokaro/ptah-operator/internal/schemaselector"
)

// ValidateUnmatchedExclude holds a list of exclude selectors that matched no
// object to the shape an exclude list has in the API: at most
// schemaselector.MaxItems, each a selector the API would admit, each once.
// Ptah writes the list as unmatched_exclude in a plan report, a drift report
// and a migration run's drift check, and the frame and the status carry it.
func ValidateUnmatchedExclude(listed []string) error {
	if err := schemaselector.Validate(listed); err != nil {
		return fmt.Errorf("unmatched_exclude: %w", err)
	}
	return nil
}

// UnmatchedExcludeWithin holds the selectors a Ptah document lists as having
// matched nothing to the ones the runner passed. Ptah names a selector it was
// given, once, so an entry the runner never passed is a document it cannot
// trust: it would reach the resource's status as a selector nobody wrote.
func UnmatchedExcludeWithin(listed, passed []string) error {
	if err := ValidateUnmatchedExclude(listed); err != nil {
		return err
	}
	for index, selector := range listed {
		if !slices.Contains(passed, selector) {
			return fmt.Errorf("unmatched_exclude entry %d names a selector the runner did not pass", index)
		}
	}
	return nil
}
