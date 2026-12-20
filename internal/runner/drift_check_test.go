package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

const (
	// testShadowURL is a shadow database on its own server, and its password
	// is what no frame may carry.
	testShadowURL      = "postgres://shadow:shadow-secret@shadow.example/app_shadow"
	testShadowPassword = "shadow-secret"
	// driftMessage stands for what Ptah says about the shadow or a finding,
	// which can name a host, a user or an object, and stays out of the frame.
	driftMessage = "CHECK-TEXT shadow.example refused user shadow"
)

func shadowDigest(t *testing.T, url string) string {
	t.Helper()
	digest, err := TargetIdentityDigest(url)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// driftApplyEnvironment is a migration Apply whose plan bound the shadow at
// expected, with the Secret's URL in the file the Job names, as the builder
// mounts it.
func driftApplyEnvironment(t *testing.T, operationID, shadowURL, expected string) []string {
	t.Helper()
	environment := migrationApplyEnvironment(t, operationID)
	if shadowURL != "" {
		environment = append(environment, EnvShadowDatabaseURLFile+"="+writeCredential(t, shadowURL))
	}
	if expected != "" {
		environment = append(environment, envExpectedShadowDigest+"="+expected)
	}
	return withRunnerProtocol(environment)
}

// refusedRunDocument is a run the drift check stopped, as Ptah v0.28.0 writes
// one: failed, the selection planned, nothing applied, the history read after.
func refusedRunDocument(check string) string {
	return `{"contract_version":2,"command":"migrations up","direction":"up","outcome":"failed","planned":[3,4],` +
		`"error":{"message":"` + driftMessage + `"},"drift_check":` + check + `,` +
		`"status":{"contract_version":2,"current_version":2,"total_migrations":4,"has_pending_changes":true}}`
}

const (
	driftedCheck = `{"outcome":"drifted","replayed":[1,2],"replayed_keys":["1","2"],"findings":[` +
		`{"kind":"extra_column","table":"widgets","column":"note","message":"` + driftMessage + `"},` +
		`{"kind":"extra_table","object":"audit_trail","message":"` + driftMessage + `"}]}`
	unableShadowCheck = `{"outcome":"unable","stage":"claim","reason":"not_clean","message":"` + driftMessage + `"}`
	cleanCheck        = `{"outcome":"clean","replayed":[1,2],"replayed_keys":["1","2"]}`
)

func appliedCheckedDocument(check string) string {
	document := `{"contract_version":2,"command":"migrations up","direction":"up","outcome":"applied","planned":[3,4],"applied":[3,4],`
	if check != "" {
		document += `"drift_check":` + check + `,`
	}
	return document + `"status":{"contract_version":2,"current_version":4,"total_migrations":4,"has_pending_changes":false}}`
}

// An Apply whose plan bound a shadow runs `migrations up --check-drift`, hands
// the shadow's URL to that child alone in its environment, and frames what the
// check concluded as outcome, codes and a count: Ptah's sentences, the objects
// it names and the shadow's password stay out of the frame.
func TestAMigrationApplyBoundToAShadowRunsTheDriftCheck(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	for _, row := range []struct {
		name     string
		document string
		exitCode int
		want     dataplane.MigrationDriftSummary
	}{
		{name: "drifted", document: refusedRunDocument(driftedCheck), exitCode: 1,
			want: dataplane.MigrationDriftSummary{Outcome: "drifted", Findings: 2, Replayed: 2}},
		{name: "unable", document: refusedRunDocument(unableShadowCheck), exitCode: 2,
			want: dataplane.MigrationDriftSummary{Outcome: "unable", Stage: "claim", Reason: "not_clean"}},
		{name: "clean", document: appliedCheckedDocument(cleanCheck),
			want: dataplane.MigrationDriftSummary{Outcome: "clean", Replayed: 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: row.document, exitCode: row.exitCode}}}
			operationID := "drift-apply-" + row.name
			result := Run(context.Background(), Config{
				Operation:   OperationMigrationApply,
				Environment: driftApplyEnvironment(t, operationID, testShadowURL, expected),
				Executor:    executor,
			})
			if len(executor.calls) != 1 {
				t.Fatalf("the child ran %d times, want once", len(executor.calls))
			}
			call := executor.calls[0]
			if !slices.Contains(call.Args, "--check-drift") {
				t.Fatalf("the Apply was not asked for the check: %q", call.Args)
			}
			if !slices.Contains(call.Env, EnvShadowDatabaseURL+"="+testShadowURL) {
				t.Fatal("the child was not given the shadow database")
			}
			for _, argument := range call.Args {
				if strings.Contains(argument, testShadowPassword) || strings.Contains(argument, "shadow.example") {
					t.Fatalf("the shadow database reached the command line: %q", call.Args)
				}
			}
			if result.ShadowIdentityDigest != expected {
				t.Fatalf("ShadowIdentityDigest = %q, want %q", result.ShadowIdentityDigest, expected)
			}
			if result.MigrationRun == nil || result.MigrationRun.DriftCheck != nil ||
				result.MigrationRun.DriftSummary == nil || !reflect.DeepEqual(*result.MigrationRun.DriftSummary, row.want) {
				t.Fatalf("the run frames drift check %#v, want summary %+v and none of Ptah's text", result.MigrationRun, row.want)
			}
			if result.Uncertain {
				t.Fatal("a run the database accounted for is framed as uncertain")
			}
			frame, err := MarshalFrame(result)
			if err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
			for _, leaked := range []string{"CHECK-TEXT", testShadowPassword, "shadow.example", "audit_trail", "widgets"} {
				if bytes.Contains(frame, []byte(leaked)) {
					t.Fatalf("the frame carries %q: %s", leaked, frame)
				}
			}
			parsed, err := ParseResultFor(frame, OperationMigrationApply, operationID)
			if err != nil {
				t.Fatalf("ParseResultFor() error = %v", err)
			}
			if parsed.MigrationRun == nil || parsed.MigrationRun.DriftSummary == nil || !reflect.DeepEqual(*parsed.MigrationRun.DriftSummary, row.want) {
				t.Fatalf("the manager parsed %#v, want summary %+v", parsed.MigrationRun, row.want)
			}
		})
	}
}

