package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// unmatchedPlanResponse is one plan read whose report lists unmatched as the
// exclude selectors that matched nothing.
func unmatchedPlanResponse(plan string, unmatched []string) scriptedResponse {
	response := planResponse(plan)
	response.stdoutFor = func(spec CommandSpec) string {
		return withUnmatchedExclude(planReport(argumentAfter(spec, "--output"), plan), unmatched)
	}
	return response
}

// withUnmatchedExclude adds unmatched_exclude to a one-line report, where Ptah
// writes it, beside the outcome.
func withUnmatchedExclude(report string, unmatched []string) string {
	if unmatched == nil {
		return report
	}
	encoded, err := json.Marshal(unmatched)
	if err != nil {
		panic(err)
	}
	return strings.Replace(report, `"outcome":`, `"unmatched_exclude":`+string(encoded)+`,"outcome":`, 1)
}

// excludedPlan is a plan that records the two selectors the plan reads pass.
func excludedPlan() string {
	return strings.Replace(
		validPlanDocument("CREATE TABLE example (id bigint);"),
		`"destructive":false`,
		`"exclude":["audit.*","legacy,archive"],"destructive":false`,
		1,
	)
}

const excludeEnvironment = `PTAH_EXCLUDE="legacy,archive",audit.*`

// Ptah lists the exclude selectors that matched no object in the plan report,
// each a comma-separated part of a value passed, as often as the values name
// it. The runner frames each part once, on each outcome it publishes, and the
// frame holds them through MarshalFrame and ParseResultFor. The list is a
// record and binds nothing, so two reads that list different selectors frame
// the ones both list.
func TestAPlanCarriesTheSelectorsThatMatchedNothing(t *testing.T) {
	t.Parallel()
	plan := excludedPlan()
	for _, row := range []struct {
		name      string
		responses []scriptedResponse
		outcome   PlanOutcome
		want      []string
	}{
		{
			name: "changes",
			responses: []scriptedResponse{
				unmatchedPlanResponse(plan, []string{"archive", "audit.*"}),
				unmatchedPlanResponse(plan, []string{"archive", "audit.*"}),
				{stdout: applyReport(t, dataplane.SchemaApplyOutcomeDryRun, plan), stderr: "Planned schema changes:\n"},
			},
			outcome: PlanOutcomeChanges,
			want:    []string{"archive", "audit.*"},
		},
		{
			name: "no changes",
			responses: []scriptedResponse{
				{stdout: withUnmatchedExclude(planNoChangesReport, []string{"archive"})},
				{stdout: withUnmatchedExclude(planNoChangesReport, []string{"archive"})},
			},
			outcome: PlanOutcomeNoChanges,
			want:    []string{"archive"},
		},
		{
			name: "a part listed twice",
			responses: []scriptedResponse{
				{stdout: withUnmatchedExclude(planNoChangesReport, []string{"audit.*", "archive", "audit.*"})},
				{stdout: withUnmatchedExclude(planNoChangesReport, []string{"audit.*", "archive", "audit.*"})},
			},
			outcome: PlanOutcomeNoChanges,
			want:    []string{"audit.*", "archive"},
		},
		{
			name: "two reads that list different selectors",
			responses: []scriptedResponse{
				unmatchedPlanResponse(plan, []string{"archive", "audit.*"}),
				unmatchedPlanResponse(plan, []string{"audit.*"}),
				{stdout: applyReport(t, dataplane.SchemaApplyOutcomeDryRun, plan), stderr: "Planned schema changes:\n"},
			},
			outcome: PlanOutcomeChanges,
			want:    []string{"audit.*"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operationID := "plan-unmatched-" + strings.ReplaceAll(row.name, " ", "-")
			result := Run(context.Background(), Config{
				Operation:   OperationPlan,
				Environment: withRunnerProtocol(append(databaseEnvironment(operationID), excludeEnvironment)),
				Executor:    &scriptedExecutor{t: t, responses: row.responses},
			})
			if result.Error != nil || result.PlanOutcome != row.outcome {
				t.Fatalf("Run() = %#v, want outcome %s", result, row.outcome)
			}
			if !slices.Equal(result.UnmatchedExclude, row.want) || result.UnmatchedExcludeOmitted != 0 {
				t.Fatalf("UnmatchedExclude = %q and %d more, want %q", result.UnmatchedExclude, result.UnmatchedExcludeOmitted, row.want)
			}
			frame, err := MarshalFrame(result)
			if err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
			parsed, err := ParseResultFor(frame, OperationPlan, operationID)
			if err != nil {
				t.Fatalf("ParseResultFor() error = %v", err)
			}
			if !slices.Equal(parsed.UnmatchedExclude, row.want) {
				t.Fatalf("the parsed frame names %q, want %q", parsed.UnmatchedExclude, row.want)
			}
		})
	}
}

