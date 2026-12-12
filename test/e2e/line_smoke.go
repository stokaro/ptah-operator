package e2e

import (
	"errors"
	"fmt"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// driftPlanWaiting is nil for a schema whose last reading found its database
// no longer matching the artifact, and whose plan of the difference waits for
// a person: DriftDetected and InSync each say ScopedChanges, ApprovalRequired
// says Waiting and PlanReady says Published, all four for the generation the
// schema holds, and no operation or post-Apply observation is outstanding.
// The phase is not part of it: what a smoke claims is what the conditions
// say, and they hold through a cycle that passes through other phases.
func driftPlanWaiting(schema *ptahv1alpha1.PtahSchema) error {
	status := schema.Status
	switch {
	case status.ObservedGeneration != schema.Generation:
		return fmt.Errorf("the status is for generation %d, and the schema holds %d", status.ObservedGeneration, schema.Generation)
	case status.ActiveOperation != nil:
		return fmt.Errorf("a %s operation is still running", status.ActiveOperation.Type)
	case status.PendingObservation != nil:
		return errors.New("an observation after an Apply is still pending")
	case status.Plan == nil || status.Plan.Name == "" || status.Plan.UID == "":
		return errors.New("the status names no plan")
	}
	for _, want := range []struct {
		kind   string
		status metav1.ConditionStatus
		reason string
	}{
		{"DriftDetected", metav1.ConditionTrue, "ScopedChanges"},
		{"InSync", metav1.ConditionFalse, "ScopedChanges"},
		{"ApprovalRequired", metav1.ConditionTrue, "Waiting"},
		{"PlanReady", metav1.ConditionTrue, "Published"},
	} {
		condition := apimeta.FindStatusCondition(status.Conditions, want.kind)
		switch {
		case condition == nil:
			return fmt.Errorf("the status has no %s condition", want.kind)
		case condition.Status != want.status || condition.Reason != want.reason:
			return fmt.Errorf("%s is %s %s, not %s %s", want.kind, condition.Status, condition.Reason, want.status, want.reason)
		case condition.ObservedGeneration != schema.Generation:
			return fmt.Errorf("%s is for generation %d, and the schema holds %d", want.kind, condition.ObservedGeneration, schema.Generation)
		}
	}
	return nil
}

// nothingAppliedSince is nil when drifted, a later reading of the schema
// settled was read from, records the same Apply settled does and no other:
// the same applied plan, fingerprint and artifact, no Apply in its journal
// that settled's does not hold, and a plan other than the applied one. A
// drifted schema that an Apply reached after settled fails it however the
// Apply ended, since the journal records an Apply that failed as well.
func nothingAppliedSince(settled, drifted *ptahv1alpha1.PtahSchema) error {
	before, after := settled.Status.Applied, drifted.Status.Applied
	switch {
	case settled.UID == "" || drifted.UID != settled.UID:
		return fmt.Errorf("the later reading is of schema UID %q, not %q", drifted.UID, settled.UID)
	case before == nil || before.PlanRef.UID == "":
		return errors.New("the settled reading records no Apply")
	case after == nil:
		return errors.New("the later reading records no Apply")
	case after.PlanRef != before.PlanRef || after.PlanFingerprint != before.PlanFingerprint ||
		after.ArtifactDigest != before.ArtifactDigest:
		return fmt.Errorf("the later reading records the Apply of plan %s, and the settled one plan %s", after.PlanRef.UID, before.PlanRef.UID)
	case drifted.Status.Plan == nil || drifted.Status.Plan.UID == before.PlanRef.UID:
		return errors.New("the later reading names the applied plan, or none, as its current plan")
	}
	if settled.Status.Journal == nil || drifted.Status.Journal == nil {
		return errors.New("a reading keeps no journal")
	}
	// A journal that dropped entries moves the instant it covers from, so an
	// unchanged one is a journal that lost nothing between the two readings.
	if !drifted.Status.Journal.CoveredSince.Equal(&settled.Status.Journal.CoveredSince) {
		return fmt.Errorf("the journal covers from %s, and from %s when the schema settled",
			drifted.Status.Journal.CoveredSince.UTC().Format(time.RFC3339), settled.Status.Journal.CoveredSince.UTC().Format(time.RFC3339))
	}
	settledApplies, driftedApplies := journaledApplies(settled), journaledApplies(drifted)
	switch {
	case settledApplies == 0:
		return errors.New("the settled reading's journal records no Apply")
	case driftedApplies != settledApplies:
		return fmt.Errorf("the journal records %d Apply runs, and %d when the schema settled", driftedApplies, settledApplies)
	}
	return nil
}

// journaledApplies counts the Apply runs a schema's journal records.
func journaledApplies(schema *ptahv1alpha1.PtahSchema) int {
	count := 0
	for _, entry := range schema.Status.Journal.Entries {
		if entry.Type == ptahv1alpha1.JournalApplyFinished {
			count++
		}
	}
	return count
}
