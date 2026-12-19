package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// pendingHistory is a status document that leaves two migrations to run.
const pendingHistory = `{"contract_version":2,"command":"migrations status","current_version":2,"total_migrations":4,` +
	`"has_pending_changes":true,"pending_migrations":[3,4]}`

// adviceStatus is the history the dry run reads when nobody moved it.
const adviceStatus = `{"contract_version":2,"current_version":2,"total_migrations":4,"has_pending_changes":true}`

// adviceDocument is what `migrations up --dry-run --check-drift` prints, as
// Ptah v0.44.0 writes it: dry-run however the check ended, and the error
// beside a check that did not come back clean.
func adviceDocument(check, status string) string {
	document := `{"contract_version":2,"command":"migrations up","direction":"up","outcome":"dry-run","planned":[3,4],`
	if !strings.Contains(check, `"clean"`) {
		document += `"error":{"message":"` + driftMessage + `"},`
	}
	return document + `"drift_check":` + check + `,"status":` + status + `}`
}

// adviceEnvironment is a history read asked to run the check for the reviewer
// by notAfter, with the shadow's URL in the file the Job names.
func adviceEnvironment(t *testing.T, operationID string, notAfter time.Time) []string {
	t.Helper()
	return withRunnerProtocol(append(migrationEnvironment(operationID),
		EnvShadowDatabaseURLFile+"="+writeCredential(t, testShadowURL),
		EnvDriftAdviceNotAfter+"="+notAfter.UTC().Format(time.RFC3339Nano)))
}

// requireAdviceFrame holds a history read's result to the read it was, and
// its frame to the shadow's password, Ptah's sentences and the names the check
// found staying out of it.
func requireAdviceFrame(t *testing.T, result Result, operationID string) {
	t.Helper()
	if result.Error != nil || result.MigrationHistory == nil || result.ChildExitCode != 0 {
		t.Fatalf("Run() = %#v, want the history the status child read", result)
	}
	frame, err := MarshalFrame(result)
	if err != nil {
		t.Fatalf("MarshalFrame() error = %v", err)
	}
	for _, leak := range []string{testShadowPassword, "CHECK-TEXT", "shadow.example", "audit_trail", "widgets"} {
		if bytes.Contains(frame, []byte(leak)) {
			t.Fatalf("the frame carries %q: %s", leak, frame)
		}
	}
	if _, err := ParseResultFor(frame, OperationMigrationHistory, operationID); err != nil {
		t.Fatalf("ParseResultFor() error = %v", err)
	}
}

