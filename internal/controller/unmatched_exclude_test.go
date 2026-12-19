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
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/runner"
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
			if strings.HasPrefix(event, corev1.EventTypeWarning+" ExcludeMatchedNothing ") {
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

// Ptah lists each part of a spec.policy.exclude value that matched no object
// in the plan report. The Plan records the parts in
// status.target.unmatchedExclude and warns once, naming them and not the
// selector that matched. A later read that lists the same parts keeps the list
// and warns no more; the next interval's Observe passes no selector and keeps
// it; a Plan whose read lists nothing clears it. The reads are the converged
// control reads of the undecided row, so the resource reaches InSync either
// way: the list says nothing about drift.
func TestAPlanRecordsTheExcludeSelectorsThatMatchedNothing(t *testing.T) {
	t.Parallel()

	drift := withoutUndecided(t, undecidedCapture(t, "drift-undecided-publication-postgres.json"))
	converged := withoutUndecided(t, undecidedCapture(t, "plan-undecided-publication-postgres.json"))
	schema, reconciler, api, recorder := excludingReconciler(t, []string{"audit.*,legacy", "public.differs_notes"})
	listing := capturedPtah{t: t, drift: drift, plan: withUnmatchedExclude(t, converged, "legacy", "audit.*", "legacy")}

	_, first := excludingCycle(t, reconciler, api, schema, listing)
	if !slices.Equal(first, []string{"legacy", "audit.*"}) {
		t.Fatalf("status.target.unmatchedExclude = %q, want the parts the plan read listed, each once", first)
	}
	stored := storedSchemaOf(t, api, schema)
	if !meta.IsStatusConditionTrue(stored.Status.Conditions, operatorv1alpha1.ConditionInSync) {
		t.Fatalf("the converged reads did not reach InSync: %#v", stored.Status.Conditions)
	}
	warnings := unmatchedWarnings(recorder)
	if len(warnings) != 1 || !strings.Contains(warnings[0], `"legacy", "audit.*"`) || strings.Contains(warnings[0], "differs_notes") {
		t.Fatalf("Warnings = %q, want one ExcludeMatchedNothing naming legacy and audit.* alone", warnings)
	}

	for _, step := range []struct {
		name       string
		ptah       capturedPtah
		kept, want []string
	}{
		{name: "the same list", ptah: listing, kept: []string{"legacy", "audit.*"}, want: []string{"legacy", "audit.*"}},
		{name: "a read that lists nothing", ptah: capturedPtah{t: t, drift: drift, plan: converged}, kept: []string{"legacy", "audit.*"}},
	} {
		reached := storedSchemaOf(t, api, schema).Status.NextReconciliationTime.Add(time.Second)
		reconciler.Clock = func() time.Time { return reached }
		kept, recorded := excludingCycle(t, reconciler, api, schema, step.ptah)
		if !slices.Equal(kept, step.kept) {
			t.Fatalf("%s: the Observe left %q, want the list the last Plan wrote", step.name, kept)
		}
		if !slices.Equal(recorded, step.want) {
			t.Fatalf("%s: status.target.unmatchedExclude = %q, want %q", step.name, recorded, step.want)
		}
		if warnings := unmatchedWarnings(recorder); len(warnings) != 0 {
			t.Fatalf("%s: a read that found no new list warned %q", step.name, warnings)
		}
	}
}

// A selector the user takes out of spec.policy.exclude stops being shown. The
// Observe after the change keeps none of a list naming it. A Plan dispatched
// before the change, whose read lists it, was given it: its result is
// discarded because its inputs changed, as any such result is, rather than
// refused for naming a selector, and it records and warns about nothing.
func TestAnUnmatchedSelectorTheSpecDroppedIsNotShown(t *testing.T) {
	t.Parallel()

	drift := withoutUndecided(t, undecidedCapture(t, "drift-undecided-publication-postgres.json"))
	converged := withoutUndecided(t, undecidedCapture(t, "plan-undecided-publication-postgres.json"))
	schema, reconciler, api, recorder := excludingReconciler(t, []string{"audit.*", "public.differs_notes"})
	listing := capturedPtah{t: t, drift: drift, plan: withUnmatchedExclude(t, converged, "audit.*")}
	if _, first := excludingCycle(t, reconciler, api, schema, listing); !slices.Equal(first, []string{"audit.*"}) {
		t.Fatalf("status.target.unmatchedExclude = %q, want audit.*", first)
	}
	_ = unmatchedWarnings(recorder)

	dropSelector := func() {
		t.Helper()
		stored := storedSchemaOf(t, api, schema)
		stored.Spec.Policy.Exclude = []string{"public.differs_notes"}
		if err := api.Update(context.Background(), stored); err != nil {
			t.Fatal(err)
		}
	}
	dropSelector()
	reached := storedSchemaOf(t, api, schema).Status.NextReconciliationTime.Add(time.Second)
	reconciler.Clock = func() time.Time { return reached }
	if kept, _ := excludingCycle(t, reconciler, api, schema, capturedPtah{t: t, drift: drift, plan: converged}); len(kept) != 0 {
		t.Fatalf("the Observe after the spec dropped audit.* kept %q, want none", kept)
	}

	// The spec names audit.* again, a Plan is dispatched with it, and the
	// user takes it out while the Plan runs.
	stored := storedSchemaOf(t, api, schema)
	stored.Spec.Policy.Exclude = []string{"audit.*", "public.differs_notes"}
	if err := api.Update(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	reached = storedSchemaOf(t, api, schema).Status.NextReconciliationTime.Add(time.Second)
	reconciler.Clock = func() time.Time { return reached }
	_ = unmatchedWarnings(recorder)
	observe := reconcileUntilOperationJob(t, reconciler, api, schema, operatorv1alpha1.OperationObserve)
	_, frame := runCapturedRead(t, reconciler, observe, operatorv1alpha1.OperationObserve, listing)
	finishBuiltJob(t, reconciler, api, observe, frame)
	plan := reconcileUntilOperationJob(t, reconciler, api, schema, operatorv1alpha1.OperationPlan)
	result, frame := runCapturedRead(t, reconciler, plan, operatorv1alpha1.OperationPlan, listing)
	if !slices.Equal(result.UnmatchedExclude, []string{"audit.*"}) {
		t.Fatalf("the Plan's frame lists %q, want audit.*", result.UnmatchedExclude)
	}
	planID := storedSchemaOf(t, api, schema).Status.ActiveOperation.ID
	dropSelector()
	finishBuiltJob(t, reconciler, api, plan, frame)
	after := reconcileSchema(t, reconciler, api, schema)
	if failed := findCondition(after.Status.Conditions, operatorv1alpha1.ConditionReconciliationFailed); failed != nil &&
		failed.Status == metav1.ConditionTrue {
		t.Fatalf("the Plan given audit.* was refused after the spec dropped it: %#v", failed)
	}
	planReady := findCondition(after.Status.Conditions, operatorv1alpha1.ConditionPlanReady)
	if active := after.Status.ActiveOperation; active != nil && active.ID == planID ||
		planReady == nil || planReady.Reason != string(operatorv1alpha1.ReasonInputsChanged) {
		t.Fatalf("the Plan given audit.* was not discarded for its changed inputs: active %#v, PlanReady %#v",
			after.Status.ActiveOperation, planReady)
	}
	if listed := storedSchemaOf(t, api, schema).Status.Target.UnmatchedExclude; len(listed) != 0 {
		t.Fatalf("status.target.unmatchedExclude = %q, want none of what the spec dropped", listed)
	}
	for _, event := range drainEvents(recorder) {
		if strings.Contains(event, "ExcludeMatchedNothing") || strings.Contains(event, "not given") {
			t.Fatalf("the Plan given audit.* was warned or refused about it after the spec dropped it: %q", event)
		}
	}
}

// An Observe keeps the list the last Plan recorded for the same target, less
// each selector the Observe's own exclude list no longer holds. An Observe of
// another target, by its coordination or its identity, keeps none.
func TestAnObserveKeepsTheUnmatchedSelectorsOfItsOwnTarget(t *testing.T) {
	t.Parallel()
	previous := operatorv1alpha1.TargetStatus{
		CoordinationDigest: "sha256:coordination", IdentityDigest: "sha256:identity",
		UnmatchedExclude: []string{"archive", "audit.*"},
	}
	same := runner.Result{CoordinationDigest: "sha256:coordination", TargetIdentityDigest: "sha256:identity"}
	for _, row := range []struct {
		name    string
		result  runner.Result
		exclude []string
		want    []string
	}{
		{name: "the same target", result: same, exclude: []string{"legacy,archive", "audit.*"}, want: []string{"archive", "audit.*"}},
		{name: "a selector the exclude list dropped", result: same, exclude: []string{"legacy,archive"}, want: []string{"archive"}},
		{name: "another coordination", exclude: []string{"legacy,archive", "audit.*"},
			result: runner.Result{CoordinationDigest: "sha256:other", TargetIdentityDigest: "sha256:identity"}},
		{name: "another identity", exclude: []string{"legacy,archive", "audit.*"},
			result: runner.Result{CoordinationDigest: "sha256:coordination", TargetIdentityDigest: "sha256:other"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := keptUnmatchedExclude(previous, row.result, row.exclude); !slices.Equal(got, row.want) {
				t.Fatalf("keptUnmatchedExclude() = %q, want %q", got, row.want)
			}
		})
	}
}

// A Warning names a list that differs from the one the resource shows, as a
// set, and nothing for an empty list.
func TestUnmatchedExcludeChangedComparesTheSets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		stored, observed []string
		changed          bool
	}{
		{name: "a first list", observed: []string{"audit.*"}, changed: true},
		{name: "the same list", stored: []string{"audit.*", "archive"}, observed: []string{"audit.*", "archive"}},
		{name: "the same list in another order", stored: []string{"audit.*", "archive"}, observed: []string{"archive", "audit.*"}},
		{name: "one more selector", stored: []string{"audit.*"}, observed: []string{"audit.*", "archive"}, changed: true},
		{name: "a cleared list", stored: []string{"audit.*"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := unmatchedExcludeChanged(row.stored, row.observed); got != row.changed {
				t.Fatalf("unmatchedExcludeChanged(%q, %q) = %t, want %t", row.stored, row.observed, got, row.changed)
			}
		})
	}
}

