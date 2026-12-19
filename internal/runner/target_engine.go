package runner

import (
	"errors"
	"fmt"
	"strings"

	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
)

// CodeTargetEngineMismatch reports a migration history read whose database
// URL connects to a server of another engine than the one the Job names. The
// read stops before Ptah runs, so nothing logs in.
const CodeTargetEngineMismatch = "target_engine_mismatch"

// targetEngineRefusal holds a migration history read to the engine its Job
// names, before the child runs: the error code and the error, or an empty code
// and nil when the two agree.
//
// The schema family holds its reads to the dialect Ptah reports in the drift
// and plan documents. Ptah v0.44.0 names the server's dialect in a migration
// document only once it has connected, and this refusal comes before the
// child runs, so the read is held to what decides that dialect's family: Ptah
// picks the driver by the URL's scheme, a postgres URL reaches only a server that speaks
// PostgreSQL's protocol and a mysql or mariadb URL only one that speaks
// MySQL's. The rule is the schema family's, dataplane.DialectMatches, so a
// MySQL or MariaDB URL is admitted under engine MySQL. What the server then
// says it is within that family, such as a CockroachDB behind a postgres URL,
// is not visible here.
//
// engine is the family the Job's engine folds to, as InputsFromEnvironment
// reads it, so a target spelled pgx or mariadb is held to its family's URLs.
// The URL has already given the target identity, so it parses. The message
// names the URL's family and the engine's, as the API names it, and no part of
// the URL.
func targetEngineRefusal(operation Operation, databaseURL, engine string) (string, error) {
	if operation != OperationMigrationHistory {
		return "", nil
	}
	if strings.TrimSpace(engine) == "" {
		return "invalid_configuration", errors.New("a migration history read needs the expected database engine")
	}
	dialect, err := targetURLDialect(databaseURL)
	if err != nil {
		return "invalid_target", err
	}
	if dataplane.DialectMatches(engine, dialect) {
		return "", nil
	}
	return CodeTargetEngineMismatch, fmt.Errorf("the database URL is a %s URL, and the target's engine is %q",
		urlFamilyName(dialect), fingerprint.DatabaseEngineName(engine))
}

// targetURLDialect is the dialect family a database URL connects with:
// postgres or mysql, the scheme its location starts with. A mariadb URL and a
// MySQL network DSN are mysql, since one driver opens both servers.
func targetURLDialect(databaseURL string) (string, error) {
	location, err := databaseLocation(databaseURL)
	if err != nil {
		return "", err
	}
	dialect, _, _ := strings.Cut(location, "\x00")
	return dialect, nil
}

// urlFamilyName is how a refusal names the servers a URL of dialect reaches.
func urlFamilyName(dialect string) string {
	if dialect == "mysql" {
		return "MySQL or MariaDB"
	}
	return "PostgreSQL"
}