// A history read asked for the check runs `migrations status` and then the
// dry run, hands the shadow to the dry run alone, and frames what the check
// found as outcome, codes and counts, beside the history it read.
func TestAHistoryReadAskedForAdviceRunsTheDryRunCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		check    string
		exitCode int
		exclude  string
		want     dataplane.MigrationDriftSummary
		wantArgs []string
	}{
		{name: "clean", check: cleanCheck, want: dataplane.MigrationDriftSummary{Outcome: "clean", Replayed: 2}},
		{name: "drifted", check: driftedCheck, exitCode: 1, want: dataplane.MigrationDriftSummary{Outcome: "drifted", Findings: 2, Replayed: 2}},
		{name: "unable", check: unableShadowCheck, exitCode: 2, want: dataplane.MigrationDriftSummary{Outcome: "unable", Stage: "claim", Reason: "not_clean"}},
		{name: "clean with an exclude list", check: cleanCheck, exclude: "public.job_queue,-dash",
			want:     dataplane.MigrationDriftSummary{Outcome: "clean", Replayed: 2},
			wantArgs: []string{"--drift-exclude=-dash", "--drift-exclude=public.job_queue"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operationID := "advice-" + strings.ReplaceAll(row.name, " ", "-")
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{
				{stdout: pendingHistory},
				{stdout: adviceDocument(row.check, adviceStatus), stderr: driftMessage, exitCode: row.exitCode},
			}}
			environment := adviceEnvironment(t, operationID, time.Now().Add(time.Hour))
			if row.exclude != "" {
				environment = append(environment, EnvDriftExclude+"="+row.exclude)
			}
			var diagnostics bytes.Buffer
			result := Run(context.Background(), Config{
				Operation: OperationMigrationHistory, Environment: environment, Executor: executor, Diagnostics: &diagnostics,
			})
			requireAdviceFrame(t, result, operationID)
			if result.DriftAdvice == nil || result.DriftAdvice.Check == nil || !reflect.DeepEqual(*result.DriftAdvice.Check, row.want) ||
				result.DriftAdvice.NotChecked != "" {
				t.Fatalf("DriftAdvice = %+v, want the check %+v", result.DriftAdvice, row.want)
			}
			if len(executor.calls) != 2 {
				t.Fatalf("the read ran %d children, want the status and the dry run", len(executor.calls))
			}
			status, check := executor.calls[0], executor.calls[1]
			if slices.ContainsFunc(status.Args, func(argument string) bool { return strings.HasPrefix(argument, "--drift-exclude") }) {
				t.Fatalf("the status child was handed the exclude list: %q", status.Args)
			}
			wantArgs := append([]string{"migrations", "up", "--migrations-dir", "/source/migrations", "--json", "--dry-run", "--check-drift"},
				row.wantArgs...)
			if !slices.Equal(check.Args, wantArgs) {
				t.Fatalf("the check ran %q, want %q", check.Args, wantArgs)
			}
			for name, call := range map[string]CommandSpec{"status": status, "check": check} {
				holds := slices.Contains(call.Env, EnvShadowDatabaseURL+"="+testShadowURL)
				if holds != (name == "check") {
					t.Errorf("the %s child holds the shadow: %t", name, holds)
				}
				// The check reaches the target too, and its sessions there are
				// bounded as every other child's are.
				if got := environmentMap(call.Env)[EnvDatabaseURL]; got != "postgres://app:secret@db.example/app?"+postgresBounds {
					t.Errorf("the %s child received %s=%q, want the target URL with its session bounds", name, EnvDatabaseURL, got)
				}
				for _, variable := range call.Env {
					if strings.HasPrefix(variable, EnvDriftAdviceNotAfter+"=") || strings.HasPrefix(variable, EnvDriftExclude+"=") {
						t.Errorf("the %s child holds %q", name, variable)
					}
				}
			}
			if strings.Contains(diagnostics.String(), testShadowPassword) {
				t.Fatalf("the Pod log carries the shadow's password: %s", diagnostics.String())
			}
		})
	}
}

// blockingCheck answers the status child from its script and holds the dry
// run until its context ends, as a replay that outlives its bound does.
type blockingCheck struct {
	status string
	calls  int
}

func (e *blockingCheck) Execute(ctx context.Context, _ CommandSpec, stdout, _ io.Writer) (int, error) {
	e.calls++
	if e.calls == 1 {
		_, _ = io.WriteString(stdout, e.status)
		return 0, nil
	}
	<-ctx.Done()
	return -1, ctx.Err()
}

