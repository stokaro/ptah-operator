package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// capturedHistory is a `migrations status` document the pinned Ptah image
// printed for the runner harness, against PostgreSQL or MySQL. Each names the
// dialect of the server it connected to, engine itself. The runner does not
// read it: the engine check comes before the child runs, so it holds the URL's
// family.
func capturedHistory(t *testing.T, engine string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "dataplane", "testdata", "runner-harness", "documents",
		"migrations-"+engine, "history-applied", "1-migrations-status.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"dialect": "`+engine+`"`) {
		t.Fatalf("the %s capture names no dialect %q:\n%s", engine, engine, data)
	}
	return string(data)
}

// engineReadEnvironment is a migration history read of databaseURL under
// engine.
func engineReadEnvironment(operationID, databaseURL, engine string) []string {
	environment := environmentWithout(migrationEnvironment(operationID), envDatabaseURL, envExpectedDatabaseEngine)
	return withRunnerProtocol(append(environment,
		envDatabaseURL+"="+databaseURL, envExpectedDatabaseEngine+"="+engine))
}

// A history read whose URL reaches a server of another engine than the Job
// names is refused before Ptah runs, under the schema family's rule. The frame
// still names the target and the realm, every manager parses it, and its
// message names the URL's family and the engine's and no part of the URL. A
// target spelled as another name of a family is held to that family's URLs and
// named as the family.
func TestAHistoryReadOfAnotherEnginesURLIsRefusedBeforeItsChild(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, url, engine, family, named string
	}{
		{name: "a mysql URL under PostgreSQL", url: "mysql://app:secret@db.example:3306/app", engine: "PostgreSQL", family: "MySQL or MariaDB", named: "PostgreSQL"},
		{name: "a mariadb URL under PostgreSQL", url: "mariadb://app:secret@db.example:3306/app", engine: "PostgreSQL", family: "MySQL or MariaDB", named: "PostgreSQL"},
		{name: "a MySQL network DSN under PostgreSQL", url: "app:secret@tcp(db.example:3306)/app", engine: "PostgreSQL", family: "MySQL or MariaDB", named: "PostgreSQL"},
		{name: "a postgres URL under MySQL", url: "postgres://app:secret@db.example/app", engine: "MySQL", family: "PostgreSQL", named: "MySQL"},
		{name: "a postgresql URL under MySQL", url: "postgresql://app:secret@db.example/app", engine: "MySQL", family: "PostgreSQL", named: "MySQL"},
		{name: "a mysql URL under pgx", url: "mysql://app:secret@db.example:3306/app", engine: "pgx", family: "MySQL or MariaDB", named: "PostgreSQL"},
		{name: "a postgres URL under mariadb", url: "postgres://app:secret@db.example/app", engine: "mariadb", family: "PostgreSQL", named: "MySQL"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const operationID = "history-engine-mismatch"
			wantTarget, err := TargetIdentityDigest(row.url)
			if err != nil {
				t.Fatal(err)
			}
			executor := &scriptedExecutor{t: t}
			result := Run(context.Background(), Config{
				Operation:   OperationMigrationHistory,
				Environment: engineReadEnvironment(operationID, row.url, row.engine),
				Executor:    executor,
			})
			if result.Error == nil || result.Error.Code != CodeTargetEngineMismatch {
				t.Fatalf("error = %#v, want %s", result.Error, CodeTargetEngineMismatch)
			}
			if len(executor.calls) != 0 || result.ChildExitCode != -1 || result.MigrationHistory != nil {
				t.Fatalf("the child ran: calls=%d exit=%d history=%#v", len(executor.calls), result.ChildExitCode, result.MigrationHistory)
			}
			want := "the database URL is a " + row.family + " URL, and the target's engine is \"" + row.named + "\""
			if result.Error.Message != want {
				t.Fatalf("message = %q, want %q", result.Error.Message, want)
			}
			if result.TargetIdentityDigest != wantTarget || result.CoordinationDigest != testCoordinationDigest() {
				t.Fatalf("the refusal names target %q and realm %q, want %q and %q",
					result.TargetIdentityDigest, result.CoordinationDigest, wantTarget, testCoordinationDigest())
			}
			frame, err := MarshalFrame(result)
			if err != nil {
				t.Fatalf("MarshalFrame() error = %v", err)
			}
			for _, part := range []string{"secret", "db.example", "app:"} {
				if strings.Contains(string(frame), part) {
					t.Fatalf("the frame carries %q from the URL: %s", part, frame)
				}
			}
			parsed, err := ParseResultFor(frame, OperationMigrationHistory, operationID)
			if err != nil {
				t.Fatalf("ParseResultFor() error = %v", err)
			}
			if parsed.Error == nil || parsed.Error.Code != CodeTargetEngineMismatch || parsed.Error.Message != want {
				t.Fatalf("the parsed refusal = %#v", parsed.Error)
			}
		})
	}
}

