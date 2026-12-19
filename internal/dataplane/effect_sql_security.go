package dataplane

import (
	"encoding/json"
	"strings"
)

// The property of a MySQL or MariaDB view's effect the operator reads, and the
// values Ptah gives it.
const (
	// PlanEffectSQLSecurity is a MySQL or MariaDB view's SQL SECURITY mode,
	// the mode the server applies: a statement that names no mode reads
	// DEFINER.
	PlanEffectSQLSecurity = "sql_security"

	PlanEffectSQLSecurityDefiner = "DEFINER"
	PlanEffectSQLSecurityInvoker = "INVOKER"
)

// keepsInvokerRights reports whether a MySQL or MariaDB statement that replaces
// a view, CREATE OR REPLACE VIEW or ALTER VIEW, leaves a view that read with
// its readers' rights reading with them. Such a view checks every reader's own
// rights on what it reads, whoever defined it, so the statement changes no
// rights, and privilegeChanges does not raise it as SecurityDefiner.
//
// It holds only where the statement's effects plainly say so, as
// securityInvokerHold reads a PostgreSQL view's: every record is one the
// operator reads, exactly one of them is a view's with an sql_security, that
// one names the view the SQL names with the statement's own verb, and it
// records INVOKER before and after, unchanged. The statement has to be one view
// replacement however its strings are read, and has to state SQL SECURITY
// INVOKER itself, which is the mode the server gives the view after it. A view
// held as DEFINER, a statement that names no mode or another one, and a
// statement with no such effect keep the reading of their SQL, which raises
// every view a statement replaces.
func keepsInvokerRights(statement PlanStatement, dialect string) bool {
	for _, escapes := range []bool{false, true} {
		segments := statementSegments(sqlKeywordTokensWithEscapes(statement.SQL, dialect, escapes))
		if len(segments) != 1 || !replacesView(segments[0]) {
			return false
		}
	}
	view, ok := readMySQLViewReplacement(statement.SQL)
	if !ok || view.mode != PlanEffectSQLSecurityInvoker {
		return false
	}
	before, after, ok := describedSQLSecurity(statement.Effects, view)
	return ok && before == PlanEffectSQLSecurityInvoker && after == PlanEffectSQLSecurityInvoker
}

// describedSQLSecurity returns the sql_security the statement's effects record
// for the view it replaces, before the statement and after, each empty where
// the effect records none. ok is false unless they plainly describe the
// statement, as keepsInvokerRights says.
func describedSQLSecurity(effects []PlanEffect, view mysqlViewReplacement) (before, after string, ok bool) {
	var (
		effect   PlanEffect
		property *PlanEffectProperty
		records  int
	)
	for _, candidate := range effects {
		if !candidate.Read() {
			return "", "", false
		}
		if candidate.Object.Kind != PlanEffectKindView {
			continue
		}
		var found *PlanEffectProperty
		for index := range candidate.Properties {
			if candidate.Properties[index].Name != PlanEffectSQLSecurity {
				continue
			}
			if found != nil {
				return "", "", false
			}
			found = &candidate.Properties[index]
		}
		if found != nil {
			effect, property = candidate, found
			records++
		}
	}
	if records != 1 || effect.Action != view.action || !view.names(effect.Object) {
		return "", "", false
	}
	if json.Unmarshal(property.Before, &before) != nil || json.Unmarshal(property.After, &after) != nil ||
		property.Changed != (before != after) {
		return "", "", false
	}
	return before, after, true
}

// mysqlViewReplacement is a MySQL or MariaDB statement that replaces one view:
// the effect action its verb is, the SQL SECURITY mode it states, empty where
// it states none, and the view it names, by its own name and by its database
// where the statement qualifies it.
type mysqlViewReplacement struct {
	action, mode string
	schema, name string
}

// names reports whether the view the statement names is object: the same name,
// and the same database where the statement names one. Both are compared as
// written, since Ptah writes the statement from the names the database holds.
func (v mysqlViewReplacement) names(object PlanEffectObject) bool {
	return v.name == object.Name && (v.schema == "" || v.schema == object.Schema)
}

// readMySQLViewReplacement reads the head of a MySQL or MariaDB CREATE OR
// REPLACE VIEW or ALTER VIEW from the statement's text: the verb, then the
// ALGORITHM, DEFINER and SQL SECURITY clauses in any order, VIEW, and a name of
// one or two parts. ok is false where anything else comes between them, a
// comment or an executable comment included, and where the name has a third
// part.
func readMySQLViewReplacement(sql string) (mysqlViewReplacement, bool) {
	var view mysqlViewReplacement
	rest := strings.TrimSpace(sql)
	if after, ok := readSQLKeywords(rest, "CREATE", "OR", "REPLACE"); ok {
		view.action, rest = PlanEffectActionReplace, after
	} else if after, ok := readSQLKeyword(rest, "ALTER"); ok {
		view.action, rest = PlanEffectActionAlter, after
	} else {
		return mysqlViewReplacement{}, false
	}
	for {
		if after, ok := readSQLKeyword(rest, "VIEW"); ok {
			rest = after
			break
		}
		var ok bool
		switch {
		case startsWithSQLKeyword(rest, "ALGORITHM"):
			rest, ok = readMySQLAlgorithm(rest)
		case startsWithSQLKeyword(rest, "DEFINER"):
			rest, ok = readMySQLDefiner(rest)
		case startsWithSQLKeyword(rest, "SQL"):
			view.mode, rest, ok = readMySQLSQLSecurity(rest)
		}
		if !ok {
			return mysqlViewReplacement{}, false
		}
	}
	first, rest, ok := readMySQLIdentifier(rest)
	if !ok {
		return mysqlViewReplacement{}, false
	}
	view.name = first
	if after, qualified := strings.CutPrefix(rest, "."); qualified {
		if view.name, rest, ok = readMySQLIdentifier(after); !ok {
			return mysqlViewReplacement{}, false
		}
		view.schema = first
	}
	if strings.HasPrefix(rest, ".") {
		return mysqlViewReplacement{}, false
	}
	return view, true
}

