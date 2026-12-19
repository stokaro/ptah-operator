// Copyright 2026 The Ptah Operator Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package controller

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

// withUnmatchedExclude is a report that lists selectors as matching nothing,
// where Ptah v0.44.0 writes unmatched_exclude.
func withUnmatchedExclude(t *testing.T, document []byte, selectors ...string) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(document, &fields); err != nil {
		t.Fatal(err)
	}
	listed, err := json.Marshal(selectors)
	if err != nil {
		t.Fatal(err)
	}
	fields["unmatched_exclude"] = listed
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// excludingReconciler is undecidedReconciler's resource with exclude as its
// spec.policy.exclude.
func excludingReconciler(t *testing.T, exclude []string) (*operatorv1alpha1.PtahSchema, *SchemaReconciler, client.Client, *record.FakeRecorder) {
	t.Helper()
	claim := &operatorv1alpha1.ActiveOperationStatus{
		Type: operatorv1alpha1.OperationObserve, ID: "observe-unmatched", Attempt: 1, StartedAt: metav1.Now(),
	}
	schema, policy := planClaimFixture(t, claim)
	schema.Spec.Policy.Exclude = exclude
	schema.Status.Phase = operatorv1alpha1.PhaseObserving
	builder, key := leaderBuilder(t)
	reconciler, api := fakeReconciler(t, staticLogs{}, schema, policy)
	reconciler.Client = jobUIDByNameClient{Client: api}
	reconciler.Jobs = builder
	reconciler.SealKey = key
	recorder := record.NewFakeRecorder(256)
	reconciler.Recorder = recorder
	return storedSchemaOf(t, api, schema), reconciler, api, recorder
}

// unmatchedWarnings drains recorder and returns the ExcludeMatchedNothing
// Warnings.
func unmatchedWarnings(recorder *record.FakeRecorder) []string {
	var warnings []string
	for {
		select {
		case event := <-recorder.Events:
			if strings.HasPrefix(event, corev1.EventTypeWarning+" "+ReasonExcludeMatchedNothing+" ") {
				warnings = append(warnings, event)
			}
		default:
			return warnings
		}
	}
}

// excludingCycle is undecidedCycle with a look at the stored list between the
// Observe and the Plan.
func excludingCycle(
	t *testing.T, reconciler *SchemaReconciler, api client.Client, schema *operatorv1alpha1.PtahSchema, ptah capturedPtah,
) (afterObserve, afterPlan []string) {
	t.Helper()
	for _, operation := range []operatorv1alpha1.OperationType{operatorv1alpha1.OperationObserve, operatorv1alpha1.OperationPlan} {
		job := reconcileUntilOperationJob(t, reconciler, api, schema, operation)
		result, frame := runCapturedRead(t, reconciler, job, operation, ptah)
		if result.Error != nil {
			t.Fatalf("the %s read failed: %#v", operation, result.Error)
		}
		finishBuiltJob(t, reconciler, api, job, frame)
		after := reconcileSchema(t, reconciler, api, schema)
		if failed := findCondition(after.Status.Conditions, operatorv1alpha1.ConditionReconciliationFailed); failed != nil &&
			failed.Status == metav1.ConditionTrue {
			t.Fatalf("the %s read was reported as a failure: %#v", operation, failed)
		}
		if operation == operatorv1alpha1.OperationObserve {
			afterObserve = slices.Clone(after.Status.Target.UnmatchedExclude)
		}
	}
	return afterObserve, storedSchemaOf(t, api, schema).Status.Target.UnmatchedExclude
}

// Ptah lists a spec.policy.exclude selector that matched no object in the
// plan report. The Plan records it in status.target.unmatchedExclude and warns
// once, naming the selector and not the one that matched. The next interval's
// Observe passes no selector and keeps the list; its Plan, whose read lists
// nothing, clears it and warns no more. The reads are the converged control
// reads of the undecided row, so the resource reaches InSync either way: the
// list says nothing about drift.
func TestAPlanRecordsTheExcludeSelectorsThatMatchedNothing(t *testing.T) {
	t.Parallel()

	drift := withoutUndecided(t, undecidedCapture(t, "drift-undecided-publication-postgres.json"))
	converged := withoutUndecided(t, undecidedCapture(t, "plan-undecided-publication-postgres.json"))
	schema, reconciler, api, recorder := excludingReconciler(t, []string{"audit.*", "public.differs_notes"})

	_, first := excludingCycle(t, reconciler, api, schema, capturedPtah{
		t: t, drift: drift, plan: withUnmatchedExclude(t, converged, "audit.*"),
	})
	if !slices.Equal(first, []string{"audit.*"}) {
		t.Fatalf("status.target.unmatchedExclude = %q, want the selector the plan read listed", first)
	}
	stored := storedSchemaOf(t, api, schema)
	if !meta.IsStatusConditionTrue(stored.Status.Conditions, operatorv1alpha1.ConditionInSync) {
		t.Fatalf("the converged reads did not reach InSync: %#v", stored.Status.Conditions)
	}
	warnings := unmatchedWarnings(recorder)
	if len(warnings) != 1 || !strings.Contains(warnings[0], `"audit.*"`) || strings.Contains(warnings[0], "differs_notes") {
		t.Fatalf("Warnings = %q, want one %s naming audit.* alone", warnings, ReasonExcludeMatchedNothing)
	}

	reached := stored.Status.NextReconciliationTime.Add(time.Second)
	reconciler.Clock = func() time.Time { return reached }
	kept, second := excludingCycle(t, reconciler, api, schema, capturedPtah{t: t, drift: drift, plan: converged})
	if !slices.Equal(kept, []string{"audit.*"}) {
		t.Fatalf("the Observe left %q, want the list the last Plan wrote", kept)
	}
	if len(second) != 0 {
		t.Fatalf("status.target.unmatchedExclude = %q after a read that listed nothing, want none", second)
	}
	if warnings := unmatchedWarnings(recorder); len(warnings) != 0 {
		t.Fatalf("a read that listed nothing warned %q", warnings)
	}
}

// A result that lists a selector the operation was not given is not this
// resource's account, whatever the runner said.
func TestUnmatchedWithinRefusesASelectorTheOperationWasNotGiven(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		unmatched, given []string
		refused          bool
	}{
		{name: "none", given: []string{"audit.*"}},
		{name: "one given", unmatched: []string{"audit.*"}, given: []string{"legacy.*", "audit.*"}},
		{name: "one not given", unmatched: []string{"other.*"}, given: []string{"audit.*"}, refused: true},
		{name: "nothing given", unmatched: []string{"audit.*"}, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if err := unmatchedWithin(row.unmatched, row.given); (err != nil) != row.refused {
				t.Fatalf("unmatchedWithin(%q, %q) = %v, want refused %t", row.unmatched, row.given, err, row.refused)
			}
		})
	}
}