// The target's server and database under a login and session of the shadow's
// own: the target's identity differs from either, and Ptah refuses both as the
// target's realm. testShadowPassword stands in for the shadow's password.
const (
	targetAsAnotherUser          = "postgres://shadow:shadow-secret@db.example:5432/app"
	targetUnderAnotherSearchPath = "postgres://app:shadow-secret@DB.example/app?options=-csearch_path%3Dshadow"
)

// An Apply whose shadow is not the one its plan bound is refused before its
// child, the way one on a moved target is: a shadow the plan did not name, a
// plan shadow the Job does not hold, a shadow that is the target under another
// password, user or search_path, and a URL the runner cannot derive an
// identity from. None of the refusals names the URL.
func TestAMigrationApplyRefusesAShadowItsPlanDidNotBindBeforeItsChild(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	const otherShadow = "postgres://shadow:shadow-secret@elsewhere.example/app_shadow"
	for _, row := range []struct {
		name, url, expected, code string
	}{
		{name: "another shadow", url: otherShadow, expected: expected, code: "shadow_binding_mismatch"},
		{name: "a shadow the plan does not bind", url: testShadowURL, code: "shadow_binding_mismatch"},
		{name: "no shadow for a plan that binds one", expected: expected, code: "missing_shadow"},
		{name: "a binding that is not a digest", url: testShadowURL, expected: "sha256:short", code: "missing_shadow_binding"},
		{name: "the target under another password", url: "postgres://app:shadow-secret@db.example/app", expected: expected, code: "shadow_is_target"},
		{name: "the target under another user", url: targetAsAnotherUser, expected: expected, code: "shadow_is_target"},
		{name: "the target under another search_path", url: targetUnderAnotherSearchPath, expected: expected, code: "shadow_is_target"},
		{name: "a URL with no identity", url: "docker://postgres/18?password=shadow-secret", expected: expected, code: "invalid_shadow"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			executor := &scriptedExecutor{t: t}
			operationID := "drift-refused-" + strings.ReplaceAll(row.name, " ", "-")
			result := Run(context.Background(), Config{
				Operation:   OperationMigrationApply,
				Environment: driftApplyEnvironment(t, operationID, row.url, row.expected),
				Executor:    executor,
			})
			if result.Error == nil || result.Error.Code != row.code {
				t.Fatalf("error = %#v, want %s", result.Error, row.code)
			}
			if len(executor.calls) != 0 || result.ChildExitCode != -1 || result.MutationStarted || result.Uncertain {
				t.Fatalf("the child ran or the refusal claims a mutation: calls=%d %#v", len(executor.calls), result)
			}
			frame, err := MarshalFrame(result)
			if err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
			if bytes.Contains(frame, []byte(testShadowPassword)) || bytes.Contains(frame, []byte("example")) {
				t.Fatalf("the refusal carries the shadow URL: %s", frame)
			}
			if _, err := ParseResultFor(frame, OperationMigrationApply, operationID); err != nil {
				t.Fatalf("ParseResultFor() error = %v", err)
			}
		})
	}
}