// startsWithSQLKeyword reports whether keyword comes next, as readSQLKeyword
// reads it.
func startsWithSQLKeyword(statement, keyword string) bool {
	_, ok := readSQLKeyword(statement, keyword)
	return ok
}

// readMySQLAlgorithm consumes ALGORITHM [=] and one of the three algorithms.
func readMySQLAlgorithm(statement string) (string, bool) {
	rest, ok := readSQLKeyword(statement, "ALGORITHM")
	if !ok {
		return statement, false
	}
	rest = readOptionalEquals(rest)
	for _, algorithm := range []string{"UNDEFINED", "MERGE", "TEMPTABLE"} {
		if after, ok := readSQLKeyword(rest, algorithm); ok {
			return after, true
		}
	}
	return statement, false
}

// readMySQLDefiner consumes DEFINER [=] and the account it names: CURRENT_USER,
// with or without its parentheses, or a user name and, after an @, a host. Each
// part is an identifier or a quoted string.
func readMySQLDefiner(statement string) (string, bool) {
	rest, ok := readSQLKeyword(statement, "DEFINER")
	if !ok {
		return statement, false
	}
	rest = readOptionalEquals(rest)
	if after, ok := readSQLKeyword(rest, "CURRENT_USER"); ok {
		if trimmed := strings.TrimLeft(after, " \t\r\n"); strings.HasPrefix(trimmed, "()") {
			after = trimmed[2:]
		}
		return after, true
	}
	if rest, ok = readMySQLAccountPart(rest); !ok {
		return statement, false
	}
	if after, host := strings.CutPrefix(rest, "@"); host {
		if rest, ok = readMySQLAccountPart(after); !ok {
			return statement, false
		}
	}
	return rest, true
}

// readMySQLSQLSecurity consumes SQL SECURITY and the mode it names. A second
// clause replaces the mode the first named; the SQL reading raises every
// statement that names DEFINER, wherever it does.
func readMySQLSQLSecurity(statement string) (mode, rest string, ok bool) {
	rest, ok = readSQLKeywords(statement, "SQL", "SECURITY")
	if !ok {
		return "", statement, false
	}
	for _, mode := range []string{PlanEffectSQLSecurityDefiner, PlanEffectSQLSecurityInvoker} {
		if after, ok := readSQLKeyword(rest, mode); ok {
			return mode, after, true
		}
	}
	return "", statement, false
}

// readOptionalEquals consumes leading whitespace and an equals sign where one
// comes next.
func readOptionalEquals(statement string) string {
	rest := strings.TrimLeft(statement, " \t\r\n")
	if after, ok := strings.CutPrefix(rest, "="); ok {
		return after
	}
	return rest
}

// readMySQLAccountPart consumes leading whitespace and one part of an account
// name: a string in single or double quotes, a quoted identifier, or a run of
// identifier characters. A quoted part is read without backslash escapes;
// keepsInvokerRights holds the statement to one view replacement in the other
// reading too.
func readMySQLAccountPart(statement string) (string, bool) {
	rest := strings.TrimLeft(statement, " \t\r\n")
	if rest == "" {
		return statement, false
	}
	switch rest[0] {
	case '\'', '"', '`':
		end := skipSQLQuoted(rest, 0, rest[0], false)
		if end < 2 || rest[end-1] != rest[0] {
			return statement, false
		}
		return rest[end:], true
	}
	end := 0
	for end < len(rest) && (identifierCharacter(rest[end]) || rest[end] == '.' || rest[end] == '-' || rest[end] == '%') {
		end++
	}
	if end == 0 {
		return statement, false
	}
	return rest[end:], true
}

// readMySQLIdentifier consumes leading whitespace and one identifier: a
// backtick-quoted one, in which a doubled backtick is a backtick and a
// backslash is itself, or a run of identifier characters. It returns the
// identifier as the server holds it.
func readMySQLIdentifier(statement string) (string, string, bool) {
	rest := strings.TrimLeft(statement, " \t\r\n")
	if rest == "" {
		return "", statement, false
	}
	if rest[0] == '`' {
		var name strings.Builder
		for index := 1; index < len(rest); index++ {
			if rest[index] != '`' {
				name.WriteByte(rest[index])
				continue
			}
			if index+1 < len(rest) && rest[index+1] == '`' {
				name.WriteByte('`')
				index++
				continue
			}
			if name.Len() == 0 {
				return "", statement, false
			}
			return name.String(), rest[index+1:], true
		}
		return "", statement, false
	}
	end := 0
	for end < len(rest) && identifierCharacter(rest[end]) {
		end++
	}
	if end == 0 {
		return "", statement, false
	}
	return rest[:end], rest[end:], true
}
