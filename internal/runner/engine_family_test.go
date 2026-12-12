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