// The history read reports the shadow's identity for the plan to bind, and its
// child, `migrations status`, is given neither the shadow nor the check.
func TestAMigrationHistoryReportsTheShadowIdentityAndHidesTheShadow(t *testing.T) {
	t.Parallel()
	document := `{"contract_version":2,"command":"migrations status","current_version":2,"total_migrations":4,"has_pending_changes":true,"pending_migrations":[3,4]}`
	executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: document}}}
	environment := append(migrationEnvironment("drift-history"), EnvShadowDatabaseURLFile+"="+writeCredential(t, testShadowURL))
	result := Run(context.Background(), Config{
		Operation:   OperationMigrationHistory,
		Environment: withRunnerProtocol(environment),
		Executor:    executor,
	})
	if result.Error != nil || result.MigrationHistory == nil {
		t.Fatalf("Run() = %#v, want the history", result)
	}
	if want := shadowDigest(t, testShadowURL); result.ShadowIdentityDigest != want {
		t.Fatalf("ShadowIdentityDigest = %q, want %q", result.ShadowIdentityDigest, want)
	}
	call := executor.calls[0]
	if slices.Contains(call.Args, "--check-drift") {
		t.Fatalf("the history read was asked for a drift check: %q", call.Args)
	}
	for _, variable := range call.Env {
		if strings.HasPrefix(variable, EnvShadowDatabaseURL+"=") || strings.Contains(variable, testShadowPassword) {
			t.Fatalf("the history read's child holds the shadow database: %q", variable)
		}
	}
	frame, err := MarshalFrame(result)
	if err != nil {
		t.Fatalf("MarshalFrame() error = %v", err)
	}
	if _, err := ParseResultFor(frame, OperationMigrationHistory, "drift-history"); err != nil {
		t.Fatalf("ParseResultFor() error = %v", err)
	}
}

// A shadow file the Job names and nobody wrote, which is what a
// SecretProviderClass that does not write the object leaves, is a history
// read with no shadow: it reports none, and the manager refuses the read for a
// policy that asks for a check (missing_shadow). An Apply whose plan binds the
// shadow is refused before its child.
func TestAShadowFileNobodyWroteIsNoShadow(t *testing.T) {
	t.Parallel()
	absent := filepath.Join(t.TempDir(), "url")

	document := `{"contract_version":2,"command":"migrations status","current_version":2,"total_migrations":4,"has_pending_changes":true,"pending_migrations":[3,4]}`
	executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: document}}}
	history := Run(context.Background(), Config{
		Operation:   OperationMigrationHistory,
		Environment: withRunnerProtocol(append(migrationEnvironment("drift-history-absent"), EnvShadowDatabaseURLFile+"="+absent)),
		Executor:    executor,
	})
	if history.Error != nil || history.MigrationHistory == nil {
		t.Fatalf("Run() = %#v, want the history", history)
	}
	if history.ShadowIdentityDigest != "" {
		t.Fatalf("ShadowIdentityDigest = %q for a file nobody wrote, want none", history.ShadowIdentityDigest)
	}

	apply := &scriptedExecutor{t: t}
	environment := append(migrationApplyEnvironment(t, "drift-apply-absent"),
		EnvShadowDatabaseURLFile+"="+absent, envExpectedShadowDigest+"="+shadowDigest(t, testShadowURL))
	result := Run(context.Background(), Config{
		Operation: OperationMigrationApply, Environment: withRunnerProtocol(environment), Executor: apply,
	})
	if result.Error == nil || result.Error.Code != "missing_shadow" || len(apply.calls) != 0 || result.MutationStarted {
		t.Fatalf("Run() = %#v after %d calls, want missing_shadow before the child", result.Error, len(apply.calls))
	}
}

// The history read refuses the shadow the Apply would refuse, before a plan
// binds it and a person approves the plan: one that is the target under a
// login or session of its own, and one with no identity. Another database on
// the target's server is a shadow of its own, and is read.
func TestAMigrationHistoryRefusesAShadowThatIsTheTarget(t *testing.T) {
	t.Parallel()
	document := `{"contract_version":2,"command":"migrations status","current_version":2,"total_migrations":4,"has_pending_changes":true,"pending_migrations":[3,4]}`
	for _, row := range []struct {
		name, url, code string
	}{
		{name: "the target under another user", url: targetAsAnotherUser, code: "shadow_is_target"},
		{name: "the target under another search_path", url: targetUnderAnotherSearchPath, code: "shadow_is_target"},
		{name: "a URL with no identity", url: "docker://postgres/18?password=shadow-secret", code: "invalid_shadow"},
		{name: "another database on the target's server", url: "postgres://shadow:shadow-secret@db.example/app_shadow"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: document}}}
			operationID := "drift-history-" + strings.ReplaceAll(strings.ReplaceAll(row.name, " ", "-"), "'", "")
			environment := append(migrationEnvironment(operationID), EnvShadowDatabaseURLFile+"="+writeCredential(t, row.url))
			result := Run(context.Background(), Config{
				Operation:   OperationMigrationHistory,
				Environment: withRunnerProtocol(environment),
				Executor:    executor,
			})
			if row.code == "" {
				if result.Error != nil || result.ShadowIdentityDigest != shadowDigest(t, row.url) {
					t.Fatalf("Run() = %#v, want the history and the shadow's identity", result)
				}
				return
			}
			if result.Error == nil || result.Error.Code != row.code {
				t.Fatalf("error = %#v, want %s", result.Error, row.code)
			}
			if len(executor.calls) != 0 || result.ShadowIdentityDigest != "" {
				t.Fatalf("the refused read ran or named the shadow: calls=%d %#v", len(executor.calls), result)
			}
			frame, err := MarshalFrame(result)
			if err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
			if bytes.Contains(frame, []byte(testShadowPassword)) || bytes.Contains(frame, []byte("example")) {
				t.Fatalf("the refusal carries the shadow URL: %s", frame)
			}
			if _, err := ParseResultFor(frame, OperationMigrationHistory, operationID); err != nil {
				t.Fatalf("ParseResultFor() error = %v", err)
			}
		})
	}
}