// Every way the check ends without a report it can stand behind is a reason it
// was not checked, and the history read stands: the same history, the same
// exit status, no error.
func TestADriftCheckForTheReviewerNeverFailsTheRead(t *testing.T) {
	t.Parallel()
	later := time.Now().Add(time.Hour)
	movedStatus := `{"contract_version":2,"current_version":3,"total_migrations":4,"has_pending_changes":true}`
	// Somebody ran the pending migrations between the read and the dry run,
	// so Ptah found nothing to run and ran no check.
	caughtUpStatus := `{"contract_version":2,"current_version":4,"total_migrations":4,"has_pending_changes":false}`
	for _, row := range []struct {
		name     string
		notAfter string
		exclude  string
		check    *scriptedResponse
		want     DriftAdviceNotChecked
	}{
		{name: "a check that printed nothing", check: &scriptedResponse{exitCode: 2}, want: DriftAdviceFailed},
		{name: "a target the dry run could not open", want: DriftAdviceFailed, check: &scriptedResponse{exitCode: 2,
			stdout: `{"contract_version":2,"command":"migrations up","direction":"up","outcome":"failed","error":{"kind":"connection_refused","message":"m"}}`}},
		{name: "a drifted check that exited 0", check: &scriptedResponse{stdout: adviceDocument(driftedCheck, adviceStatus)}, want: DriftAdviceFailed},
		{name: "a clean check that exited 2", check: &scriptedResponse{stdout: adviceDocument(cleanCheck, adviceStatus), exitCode: 2}, want: DriftAdviceFailed},
		{name: "an unable check that exited 1", check: &scriptedResponse{stdout: adviceDocument(unableShadowCheck, adviceStatus), exitCode: 1},
			want: DriftAdviceFailed},
		{name: "a dry run that reported no check", want: DriftAdviceFailed, check: &scriptedResponse{
			stdout: `{"contract_version":2,"command":"migrations up","direction":"up","outcome":"dry-run","planned":[3,4],"status":` + adviceStatus + `}`}},
		{name: "a dry run with no history", want: DriftAdviceFailed, check: &scriptedResponse{
			stdout: `{"contract_version":2,"command":"migrations up","direction":"up","outcome":"dry-run","planned":[3,4],"drift_check":` + cleanCheck + `}`}},
		{name: "a history moved between the read and the dry run", check: &scriptedResponse{stdout: adviceDocument(cleanCheck, movedStatus)},
			want: DriftAdviceHistoryMoved},
		{name: "a history moved so far that nothing is left to run", want: DriftAdviceHistoryMoved, check: &scriptedResponse{
			stdout: `{"contract_version":2,"command":"migrations up","direction":"up","outcome":"up-to-date","status":` + caughtUpStatus + `}`}},
		{name: "a child that could not be started", check: &scriptedResponse{err: io.ErrUnexpectedEOF}, want: DriftAdviceFailed},
		{name: "an instant already past", notAfter: time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), want: DriftAdviceTimedOut},
		{name: "an instant that is no instant", notAfter: "soon", want: DriftAdviceFailed},
		{name: "an exclude list the API would not admit", exclude: "public.job_queue,public.job_queue", want: DriftAdviceFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operationID := "advice-not-checked-" + strings.ReplaceAll(row.name, " ", "-")
			responses := []scriptedResponse{{stdout: pendingHistory}}
			if row.check != nil {
				responses = append(responses, *row.check)
			}
			executor := &scriptedExecutor{t: t, responses: responses}
			environment := adviceEnvironment(t, operationID, later)
			if row.notAfter != "" {
				environment = append(environment, EnvDriftAdviceNotAfter+"="+row.notAfter)
			}
			if row.exclude != "" {
				environment = append(environment, EnvDriftExclude+"="+row.exclude)
			}
			result := Run(context.Background(), Config{Operation: OperationMigrationHistory, Environment: environment, Executor: executor})
			requireAdviceFrame(t, result, operationID)
			if result.DriftAdvice == nil || result.DriftAdvice.Check != nil || result.DriftAdvice.NotChecked != row.want {
				t.Fatalf("DriftAdvice = %+v, want not checked: %s", result.DriftAdvice, row.want)
			}
			if len(executor.calls) != len(responses) {
				t.Fatalf("the read ran %d children, want %d", len(executor.calls), len(responses))
			}
		})
	}
	t.Run("a check that outlived its bound", func(t *testing.T) {
		t.Parallel()
		executor := &blockingCheck{status: pendingHistory}
		started := time.Now()
		result := Run(context.Background(), Config{
			Operation:   OperationMigrationHistory,
			Environment: adviceEnvironment(t, "advice-timed-out", started.Add(200*time.Millisecond)),
			Executor:    executor,
		})
		requireAdviceFrame(t, result, "advice-timed-out")
		if result.DriftAdvice == nil || result.DriftAdvice.NotChecked != DriftAdviceTimedOut || executor.calls != 2 {
			t.Fatalf("DriftAdvice = %+v after %d children, want the dry run stopped at its bound", result.DriftAdvice, executor.calls)
		}
		if elapsed := time.Since(started); elapsed > 30*time.Second {
			t.Fatalf("the read took %s, want it over soon after the bound", elapsed)
		}
	})
}

