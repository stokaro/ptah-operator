package runner

import (
	"context"
	"strings"
	"testing"
)

// The runner reads the Job's engine as the family it folds to, so every check
// below it compares families: postgres and pgx are postgresql, and mariadb is
// mysql. A spelling of no family stays as written, and whatever refused it
// still does.
func TestInputsReadTheEngineFamily(t *testing.T) {
	t.Parallel()
	for engine, want := range map[string]string{
		"PostgreSQL": "postgresql",
		"postgres":   "postgresql",
		"pgx":        "postgresql",
		"MySQL":      "mysql",
		"mariadb":    "mysql",
		"MariaDB":    "mysql",
		"oracle":     "oracle",
		"":           "",
	} {
		got := InputsFromEnvironment([]string{envExpectedDatabaseEngine + "=" + engine}).ExpectedDatabaseEngine
		if got != want {
			t.Errorf("InputsFromEnvironment(%s=%q).ExpectedDatabaseEngine = %q, want %q", envExpectedDatabaseEngine, engine, got, want)
		}
	}
}

// An Observe holds the dialect Ptah reports to the family of the Job's engine.
// A MySQL server read by a target spelled mariadb, or a PostgreSQL server by
// one spelled pgx, frames its report; a server of the other family does not.
func TestObserveHoldsTheReportToTheFamilyOfTheJobsEngine(t *testing.T) {
	t.Parallel()
	const (
		postgresURL = "postgres://app:secret@db.example/app"
		mysqlURL    = "mysql://app:secret@tcp(db.example:3306)/app"
	)
	for _, row := range []struct {
		engine, url, dialect string
		accepted             bool
	}{
		{engine: "pgx", url: postgresURL, dialect: "postgres", accepted: true},
		{engine: "postgres", url: postgresURL, dialect: "postgresql", accepted: true},
		{engine: "mariadb", url: mysqlURL, dialect: "mysql", accepted: true},
		{engine: "mariadb", url: mysqlURL, dialect: "mariadb", accepted: true},
		{engine: "pgx", url: mysqlURL, dialect: "mysql", accepted: false},
		{engine: "mariadb", url: postgresURL, dialect: "postgres", accepted: false},
		{engine: "oracle", url: postgresURL, dialect: "postgres", accepted: false},
	} {
		t.Run(row.engine+" reading "+row.dialect, func(t *testing.T) {
			t.Parallel()
			report := strings.Replace(`{"contract_version":1,"command":"schema drift","drift":true,"failed":true,"failure_threshold":"all",`+
				`"highest_severity":"warning","dialect":"DIALECT","findings":[{"category":"columns_added","count":1,"severity":"warning"}],`+
				`"diff":{"columns_added":["app.users.email"]}}`, "DIALECT", row.dialect, 1)
			executor := &scriptedExecutor{t: t, responses: []scriptedResponse{{stdout: report, exitCode: 1}}}
			result := Run(context.Background(), Config{
				Operation:   OperationObserve,
				Environment: withRunnerProtocol(environmentFor(databaseEnvironment("observe-family"), row.url, row.engine)),
				Executor:    executor,
			})
			if len(executor.calls) != 1 {
				t.Fatalf("the drift read ran %d times, want once", len(executor.calls))
			}
			if !row.accepted {
				if result.Error == nil || result.Error.Code != "invalid_observed_state" || result.DriftReportDigest != "" {
					t.Fatalf("Run() = %#v, want the %s report refused under engine %s", result.Error, row.dialect, row.engine)
				}
				return
			}
			if result.Error != nil || result.ObservedDialect != row.dialect || result.DriftReportDigest == "" {
				t.Fatalf("Run() = %#v with dialect %q, want the %s report framed under engine %s",
					result.Error, result.ObservedDialect, row.dialect, row.engine)
			}
		})
	}
}

// A desired file that does not load is explained by the check in the family
// of the Job's engine: a target spelled pgx validates as PostgreSQL, the name
// a PostgreSQL target always passed, and reads the postgres line the check
// prints. A target spelled as no family is held to no dialect, so the check's
// line explains nothing and the failure keeps its own code.
func TestTheDeclarationCheckRunsInTheEngineFamily(t *testing.T) {
	t.Parallel()
	run := desiredSourceRuns()["observe"]
	for _, row := range []struct {
		engine, dialect string
		explained       bool
	}{
		{engine: "PostgreSQL", dialect: "PostgreSQL", explained: true},
		{engine: "pgx", dialect: "PostgreSQL", explained: true},
		{engine: "postgres", dialect: "PostgreSQL", explained: true},
		{engine: "oracle", dialect: "oracle"},
	} {
		t.Run(row.engine, func(t *testing.T) {
			t.Parallel()
			spelled := run
			spelled.environment = nil
			for _, entry := range run.environment {
				if strings.HasPrefix(entry, envExpectedDatabaseEngine+"=") {
					entry = envExpectedDatabaseEngine + "=" + row.engine
				}
				spelled.environment = append(spelled.environment, entry)
			}
			result, executor, _ := runDesiredSource(t, spelled, run.failed(t), run.unreadable(t))
			if len(executor.calls) != 2 {
				t.Fatalf("ran %d children, want the failed command and its check", len(executor.calls))
			}
			if want := "--dialect=" + row.dialect; executor.calls[1].Args[2] != want {
				t.Fatalf("the check ran as %q, want %s", executor.calls[1].Args, want)
			}
			explained := result.Error != nil && result.Error.Code == CodeDesiredSourceUnreadable && result.Error.Message == run.reason
			if explained != row.explained {
				t.Fatalf("a target spelled %q reported %#v; explained by the check = %v, want %v",
					row.engine, result.Error, explained, row.explained)
			}
		})
	}
}