// A shadow reaches no operation but the two that bind it.
func TestOnlyTheMigrationOperationsReadAShadow(t *testing.T) {
	t.Parallel()
	executor := &scriptedExecutor{t: t}
	result := Run(context.Background(), Config{
		Operation:   OperationObserve,
		Environment: withRunnerProtocol(append(databaseEnvironment("drift-observe"), EnvShadowDatabaseURL+"="+testShadowURL)),
		Executor:    executor,
	})
	if result.Error == nil || result.Error.Code != "invalid_configuration" || len(executor.calls) != 0 {
		t.Fatalf("an Observe holding a shadow ran: calls=%d error=%#v", len(executor.calls), result.Error)
	}
}

// What a run says about the check has to answer what the runner asked. A run
// asked for a check that reports none and ran migrations, or one asked for
// none that reports one, is no account of whether the check stood in front of
// the migrations, so it reaches the frame as no report and the mutation stays
// uncertain. A run asked for the check that stopped before it, as the
// expected-sequence guard does, ran nothing and is read as the failure it is.
func TestADriftCheckAnswersWhatTheRunnerAsked(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	sequenceRefusal := `{"contract_version":2,"command":"migrations up","direction":"up","outcome":"failed","planned":[3,4,5],` +
		`"error":{"message":"selected sequence differs"},` +
		`"status":{"contract_version":2,"current_version":2,"total_migrations":5,"has_pending_changes":true}}`
	for _, row := range []struct {
		name        string
		document    string
		exitCode    int
		shadow      bool
		wantRefused bool
	}{
		{name: "asked, none reported, migrations ran", document: appliedCheckedDocument(""), shadow: true, wantRefused: true},
		{name: "not asked, one reported", document: appliedCheckedDocument(cleanCheck), wantRefused: true},
		{name: "asked, stopped by the sequence guard before it", document: sequenceRefusal, exitCode: 1, shadow: true},
		// The decoder takes it, since it is how a dry run the check stopped
		// reports; the Apply is no dry run.
		{name: "asked, stopped by the check, and reported as a dry run", shadow: true, exitCode: 1, wantRefused: true,
			document: strings.Replace(refusedRunDocument(driftedCheck), `"outcome":"failed"`, `"outcome":"dry-run"`, 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url, digest := "", ""
			if row.shadow {
				url, digest = testShadowURL, expected
			}
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: row.document, exitCode: row.exitCode}}}
			result := Run(context.Background(), Config{
				Operation:   OperationMigrationApply,
				Environment: driftApplyEnvironment(t, "drift-answer", url, digest),
				Executor:    executor,
			})
			if row.wantRefused {
				if result.Error == nil || result.Error.Code != "invalid_migration_run_output" || result.MigrationRun != nil ||
					!result.MutationStarted || !result.Uncertain {
					t.Fatalf("Run() = %#v, want no report and an uncertain mutation", result)
				}
				return
			}
			if result.MigrationRun == nil || result.MigrationRun.DriftSummary != nil || result.Uncertain {
				t.Fatalf("Run() = %#v, want the failed run with no drift summary", result)
			}
		})
	}
}