// The control rows: a URL of the engine's own family runs the read, and the
// captured document it answers with is the history the frame carries. A
// MariaDB server is read under engine MySQL, through a mysql or a mariadb URL,
// as the schema family accepts its dialect there. Every spelling the realm
// digest folds runs as its family: a target spelled mariadb is MySQL, so a
// mysql URL runs under it, and one spelled pgx or postgres is PostgreSQL.
func TestAHistoryReadOfItsEnginesURLRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, url, engine, capture string
	}{
		{name: "a postgres URL under PostgreSQL", url: "postgres://app:secret@db.example/app", engine: "PostgreSQL", capture: "postgres"},
		{name: "a postgresql URL under PostgreSQL", url: "postgresql://app:secret@db.example/app", engine: "PostgreSQL", capture: "postgres"},
		{name: "a mysql URL under MySQL", url: "mysql://app:secret@db.example:3306/app", engine: "MySQL", capture: "mysql"},
		{name: "a mariadb URL under MySQL", url: "mariadb://app:secret@db.example:3306/app", engine: "MySQL", capture: "mysql"},
		{name: "a MySQL network DSN under MySQL", url: "app:secret@tcp(db.example:3306)/app", engine: "MySQL", capture: "mysql"},
		{name: "a postgres URL under pgx", url: "postgres://app:secret@db.example/app", engine: "pgx", capture: "postgres"},
		{name: "a postgresql URL under postgres", url: "postgresql://app:secret@db.example/app", engine: "postgres", capture: "postgres"},
		{name: "a mysql URL under mariadb", url: "mysql://app:secret@db.example:3306/app", engine: "mariadb", capture: "mysql"},
		{name: "a mariadb URL under MariaDB", url: "mariadb://app:secret@db.example:3306/app", engine: "MariaDB", capture: "mysql"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: capturedHistory(t, row.capture)}}}
			result := Run(context.Background(), Config{
				Operation:   OperationMigrationHistory,
				Environment: engineReadEnvironment("history-engine-match", row.url, row.engine),
				Executor:    executor,
			})
			if result.Error != nil || len(executor.calls) != 1 {
				t.Fatalf("the read did not run: calls=%d error=%#v", len(executor.calls), result.Error)
			}
			if result.MigrationHistory == nil || result.MigrationHistory.CurrentVersion != 3 {
				t.Fatalf("history = %#v, want the captured history at version 3", result.MigrationHistory)
			}
		})
	}
}

// The check is the history read's. A migration Apply under the same mismatch
// reaches its own gates, which the realm and target bindings hold, and a
// schema read is held to the dialect Ptah reports.
func TestOnlyTheHistoryReadIsHeldToTheURLsEngine(t *testing.T) {
	t.Parallel()
	for _, operation := range []Operation{OperationObserve, OperationPlan, OperationApply, OperationMigrationApply} {
		if code, err := targetEngineRefusal(operation, "mysql://app:secret@db.example:3306/app", "PostgreSQL"); code != "" || err != nil {
			t.Errorf("%s: refusal = %q, %v, want none", operation, code, err)
		}
	}
	if code, _ := targetEngineRefusal(OperationMigrationHistory, "mysql://app:secret@db.example:3306/app", "PostgreSQL"); code != CodeTargetEngineMismatch {
		t.Fatalf("the history read's refusal = %q, want %s", code, CodeTargetEngineMismatch)
	}
}

// A history Job that names no engine is not one this manager builds, and the
// read does not guess one.
func TestAHistoryReadThatNamesNoEngineIsRefused(t *testing.T) {
	t.Parallel()
	executor := &scriptedExecutor{t: t}
	result := Run(context.Background(), Config{
		Operation:   OperationMigrationHistory,
		Environment: engineReadEnvironment("history-no-engine", "postgres://app:secret@db.example/app", " "),
		Executor:    executor,
	})
	if result.Error == nil || result.Error.Code != "invalid_configuration" || len(executor.calls) != 0 {
		t.Fatalf("Run() = %#v after %d calls, want invalid_configuration before the child", result.Error, len(executor.calls))
	}
}
