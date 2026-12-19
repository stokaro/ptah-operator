package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// readValueRounding reads one of the documents Ptah v0.44.0 printed or saved
// for a column whose numeric type keeps fewer digits after the point.
// testdata/value-rounding says where they are from.
func readValueRounding(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "value-rounding", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Since Ptah v0.37.0 a type change that can round a value is planned only
// after Ptah read the rows, and the saved plan records the change under
// roundings, which `schema apply --plan` reads again. A plan that records one
// is an ordinary plan to the runner: it is published after the dry run that
// read it back, with the digest of the bytes Ptah saved.
func TestAPlanThatRecordsItsRoundingsIsPublished(t *testing.T) {
	t.Parallel()

	plan := readValueRounding(t, "saved-plan-postgres-17.json")
	executor := &scriptedExecutor{t: t, responses: []scriptedResponse{
		planResponse(plan),
		planResponse(plan),
		{stdout: readValueRounding(t, "schema-apply-dry-run-postgres-17.json"), stderr: "Planned schema changes:\n"},
	}}
	result := Run(context.Background(), Config{
		Operation: OperationPlan, Environment: withRunnerProtocol(databaseEnvironment("value-rounding")), Executor: executor,
		TempDir: t.TempDir(),
	})
	if result.Error != nil || result.PlanOutcome != PlanOutcomeChanges || result.PlanContentDigest != sha256Digest([]byte(plan)) {
		t.Fatalf("Run() = %#v, want the captured plan published", result)
	}
	if len(executor.calls) != 3 {
		t.Fatalf("ran %d commands, want two plan reads and the dry run", len(executor.calls))
	}
}

// A plan Ptah computed with --allow-value-rounding records that it reads no
// row before its type changes, and its Apply rounds what the rows hold. The
// runner never asks for that, so it does not publish such a plan, whatever
// else the plan holds. The plan is what v0.44.0 saved with the flag, for a
// table that holds a value the change rounds.
func TestAPlanComputedToRoundValuesIsNotPublished(t *testing.T) {
	t.Parallel()

	plan := readValueRounding(t, "saved-plan-allowed-postgres-17.json")
	if !strings.Contains(plan, `"value_rounding_allowed": true`) {
		t.Fatal("the captured plan does not record the request to round values")
	}
	executor := &scriptedExecutor{t: t, responses: []scriptedResponse{planResponse(plan), planResponse(plan)}}
	result := Run(context.Background(), Config{
		Operation: OperationPlan, Environment: withRunnerProtocol(databaseEnvironment("value-rounding-allowed")), Executor: executor,
		TempDir: t.TempDir(),
	})
	if result.Error == nil || result.Error.Code != "invalid_plan_output" || result.Stdout != "" || result.PlanOutcome != "" {
		t.Fatalf("Run() = %#v, want invalid_plan_output and no plan", result)
	}
	if len(executor.calls) != 2 {
		t.Fatalf("ran %d commands, want the two plan reads and no dry run", len(executor.calls))
	}
}

// A row that holds a value the type change would round stops the change under
// the code rounded-values: at the plan, and at the dry run of a saved plan once
// such a row arrived after the plan read the table. The runner reads both as a
// refusal to plan, asks the credential-free check nothing, since the code is
// about the rows rather than the file, and keeps Ptah's sentence, which names
// the table and the column, in the Pod log alone.
func TestARoundedValueIsAPlanRefusal(t *testing.T) {
	t.Parallel()

	const want = "ptah refused to plan the change (" + dataplane.SchemaRefusalRoundedValues + ")"
	run := desiredSourceRuns()["plan"]
	plan := readValueRounding(t, "saved-plan-postgres-17.json")
	for _, test := range []struct {
		name      string
		responses []scriptedResponse
		calls     int
		sentence  string
	}{
		{
			name: "at the plan",
			responses: []scriptedResponse{
				{stdout: readValueRounding(t, "schema-plan-rounded-postgres-17.json"),
					stderr: readValueRounding(t, "schema-plan-rounded-postgres-17.stderr"), exitCode: 2},
			},
			calls:    1,
			sentence: "--allow-value-rounding",
		},
		{
			name: "at the dry run of the saved plan",
			responses: []scriptedResponse{
				planResponse(plan),
				planResponse(plan),
				{stdout: readValueRounding(t, "schema-apply-dry-run-rounded-postgres-17.json"),
					stderr: readValueRounding(t, "schema-apply-dry-run-rounded-postgres-17.stderr"), exitCode: 2},
			},
			calls:    3,
			sentence: "The plan found no such value when it read the table",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			result, executor, diagnostics := runDesiredSource(t, run, test.responses...)
			if result.Error == nil || result.Error.Code != CodePlanRefused || result.Error.Message != want {
				t.Fatalf("Run() error = %#v, want %s with %q", result.Error, CodePlanRefused, want)
			}
			if len(executor.calls) != test.calls {
				t.Fatalf("ran %d children, want %d", len(executor.calls), test.calls)
			}
			if result.PlanOutcome != "" || result.PlanContentDigest != "" || result.Stdout != "" {
				t.Fatalf("a refused plan was reported as a plan: %#v", result)
			}
			if !strings.Contains(diagnostics, "ptah-runner: ptah reported: refusing a type change") ||
				!strings.Contains(diagnostics, test.sentence) {
				t.Fatalf("the Pod log does not carry Ptah's sentence:\n%s", diagnostics)
			}
			encoded, err := EncodeResult(result)
			if err != nil {
				t.Fatalf("EncodeResult() error = %v", err)
			}
			for name, crossing := range map[string][]byte{"the frame": encoded.Frame, "the summary": encoded.Summary} {
				if slices.ContainsFunc([]string{"prices", "amount", "numeric(10,4)"}, func(word string) bool {
					return strings.Contains(string(crossing), word)
				}) {
					t.Errorf("%s carries what Ptah's sentence names: %s", name, crossing)
				}
			}
		})
	}
}
