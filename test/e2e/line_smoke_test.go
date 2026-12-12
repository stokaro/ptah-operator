package e2e

import (
	"slices"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

func TestDriftPlanWaitingReadsTheConditionsOfTheGeneration(t *testing.T) {
	t.Parallel()
	// The recovered schema of the unresolved-schema alert row found a column
	// to add after its Apply ended Unknown, and planned it: the conditions a
	// drifted schema waiting for a person carries.
	if err := driftPlanWaiting(readSchemaReading(t, "alert-schema-recovered.json")); err != nil {
		t.Fatalf("driftPlanWaiting() refused a drifted schema waiting for a person: %v", err)
	}
	for _, test := range []struct {
		name, want string
		edit       func(*ptahv1alpha1.PtahSchema)
	}{
		{"status of an older generation", "status is for generation", func(s *ptahv1alpha1.PtahSchema) { s.Generation++ }},
		{"condition of an older generation", "DriftDetected is for generation", func(s *ptahv1alpha1.PtahSchema) {
			apimeta.FindStatusCondition(s.Status.Conditions, "DriftDetected").ObservedGeneration--
		}},
		{"an operation running", "operation is still running", func(s *ptahv1alpha1.PtahSchema) {
			s.Status.ActiveOperation = &ptahv1alpha1.ActiveOperationStatus{Type: "Observe"}
		}},
		{"an observation pending", "observation after an Apply", func(s *ptahv1alpha1.PtahSchema) {
			s.Status.PendingObservation = &ptahv1alpha1.PendingObservationStatus{}
		}},
		{"no plan", "names no plan", func(s *ptahv1alpha1.PtahSchema) { s.Status.Plan = nil }},
		{"in sync", "DriftDetected is False ScopedConverged", func(s *ptahv1alpha1.PtahSchema) {
			condition := apimeta.FindStatusCondition(s.Status.Conditions, "DriftDetected")
			condition.Status, condition.Reason = "False", "ScopedConverged"
		}},
		{"approval given", "ApprovalRequired is False Satisfied", func(s *ptahv1alpha1.PtahSchema) {
			condition := apimeta.FindStatusCondition(s.Status.Conditions, "ApprovalRequired")
			condition.Status, condition.Reason = "False", "Satisfied"
		}},
		{"no plan published", "no PlanReady condition", func(s *ptahv1alpha1.PtahSchema) {
			apimeta.RemoveStatusCondition(&s.Status.Conditions, "PlanReady")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			schema := readSchemaReading(t, "alert-schema-recovered.json")
			test.edit(schema)
			err := driftPlanWaiting(schema)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("driftPlanWaiting() = %v, want a refusal saying %q", err, test.want)
			}
		})
	}
	// The extension row's schema found drift and is still planning it: the
	// conditions say ScopedPlanPending until the plan is back.
	planning := readSchemaReading(t, "postgresql-extension-drift.json")
	planning.Generation = planning.Status.ObservedGeneration
	if err := driftPlanWaiting(planning); err == nil {
		t.Fatal("driftPlanWaiting() accepted a schema still planning its drift")
	}
}

// readingsApart is a settled schema and a later reading of it that found
// drift and planned it: the same Apply recorded, the same journal, and a plan
// other than the applied one. The settled reading is the journal row's schema
// after its third Apply, given the artifact and fingerprint every Apply
// records.
func readingsApart(t *testing.T) (settled, drifted *ptahv1alpha1.PtahSchema) {
	t.Helper()
	settled = readSchemaReading(t, "journal-plan-published-again.json")
	settled.Status.Applied.ArtifactDigest = "sha256:" + strings.Repeat("a", 64)
	settled.Status.Applied.PlanFingerprint = "sha256:" + strings.Repeat("b", 64)
	drifted = settled.DeepCopy()
	drifted.Status.Plan = &ptahv1alpha1.CurrentPlanStatus{Name: "ptah-plan-drift", UID: "drift-plan-uid"}
	return settled, drifted
}

func TestNothingAppliedSinceRefusesAnApplyAfterTheSettledReading(t *testing.T) {
	t.Parallel()
	settled, drifted := readingsApart(t)
	if err := nothingAppliedSince(settled, drifted); err != nil {
		t.Fatalf("nothingAppliedSince() refused a drift nothing applied: %v", err)
	}
	if count := journaledApplies(settled); count != 3 {
		t.Fatalf("journaledApplies() = %d, want the 3 Apply runs the reading's journal records", count)
	}
	for _, test := range []struct {
		name, want string
		edit       func(settled, drifted *ptahv1alpha1.PtahSchema)
	}{
		{"another schema", "later reading is of schema UID", func(_, d *ptahv1alpha1.PtahSchema) { d.UID = "another-schema" }},
		{"no Apply when it settled", "settled reading records no Apply", func(s, _ *ptahv1alpha1.PtahSchema) { s.Status.Applied = nil }},
		{"the Apply record gone", "later reading records no Apply", func(_, d *ptahv1alpha1.PtahSchema) { d.Status.Applied = nil }},
		{"another plan applied", "records the Apply of plan", func(_, d *ptahv1alpha1.PtahSchema) {
			d.Status.Applied.PlanRef.UID = "drift-plan-uid"
		}},
		{"the same plan applied again under another fingerprint", "records the Apply of plan", func(_, d *ptahv1alpha1.PtahSchema) {
			d.Status.Applied.PlanFingerprint = "sha256:" + strings.Repeat("c", 64)
		}},
		{"the applied plan named as current", "names the applied plan", func(_, d *ptahv1alpha1.PtahSchema) {
			d.Status.Plan.UID = d.Status.Applied.PlanRef.UID
		}},
		{"no current plan", "names the applied plan, or none", func(_, d *ptahv1alpha1.PtahSchema) { d.Status.Plan = nil }},
		{"an Apply journaled since", "journal records 4 Apply runs", func(_, d *ptahv1alpha1.PtahSchema) {
			d.Status.Journal.Entries = append(d.Status.Journal.Entries, ptahv1alpha1.JournalEntry{
				Type: ptahv1alpha1.JournalApplyFinished, At: metav1.Now(),
			})
		}},
		{"entries dropped since", "journal covers from", func(_, d *ptahv1alpha1.PtahSchema) {
			d.Status.Journal.CoveredSince = metav1.NewTime(d.Status.Journal.CoveredSince.Add(time.Minute))
		}},
		{"no journal", "keeps no journal", func(_, d *ptahv1alpha1.PtahSchema) { d.Status.Journal = nil }},
		{"no Apply journaled when it settled", "settled reading's journal records no Apply", func(s, d *ptahv1alpha1.PtahSchema) {
			for _, journal := range []*ptahv1alpha1.LifecycleJournal{s.Status.Journal, d.Status.Journal} {
				journal.Entries = slices.DeleteFunc(journal.Entries, func(entry ptahv1alpha1.JournalEntry) bool {
					return entry.Type == ptahv1alpha1.JournalApplyFinished
				})
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			settled, drifted := readingsApart(t)
			test.edit(settled, drifted)
			err := nothingAppliedSince(settled, drifted)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("nothingAppliedSince() = %v, want a refusal saying %q", err, test.want)
			}
		})
	}
}
