package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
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

// leftOutSelectors is how many selectors a runner's list left out past the
// ones it named, which the Warning counts. The runner counts parts of the
// values its Job was given, and the spec may have dropped one of them since,
// so atMost says the count may include such a selector and only bounds the
// ones the spec holds.
type leftOutSelectors struct {
	count  int
	atMost bool
}

// leftOutWithin reads omitted, what the runner left out of a list of parts of
// given, against values, the list the spec holds now. The count is exact when
// every part of given is a part of values, read with the predicate the lists
// are held to.
func leftOutWithin(omitted int, given, values []string) leftOutSelectors {
	dropped := dataplane.HoldUnmatchedExclude(schemaselector.Parts(given), values).Foreign
	return leftOutSelectors{count: omitted, atMost: omitted > 0 && len(dropped) != 0}
}

// driftLeftOut is leftOutWithin for a migration drift check, whose Job was
// given the policy.driftCheck.exclude it was built from. A Job whose list
// cannot be read leaves the count a bound.
func driftLeftOut(job *batchv1.Job, migration *operatorv1alpha1.PtahMigration, omitted int) leftOutSelectors {
	var values []string
	if check := migration.Spec.Policy.DriftCheck; check != nil {
		values = check.Exclude
	}
	given, known := driftExcludeGiven(job)
	if !known {
		return leftOutSelectors{count: omitted, atMost: omitted > 0}
	}
	return leftOutWithin(omitted, given, values)
}

// driftExcludeGiven is the drift check exclude list job carries for the
// runner, decoded as the runner decodes it. A Job that carries none was given
// none; false means there is no Job, or its list does not decode.
func driftExcludeGiven(job *batchv1.Job) ([]string, bool) {
	if job == nil {
		return nil, false
	}
	spec := &job.Spec.Template.Spec
	for _, containers := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for _, container := range containers {
			for _, variable := range container.Env {
				if variable.Name != runner.EnvDriftExclude {
					continue
				}
				given, err := runner.DriftExcludeSelectors(variable.Value)
				return given, err == nil
			}
		}
	}
	return nil, true
}

// maxUnmatchedExcludeMessage bounds the ExcludeMatchedNothing Event's
// message, as the other Events this operator writes are bounded.
const maxUnmatchedExcludeMessage = 512

// unmatchedExcludeMessage names the selectors of field that matched no object,
// each that fits in maxUnmatchedExcludeMessage bytes, and counts the rest:
// those it could not fit and those the runner's list left out. A long
// selector that does not fit leaves room for shorter ones after it. The count
// is never the part cut, since it is what says the list is longer. Each
// selector is a part of a value the resource's own spec holds, so the message
// carries nothing the database or a credential wrote.
func unmatchedExcludeMessage(field string, unmatched []string, leftOut leftOutSelectors) string {
	tail := func(rest int) string {
		if rest == 0 {
			return ""
		}
		bound := ""
		if leftOut.atMost {
			bound = "up to "
		}
		if rest == 1 {
			return fmt.Sprintf("; %s1 more such selector is not listed", bound)
		}
		return fmt.Sprintf("; %s%d more such selectors are not listed", bound, rest)
	}
	var named []string
	for _, selector := range unmatched {
		candidate := append(slices.Clone(named), strconv.Quote(selector))
		// The selectors after this one may still be named, so the count it
		// leaves room for is the most the message can end with.
		rest := len(unmatched) - len(candidate) + leftOut.count
		if len(unmatchedExcludeSentence(field, candidate))+len(tail(rest)) > maxUnmatchedExcludeMessage {
			continue
		}
		named = candidate
	}
	if len(named) != 0 {
		return unmatchedExcludeSentence(field, named) + tail(len(unmatched)-len(named)+leftOut.count)
	}
	total := len(unmatched) + leftOut.count
	if total == 1 {
		return fmt.Sprintf("One %s selector matched no object and excludes nothing; it is too long to name here", field)
	}
	if leftOut.atMost {
		return fmt.Sprintf("Up to %d %s selectors matched no object and exclude nothing; they are too long to name here", total, field)
	}
	return fmt.Sprintf("%d %s selectors matched no object and exclude nothing; they are too long to name here", total, field)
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