// The Warning names the field the selectors came from and counts what a full
// list left out, as a bound where the spec may have dropped some of it.
func TestUnmatchedExcludeMessageNamesTheFieldAndTheRest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, field string
		unmatched   []string
		leftOut     leftOutSelectors
		want        string
	}{
		{name: "one", field: "spec.policy.exclude", unmatched: []string{"audit.*"},
			want: `The spec.policy.exclude selector "audit.*" matched no object and excludes nothing`},
		{name: "two", field: "spec.policy.exclude", unmatched: []string{"audit.*", "archive"},
			want: `The spec.policy.exclude selectors "audit.*", "archive" matched no object and exclude nothing`},
		{name: "a full list", field: "spec.policy.driftCheck.exclude", unmatched: []string{"x"}, leftOut: leftOutSelectors{count: 4},
			want: `The spec.policy.driftCheck.exclude selector "x" matched no object and excludes nothing; 4 more such selectors are not listed`},
		{name: "a full list the spec has dropped from", field: "spec.policy.driftCheck.exclude", unmatched: []string{"x"},
			leftOut: leftOutSelectors{count: 4, atMost: true},
			want:    `The spec.policy.driftCheck.exclude selector "x" matched no object and excludes nothing; up to 4 more such selectors are not listed`},
		{name: "one more", field: "spec.policy.exclude", unmatched: []string{"x"}, leftOut: leftOutSelectors{count: 1},
			want: `The spec.policy.exclude selector "x" matched no object and excludes nothing; 1 more such selector is not listed`},
		{name: "a short selector after one that does not fit", field: "spec.policy.exclude",
			unmatched: []string{strings.Repeat("a", 240), strings.Repeat("b", 240), "c"},
			want:      `The spec.policy.exclude selectors "` + strings.Repeat("a", 240) + `", "c" matched no object and exclude nothing; 1 more such selector is not listed`},
		{name: "a selector longer than the bound", field: "spec.policy.exclude", unmatched: []string{strings.Repeat("é", 256)},
			want: `One spec.policy.exclude selector matched no object and excludes nothing; it is too long to name here`},
		{name: "selectors longer than the bound", field: "spec.policy.exclude", unmatched: []string{strings.Repeat("é", 256), strings.Repeat("ü", 256)},
			want: `2 spec.policy.exclude selectors matched no object and exclude nothing; they are too long to name here`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := unmatchedExcludeMessage(row.field, row.unmatched, row.leftOut)
			if got != row.want || len(got) > 512 {
				t.Fatalf("unmatchedExcludeMessage() = %q (%d bytes), want %q within 512 bytes", got, len(got), row.want)
			}
		})
	}
}