// The frame is held to the same account: Ptah's own drift check never crosses
// it, a summary comes only from an Apply that held a shadow, a refusing one
// only beside a run that ran nothing, and a shadow identity only from the two
// operations that read one.
func TestAFrameHoldsItsDriftCheckToTheRunAroundIt(t *testing.T) {
	t.Parallel()
	shadow := "sha256:" + strings.Repeat("5", 64)
	base := func() Result {
		result := Result{
			ProtocolVersion: ProtocolVersion, Operation: OperationMigrationApply, OperationID: "drift-frame",
			ChildExitCode: 1, CoordinationDigest: testCoordinationDigest(), TargetIdentityDigest: "sha256:" + strings.Repeat("6", 64),
			ShadowIdentityDigest: shadow, MutationStarted: true,
			Error: &ResultError{Code: "child_exit", Message: "exit status 1"},
			MigrationRun: &dataplane.MigrationRunReport{
				ContractVersion: 2, Direction: "up", Outcome: dataplane.MigrationOutcomeFailed, Planned: []int64{3},
				DriftSummary: &dataplane.MigrationDriftSummary{Outcome: dataplane.MigrationDriftDrifted, Findings: 1},
			},
		}
		return result
	}
	if _, err := ParseResultFor(mustFrame(t, base()), OperationMigrationApply, "drift-frame"); err != nil {
		t.Fatalf("the frame of a drifted refusal was refused: %v", err)
	}
	for _, row := range []struct {
		name string
		edit func(*Result)
	}{
		{name: "Ptah's drift check", edit: func(r *Result) {
			r.MigrationRun.DriftCheck = &dataplane.MigrationDriftCheck{Outcome: "drifted", Message: driftMessage}
		}},
		{name: "a summary with no shadow", edit: func(r *Result) { r.ShadowIdentityDigest = "" }},
		{name: "a refusal beside applied migrations", edit: func(r *Result) {
			r.MigrationRun.Outcome, r.MigrationRun.Applied = dataplane.MigrationOutcomePartial, []int64{3}
		}},
		{name: "a drifted summary with no finding", edit: func(r *Result) { r.MigrationRun.DriftSummary.Findings = 0 }},
		{name: "a negative finding count", edit: func(r *Result) { r.MigrationRun.DriftSummary.Findings = -1 }},
		{name: "more findings than a schema has objects", edit: func(r *Result) { r.MigrationRun.DriftSummary.Findings = 1<<20 + 1 }},
		{name: "a shadow identity that is not a digest", edit: func(r *Result) { r.ShadowIdentityDigest = "sha256:short" }},
		{name: "a shadow identity on a Resolve", edit: func(r *Result) {
			r.Operation, r.MigrationRun, r.MutationStarted, r.CoordinationDigest, r.TargetIdentityDigest = OperationResolve, nil, false, "", ""
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			result := base()
			row.edit(&result)
			// MarshalFrame refuses each of these too, so the frame is built
			// the way a runner that wrote one would build it.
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

func mustFrame(t *testing.T, result Result) []byte {
	t.Helper()
	frame, err := MarshalFrame(result)
	if err != nil {
		t.Fatalf("MarshalFrame() error = %v", err)
	}
	return frame
}

// The Apply's run is asked for the check by the argument alone, and only when
// the plan bound a shadow. A history read's status command never is: the
// check it runs for the reviewer is a child of its own.
func TestOnlyAnApplyWithAShadowBindingIsAskedForTheCheck(t *testing.T) {
	t.Parallel()
	inputs := Inputs{MigrationsDir: "/source/migrations", ExpectedSequencePath: "/work/sequence.json"}
	for _, row := range []struct {
		operation Operation
		shadow    string
		want      bool
	}{
		{operation: OperationMigrationApply, shadow: "sha256:" + strings.Repeat("5", 64), want: true},
		{operation: OperationMigrationApply},
		{operation: OperationMigrationHistory, shadow: "sha256:" + strings.Repeat("5", 64)},
	} {
		in := inputs
		in.ExpectedShadowDigest = row.shadow
		spec, err := BuildCommand("/ptah", row.operation, in)
		if err != nil {
			t.Fatalf("BuildCommand(%s) error = %v", row.operation, err)
		}
		if got := slices.Contains(spec.Args, "--check-drift"); got != row.want {
			t.Errorf("BuildCommand(%s, shadow %t) asks for the check: %t, want %t", row.operation, row.shadow != "", got, row.want)
		}
	}
	child := childEnvironment([]string{
		EnvShadowDatabaseURL + "=" + testShadowURL, "PTAH_CHECK_DRIFT=true", "PTAH_DRIFT_EXCLUDE=public.audit",
		envExpectedShadowDigest + "=sha256:x", "PTAH_DB_URL=postgres://app:secret@db.example/app",
	})
	if !slices.Equal(child, []string{"PTAH_DB_URL=postgres://app:secret@db.example/app?" + postgresBounds}) {
		t.Fatalf("childEnvironment() = %q, want the shadow and the check's variables removed", child)
	}
}

// The shadow's URL and its password are redacted wherever the runner prints.
func TestTheShadowDatabaseIsRedacted(t *testing.T) {
	t.Parallel()
	redactor := NewRedactor([]string{EnvShadowDatabaseURL + "=" + testShadowURL})
	got := redactor.Redact("dial " + testShadowURL + " as shadow with " + testShadowPassword)
	if strings.Contains(got, testShadowPassword) || strings.Contains(got, testShadowURL) {
		t.Fatalf("Redact() = %q, want the shadow URL and its password redacted", got)
	}
}

// What Ptah v0.28.0 printed for a target holding a column nobody migrated, for
// a shadow holding a table, and for an exclude selector deeper than the URL's
// scope (see internal/dataplane/testdata): the first line of Ptah's error
// reaches the Pod log, where the manager's message points, and nothing Ptah
// named reaches the frame.
func TestPtahsDriftSentenceReachesThePodLogAndNotTheFrame(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	for _, row := range []struct {
		document, logged, named string
		exitCode                int
		want                    dataplane.MigrationDriftSummary
	}{
		{
			document: "migrations-up-drifted-postgres.json", exitCode: 1,
			logged: "ptah-runner: ptah reported: the database schema differs from the schema its 2 applied migrations produce, " +
				"in 1 place, so no pending migration was run; first: extra column e2e_migration_widgets.nickname\n",
			named: "nickname", want: dataplane.MigrationDriftSummary{Outcome: "drifted", Findings: 1, Replayed: 2},
		},
		{
			document: "migrations-up-drift-shadow-not-empty-postgres.json", exitCode: 2,
			logged: "ptah-runner: ptah reported: the drift check could not compare the database with its applied history, " +
				"so no pending migration was run: applied history shadow check failed: connected database is not clean: " +
				"found table \"left_behind\" in schema \"public\"",
			named: "left_behind", want: dataplane.MigrationDriftSummary{Outcome: "unable", Stage: "claim", Reason: "not_clean", Replayed: 2},
		},
		{
			document: "migrations-up-drift-exclude-refused-postgres.json", exitCode: 2,
			logged: "ptah-runner: ptah reported: the drift check could not compare the database with its applied history, " +
				"so no pending migration was run: applied history shadow check failed: select the objects to compare: " +
				"apply exclude selectors to current schema: too many parts in pattern \"public.e2e_migration_widgets.nickname.extra\"",
			named: "nickname.extra", want: dataplane.MigrationDriftSummary{Outcome: "unable", Stage: "scope", Reason: "scope_error", Replayed: 2},
		},
	} {
		t.Run(row.document, func(t *testing.T) {
			t.Parallel()
			document, err := os.ReadFile(filepath.Join("..", "dataplane", "testdata", row.document))
			if err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: string(document), exitCode: row.exitCode}}}
			result := Run(context.Background(), Config{
				Operation:   OperationMigrationApply,
				Environment: driftApplyEnvironment(t, "drift-sentence", testShadowURL, expected),
				Executor:    executor,
				Diagnostics: &log,
			})
			if !strings.Contains(log.String(), row.logged) {
				t.Fatalf("the Pod log reads %q, want Ptah's sentence %q", log.String(), row.logged)
			}
			if result.MigrationRun == nil || result.MigrationRun.DriftSummary == nil || !reflect.DeepEqual(*result.MigrationRun.DriftSummary, row.want) {
				t.Fatalf("the run frames %#v, want summary %+v", result.MigrationRun, row.want)
			}
			frame, err := MarshalFrame(result)
			if err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
			if bytes.Contains(frame, []byte(row.named)) {
				t.Fatalf("the frame carries %q, which Ptah named: %s", row.named, frame)
			}
		})
	}
}

// What a drift check leaves out reaches the checked Apply as one
// --drift-exclude= argument per selector, right after --check-drift and as a
// set, sorted, so two orders of one list run one command line. A selector
// that starts with a dash is the flag's value and never a flag of its own, and
// the variable that carried the list reaches no child.
func TestADriftCheckPassesItsExcludeListAsArguments(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	want := []string{"--check-drift", "--drift-exclude=-leading-dash", "--drift-exclude=legacy,archive", "--drift-exclude=public.job_queue"}
	for _, encoded := range []string{
		`public.job_queue,"legacy,archive",-leading-dash`,
		`-leading-dash,"legacy,archive",public.job_queue`,
	} {
		executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: appliedCheckedDocument(cleanCheck)}}}
		result := Run(context.Background(), Config{
			Operation:   OperationMigrationApply,
			Environment: append(driftApplyEnvironment(t, "drift-exclude", testShadowURL, expected), EnvDriftExclude+"="+encoded),
			Executor:    executor,
		})
		if result.Error != nil || len(executor.calls) != 1 {
			t.Fatalf("Run() with %s = %#v after %d calls, want one checked Apply", encoded, result.Error, len(executor.calls))
		}
		call := executor.calls[0]
		start := slices.Index(call.Args, "--check-drift")
		if start < 0 || len(call.Args) < start+len(want) || !slices.Equal(call.Args[start:start+len(want)], want) {
			t.Fatalf("the Apply with %s ran %q, want %q in a row", encoded, call.Args, want)
		}
		var passed int
		for _, argument := range call.Args {
			if strings.HasPrefix(argument, "--drift-exclude") {
				passed++
			}
		}
		if passed != len(want)-1 {
			t.Fatalf("the Apply with %s passed %d --drift-exclude arguments, want %d: %q", encoded, passed, len(want)-1, call.Args)
		}
		for _, variable := range call.Env {
			if strings.HasPrefix(variable, EnvDriftExclude+"=") {
				t.Fatalf("the child holds the exclude list as %q", variable)
			}
		}
	}
}