// ptahCleanupGrace is devclean.CleanupGrace in the pinned Ptah, v0.44.0: how
// long Ptah keeps emptying the shadow after its context was canceled.
const ptahCleanupGrace = 30 * time.Second

// The stop delay outlasts Ptah's cleanup grace, with time left for Ptah to exit
// once the cleanup is over.
func TestTheDriftCheckStopDelayOutlastsPtahsCleanupGrace(t *testing.T) {
	t.Parallel()
	if margin := DriftAdviceStopDelay - ptahCleanupGrace; margin < 10*time.Second {
		t.Fatalf("DriftAdviceStopDelay = %s leaves %s past Ptah's %s cleanup grace, want at least 10s", DriftAdviceStopDelay, margin, ptahCleanupGrace)
	}
	if ChildStopDelay(DefaultTerminationGracePeriod) >= DriftAdviceStopDelay {
		t.Fatalf("the ordinary stop delay %s is no shorter than the check's %s", ChildStopDelay(DefaultTerminationGracePeriod), DriftAdviceStopDelay)
	}
}

// A check stopped at its bound is not killed at the Pod's ordinary stop delay:
// Ptah empties the shadow after SIGTERM, and a kill inside its cleanup grace
// leaves the replay there for the Apply's check to refuse. A Pod that is
// terminating stops the check within the ordinary delay, which is what the
// Pod's grace leaves room for. The child is real, since a signal is a property
// of a process.
func TestAStoppedDriftCheckForTheReviewerIsNotKilledBeforeItsStopDelay(t *testing.T) {
	t.Parallel()
	const ordinary, advisory = 100 * time.Millisecond, 2 * time.Second
	config := func(child testChild, environment []string) Config {
		return Config{
			Operation:            OperationMigrationHistory,
			Environment:          append(environment, child.spec.Env...),
			PtahBinary:           child.spec.Path,
			Executor:             OSExecutor{StopDelay: ordinary},
			DriftAdviceStopDelay: advisory,
		}
	}
	t.Run("at its bound", func(t *testing.T) {
		t.Parallel()
		child := newTestChild(t, childAdviceIgnoresTerm)
		notAfter := time.Now().Add(1500 * time.Millisecond)
		result := Run(context.Background(), config(child, adviceEnvironment(t, "advice-stop-delay", notAfter)))
		stopped := time.Since(notAfter)
		requireAdviceFrame(t, result, "advice-stop-delay")
		if result.DriftAdvice == nil || result.DriftAdvice.NotChecked != DriftAdviceTimedOut {
			t.Fatalf("DriftAdvice = %+v, want the check stopped at its bound", result.DriftAdvice)
		}
		if !child.sawTerm() {
			t.Fatal("the check never received SIGTERM, so it had no chance to empty the shadow")
		}
		if stopped < advisory {
			t.Fatalf("the check was killed %s after its bound, before its %s stop delay", stopped, advisory)
		}
		// The child sleeps a minute after SIGTERM, so a return well inside
		// that is a kill rather than a wait.
		if stopped > 30*time.Second {
			t.Fatalf("the check outlived its stop delay by %s", stopped-advisory)
		}
	})
	t.Run("in a Pod that is terminating", func(t *testing.T) {
		t.Parallel()
		child := newTestChild(t, childAdviceIgnoresTerm)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		canceled := make(chan time.Time, 1)
		go func() {
			// Only the dry run writes the file, so the cancel reaches it and
			// not the status child.
			for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(child.ready); err == nil {
					break
				}
			}
			canceled <- time.Now()
			cancel()
		}()
		result := Run(ctx, config(child, adviceEnvironment(t, "advice-pod-stopped", time.Now().Add(time.Hour))))
		stopped := time.Since(<-canceled)
		if !child.sawTerm() {
			t.Fatal("the check never received SIGTERM before the kill")
		}
		if result.DriftAdvice == nil || result.DriftAdvice.NotChecked != DriftAdviceFailed {
			t.Fatalf("DriftAdvice = %+v, want a check that did not finish", result.DriftAdvice)
		}
		if stopped < ordinary || stopped >= advisory {
			t.Fatalf("the check was killed %s after the Pod's stop, want the ordinary %s delay and not the %s one", stopped, ordinary, advisory)
		}
	})
	t.Run("in a Pod that starts terminating while the check stops", func(t *testing.T) {
		t.Parallel()
		// A delay long enough that what is left of it after the cancel cannot
		// pass for the ordinary one.
		const advisory = 10 * time.Second
		child := newTestChild(t, childAdviceIgnoresTerm)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		notAfter := time.Now().Add(1500 * time.Millisecond)
		canceled := make(chan time.Time, 1)
		go func() {
			// The child notes SIGTERM at the bound; the Pod starts terminating
			// after that.
			child.awaitTerm()
			canceled <- time.Now()
			cancel()
		}()
		late := config(child, adviceEnvironment(t, "advice-pod-stopped-late", notAfter))
		late.DriftAdviceStopDelay = advisory
		result := Run(ctx, late)
		stopped := time.Since(<-canceled)
		if !child.sawTerm() {
			t.Fatal("the check never received SIGTERM at its bound")
		}
		if result.DriftAdvice == nil || result.DriftAdvice.Check != nil {
			t.Fatalf("DriftAdvice = %+v, want a check that did not finish", result.DriftAdvice)
		}
		if stopped < ordinary || stopped >= advisory/2 {
			t.Fatalf("the check was killed %s after the Pod's stop, want the ordinary %s delay and not what is left of the %s one",
				stopped, ordinary, advisory)
		}
	})
}

