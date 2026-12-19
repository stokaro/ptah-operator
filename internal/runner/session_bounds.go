package runner

import (
	"errors"
	"net/url"
	"strings"
)

// How long a child's database session can outlive the child.
//
// A session keeps what Ptah took on it -- the schema apply lock, the migration
// lock, an open transaction, a statement the server is still running -- until
// the server ends it. A child that is killed has its socket closed by its
// kernel, and the server sees that. A child cut off from the server, on a node
// that lost its route to the database or is gone, closes nothing, and the
// server keeps the session until it notices that the peer is gone. Left to
// itself, each server leaves that to TCP keepalive at the database host's
// timing, about two hours and eleven minutes with Linux defaults, and MySQL's
// wait_timeout is eight hours.
//
// So the runner asks each session its child opens to the target for a bound,
// in the URL the child reads. The target identity is taken from the URL as the
// user wrote it, before the bounds are added, so a plan, an approval or a proof
// bound to it stays bound. A setting the URL already makes is left as the URL
// makes it.
//
// PostgreSQL takes the bounds as startup parameters: pgx sends every URL
// parameter it does not read itself in the startup message, and Ptah v0.44.0
// passes the URL to pgx with only its pool parameters removed. Every one of
// them may be set by any role. Keepalive starts probing a session that has
// exchanged nothing for tcp_keepalives_idle seconds, and tcp_user_timeout
// closes a connection whose data or probes have gone unacknowledged that long,
// so a session cut off from its child ends about two minutes after the last
// thing the child sent or acknowledged, whether the server was waiting for the
// next command or sending. client_connection_check_interval has the server
// check the socket while a statement runs, which it otherwise does only when it
// next writes, so a statement whose child is gone is canceled within ten
// seconds of the socket closing, or of keepalive declaring it dead. A server
// older than PostgreSQL 14 does not know that parameter and refuses the
// connection; the operator supports none (support/databases.json).
//
// MySQL and MariaDB keep no keepalive timing per session. The one bound a
// session can set is wait_timeout, which ends a session that waits that long
// for its next command, and go-sql-driver sends a URL parameter it does not
// read as a SET of that system variable when it connects. A session Ptah holds
// a lock on is not idle that long while the child lives: Ptah asks the session
// of a migration lock whether it is still there every second, and an Apply and
// the dry run of a Plan work on the session that holds the schema apply lock.
// A pooled session the server ends this way is replaced by the driver on its
// next use. A statement that is still running is not idle, and nothing a
// session can set bounds a DDL statement there; the databases page says what
// that leaves.

// withBoundedTargetSessions is environment with the target URL replaced by
// the same URL with the session bounds added, in place. Run refuses a target
// URL the bounds cannot be added to before it builds a child; were one to
// reach here, the child would receive no target URL and could connect nowhere,
// rather than connect unbounded.
func withBoundedTargetSessions(environment []string) []string {
	bounded := make([]string, 0, len(environment))
	for _, item := range environment {
		key, value, _ := strings.Cut(item, "=")
		if key != EnvDatabaseURL || value == "" {
			bounded = append(bounded, item)
			continue
		}
		boundedURL, err := boundedDatabaseURL(value)
		if err != nil {
			continue
		}
		bounded = append(bounded, EnvDatabaseURL+"="+boundedURL)
	}
	return bounded
}

// sessionBound is one session setting the runner asks the target for.
type sessionBound struct {
	name  string
	value string
}

// postgresSessionBounds are the startup parameters a PostgreSQL session is
// bounded by: about two minutes for a session cut off from its child, and ten
// seconds for a statement to notice its child is gone.
var postgresSessionBounds = []sessionBound{
	{name: "tcp_keepalives_idle", value: "60"},
	{name: "tcp_keepalives_interval", value: "10"},
	{name: "tcp_keepalives_count", value: "6"},
	{name: "tcp_user_timeout", value: "120000"},
	{name: "client_connection_check_interval", value: "10000"},
}

// mysqlSessionBounds are the system variables a MySQL or MariaDB session is
// bounded by: five minutes waiting for a command.
var mysqlSessionBounds = []sessionBound{
	{name: "wait_timeout", value: "300"},
}