// Values may hold more parts than an exclude list may: the frame carries the
// first 128 Ptah listed and counts the rest.
func TestAPlanFramesTheFirstSelectorsThatMatchedNothingAndCountsTheRest(t *testing.T) {
	t.Parallel()
	var values, parts []string
	for value := range 4 {
		var group []string
		for index := range 40 {
			group = append(group, fmt.Sprintf("x%d", value*40+index))
		}
		values = append(values, strconv.Quote(strings.Join(group, ",")))
		parts = append(parts, group...)
	}
	listed := withUnmatchedExclude(planNoChangesReport, parts)
	operationID := "plan-unmatched-bounded"
	result := Run(context.Background(), Config{
		Operation:   OperationPlan,
		Environment: withRunnerProtocol(append(databaseEnvironment(operationID), "PTAH_EXCLUDE="+strings.Join(values, ","))),
		Executor:    &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: listed}, {stdout: listed}}},
	})
	if result.Error != nil || result.PlanOutcome != PlanOutcomeNoChanges {
		t.Fatalf("Run() = %#v, want no changes", result)
	}
	if !slices.Equal(result.UnmatchedExclude, parts[:128]) || result.UnmatchedExcludeOmitted != len(parts)-128 {
		t.Fatalf("the frame names %d selectors and %d more, want the first 128 and %d more",
			len(result.UnmatchedExclude), result.UnmatchedExcludeOmitted, len(parts)-128)
	}
	if _, err := MarshalFrame(result); err != nil {
		t.Fatalf("MarshalFrame() error = %v", err)
	}
}

// A plan report that lists a selector the runner did not pass is not this
// read's account. Nothing has run, so the read publishes no plan and no list.
// A whole comma-separated value is no selector Ptah lists: it lists the parts.
func TestAPlanThatListsASelectorItWasNotGivenIsNotPublished(t *testing.T) {
	t.Parallel()
	plan := excludedPlan()
	for _, row := range []struct {
		name   string
		listed []string
	}{
		{name: "a selector nobody passed", listed: []string{"other.*"}},
		{name: "a whole comma-separated value", listed: []string{"legacy,archive"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{
				unmatchedPlanResponse(plan, row.listed),
			}}
			result := Run(context.Background(), Config{
				Operation:   OperationPlan,
				Environment: withRunnerProtocol(append(databaseEnvironment("plan-unmatched-refused"), excludeEnvironment)),
				Executor:    executor,
			})
			if result.Error == nil || result.Error.Code != "invalid_plan_output" {
				t.Fatalf("Run() error = %#v, want invalid_plan_output", result.Error)
			}
			if result.PlanOutcome != "" || result.UnmatchedExclude != nil || result.Stdout != "" {
				t.Fatalf("Run() = %#v, want no plan and no list", result)
			}
		})
	}
}

// An Observe passes no selector, so a drift report that lists one lists what
// this read cannot account for. The list binds nothing an observation records:
// the Pod log names it and the observation stands.
func TestAnObservationThatListsAnUnmatchedSelectorStands(t *testing.T) {
	t.Parallel()
	report, err := json.Marshal(dataplane.DriftReport{
		ContractVersion: dataplane.SupportedDriftContract, Command: dataplane.DriftCommand,
		Dialect: "postgres", Diff: json.RawMessage(`{}`), UnmatchedExclude: []string{"audit.*"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	result := Run(context.Background(), Config{
		Operation: OperationObserve, Environment: withRunnerProtocol(databaseEnvironment("observe-unmatched")),
		Executor:    &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: string(report)}}},
		Diagnostics: &diagnostics,
	})
	if result.Error != nil || result.DriftReportDigest == "" {
		t.Fatalf("Run() = %#v, want the observation", result)
	}
	if !strings.Contains(diagnostics.String(), `the drift report lists "audit.*" as an exclude selector that matched nothing`) {
		t.Fatalf("diagnostics = %q, want the unaccounted selector named", diagnostics.String())
	}
}