// The runner counts what it left out among the parts its Job was given. The
// count is exact while the spec holds every one of them, and a bound once the
// spec has dropped one.
func TestLeftOutWithinBoundsACountTheSpecHasDroppedFrom(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		omitted       int
		given, values []string
		want          leftOutSelectors
	}{
		{name: "the same list", omitted: 2, given: []string{"a", "b"}, values: []string{"b", "a"}, want: leftOutSelectors{count: 2}},
		{name: "the same parts in other values", omitted: 2, given: []string{"a,b"}, values: []string{"a", " b"}, want: leftOutSelectors{count: 2}},
		{name: "a part the spec dropped", omitted: 2, given: []string{"a,gone"}, values: []string{"a"}, want: leftOutSelectors{count: 2, atMost: true}},
		{name: "nothing left out", given: []string{"a,gone"}, values: []string{"a"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := leftOutWithin(row.omitted, row.given, row.values); got != row.want {
				t.Fatalf("leftOutWithin() = %+v, want %+v", got, row.want)
			}
		})
	}
}

// The manager reads the drift check exclude list a Job carries the way the
// runner reads it, and a Job whose list it cannot read leaves the count a bound.
func TestDriftExcludeGivenReadsTheJobsList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		job   *batchv1.Job
		want  []string
		known bool
	}{
		{name: "a list", job: jobWithDriftExclude(`"legacy,archive",-dash`), want: []string{"-dash", "legacy,archive"}, known: true},
		{name: "no list", job: &batchv1.Job{}, known: true},
		{name: "a list that does not decode", job: jobWithDriftExclude(`"legacy`)},
		{name: "no Job"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, known := driftExcludeGiven(row.job)
			if !slices.Equal(got, row.want) || known != row.known {
				t.Fatalf("driftExcludeGiven() = %q, %t, want %q, %t", got, known, row.want, row.known)
			}
		})
	}
}

