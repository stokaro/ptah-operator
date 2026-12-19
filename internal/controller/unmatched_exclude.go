package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/schemaselector"
)

// unmatchedWithin holds the selectors a Plan's frame lists as matching nothing
// to the parts of the values the operation gave the Job
// (ActiveOperation.ObservationExclude), read the way the runner and Ptah read
// them. The runner refuses a plan report that lists another; this is the
// manager's own check that the list is this operation's. Nothing has run, so a
// list that is not is refused.
func unmatchedWithin(unmatched, given []string) error {
	held := dataplane.HoldUnmatchedExclude(unmatched, given)
	if len(held.Foreign) != 0 || len(held.Listed) != len(unmatched) {
		return errors.New("the result lists an exclude selector the operation was not given")
	}
	return nil
}

// unmatchedInSpec keeps the selectors of unmatched that are parts of values,
// the exclude list the resource's spec holds now, in the order Ptah listed
// them. A selector the spec dropped after the operation was dispatched is no
// longer the user's to fix, so it is neither recorded nor warned about;
// dropped returns how many were.
func unmatchedInSpec(unmatched, values []string) (kept []string, dropped int) {
	held := dataplane.HoldUnmatchedExclude(unmatched, values)
	return held.Listed, len(held.Foreign)
}

// keptUnmatchedExclude is the list an Observe keeps. The Observe reads the raw
// target and passes no selector, so the list stays what the latest Plan that
// finished on the same target found, less each selector the Observe's own
// exclude list (ActiveOperation.ObservationExclude) no longer holds; the next
// Plan replaces it. A read of another target keeps none.
func keptUnmatchedExclude(previous operatorv1alpha1.TargetStatus, result runner.Result, observationExclude []string) []string {
	if previous.CoordinationDigest != result.CoordinationDigest || previous.IdentityDigest != result.TargetIdentityDigest {
		return nil
	}
	kept, _ := unmatchedInSpec(previous.UnmatchedExclude, observationExclude)
	return kept
}

// unmatchedExcludeChanged reports whether a new list names other selectors
// than the stored one, which is when a Warning names it: a list that repeats
// what the resource already shows is no news.
func unmatchedExcludeChanged(stored, observed []string) bool {
	return len(observed) != 0 && !slices.Equal(schemaselector.Normalize(stored), schemaselector.Normalize(observed))
}

// maxUnmatchedExcludeMessage bounds the ExcludeMatchedNothing Event's
// message, as the other Events this operator writes are bounded.
const maxUnmatchedExcludeMessage = 512

// unmatchedExcludeMessage names the selectors of field that matched no object,
// as many as fit in maxUnmatchedExcludeMessage bytes, and counts the rest:
// those it could not fit and the omitted ones the list left out. The count is
// never the part cut, since it is what says the list is longer. Each selector
// is a part of a value the resource's own spec holds, so the message carries
// nothing the database or a credential wrote.
func unmatchedExcludeMessage(field string, unmatched []string, omitted int) string {
	total := len(unmatched) + omitted
	tail := func(rest int) string {
		if rest == 0 {
			return ""
		}
		return fmt.Sprintf("; %d more such selectors are not listed", rest)
	}
	var named []string
	for index, selector := range unmatched {
		candidate := append(slices.Clone(named), strconv.Quote(selector))
		if len(unmatchedExcludeSentence(field, candidate))+len(tail(total-index-1)) > maxUnmatchedExcludeMessage {
			break
		}
		named = candidate
	}
	if len(named) == 0 {
		return fmt.Sprintf("%d %s selectors matched no object and exclude nothing; they are too long to name here", total, field)
	}
	return unmatchedExcludeSentence(field, named) + tail(total-len(named))
}

// unmatchedExcludeSentence says that the quoted selectors of field matched no
// object.
func unmatchedExcludeSentence(field string, quoted []string) string {
	if len(quoted) == 1 {
		return fmt.Sprintf("The %s selector %s matched no object and excludes nothing", field, quoted[0])
	}
	return fmt.Sprintf("The %s selectors %s matched no object and exclude nothing", field, strings.Join(quoted, ", "))
}

// unmatchedDriftExcludeInSpec keeps the selectors a migration drift check
// listed as matching nothing that are parts of the spec's
// policy.driftCheck.exclude. The check has run, and the run or the advice
// stands whatever the list says, so a selector the spec does not hold, one
// dropped after the Job was built, is logged and left out rather than
// refusing the result.
func unmatchedDriftExcludeInSpec(ctx context.Context, migration *operatorv1alpha1.PtahMigration, unmatched []string) []string {
	var values []string
	if check := migration.Spec.Policy.DriftCheck; check != nil {
		values = check.Exclude
	}
	kept, dropped := unmatchedInSpec(unmatched, values)
	if dropped != 0 {
		ctrl.LoggerFrom(ctx).Info("the drift check lists exclude selectors the spec does not hold; they are left out", "count", dropped)
	}
	return kept
}
