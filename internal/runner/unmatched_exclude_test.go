package runner

import (
	"context"
	"encoding/json"
	"slices"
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

// Ptah lists the exclude selectors that matched no object in the plan report.
// The runner frames them with the plan, on each outcome it publishes, and the
// frame holds them through MarshalFrame and ParseResultFor.
func TestAPlanCarriesTheSelectorsThatMatchedNothing(t *testing.T) {
	t.Parallel()
	plan := excludedPlan()
	for _, row := range []struct {
		name      string
		responses []scriptedResponse
		outcome   PlanOutcome
	}{
		{
			name: "changes",
			responses: []scriptedResponse{
				unmatchedPlanResponse(plan, []string{"legacy,archive"}),
				unmatchedPlanResponse(plan, []string{"legacy,archive"}),
				{stdout: applyReport(t, dataplane.SchemaApplyOutcomeDryRun, plan), stderr: "Planned schema changes:\n"},
			},
			outcome: PlanOutcomeChanges,
		},
		{
			name: "no changes",
			responses: []scriptedResponse{
				{stdout: withUnmatchedExclude(planNoChangesReport, []string{"legacy,archive"})},
				{stdout: withUnmatchedExclude(planNoChangesReport, []string{"legacy,archive"})},
			},
			outcome: PlanOutcomeNoChanges,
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
			if !slices.Equal(result.UnmatchedExclude, []string{"legacy,archive"}) {
				t.Fatalf("UnmatchedExclude = %q, want the selector the report lists", result.UnmatchedExclude)
			}
			frame, err := MarshalFrame(result)
			if err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
			parsed, err := ParseResultFor(frame, OperationPlan, operationID)
			if err != nil {
				t.Fatalf("ParseResultFor() error = %v", err)
			}
			if !slices.Equal(parsed.UnmatchedExclude, []string{"legacy,archive"}) {
				t.Fatalf("the parsed frame names %q, want the selector the report lists", parsed.UnmatchedExclude)
			}
		})
	}
}

// A plan report that lists a selector the runner did not pass is not this
// read's account, and two reads that disagree on the list are not one plan.
// Neither publishes a plan or a list.
func TestAPlanThatListsASelectorItWasNotGivenIsNotPublished(t *testing.T) {
	t.Parallel()
	plan := excludedPlan()
	for _, row := range []struct {
		name          string
		first, second []string
		code          string
	}{
		{name: "a selector nobody passed", first: []string{"other.*"}, second: []string{"other.*"}, code: "invalid_plan_output"},
		{name: "a selector listed twice", first: []string{"audit.*", "audit.*"}, second: []string{"audit.*", "audit.*"}, code: "invalid_plan_output"},
		{name: "two reads that disagree", first: []string{"audit.*"}, second: nil, code: "unstable_plan"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{
				unmatchedPlanResponse(plan, row.first),
				unmatchedPlanResponse(plan, row.second),
			}}
			result := Run(context.Background(), Config{
				Operation:   OperationPlan,
				Environment: withRunnerProtocol(append(databaseEnvironment("plan-unmatched-refused"), excludeEnvironment)),
				Executor:    executor,
			})
			if result.Error == nil || result.Error.Code != row.code {
				t.Fatalf("Run() error = %#v, want %s", result.Error, row.code)
			}
			if result.PlanOutcome != "" || result.UnmatchedExclude != nil || result.Stdout != "" {
				t.Fatalf("Run() = %#v, want no plan and no list", result)
			}
		})
	}
}

// An Observe passes no selector, so a drift report that lists one is not the
// report of the command the runner ran.
func TestAnObservationThatListsAnUnmatchedSelectorIsRefused(t *testing.T) {
	t.Parallel()
	report, err := json.Marshal(dataplane.DriftReport{
		ContractVersion: dataplane.SupportedDriftContract, Command: dataplane.DriftCommand,
		Dialect: "postgres", Diff: json.RawMessage(`{}`), UnmatchedExclude: []string{"audit.*"},
	})
	if err != nil {
		t.Fatal(err)
	}
	result := Run(context.Background(), Config{
		Operation: OperationObserve, Environment: withRunnerProtocol(databaseEnvironment("observe-unmatched")),
		Executor: &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: string(report)}}},
	})
	if result.Error == nil || result.Error.Code != "invalid_observed_state" || result.DriftReportDigest != "" {
		t.Fatalf("Run() = %#v, want invalid_observed_state and no observation", result)
	}
}