// boundedDatabaseURL is rawURL with the session bounds of its engine added,
// each one the URL does not already set. The bounds go at the end of the
// query, and the rest of the URL is kept byte for byte, so the login, the
// password and every parameter reach the driver as they were written.
//
// A PostgreSQL URL sets a parameter by naming it in the query, in any letter
// case, since the server reads both as one setting, or in a -c or -- switch of
// its options parameter. The server applies its startup parameters after the
// switches, so a bound sent beside a switch for the same setting would
// overrule the URL. A MySQL URL names no system variable: the target identity
// refuses one, since go-sql-driver would send it to the server as SQL.
func boundedDatabaseURL(rawURL string) (string, error) {
	if looksLikeMySQLNetworkDSN(rawURL) {
		parsed, err := parseMySQLNetworkDSN(rawURL)
		if err != nil {
			return "", err
		}
		query, err := normalizedQuery(parsed.queryText)
		if err != nil {
			return "", errors.New("MySQL network DSN has an invalid query")
		}
		return withSessionBounds(rawURL, parsed.querySeparator, mysqlSessionBounds, setParameters(query)), nil
	}
	head, fragment, hasFragment := strings.Cut(rawURL, "#")
	parsed, err := url.Parse(head)
	if err != nil || parsed.Scheme == "" || parsed.Opaque != "" {
		return "", errors.New("database URL is invalid")
	}
	query, err := normalizedQuery(parsed.RawQuery)
	if err != nil {
		return "", err
	}
	set := setParameters(query)
	bounds := mysqlSessionBounds
	switch canonicalDatabaseScheme(parsed.Scheme) {
	case "postgres":
		bounds = postgresSessionBounds
		for _, options := range query["options"] {
			for _, name := range postgresOptionSettings(options) {
				set[name] = struct{}{}
			}
		}
	case "mysql":
	default:
		return "", errors.New("database URL uses an unsupported scheme")
	}
	bounded := withSessionBounds(head, strings.Contains(head, "?"), bounds, set)
	if hasFragment {
		bounded += "#" + fragment
	}
	return bounded, nil
}

// withSessionBounds appends to raw each bound that set does not name. hasQuery
// says whether raw already opens a query, so the first bound is joined to it
// rather than opening a second one.
func withSessionBounds(raw string, hasQuery bool, bounds []sessionBound, set map[string]struct{}) string {
	var added strings.Builder
	for _, bound := range bounds {
		if _, named := set[bound.name]; named {
			continue
		}
		if added.Len() > 0 {
			added.WriteByte('&')
		}
		added.WriteString(bound.name + "=" + bound.value)
	}
	if added.Len() == 0 {
		return raw
	}
	separator := "?"
	switch {
	case !hasQuery:
	case strings.HasSuffix(raw, "?"), strings.HasSuffix(raw, "&"):
		separator = ""
	default:
		separator = "&"
	}
	return raw + separator + added.String()
}

// setParameters is the names of the parameters a query sets, in lower case.
func setParameters(query map[string][]string) map[string]struct{} {
	set := make(map[string]struct{}, len(query))
	for key := range query {
		set[strings.ToLower(key)] = struct{}{}
	}
	return set
}

// postgresOptionSettings is the names of the settings a PostgreSQL options
// parameter makes, in lower case and with a dash read as an underscore, as the
// server reads them: `-c name=value`, `-cname=value` and `--name=value`. The
// one value splitOptionFields refuses ends in an unpaired backslash, which the
// server drops before it reads the switches (pg_split_opts), so it is read
// without it.
func postgresOptionSettings(options string) []string {
	fields, err := splitOptionFields(options)
	if err != nil {
		fields, err = splitOptionFields(strings.TrimSuffix(options, `\`))
	}
	if err != nil {
		return nil
	}
	var names []string
	for index := 0; index < len(fields); index++ {
		assignment := ""
		switch field := fields[index]; {
		case field == "-c" && index+1 < len(fields):
			index++
			assignment = fields[index]
		case strings.HasPrefix(field, "--"):
			assignment = strings.TrimPrefix(field, "--")
		case strings.HasPrefix(field, "-c"):
			assignment = strings.TrimPrefix(field, "-c")
		}
		name, _, ok := strings.Cut(assignment, "=")
		if !ok || name == "" {
			continue
		}
		names = append(names, strings.ReplaceAll(strings.ToLower(name), "-", "_"))
	}
	return names
}