// The check runs only where its answer can reach a plan, and only when the
// Job asked for it: a read with no shadow, a history with nothing to run and
// a Job that did not ask start no second child and carry no advice.
func TestADriftCheckForTheReviewerRunsOnlyWhereItCanReachAPlan(t *testing.T) {
	t.Parallel()
	later := time.Now().Add(time.Hour)
	upToDate := `{"contract_version":2,"command":"migrations status","current_version":4,"total_migrations":4,` +
		`"has_pending_changes":false,"pending_migrations":[]}`
	for _, row := range []struct {
		name        string
		status      string
		environment func(t *testing.T, operationID string) []string
	}{
		{name: "no shadow", status: pendingHistory, environment: func(_ *testing.T, operationID string) []string {
			return withRunnerProtocol(append(migrationEnvironment(operationID),
				EnvDriftAdviceNotAfter+"="+later.UTC().Format(time.RFC3339Nano)))
		}},
		{name: "nothing to run", status: upToDate, environment: func(t *testing.T, operationID string) []string {
			return adviceEnvironment(t, operationID, later)
		}},
		{name: "not asked", status: pendingHistory, environment: func(t *testing.T, operationID string) []string {
			return withRunnerProtocol(append(migrationEnvironment(operationID),
				EnvShadowDatabaseURLFile+"="+writeCredential(t, testShadowURL)))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operationID := "advice-skipped-" + strings.ReplaceAll(row.name, " ", "-")
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: row.status}}}
			result := Run(context.Background(), Config{
				Operation: OperationMigrationHistory, Environment: row.environment(t, operationID), Executor: executor,
			})
			if result.Error != nil || result.MigrationHistory == nil || result.DriftAdvice != nil || len(executor.calls) != 1 {
				t.Fatalf("Run() = %#v after %d children, want the history alone", result, len(executor.calls))
			}
		})
	}
}

