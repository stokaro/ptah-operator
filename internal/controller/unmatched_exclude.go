package controller

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
)

// ReasonExcludeMatchedNothing is the reason of the Warning Event a resource
// gets each time a read finds exclude selectors of its own spec that matched
// no object.
const ReasonExcludeMatchedNothing = "ExcludeMatchedNothing"

// unmatchedWithin holds the selectors a result lists as matching nothing to the
// ones the operation was given. The runner holds them to what it passed; this
// is the manager's own check that the list names the spec it is recorded on.
func unmatchedWithin(unmatched, given []string) error {
	for _, selector := range unmatched {
		if !slices.Contains(given, selector) {
			return errors.New("the result lists an exclude selector the operation was not given")
		}
	}
	return nil
}

// keptUnmatchedExclude is the list an Observe keeps. The Observe reads the raw
// target and passes no selector, so the list stays what the latest Plan of the
// same target found, and the Plan after this read replaces it. A read of
// another target keeps none.
func keptUnmatchedExclude(previous operatorv1alpha1.TargetStatus, result runner.Result) []string {
	if previous.CoordinationDigest != result.CoordinationDigest || previous.IdentityDigest != result.TargetIdentityDigest {
		return nil
	}
	return previous.UnmatchedExclude
}

// unmatchedExcludeMessage names the selectors of field that matched no object.
// Each is a value the resource's own spec holds, so the message carries
// nothing the database or a credential wrote.
func unmatchedExcludeMessage(field string, unmatched []string) string {
	quoted := make([]string, len(unmatched))
	for index, selector := range unmatched {
		quoted[index] = strconv.Quote(selector)
	}
	if len(unmatched) == 1 {
		return fmt.Sprintf("The %s selector %s matched no object and excludes nothing", field, quoted[0])
	}
	return fmt.Sprintf("The %s selectors %s matched no object and exclude nothing", field, strings.Join(quoted, ", "))
}