// An exclude list is refused before any child where Ptah could not use it, or
// would read it otherwise than the API admitted: on a command that runs no
// check, in an encoding that is not one record, with a selector the API would
// have refused, and with one that would put a credential on the command line.
func TestAnExcludeListIsRefusedBeforeItsChild(t *testing.T) {
	t.Parallel()
	expected := shadowDigest(t, testShadowURL)
	for _, row := range []struct {
		name        string
		operation   Operation
		environment func(t *testing.T, operationID string) []string
		exclude     string
		code        string
	}{
		{name: "on a history read", operation: OperationMigrationHistory, exclude: "public.job_queue", code: "invalid_input",
			environment: func(t *testing.T, operationID string) []string {
				return withRunnerProtocol(append(migrationEnvironment(operationID),
					EnvShadowDatabaseURLFile+"="+writeCredential(t, testShadowURL)))
			}},
		{name: "on an Apply its plan bound no shadow for", operation: OperationMigrationApply, exclude: "public.job_queue",
			code: "invalid_input", environment: func(t *testing.T, operationID string) []string {
				return driftApplyEnvironment(t, operationID, "", "")
			}},
		{name: "in two records", exclude: "public.job_queue\naudit", code: "invalid_input"},
		{name: "in an unterminated quote", exclude: `"public.job_queue`, code: "invalid_input"},
		{name: "with a control character", exclude: "\"public.job\tqueue\"", code: "invalid_input"},
		{name: "with whitespace Ptah would trim", exclude: `" public.job_queue"`, code: "invalid_input"},
		{name: "with a repeated selector", exclude: "public.job_queue,public.job_queue", code: "invalid_input"},
		{name: "with the shadow's URL", exclude: testShadowURL, code: "credential_in_arguments"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			operation, environment := row.operation, row.environment
			if operation == "" {
				operation = OperationMigrationApply
			}
			if environment == nil {
				environment = func(t *testing.T, operationID string) []string {
					return driftApplyEnvironment(t, operationID, testShadowURL, expected)
				}
			}
			executor := &scriptedExecutor{t: t}
			operationID := "drift-exclude-refused-" + strings.ReplaceAll(row.name, " ", "-")
			result := Run(context.Background(), Config{
				Operation:   operation,
				Environment: append(environment(t, operationID), EnvDriftExclude+"="+row.exclude),
				Executor:    executor,
			})
			if result.Error == nil || result.Error.Code != row.code {
				t.Fatalf("error = %#v, want %s", result.Error, row.code)
			}
			if len(executor.calls) != 0 || result.MutationStarted || result.Uncertain {
				t.Fatalf("the child ran or the refusal claims a mutation: calls=%d %#v", len(executor.calls), result)
			}
			frame, err := MarshalFrame(result)
			if err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
			if bytes.Contains(frame, []byte(testShadowPassword)) {
				t.Fatalf("the refusal carries the shadow's password: %s", frame)
			}
			if _, err := ParseResultFor(frame, operation, operationID); err != nil {
				t.Fatalf("ParseResultFor() error = %v", err)
			}
		})
	}
}