// A migration's Warning reads the list its Job was given against the spec's
// policy.driftCheck.exclude. The Apply tests build their Job by hand, which the
// claim's intent check refuses with an environment, so the Job's side is held
// here.
func TestDriftLeftOutReadsTheJobAgainstTheSpec(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		job     *batchv1.Job
		spec    []string
		omitted int
		want    leftOutSelectors
	}{
		{name: "the list the spec holds", job: jobWithDriftExclude(encodedSelectors(t, []string{"a,b"})), spec: []string{"a,b"}, omitted: 3,
			want: leftOutSelectors{count: 3}},
		{name: "a list the spec dropped from", job: jobWithDriftExclude(encodedSelectors(t, []string{"a,gone"})), spec: []string{"a"}, omitted: 3,
			want: leftOutSelectors{count: 3, atMost: true}},
		{name: "a Job that carries no list", job: &batchv1.Job{}, spec: []string{"a"}, omitted: 3, want: leftOutSelectors{count: 3}},
		{name: "no Job", spec: []string{"a"}, omitted: 3, want: leftOutSelectors{count: 3, atMost: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migration := migrationFixture()
			migration.Spec.Policy.DriftCheck = driftCheckPolicy()
			migration.Spec.Policy.DriftCheck.Exclude = row.spec
			if got := driftLeftOut(row.job, migration, row.omitted); got != row.want {
				t.Fatalf("driftLeftOut() = %+v, want %+v", got, row.want)
			}
		})
	}
}