// Only a history read is asked for the check: any other operation whose Job
// names the instant is refused before its child.
func TestOnlyAHistoryReadRunsTheDriftCheckForTheReviewer(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	notAfter := EnvDriftAdviceNotAfter + "=" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	for _, row := range []struct {
		operation   Operation
		environment []string
	}{
		{operation: OperationMigrationApply, environment: driftApplyEnvironment(t, "advice-on-apply", testShadowURL, expected)},
		{operation: OperationObserve, environment: withRunnerProtocol(databaseEnvironment("advice-on-observe"))},
	} {
		t.Run(string(row.operation), func(t *testing.T) {
			t.Parallel()
			executor := &scriptedExecutor{t: t}
			result := Run(context.Background(), Config{
				Operation: row.operation, Environment: append(row.environment, notAfter), Executor: executor,
			})
			if result.Error == nil || result.Error.Code != "invalid_configuration" || len(executor.calls) != 0 || result.MutationStarted {
				t.Fatalf("Run() = %#v after %d children, want invalid_configuration before any child", result, len(executor.calls))
			}
		})
	}
}

// The frame holds the advice to the read it came from: a successful history
// read that holds a shadow, with exactly one of a valid check and a reason
// this runner knows.
func TestAFrameHoldsItsDriftAdviceToTheReadAroundIt(t *testing.T) {
	t.Parallel()
	base := func() Result {
		return Result{
			ProtocolVersion: ProtocolVersion, Operation: OperationMigrationHistory, OperationID: "advice-frame",
			CoordinationDigest: testCoordinationDigest(), TargetIdentityDigest: "sha256:" + strings.Repeat("6", 64),
			ShadowIdentityDigest: "sha256:" + strings.Repeat("5", 64),
			MigrationHistory:     &dataplane.MigrationStatusReport{ContractVersion: 2, CurrentVersion: 2, TotalMigrations: 4, PendingMigrations: []int64{3, 4}},
			DriftAdvice:          &DriftAdvice{Check: &dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftDrifted, Findings: 1}},
		}
	}
	for _, reason := range []DriftAdviceNotChecked{DriftAdviceTimedOut, DriftAdviceFailed, DriftAdviceHistoryMoved} {
		result := base()
		result.DriftAdvice = &DriftAdvice{NotChecked: reason}
		if _, err := ParseResultFor(mustFrame(t, result), OperationMigrationHistory, "advice-frame"); err != nil {
			t.Fatalf("the frame of advice not checked (%s) was refused: %v", reason, err)
		}
	}
	if _, err := ParseResultFor(mustFrame(t, base()), OperationMigrationHistory, "advice-frame"); err != nil {
		t.Fatalf("the frame of a drifted check was refused: %v", err)
	}
	for _, row := range []struct {
		name string
		edit func(*Result)
	}{
		{name: "advice on an Apply", edit: func(r *Result) {
			r.Operation, r.MigrationHistory, r.MutationStarted = OperationMigrationApply, nil, true
			r.MigrationRun = &dataplane.MigrationRunReport{ContractVersion: 2, Direction: "up", Outcome: dataplane.MigrationOutcomeUpToDate}
		}},
		{name: "advice beside a failed read", edit: func(r *Result) {
			r.MigrationHistory, r.ChildExitCode, r.Error = nil, 1, &ResultError{Code: "child_exit", Message: "exit status 1"}
		}},
		{name: "advice from a read with no shadow", edit: func(r *Result) { r.ShadowIdentityDigest = "" }},
		{name: "a check and a reason", edit: func(r *Result) { r.DriftAdvice.NotChecked = DriftAdviceFailed }},
		{name: "neither a check nor a reason", edit: func(r *Result) { r.DriftAdvice.Check = nil }},
		{name: "a reason nobody knows", edit: func(r *Result) { r.DriftAdvice = &DriftAdvice{NotChecked: "busy"} }},
		{name: "a drifted check with no finding", edit: func(r *Result) { r.DriftAdvice.Check.Findings = 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			result := base()
			row.edit(&result)
			if _, err := MarshalFrame(result); err == nil {
				t.Fatalf("MarshalFrame() framed a result with %s", row.name)
			}
			payload, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseResult(foreignFrame(payload)); err == nil {
				t.Fatalf("a frame with %s was accepted", row.name)
			}
		})
	}
}
