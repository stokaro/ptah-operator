package controller

import (
	"context"
	"slices"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/runner"
)

// migrationAsksForDriftAdvice reports whether a History claim runs the drift
// check for the reviewer of the plan the read may publish. It asks only for a
// resource that declares a check, and only when no published plan the current
// evidence supports exists, so the read can publish a new one. A read that
// confirms the existing plan replays nothing. A plan that cannot be read is
// one the current evidence does not support, and the read checks: the check
// costs a replay into the shadow, and decides nothing.
func (r *MigrationReconciler) migrationAsksForDriftAdvice(ctx context.Context, migration *operatorv1alpha1.PtahMigration) bool {
	if migration.Spec.Policy.DriftCheck == nil {
		return false
	}
	_, err := r.currentMigrationPlan(ctx, migration)
	return err != nil
}

// migrationDriftAdvice is what a plan published from this History read says
// about drift, from the claim that asked for the check and the frame the read
// wrote. A resource that declares no check gets none, and a plan it publishes
// carries none.
//
// The advice is the read's account and authorizes nothing: it never enters the
// plan's fingerprint, and the Apply runs its own check under the migration lock.
// It carries Ptah's counts and codes and none of Ptah's text, the way a
// condition does.
func migrationDriftAdvice(
	migration *operatorv1alpha1.PtahMigration,
	operation *operatorv1alpha1.MigrationOperationStatus,
	result runner.Result,
) *operatorv1alpha1.MigrationDriftAdvice {
	if migration.Spec.Policy.DriftCheck == nil {
		return nil
	}
	if operation == nil || !operation.DriftAdvice {
		return driftAdviceNotChecked(operatorv1alpha1.MigrationDriftAdviceNotRequested)
	}
	advice := result.DriftAdvice
	switch {
	case advice == nil:
		// The runner reports no advice when the read had no shadow or nothing
		// to run, and neither publishes a plan. A read that publishes one and
		// reports none ran a check that left no account of itself.
		return driftAdviceNotChecked(operatorv1alpha1.MigrationDriftAdviceCheckFailed)
	case advice.NotChecked == runner.DriftAdviceTimedOut:
		return driftAdviceNotChecked(operatorv1alpha1.MigrationDriftAdviceTimedOut)
	case advice.NotChecked == runner.DriftAdviceHistoryMoved:
		return driftAdviceNotChecked(operatorv1alpha1.MigrationDriftAdviceHistoryMoved)
	case advice.NotChecked != "" || advice.Check == nil:
		return driftAdviceNotChecked(operatorv1alpha1.MigrationDriftAdviceCheckFailed)
	}
	summary := advice.Check
	published := &operatorv1alpha1.MigrationDriftAdvice{
		Findings:            int32(summary.Findings),            // #nosec G115 -- the frame bounds it to 1 << 20.
		Replayed:            int32(summary.Replayed),            // #nosec G115 -- the frame bounds it to 1 << 20.
		ReplayedRepeatables: int32(summary.ReplayedRepeatables), // #nosec G115 -- the frame bounds it to 1 << 20.
	}
	switch summary.Outcome {
	case dataplane.MigrationDriftClean:
		published.Outcome = operatorv1alpha1.MigrationDriftAdviceClean
	case dataplane.MigrationDriftDrifted:
		published.Outcome = operatorv1alpha1.MigrationDriftAdviceDrifted
	default:
		// The same split an Apply's check makes, so the reviewer reads the
		// reason an Apply that met the same database and shadow would stop
		// with.
		published.Outcome = operatorv1alpha1.MigrationDriftAdviceNotChecked
		published.Reason = operatorv1alpha1.MigrationDriftAdviceShadowDatabaseUnavailable
		if slices.Contains(driftCheckStages, summary.Stage) {
			published.Reason = operatorv1alpha1.MigrationDriftAdviceDriftCheckUnsupported
		}
		published.CheckStage, published.CheckReason = summary.Stage, summary.Reason
	}
	return published
}

func driftAdviceNotChecked(reason operatorv1alpha1.MigrationDriftAdviceReason) *operatorv1alpha1.MigrationDriftAdvice {
	return &operatorv1alpha1.MigrationDriftAdvice{Outcome: operatorv1alpha1.MigrationDriftAdviceNotChecked, Reason: reason}
}