// encodedSelectors encodes selectors as the Job builder writes a list to the
// runner's environment: one CSV record.
func encodedSelectors(t *testing.T, selectors []string) string {
	t.Helper()
	var encoded strings.Builder
	writer := csv.NewWriter(&encoded)
	if err := writer.Write(selectors); err != nil {
		t.Fatalf("encode %q: %v", selectors, err)
	}
	writer.Flush()
	return strings.TrimSuffix(encoded.String(), "\n")
}

// jobWithDriftExclude is a Job whose executor carries encoded as the drift
// check exclude list the runner reads.
func jobWithDriftExclude(encoded string) *batchv1.Job {
	job := &batchv1.Job{}
	job.Spec.Template.Spec.Containers = []corev1.Container{{
		Name: executorContainerName,
		Env:  []corev1.EnvVar{{Name: runner.EnvDriftExclude, Value: encoded}},
	}}
	return job
}

// A Plan's frame lists parts of the values its Job was given, read the way Ptah
// reads them. Anything else is not this operation's account.
func TestUnmatchedWithinRefusesASelectorTheOperationWasNotGiven(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		unmatched, given []string
		refused          bool
	}{
		{name: "none", given: []string{"audit.*"}},
		{name: "one given", unmatched: []string{"audit.*"}, given: []string{"legacy.*", "audit.*"}},
		{name: "a part of a value given", unmatched: []string{"archive"}, given: []string{"legacy, archive"}},
		{name: "a whole value with a comma", unmatched: []string{"legacy,archive"}, given: []string{"legacy,archive"}, refused: true},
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

// A migration's drift check has run, so its list is held to the spec's
// policy.driftCheck.exclude by leaving out what the spec does not hold.
func TestUnmatchedDriftExcludeInSpecLeavesOutWhatTheSpecDoesNotHold(t *testing.T) {
	t.Parallel()
	migration := &operatorv1alpha1.PtahMigration{}
	migration.Spec.Policy.DriftCheck = &operatorv1alpha1.MigrationDriftCheck{Exclude: []string{"legacy,archive", "-dash"}}
	got := unmatchedDriftExcludeInSpec(context.Background(), migration, []string{"archive", "other.*", "-dash"})
	if !slices.Equal(got, []string{"archive", "-dash"}) {
		t.Fatalf("unmatchedDriftExcludeInSpec() = %q, want the parts the spec holds", got)
	}
	if got := unmatchedDriftExcludeInSpec(context.Background(), &operatorv1alpha1.PtahMigration{}, []string{"archive"}); len(got) != 0 {
		t.Fatalf("a migration with no check kept %q", got)
	}
}

// excludingDriftCheckedApply is driftRefusedApply's run under a check whose
// policy.driftCheck.exclude is exclude, after a run that listed stored, with a
// clean check that listed summary's selectors and applied the plan's
// migration.
func excludingDriftCheckedApply(
	t *testing.T, exclude, stored []string, summary dataplane.MigrationDriftSummary,
) (*operatorv1alpha1.PtahMigration, *MigrationReconciler, client.WithWatch, *record.FakeRecorder) {
	t.Helper()
	migration, plan := awaitingApprovalFixture(t)
	withDriftCheck(migration)
	migration.Spec.Policy.DriftCheck.Exclude = exclude
	repolicyPlan(t, migration, plan)
	if stored != nil {
		migration.Status.LastRun = &operatorv1alpha1.MigrationRunStatus{
			Outcome: operatorv1alpha1.MigrationRunOutcomeApplied, UnmatchedDriftExclude: stored,
		}
	}
	operation := applyClaimFor(t, migration, plan)
	operation.ApprovalRef = &operatorv1alpha1.ImmutableObjectReference{Name: "approval", UID: "approval-uid"}
	history := pendingMigrationHistory()
	job, pod := terminalMigrationWorkload(migration, batchv1.JobComplete)
	frame := migrationFrame(t, runner.Result{
		ProtocolVersion: runner.ProtocolVersion, Operation: runner.OperationMigrationApply,
		OperationID: operation.ID, ChildExitCode: 1, MutationStarted: true,
		CoordinationDigest:   operation.CoordinationDigest,
		TargetIdentityDigest: migration.Status.History.TargetIdentityDigest,
		ShadowIdentityDigest: testShadowDigest,
		MigrationRun: &dataplane.MigrationRunReport{
			ContractVersion: dataplane.SupportedMigrationRunContract, Direction: "up",
			Outcome: dataplane.MigrationOutcomeFailed, Planned: []int64{3}, Status: &history,
			DriftSummary: &summary,
		},
		Error: &runner.ResultError{Code: "child_exit", Message: frameText},
	})
	reconciler, api := fakeMigrationReconciler(
		t, staticLogs{content: frame}, migration, plan, job, pod, verificationPolicyConfigMap(),
	)
	holdMigrationApplyLease(t, reconciler, api, migration)
	recorder := record.NewFakeRecorder(32)
	reconciler.Recorder = recorder
	return migration, reconciler, api, recorder
}

// An Apply's drift check records the policy.driftCheck.exclude selectors that
// matched nothing on the run, less any the spec no longer holds, and warns
// when the list differs from the one the last run recorded. The list never
// changes the run's outcome.
func TestAnApplyRecordsItsUnmatchedDriftExcludeAndWarnsOnAChange(t *testing.T) {
	t.Parallel()
	full := make([]string, 128)
	for index := range full {
		full[index] = fmt.Sprintf("x%d", index)
	}
	for _, row := range []struct {
		name                    string
		exclude, stored, listed []string
		omitted                 int
		want                    []string
		warning                 string
	}{
		{name: "a first list", exclude: []string{"legacy,archive", "-dash"}, listed: []string{"archive"},
			want: []string{"archive"}, warning: `selector "archive" matched no object`},
		{name: "the list the last run recorded", exclude: []string{"legacy,archive"}, stored: []string{"archive"},
			listed: []string{"archive"}, want: []string{"archive"}},
		{name: "a selector the spec no longer holds", exclude: []string{"-dash"}, listed: []string{"archive"}},
		{name: "more selectors than a list holds", exclude: []string{strings.Join(full, ",") + ",y1,y2"}, listed: full, omitted: 2,
			want: full, warning: "; 73 more such selectors are not listed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			summary := dataplane.MigrationDriftSummary{
				Outcome: dataplane.MigrationDriftDrifted, Findings: 1,
				UnmatchedExclude: row.listed, UnmatchedExcludeOmitted: row.omitted,
			}
			migration, reconciler, api, recorder := excludingDriftCheckedApply(t, row.exclude, row.stored, summary)
			if _, err := reconciler.Reconcile(context.Background(), migrationRequest(migration)); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			run := readMigration(t, api, migration).Status.LastRun
			if run == nil || run.Outcome != operatorv1alpha1.MigrationRunOutcomeFailed || run.OperationID == "" {
				t.Fatalf("lastRun = %#v, want the failed run the check stopped", run)
			}
			if !slices.Equal(run.UnmatchedDriftExclude, row.want) {
				t.Fatalf("lastRun.unmatchedDriftExclude = %q, want %q", run.UnmatchedDriftExclude, row.want)
			}
			warnings := unmatchedWarnings(recorder)
			if row.warning == "" && len(warnings) != 0 || row.warning != "" && (len(warnings) != 1 || !strings.Contains(warnings[0], row.warning)) {
				t.Fatalf("Warnings = %q, want %q", warnings, row.warning)
			}
		})
	}
}

