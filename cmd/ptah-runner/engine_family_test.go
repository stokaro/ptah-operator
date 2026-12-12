package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/runner"
)

// respell is environment with the Job's engine spelled engine. It fails the
// test unless the environment carried the engine exactly once.
func respell(t *testing.T, environment []string, engine string) []string {
	t.Helper()
	spelled := 0
	for i, entry := range environment {
		if strings.HasPrefix(entry, runner.EnvExpectedDatabaseEngine+"=") {
			environment[i] = runner.EnvExpectedDatabaseEngine + "=" + engine
			spelled++
		}
	}
	if spelled != 1 {
		t.Fatalf("the delivery environment carries %d engines, want 1", spelled)
	}
	return environment
}

// The result identity names the engine's family, so the runner matches the
// Job's engine to it by family over either transport: a Job spelled pgx or
// postgres delivers under a postgresql identity, and one spelled mariadb, or
// as no family, does not.
func TestRunnerDeliveryMatchesTheEngineFamily(t *testing.T) {
	for _, row := range []struct {
		engine   string
		accepted bool
	}{
		{"PostgreSQL", true},
		{"pgx", true},
		{"postgres", true},
		{"POSTGRESQL", true},
		{"mariadb", false},
		{"MySQL", false},
		{"oracle", false},
	} {
		t.Run(row.engine, func(t *testing.T) {
			f := newDeliveryFixture(t, nil)
			if f.identity.Engine != "postgresql" {
				t.Fatalf("the fixture's identity names engine %q, want postgresql", f.identity.Engine)
			}
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("bound.token.value"), 0o600); err != nil {
				t.Fatal(err)
			}
			for transport, prepare := range map[string]func() (*runnerDelivery, error){
				"certificate": func() (*runnerDelivery, error) {
					return prepareDelivery("https://127.0.0.1", f.credentials, runner.OperationMigrationApply,
						respell(t, f.environment(t), row.engine))
				},
				"Pod token": func() (*runnerDelivery, error) {
					return prepareTokenDelivery("https://127.0.0.1", token, runner.OperationMigrationApply,
						respell(t, f.tokenEnvironment(t), row.engine))
				},
			} {
				delivery, err := prepare()
				if err == nil {
					delivery.sender.Close()
				}
				if row.accepted && err != nil {
					t.Errorf("%s delivery refused a Job spelled %q: %v", transport, row.engine, err)
				}
				if !row.accepted && err == nil {
					t.Errorf("%s delivery accepted a Job spelled %q under a postgresql identity", transport, row.engine)
				}
			}
		})
	}
}