// capturedDriftApply is what the pinned Ptah did for one checked migration
// Apply of the runner harness: the arguments of its `migrations up
// --check-drift`, its document, what it wrote to standard error, its exit
// status, the operation the run reference names and the error the harness
// framed.
type capturedDriftApply struct {
	args           []string
	stdout, stderr string
	exit           int
	operationID    string
	errorCode      string
}

func readCapturedDriftApply(t *testing.T, row string) capturedDriftApply {
	t.Helper()
	testdata := filepath.Join("..", "dataplane", "testdata")
	data, err := os.ReadFile(filepath.Join(testdata, "runner-harness", "transcript.json"))
	if err != nil {
		t.Fatal(err)
	}
	var transcript []struct {
		Name     string `json:"name"`
		Children []struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Exit    int      `json:"exit"`
			Stderr  string   `json:"stderr"`
			Stdout  string   `json:"stdout"`
		} `json:"children"`
		Result struct {
			OperationID string `json:"operationId"`
			Error       *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &transcript); err != nil {
		t.Fatal(err)
	}
	for _, each := range transcript {
		if each.Name != row {
			continue
		}
		var checked []int
		for index, child := range each.Children {
			if child.Command == "migrations up --check-drift" {
				checked = append(checked, index)
			}
		}
		if len(checked) != 1 {
			t.Fatalf("%s ran %d checked Applies, want one", row, len(checked))
		}
		child := each.Children[checked[0]]
		stdout, err := os.ReadFile(filepath.Join(testdata, child.Stdout))
		if err != nil {
			t.Fatal(err)
		}
		captured := capturedDriftApply{
			args: child.Args, stdout: string(stdout), stderr: child.Stderr, exit: child.Exit,
			operationID: each.Result.OperationID,
		}
		if each.Result.Error != nil {
			captured.errorCode = each.Result.Error.Code
		}
		return captured
	}
	t.Fatalf("the transcript has no row %s", row)
	return capturedDriftApply{}
}

