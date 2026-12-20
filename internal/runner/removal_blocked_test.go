package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Since Ptah v0.44.0 a plan whose selection excludes a part of a table the
// desired schema does not declare keeps the table rather than dropping the
// part with it, and refuses the plan with no refusal code. The runner asks the
// credential-free check about the failure, the check finds nothing wrong with
// the file, and the plan stops as invalid_plan_output with Ptah's sentence,
// which names the table and the selector to use, in the Pod log alone. The
// documents are what the pinned image printed against PostgreSQL 17;
// testdata/removal-blocked says where they are from.
func TestAnExcludeThatBlocksADropIsAFailedPlan(t *testing.T) {
	t.Parallel()
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join("testdata", "removal-blocked", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	run := desiredSourceRuns()["plan"]
	run.environment = append(slices.Clone(run.environment), ptahExcludeEnvironment+"=legacy.note")
	const sentence = `compare database schema: cannot drop table "public.legacy": it would remove column ` +
		`public.legacy.note, which the selection excludes; declare the table in the desired schema to keep it, ` +
		`or exclude the whole table (--exclude public.legacy) to leave it alone`

	result, executor, diagnostics := runDesiredSource(t, run,
		scriptedResponse{stdout: read("schema-plan-postgres-17.json"), stderr: read("schema-plan-postgres-17.stderr"), exitCode: 2},
		scriptedResponse{exitCode: 0})
	const want = "plan command did not complete successfully"
	if result.Error == nil || result.Error.Code != "invalid_plan_output" || result.Error.Message != want {
		t.Fatalf("Run() error = %#v, want invalid_plan_output with %q", result.Error, want)
	}
	if len(executor.calls) != 2 || !slices.Contains(executor.calls[0].Args, "--exclude=legacy.note") ||
		!slices.Equal(executor.calls[1].Args, run.checkArgs) {
		t.Fatalf("ran %d children as %q then %q; want the plan with the selector and then %q",
			len(executor.calls), argsOf(executor, 0), argsOf(executor, 1), run.checkArgs)
	}
	if result.PlanOutcome != "" || result.PlanContentDigest != "" || result.Uncertain || result.MutationStarted {
		t.Fatalf("a failed plan was reported as a plan: %#v", result)
	}
	if strings.Count(diagnostics, "ptah-runner: ptah reported: ") != 1 ||
		!strings.Contains(diagnostics, "ptah-runner: ptah reported: "+sentence+"\n") {
		t.Fatalf("the Pod log does not carry Ptah's sentence whole on one line:\n%s", diagnostics)
	}
	encoded, err := EncodeResult(result)
	if err != nil {
		t.Fatalf("EncodeResult() error = %v", err)
	}
	for name, crossing := range map[string][]byte{"the frame": encoded.Frame, "the summary": encoded.Summary} {
		if bytes.Contains(crossing, []byte("legacy")) {
			t.Errorf("%s carries Ptah's sentence: %s", name, crossing)
		}
	}
}
