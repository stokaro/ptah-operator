package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// postgresServerLogFile is where the data plane's PostgreSQL writes its log.
// databaseAuditArgs turns the logging collector on, so the container's own log
// ends at the line that hands the log over, and kubectl logs shows nothing a
// connection did.
const postgresServerLogFile = "/tmp/ptah-sql-audit/statements.json"

// postgresServerLogRows is how many of the log's last rows a failed phase reads.
// The server logs no statement and no connection that succeeded unless a row
// turns that on, so these reach back well past the operation that failed.
const postgresServerLogRows = 200

// postgresSQLText are the openings of the messages that carry a statement's
// text: what log_statement and the duration settings write. The statement an
// error names travels in fields of its own, which postgresServerLogRow leaves
// out.
var postgresSQLText = []string{"statement: ", "execute ", "parse ", "bind ", "duration: "}

// postgresServerLogRow is what a diagnosis prints of one jsonlog row: when,
// which process, how severe, which session, and what the server said. The
// statement, detail, hint, context and query fields are not read, because they
// carry the text a client sent.
type postgresServerLogRow struct {
	Timestamp   string `json:"timestamp"`
	Severity    string `json:"error_severity"`
	State       string `json:"state_code"`
	BackendType string `json:"backend_type"`
	Database    string `json:"dbname"`
	User        string `json:"user"`
	RemoteHost  string `json:"remote_host"`
	Message     string `json:"message"`
}

func (row postgresServerLogRow) String() string {
	var line strings.Builder
	line.WriteString(row.Timestamp + " " + row.Severity)
	for _, field := range []struct{ name, value string }{
		{"state", row.State}, {"process", row.BackendType}, {"db", row.Database}, {"user", row.User}, {"host", row.RemoteHost},
	} {
		if field.value != "" {
			line.WriteString(" " + field.name + "=" + field.value)
		}
	}
	message := []rune(row.Message)
	if len(message) > conditionMessageBound {
		message = message[:conditionMessageBound]
	}
	line.WriteString(": " + string(message))
	return line.String()
}

// postgresServerLog is what a failed source phase prints of the PostgreSQL
// server's own log, raw being the jsonlog rows it read: each row about one of
// databases or about no database, as postgresServerLogRow projects it, and a
// count of what it left out. A row of another database is another phase's, a
// row that carries a statement's text may carry a credential, and a row that
// is not whole JSON is never quoted. The projection is scanned like every other
// diagnostic and withheld when there is nothing to scan it with or it carries a
// protected credential.
func postgresServerLog(raw []byte, scanner credentialScanner, databases ...string) string {
	var kept []string
	read, otherDatabase, sqlText, unreadable := 0, 0, 0, 0
	lines := bufio.NewScanner(bytes.NewReader(raw))
	lines.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for lines.Scan() {
		text := bytes.TrimSpace(lines.Bytes())
		if len(text) == 0 {
			continue
		}
		read++
		var row postgresServerLogRow
		if err := json.Unmarshal(text, &row); err != nil {
			unreadable++
			continue
		}
		switch {
		case slices.ContainsFunc(postgresSQLText, func(opening string) bool { return strings.HasPrefix(row.Message, opening) }):
			sqlText++
		case row.Database != "" && !slices.Contains(databases, row.Database):
			otherDatabase++
		default:
			kept = append(kept, row.String())
		}
	}
	if lines.Err() != nil {
		unreadable++
	}
	summary := fmt.Sprintf("the PostgreSQL server log: %d of its last %d rows are about %s or no database; "+
		"%d about another database, %d with statement text and %d not whole rows are left out",
		len(kept), read, strings.Join(databases, ", "), otherDatabase, sqlText, unreadable)
	if len(kept) == 0 {
		return summary
	}
	projection := strings.Join(kept, "\n")
	if !scanner.ready() || scanner.leaks([]byte(projection)) {
		return summary + "; the rows are withheld: they could not be cleared of protected credentials"
	}
	return summary + "\n" + projection
}