// The drift check an Apply runs lists the --drift-exclude selectors that
// matched nothing. The frame carries the ones the runner passed, in the run's
// drift summary, and refuses a run that lists another.
func TestAnApplysDriftCheckCarriesOnlyTheSelectorsItWasGiven(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	check := func(unmatched string) string {
		return strings.Replace(cleanCheck, `"outcome":"clean"`, `"outcome":"clean","unmatched_exclude":`+unmatched, 1)
	}
	for _, row := range []struct {
		name, unmatched, code string
		want                  []string
	}{
		{name: "a selector it passed", unmatched: `["-dash"]`, want: []string{"-dash"}},
		{name: "a selector it did not pass", unmatched: `["other.*"]`, code: "invalid_migration_run_output"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operationID := "drift-apply-unmatched-" + strings.ReplaceAll(row.name, " ", "-")
			result := Run(context.Background(), Config{
				Operation: OperationMigrationApply,
				Environment: append(driftApplyEnvironment(t, operationID, testShadowURL, expected),
					EnvDriftExclude+"=public.job_queue,-dash"),
				Executor: &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: appliedCheckedDocument(check(row.unmatched))}}},
			})
			code := ""
			if result.Error != nil {
				code = result.Error.Code
			}
			if code != row.code {
				t.Fatalf("Run() error = %#v, want %q", result.Error, row.code)
			}
			var got []string
			if result.MigrationRun != nil && result.MigrationRun.DriftSummary != nil {
				got = result.MigrationRun.DriftSummary.UnmatchedExclude
			}
			if !slices.Equal(got, row.want) {
				t.Fatalf("the drift summary names %q, want %q", got, row.want)
			}
		})
	}
}

// The reviewer's dry run is held to the same list. One that lists a selector
// it was not given is advice the read cannot trust, and the read says the
// check did not run to a report.
func TestTheReviewersDriftCheckCarriesOnlyTheSelectorsItWasGiven(t *testing.T) {
	t.Parallel()
	check := func(unmatched string) string {
		return strings.Replace(cleanCheck, `"outcome":"clean"`, `"outcome":"clean","unmatched_exclude":`+unmatched, 1)
	}
	for _, row := range []struct {
		name, unmatched string
		want            *dataplane.MigrationDriftSummary
		notChecked      DriftAdviceNotChecked
	}{
		{name: "a selector it passed", unmatched: `["-dash"]`,
			want: &dataplane.MigrationDriftSummary{Outcome: "clean", Replayed: 2, UnmatchedExclude: []string{"-dash"}}},
		{name: "a selector it did not pass", unmatched: `["other.*"]`, notChecked: DriftAdviceFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operationID := "advice-unmatched-" + strings.ReplaceAll(row.name, " ", "-")
			result := Run(context.Background(), Config{
				Operation: OperationMigrationHistory,
				Environment: append(adviceEnvironment(t, operationID, time.Now().Add(time.Hour)),
					EnvDriftExclude+"=public.job_queue,-dash"),
				Executor: &scriptedExecutor{t: t, responses: []scriptedResponse{
					{stdout: pendingHistory},
					{stdout: adviceDocument(check(row.unmatched), adviceStatus)},
				}},
			})
			requireAdviceFrame(t, result, operationID)
			if result.DriftAdvice == nil || result.DriftAdvice.NotChecked != row.notChecked {
				t.Fatalf("DriftAdvice = %+v, want not checked %q", result.DriftAdvice, row.notChecked)
			}
			if row.want != nil && (result.DriftAdvice.Check == nil ||
				!slices.Equal(result.DriftAdvice.Check.UnmatchedExclude, row.want.UnmatchedExclude) ||
				result.DriftAdvice.Check.Outcome != row.want.Outcome) {
				t.Fatalf("DriftAdvice.Check = %+v, want %+v", result.DriftAdvice.Check, row.want)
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
		{name: "listed twice", result: Result{
			ProtocolVersion: ProtocolVersion, Operation: OperationPlan, OperationID: "frame-unmatched",
			CoordinationDigest: "sha256:" + strings.Repeat("a", 64), TargetIdentityDigest: "sha256:" + strings.Repeat("a", 64),
			PlanOutcome: PlanOutcomeNoChanges, UnmatchedExclude: []string{"audit.*", "audit.*"},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			control := row.result
			control.UnmatchedExclude = nil
			if _, err := MarshalFrame(control); err != nil {
				t.Fatalf("MarshalFrame() of the result without the list error = %v", err)
			}
			if _, err := MarshalFrame(row.result); err == nil {
				t.Fatalf("MarshalFrame(%+v) = nil error, want a malformed frame", row.result)
			}
		})
	}
}