// The reviewer's drift check records the policy.driftCheck.exclude selectors
// that matched nothing in the advice of the plan it publishes and of the
// resource, and warns the same way an Apply does: once for a list that differs
// from the advice the resource shows, and not for the same list again.
func TestTheReviewersDriftCheckWarnsOnAChangedList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		stored, listed, want []string
		warned               bool
	}{
		{name: "a first list", listed: []string{"audit.*"}, want: []string{"audit.*"}, warned: true},
		{name: "the same list", stored: []string{"audit.*"}, listed: []string{"audit.*"}, want: []string{"audit.*"}},
		{name: "a selector the spec no longer holds", stored: []string{"audit.*"}, listed: []string{"gone.*", "audit.*"}, want: []string{"audit.*"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migration := migrationFixture()
			migration.Spec.Policy.DriftCheck = driftCheckPolicy()
			migration.Spec.Policy.DriftCheck.Exclude = []string{"audit.*"}
			migration.Status.ExecutionBinding = migrationExecutionBinding()
			migration.Status.Artifact = resolvedMigrationArtifact()
			migration.Status.Phase = operatorv1alpha1.MigrationPhaseReading
			migration.Finalizers = []string{migrationOperationFinalizer}
			operation := migrationClaim(t, migration, operatorv1alpha1.MigrationOperationHistory)
			operation.DriftAdvice = true
			job, pod := terminalMigrationWorkload(migration, batchv1.JobComplete)
			report := pendingMigrationHistory()
			frame := migrationFrame(t, runner.Result{
				ProtocolVersion: runner.ProtocolVersion, Operation: runner.OperationMigrationHistory,
				OperationID: operation.ID, CoordinationDigest: operation.CoordinationDigest,
				TargetIdentityDigest: testDigest, ShadowIdentityDigest: testShadowDigest, MigrationHistory: &report,
				DriftAdvice: &runner.DriftAdvice{Check: &dataplane.MigrationDriftSummary{
					Outcome: dataplane.MigrationDriftClean, Replayed: 2, UnmatchedExclude: row.listed,
				}},
			})
			if row.stored != nil {
				migration.Status.LatestDriftAdvice = &operatorv1alpha1.MigrationDriftAdviceRecord{
					PlanName: "earlier", Advice: operatorv1alpha1.MigrationDriftAdvice{
						Outcome: operatorv1alpha1.MigrationDriftAdviceClean, UnmatchedExclude: row.stored,
					},
				}
			}
			reconciler, api := fakeMigrationReconciler(t, staticLogs{content: frame}, migration, job, pod, verificationPolicyConfigMap())
			recorder := record.NewFakeRecorder(32)
			reconciler.Recorder = recorder
			if _, err := reconciler.Reconcile(context.Background(), migrationRequest(migration)); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			latest := readMigration(t, api, migration).Status.LatestDriftAdvice
			if latest == nil || !slices.Equal(latest.Advice.UnmatchedExclude, row.want) {
				t.Fatalf("latestDriftAdvice = %#v, want the list %q", latest, row.want)
			}
			plans := &operatorv1alpha1.PtahMigrationPlanList{}
			if err := api.List(context.Background(), plans); err != nil {
				t.Fatal(err)
			}
			if len(plans.Items) != 1 || plans.Items[0].Spec.DriftAdvice == nil ||
				!slices.Equal(plans.Items[0].Spec.DriftAdvice.UnmatchedExclude, row.want) {
				t.Fatalf("the read published %#v, want one plan whose advice names %q", plans.Items, row.want)
			}
			if warnings := unmatchedWarnings(recorder); (len(warnings) == 1) != row.warned || len(warnings) > 1 {
				t.Fatalf("Warnings = %q, want warned %t", warnings, row.warned)
			}
		})
	}
}