// The drift check an Apply runs lists the --drift-exclude parts that matched
// nothing. The frame carries each part the runner passed, once. The run has
// happened, so an entry the runner did not pass goes to the Pod log and is
// left out, and the run keeps its outcome.
func TestAnApplysDriftCheckCarriesOnlyTheSelectorsItWasGiven(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	check := func(unmatched string) string {
		return strings.Replace(cleanCheck, `"outcome":"clean"`, `"outcome":"clean","unmatched_exclude":`+unmatched, 1)
	}
	for _, row := range []struct {
		name, unmatched, noted string
		want                   []string
	}{
		{name: "parts it passed", unmatched: `["archive","-dash","-dash"]`, want: []string{"archive", "-dash"}},
		{name: "a selector it did not pass", unmatched: `["other.*","-dash"]`, want: []string{"-dash"}, noted: `"other.*"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operationID := "drift-apply-unmatched-" + strings.ReplaceAll(row.name, " ", "-")
			var diagnostics bytes.Buffer
			result := Run(context.Background(), Config{
				Operation: OperationMigrationApply,
				Environment: append(driftApplyEnvironment(t, operationID, testShadowURL, expected),
					EnvDriftExclude+`="legacy,archive",-dash`),
				Executor:    &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: appliedCheckedDocument(check(row.unmatched))}}},
				Diagnostics: &diagnostics,
			})
			if result.Error != nil || result.MigrationRun == nil || result.MigrationRun.DriftSummary == nil {
				t.Fatalf("Run() = %#v, want the run's report", result)
			}
			if got := result.MigrationRun.DriftSummary.UnmatchedExclude; !slices.Equal(got, row.want) {
				t.Fatalf("the drift summary names %q, want %q", got, row.want)
			}
			if !strings.Contains(diagnostics.String(), row.noted) {
				t.Fatalf("diagnostics = %q, want %s named", diagnostics.String(), row.noted)
			}
			if _, err := MarshalFrame(result); err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
		})
	}
}

// The reviewer's dry run is held to the same list, and its check stands the
// same way.
func TestTheReviewersDriftCheckCarriesOnlyTheSelectorsItWasGiven(t *testing.T) {
	t.Parallel()
	check := func(unmatched string) string {
		return strings.Replace(cleanCheck, `"outcome":"clean"`, `"outcome":"clean","unmatched_exclude":`+unmatched, 1)
	}
	for _, row := range []struct {
		name, unmatched string
		want            []string
	}{
		{name: "parts it passed", unmatched: `["archive","-dash","archive"]`, want: []string{"archive", "-dash"}},
		{name: "a selector it did not pass", unmatched: `["other.*","-dash"]`, want: []string{"-dash"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operationID := "advice-unmatched-" + strings.ReplaceAll(row.name, " ", "-")
			result := Run(context.Background(), Config{
				Operation: OperationMigrationHistory,
				Environment: append(adviceEnvironment(t, operationID, time.Now().Add(time.Hour)),
					EnvDriftExclude+`="legacy,archive",-dash`),
				Executor: &scriptedExecutor{t: t, responses: []scriptedResponse{
					{stdout: pendingHistory},
					{stdout: adviceDocument(check(row.unmatched), adviceStatus)},
				}},
			})
			requireAdviceFrame(t, result, operationID)
			if result.DriftAdvice == nil || result.DriftAdvice.NotChecked != "" || result.DriftAdvice.Check == nil ||
				result.DriftAdvice.Check.Outcome != "clean" || !slices.Equal(result.DriftAdvice.Check.UnmatchedExclude, row.want) {
				t.Fatalf("DriftAdvice = %+v, want a clean check naming %q", result.DriftAdvice, row.want)
			}
		})
	}
}

// A frame names unmatched selectors on a successful plan alone, each a
// selector the API would admit, each once. Each result is a valid frame
// without its list.
func TestAFrameHoldsItsUnmatchedSelectors(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		result Result
	}{
		{name: "on an observation", result: Result{
			ProtocolVersion: ProtocolVersion, Operation: OperationObserve, OperationID: "frame-unmatched",
			CoordinationDigest: "sha256:" + strings.Repeat("a", 64), TargetIdentityDigest: "sha256:" + strings.Repeat("a", 64), DriftReportDigest: "sha256:" + strings.Repeat("a", 64),
			ObservedDialect: "postgres", UnmatchedExclude: []string{"audit.*"},
		}},
		{name: "on a failed plan", result: Result{
			ProtocolVersion: ProtocolVersion, Operation: OperationPlan, OperationID: "frame-unmatched", ChildExitCode: -1,
			Error: &ResultError{Code: "invalid_plan_output", Message: "refused"}, UnmatchedExclude: []string{"audit.*"},
		}},
		{name: "listed twice", result: plannedFrame([]string{"audit.*", "audit.*"}, 0)},
		{name: "a selector with a comma", result: plannedFrame([]string{"legacy,archive"}, 0)},
		{name: "a count left out beside a list that is not full", result: plannedFrame([]string{"audit.*"}, 1)},
		{name: "a negative count", result: plannedFrame(nil, -1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			control := row.result
			control.UnmatchedExclude, control.UnmatchedExcludeOmitted = nil, 0
			if _, err := MarshalFrame(control); err != nil {
				t.Fatalf("MarshalFrame() of the result without the list error = %v", err)
			}
			if _, err := MarshalFrame(row.result); err == nil {
				t.Fatalf("MarshalFrame(%+v) = nil error, want a malformed frame", row.result)
			}
		})
	}
}

// plannedFrame is a successful plan's result that names unmatched and counts
// omitted more.
func plannedFrame(unmatched []string, omitted int) Result {
	return Result{
		ProtocolVersion: ProtocolVersion, Operation: OperationPlan, OperationID: "frame-unmatched",
		CoordinationDigest: "sha256:" + strings.Repeat("a", 64), TargetIdentityDigest: "sha256:" + strings.Repeat("a", 64),
		PlanOutcome: PlanOutcomeNoChanges, UnmatchedExclude: unmatched, UnmatchedExcludeOmitted: omitted,
	}
}

// A full list may count what it left out, which is the frame a plan whose
// values hold more parts than a list does carries.
func TestAFrameCountsWhatAFullListLeftOut(t *testing.T) {
	t.Parallel()
	full := make([]string, 128)
	for index := range full {
		full[index] = fmt.Sprintf("x%d", index)
	}
	if _, err := MarshalFrame(plannedFrame(full, 3)); err != nil {
		t.Fatalf("MarshalFrame() of a full list and a count error = %v", err)
	}
}