// Ptah warns on standard error when a --drift-exclude selector matched no
// object (stokaro/ptah#6069), and lists the selector in the check's
// unmatched_exclude. The runner reads no standard error of a migration Apply,
// so the frame names the selector, from the document, in the run's drift
// summary, and neither the frame nor the Pod log carries Ptah's sentence: each
// captured run replays to the same frame and the same log with the warning and
// without it, on the Apply that ran and on the one the drift check stopped.
func TestAnUnmatchedDriftExcludeReachesTheFrameAsItsSelectorAlone(t *testing.T) {
	t.Parallel()
	const (
		selector = "-not-a-flag"
		warning  = `Warning: the --drift-exclude selection matched no objects: "` + selector + `".`
	)
	expected := shadowDigest(t, testShadowURL)
	for _, row := range []struct {
		name, errorCode string
		summary         dataplane.MigrationDriftSummary
	}{
		{name: "migrations-drift-excluded-postgres/apply", summary: dataplane.MigrationDriftSummary{Outcome: "clean"}},
		{name: "migrations-drift-excluded-drifted-postgres/apply", errorCode: "child_exit",
			summary: dataplane.MigrationDriftSummary{Outcome: "drifted", Findings: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			captured := readCapturedDriftApply(t, row.name)
			if !slices.Contains(captured.args, "--drift-exclude="+selector) {
				t.Fatalf("the captured Apply ran %q, want the unmatched selector %s", captured.args, selector)
			}
			if !strings.Contains(captured.stderr, warning+"\n") {
				t.Fatalf("the captured standard error lacks Ptah's warning %q:\n%s", warning, captured.stderr)
			}
			if captured.errorCode != row.errorCode {
				t.Fatalf("the harness framed error %q, want %q", captured.errorCode, row.errorCode)
			}
			replay := func(stderr string) ([]byte, string) {
				t.Helper()
				var log bytes.Buffer
				executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{
					stdout: captured.stdout, stderr: stderr, exitCode: captured.exit,
				}}}
				result := Run(context.Background(), Config{
					Operation: OperationMigrationApply,
					Environment: append(driftApplyEnvironment(t, captured.operationID, testShadowURL, expected),
						EnvDriftExclude+"="+selector+",public.harness_job_queue"),
					Executor:    executor,
					Diagnostics: &log,
				})
				if len(executor.calls) != 1 || !slices.Contains(executor.calls[0].Args, "--drift-exclude="+selector) {
					t.Fatalf("the replay ran %d children, want the checked Apply with %s", len(executor.calls), selector)
				}
				var code string
				if result.Error != nil {
					code = result.Error.Code
				}
				if code != row.errorCode {
					t.Fatalf("the replay framed error %#v, want %q", result.Error, row.errorCode)
				}
				if result.MigrationRun == nil || result.MigrationRun.DriftSummary == nil ||
					result.MigrationRun.DriftSummary.Outcome != row.summary.Outcome ||
					result.MigrationRun.DriftSummary.Findings != row.summary.Findings ||
					!slices.Equal(result.MigrationRun.DriftSummary.UnmatchedExclude, []string{selector}) {
					t.Fatalf("the replay framed %#v, want summary %+v naming %s as matching nothing",
						result.MigrationRun, row.summary, selector)
				}
				frame, err := MarshalFrame(result)
				if err != nil {
					t.Fatalf("MarshalFrame() error = %v", err)
				}
				return frame, log.String()
			}
			warnedFrame, warnedLog := replay(captured.stderr)
			quietFrame, quietLog := replay(strings.Replace(captured.stderr, warning+"\n", "", 1))
			if !bytes.Equal(warnedFrame, quietFrame) {
				t.Fatalf("the warning changed the frame:\nwith    %s\nwithout %s", warnedFrame, quietFrame)
			}
			if warnedLog != quietLog {
				t.Fatalf("the warning changed the Pod log:\nwith    %q\nwithout %q", warnedLog, quietLog)
			}
			for _, sentence := range []string{"matched no objects", "Warning:"} {
				if bytes.Contains(warnedFrame, []byte(sentence)) || strings.Contains(warnedLog, sentence) {
					t.Fatalf("%q reached the frame or the Pod log:\nframe %s\nlog %q", sentence, warnedFrame, warnedLog)
				}
			}
		})
	}
}