// The read that proves an Apply runs with the exclude list the Apply ran with,
// status.pendingObservation.exclude, which may name a selector the spec has
// dropped since. The proof's Plan records and warns about the selectors that
// matched nothing that spec.policy.exclude still holds, and the Warning names
// that field. What the runner left out of a full list may count a selector the
// spec dropped, so the Warning gives that count as a bound.
func TestAProofsPlanRecordsOnlyTheSelectorsTheSpecStillHolds(t *testing.T) {
	t.Parallel()
	full := make([]string, 128)
	for index := range full {
		full[index] = fmt.Sprintf("x%d", index)
	}
	// Three values of at most 256 characters that hold the 128 parts.
	values := []string{strings.Join(full[:50], ","), strings.Join(full[50:100], ","), strings.Join(full[100:], ",")}
	for _, row := range []struct {
		name                  string
		given, spec, listed   []string
		omitted               int
		recorded              []string
		warning, notInWarning string
	}{
		{name: "a selector the spec dropped", given: []string{"audit.*", "gone.*"}, spec: []string{"audit.*"},
			listed: []string{"gone.*", "audit.*"}, recorded: []string{"audit.*"},
			warning: `The spec.policy.exclude selector "audit.*" matched`, notInWarning: "gone.*"},
		{name: "a full list the spec dropped from", given: append(slices.Clone(values), "y1,gone.*"), spec: append(slices.Clone(values), "y1"),
			listed: full, omitted: 2, recorded: full,
			warning: "; up to 72 more such selectors are not listed", notInWarning: "status.pendingObservation"},
		{name: "a full list the spec still holds", given: append(slices.Clone(values), "y1,y2"), spec: append(slices.Clone(values), "y1,y2"),
			listed: full, omitted: 2, recorded: full,
			warning: "; 71 more such selectors are not listed", notInWarning: "up to"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			schema, reconciler, api := builtProofFixture(t, operatorv1alpha1.OperationPlan, func(schema *operatorv1alpha1.PtahSchema) {
				schema.Status.PendingObservation.Exclude = row.given
				schema.Status.ActiveOperation.ObservationExclude = row.given
				schema.Spec.Policy.Exclude = row.spec
			})
			recorder := record.NewFakeRecorder(256)
			reconciler.Recorder = recorder
			job := reconcileUntilJobNamed(t, reconciler, api, schema, schema.Status.ActiveOperation.JobName)
			if passed := executorEnv(t, job)["PTAH_EXCLUDE"].Value; !strings.Contains(passed, row.given[len(row.given)-1]) {
				t.Fatalf("the proof's Plan Job passes %q, want the Apply's exclude list", passed)
			}
			claim := storedSchemaOf(t, api, schema).Status.ActiveOperation
			finishBuiltJob(t, reconciler, api, job, safetyRunnerFrame(t, runner.Result{
				ProtocolVersion: runner.ProtocolVersion, Operation: runner.OperationPlan, OperationID: claim.ID,
				CoordinationDigest: claim.CoordinationDigest, TargetIdentityDigest: claim.TargetIdentityDigest,
				PlanOutcome: runner.PlanOutcomeNoChanges, UnmatchedExclude: row.listed, UnmatchedExcludeOmitted: row.omitted,
			}))
			actual := reconcileSchema(t, reconciler, api, schema)
			if failed := findCondition(actual.Status.Conditions, operatorv1alpha1.ConditionReconciliationFailed); failed != nil &&
				failed.Status == metav1.ConditionTrue {
				t.Fatalf("the proof's Plan was refused: %#v", failed)
			}
			if listed := actual.Status.Target.UnmatchedExclude; !slices.Equal(listed, row.recorded) {
				t.Fatalf("status.target.unmatchedExclude = %q, want the selectors the spec still holds", listed)
			}
			warnings := unmatchedWarnings(recorder)
			if len(warnings) != 1 || !strings.Contains(warnings[0], row.warning) || strings.Contains(warnings[0], row.notInWarning) {
				t.Fatalf("Warnings = %q, want one with %q and without %q", warnings, row.warning, row.notInWarning)
			}
		})
	}
}
