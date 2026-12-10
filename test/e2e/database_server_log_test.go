package e2e

import (
	"os"
	"strings"
	"testing"
)

// postgresServerLogReading is what the data plane's PostgreSQL 15 image wrote
// under databaseAuditArgs: testdata/e2e/readings/README.md says how.
func postgresServerLogReading(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../testdata/e2e/readings/postgresql-server-log.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPostgresServerLogKeepsThePhasesRowsAndNoStatementText(t *testing.T) {
	t.Parallel()
	scanner, err := newCredentialScanner("e2e-server-log-admin")
	if err != nil {
		t.Fatal(err)
	}
	raw := postgresServerLogReading(t)
	for _, tc := range []struct {
		name, database, summary string
		want, refused           []string
	}{
		{
			name: "a database the server does not have", database: "ptah_e2e_missing",
			summary: "the PostgreSQL server log: 27 of its last 32 rows are about ptah_e2e_missing or no database; " +
				"2 about another database, 3 with statement text and 0 not whole rows are left out",
			want: []string{
				`FATAL state=3D000 process=client backend db=ptah_e2e_missing user=ptah host=127.0.0.1: database "ptah_e2e_missing" does not exist`,
				`LOG state=08P01 process=not initialized host=127.0.0.1: incomplete startup packet`,
				`LOG process=checkpointer: checkpoint starting: immediate force wait`,
				`LOG process=postmaster: database system is ready to accept connections`,
			},
			refused: []string{"division by zero", "already exists", "statement: SELECT 42"},
		},
		{
			name: "the server's own database", database: "ptah",
			summary: "the PostgreSQL server log: 28 of its last 32 rows are about ptah or no database; " +
				"1 about another database, 3 with statement text and 0 not whole rows are left out",
			want: []string{
				`ERROR state=42710 process=client backend db=ptah user=ptah host=127.0.0.1: role "ptah_e2e_login" already exists`,
				`ERROR state=22012 process=client backend db=ptah user=ptah host=127.0.0.1: division by zero`,
			},
			// The failed CREATE ROLE travels in the row's statement field.
			refused: []string{"e2e-server-log-literal", "PASSWORD", "CREATE ROLE", "ptah_e2e_missing", "statement: "},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			printed := postgresServerLog(raw, scanner, tc.database)
			summary, rows, _ := strings.Cut(printed, "\n")
			if summary != tc.summary {
				t.Errorf("summary = %q, want %q", summary, tc.summary)
			}
			lines := strings.Split(rows, "\n")
			for _, want := range tc.want {
				found := false
				for _, line := range lines {
					found = found || strings.HasSuffix(line, want) && strings.HasPrefix(line, "2026-12-10 ")
				}
				if !found {
					t.Errorf("no row of\n%s\nreads %q", rows, want)
				}
			}
			for _, refused := range tc.refused {
				if strings.Contains(printed, refused) {
					t.Errorf("the log printed %q:\n%s", refused, printed)
				}
			}
		})
	}
}

func TestPostgresServerLogWithholdsAndCountsWhatItCannotPrint(t *testing.T) {
	t.Parallel()
	raw := postgresServerLogReading(t)
	inStatement, err := newCredentialScanner("e2e-server-log-literal")
	if err != nil {
		t.Fatal(err)
	}
	if printed := postgresServerLog(raw, inStatement, "ptah"); strings.Contains(printed, "withheld") ||
		!strings.Contains(printed, "division by zero") {
		t.Errorf("a pattern only the left-out statement holds withheld the rows:\n%s", printed)
	}
	inMessage, err := newCredentialScanner("ptah_e2e_login")
	if err != nil {
		t.Fatal(err)
	}
	for name, scanner := range map[string]credentialScanner{
		"a row carrying a protected pattern": inMessage,
		"a scanner never built":              {},
	} {
		printed := postgresServerLog(raw, scanner, "ptah")
		if strings.Contains(printed, "ptah_e2e_login") || strings.Contains(printed, "\n") ||
			!strings.HasSuffix(printed, "; the rows are withheld: they could not be cleared of protected credentials") {
			t.Errorf("%s: the rows were not withheld:\n%s", name, printed)
		}
	}
	cut := append(append([]byte{}, raw...), []byte(`{"timestamp":"2026-12-10 12:28:00.000 UTC","message":"could not `)...)
	printed := postgresServerLog(cut, inMessage, "ptah_e2e_missing")
	if summary, _, _ := strings.Cut(printed, "\n"); !strings.Contains(summary, "of its last 33 rows") ||
		!strings.Contains(summary, "and 1 not whole rows are left out") || strings.Contains(printed, "could not ") {
		t.Errorf("a row cut short was not counted and left out:\n%s", printed)
	}
	long := append(append([]byte{}, raw...), []byte(`{"timestamp":"2026-12-10 12:28:00.000 UTC","error_severity":"LOG",`+
		`"backend_type":"postmaster","message":"`+strings.Repeat("a", conditionMessageBound)+`TAIL"}`+"\n")...)
	if printed := postgresServerLog(long, inMessage, "ptah_e2e_missing"); !strings.Contains(printed, strings.Repeat("a", conditionMessageBound)) ||
		strings.Contains(printed, "TAIL") {
		t.Errorf("a long message was not bounded to %d characters:\n%s", conditionMessageBound, printed)
	}
	if empty := postgresServerLog(nil, inMessage, "ptah"); !strings.HasPrefix(empty, "the PostgreSQL server log: 0 of its last 0 rows") ||
		strings.Contains(empty, "\n") {
		t.Errorf("an empty log printed %q", empty)
	}
}
