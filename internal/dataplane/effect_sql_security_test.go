package dataplane_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// keptInvoker is the plan the runner harness captured from the pinned Ptah for
// a body change of a view held and declared as SQL SECURITY INVOKER: CREATE OR
// REPLACE SQL SECURITY INVOKER VIEW, with an effect that records sql_security
// INVOKER before and after.
const keptInvoker = "differing/plan-view-sql-security-kept.json"

// sqlSecurityOf edits the sql_security property of effect.
func sqlSecurityOf(effect map[string]any, edit func(property map[string]any)) {
	for _, property := range effect["properties"].([]any) {
		if property := property.(map[string]any); property["name"] == dataplane.PlanEffectSQLSecurity {
			edit(property)
		}
	}
}

// respellMySQLView writes the view's name in the captured statement as
// spelling.
func respellMySQLView(t *testing.T, sql, spelling string) string {
	t.Helper()
	const captured = "`differs_notes_view`"
	if count := strings.Count(sql, captured); count != 1 {
		t.Fatalf("the captured statement names %s %d times, want once: %s", captured, count, sql)
	}
	return strings.Replace(sql, captured, spelling, 1)
}

// withoutSecurityDefiner is privileges without SecurityDefiner.
func withoutSecurityDefiner(privileges []string) []string {
	return slices.DeleteFunc(slices.Clone(privileges), func(kind string) bool { return kind == "SecurityDefiner" })
}

// mysqlFromSQL is how the plan reads on MySQL without its effects.
func mysqlFromSQL(t *testing.T, plan []byte) []string {
	t.Helper()
	decoded, err := dataplane.DecodePlan(editStatement(t, plan, func(statement map[string]any) {
		delete(statement, "effects")
	}), "MySQL")
	if err != nil {
		t.Fatal(err)
	}
	return decoded.PrivilegeChanges
}

// A view that reads with its readers' rights checks each reader's own rights
// on what it reads, whoever defined it. Replacing it with SQL SECURITY INVOKER,
// where Ptah records INVOKER before and after, changes no rights, on MySQL and
// on MariaDB. The same plan without its effect reads its SQL, which raises
// every view a statement replaces: the control that shows the effect decided.
func TestDecodePlanLetsAMySQLViewKeepItsInvokerRights(t *testing.T) {
	t.Parallel()

	data := loadCapture(t, keptInvoker)
	for _, dialect := range []string{"mysql", "mariadb"} {
		t.Run(dialect, func(t *testing.T) {
			t.Parallel()
			plan := bytes.Replace(data, []byte(`"dialect": "mysql"`), []byte(`"dialect": "`+dialect+`"`), 1)
			if !bytes.Contains(plan, []byte(`"dialect": "`+dialect+`"`)) {
				t.Fatalf("the capture names no dialect to read as %s", dialect)
			}
			decoded, err := dataplane.DecodePlan(plan, "MySQL")
			if err != nil {
				t.Fatalf("DecodePlan() error = %v", err)
			}
			if len(decoded.Statements) != 1 || !strings.Contains(decoded.Statements[0].SQL, "SQL SECURITY INVOKER") {
				t.Fatalf("the capture holds %+v, want one statement that states INVOKER", decoded.Statements)
			}
			if len(decoded.PrivilegeChanges) != 0 {
				t.Fatalf("PrivilegeChanges = %q, want none", decoded.PrivilegeChanges)
			}
		})
	}
	if sql := mysqlFromSQL(t, data); !slices.Equal(sql, []string{"SecurityDefiner"}) {
		t.Fatalf("the plan without its effect reads %q, want SecurityDefiner", sql)
	}
}

// The view a DEFINER view reads with is its definer's, and a replacement can
// make another account the definer, so a view held as DEFINER is raised
// whatever its effect says after: a replacement that keeps it DEFINER, and one
// that turns invoker rights on. Both plans are what the pinned Ptah wrote.
func TestDecodePlanRaisesAMySQLViewHeldAsDefiner(t *testing.T) {
	t.Parallel()

	for _, file := range []string{
		"differing/plan-view-definer-named.json",
		"runner-harness/documents/differs-view-invoker-declared-mysql/plan/4-saved-plan.json",
	} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			data := loadCapture(t, file)
			decoded, err := dataplane.DecodePlan(data, "MySQL")
			if err != nil {
				t.Fatalf("DecodePlan() error = %v", err)
			}
			effects := decoded.Statements[0].Effects
			if len(effects) != 1 || propertyOf(effects[0], dataplane.PlanEffectSQLSecurity) == nil ||
				string(propertyOf(effects[0], dataplane.PlanEffectSQLSecurity).Before) != `"DEFINER"` {
				t.Fatalf("effects = %+v, want one that records the view held as DEFINER", effects)
			}
			if !slices.Contains(decoded.PrivilegeChanges, "SecurityDefiner") {
				t.Fatalf("PrivilegeChanges = %q, want SecurityDefiner", decoded.PrivilegeChanges)
			}
		})
	}
}

// Where the effect does not plainly say the view read with its readers' rights
// before the statement and still does, the statement is read from its SQL,
// which raises it. Each row edits the captured plan in one way.
func TestDecodePlanReadsTheSQLWhereTheSQLSecurityEffectDoesNotDescribeTheStatement(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name string
		edit func(t *testing.T, statement, effect map[string]any)
	}{
		{"no effects", func(_ *testing.T, statement, _ map[string]any) { delete(statement, "effects") }},
		{"DEFINER before", func(_ *testing.T, _, effect map[string]any) {
			sqlSecurityOf(effect, func(property map[string]any) { property["before"], property["changed"] = "DEFINER", true })
		}},
		{"DEFINER after", func(_ *testing.T, _, effect map[string]any) {
			sqlSecurityOf(effect, func(property map[string]any) { property["after"], property["changed"] = "DEFINER", true })
		}},
		{"a mode in lower case", func(_ *testing.T, _, effect map[string]any) {
			sqlSecurityOf(effect, func(property map[string]any) { property["before"] = "invoker" })
		}},
		{"changed beside equal values", func(_ *testing.T, _, effect map[string]any) {
			sqlSecurityOf(effect, func(property map[string]any) { property["changed"] = true })
		}},
		{"no value before", func(_ *testing.T, _, effect map[string]any) {
			sqlSecurityOf(effect, func(property map[string]any) { delete(property, "before"); property["changed"] = true })
		}},
		{"a null value after", func(_ *testing.T, _, effect map[string]any) {
			sqlSecurityOf(effect, func(property map[string]any) { property["after"], property["changed"] = nil, true })
		}},
		{"a value that is not a string", func(_ *testing.T, _, effect map[string]any) {
			sqlSecurityOf(effect, func(property map[string]any) { property["before"], property["after"] = true, true })
		}},
		{"no sql_security", func(_ *testing.T, _, effect map[string]any) { effect["properties"] = []any{} }},
		{"sql_security twice", func(_ *testing.T, _, effect map[string]any) {
			properties := effect["properties"].([]any)
			effect["properties"] = append(properties, properties[0])
		}},
		{"alter for a replace", func(_ *testing.T, _, effect map[string]any) { effect["action"] = "alter" }},
		{"create for a replace", func(_ *testing.T, _, effect map[string]any) { effect["action"] = "create" }},
		{"another kind of object", func(_ *testing.T, _, effect map[string]any) {
			effect["object"].(map[string]any)["kind"] = "table"
		}},
		{"another version", func(_ *testing.T, _, effect map[string]any) { effect["version"] = 2 }},
		{"an effect for another view", func(_ *testing.T, _, effect map[string]any) {
			effect["object"].(map[string]any)["name"] = "unrelated_view"
		}},
		{"an effect for the view's name in another case", func(_ *testing.T, _, effect map[string]any) {
			effect["object"].(map[string]any)["name"] = "Differs_Notes_View"
		}},
		{"a second record for the view", func(_ *testing.T, statement, effect map[string]any) {
			statement["effects"] = []any{effect, effect}
		}},
		{"a record the operator does not read beside it", func(_ *testing.T, statement, effect map[string]any) {
			statement["effects"] = []any{effect, map[string]any{"version": 2, "object": "anything"}}
		}},
		{"a view in another database", func(t *testing.T, statement, _ map[string]any) {
			statement["sql"] = respellMySQLView(t, statement["sql"].(string), "`shop`.`differs_notes_view`")
		}},
		{"a view name with a third part", func(t *testing.T, statement, _ map[string]any) {
			statement["sql"] = respellMySQLView(t, statement["sql"].(string),
				"`harness_differs_view_invoker_body_mysql`.`differs_notes_view`.`more`")
		}},
		{"a comment before the view's name", func(t *testing.T, statement, _ map[string]any) {
			statement["sql"] = respellMySQLView(t, statement["sql"].(string), "/* x */ `differs_notes_view`")
		}},
		{"a statement that names no mode", func(_ *testing.T, statement, _ map[string]any) {
			statement["sql"] = strings.Replace(statement["sql"].(string), "SQL SECURITY INVOKER ", "", 1)
		}},
		{"a statement that names DEFINER", func(_ *testing.T, statement, _ map[string]any) {
			statement["sql"] = strings.Replace(statement["sql"].(string), "SQL SECURITY INVOKER", "SQL SECURITY DEFINER", 1)
		}},
		{"a statement that names its mode twice", func(_ *testing.T, statement, _ map[string]any) {
			statement["sql"] = strings.Replace(statement["sql"].(string), "SQL SECURITY INVOKER", "SQL SECURITY DEFINER SQL SECURITY INVOKER", 1)
		}},
		{"an executable comment around the statement", func(_ *testing.T, statement, _ map[string]any) {
			statement["sql"] = "/*!50001 " + statement["sql"].(string) + " */"
		}},
		{"a second statement in the SQL", func(_ *testing.T, statement, _ map[string]any) {
			statement["sql"] = statement["sql"].(string) + "; CREATE OR REPLACE VIEW `other_view` AS SELECT 1"
		}},
		// The server reads a backslash in a string as an escape or as itself,
		// as its sql_mode says, so each statement is read both ways. Each row
		// is one view replacement in one reading and two statements in the
		// other.
		{"a second statement only the reading without escapes sees", func(_ *testing.T, statement, _ map[string]any) {
			statement["sql"] = statement["sql"].(string) + ", 'a\\'; CREATE OR REPLACE VIEW `other_view` AS SELECT 1; -- '"
		}},
		{"a second statement only the reading with escapes sees", func(_ *testing.T, statement, _ map[string]any) {
			statement["sql"] = statement["sql"].(string) + ", 'a\\'';CREATE OR REPLACE VIEW `other_view` AS SELECT 1;-- '"
		}},
		{"a definer that holds a backslash", func(_ *testing.T, statement, _ map[string]any) {
			statement["sql"] = strings.Replace(statement["sql"].(string), "CREATE OR REPLACE ",
				"CREATE OR REPLACE DEFINER='a\\'@'%' ", 1)
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			edited := editStatement(t, loadCapture(t, keptInvoker), func(statement map[string]any) {
				row.edit(t, statement, statement["effects"].([]any)[0].(map[string]any))
			})
			decoded, err := dataplane.DecodePlan(edited, "MySQL")
			if err != nil {
				t.Fatalf("DecodePlan() error = %v", err)
			}
			if want := mysqlFromSQL(t, edited); !slices.Equal(decoded.PrivilegeChanges, want) || !slices.Contains(want, "SecurityDefiner") {
				t.Fatalf("PrivilegeChanges = %q, want the SQL's %q, which raises SecurityDefiner", decoded.PrivilegeChanges, want)
			}
		})
	}
}

// The effect is read where the statement names its view however it is spelled
// and whatever clauses come before VIEW. A DEFINER clause names who defines the
// view, which an INVOKER view does not read with: the clause is still raised
// as Definer, from the SQL, and only SecurityDefiner goes. Each row is the
// captured plan with one edit, which its SQL raises as SecurityDefiner and its
// effect does not.
func TestDecodePlanReadsTheSQLSecurityEffectWhateverTheSpelling(t *testing.T) {
	t.Parallel()

	replaceHead := func(head string) func(*testing.T, map[string]any) {
		return func(t *testing.T, statement map[string]any) {
			t.Helper()
			sql := statement["sql"].(string)
			const captured = "CREATE OR REPLACE SQL SECURITY INVOKER VIEW "
			if !strings.HasPrefix(sql, captured) {
				t.Fatalf("the captured statement starts otherwise: %s", sql)
			}
			statement["sql"] = head + strings.TrimPrefix(sql, captured)
		}
	}
	for name, edit := range map[string]func(*testing.T, map[string]any){
		"in lower case":           replaceHead("create or replace sql security invoker view "),
		"with an algorithm":       replaceHead("CREATE OR REPLACE ALGORITHM = MERGE SQL SECURITY INVOKER VIEW "),
		"with the definer":        replaceHead("CREATE OR REPLACE DEFINER=`harness_view_own`@`%` SQL SECURITY INVOKER VIEW "),
		"after the mode":          replaceHead("CREATE OR REPLACE SQL SECURITY INVOKER DEFINER = 'app'@'10.0.0.%' VIEW "),
		"with CURRENT_USER":       replaceHead("CREATE OR REPLACE DEFINER = CURRENT_USER() SQL SECURITY INVOKER VIEW "),
		"with a definer unquoted": replaceHead("CREATE OR REPLACE DEFINER=app@localhost SQL SECURITY INVOKER VIEW "),
		"with its database": func(t *testing.T, statement map[string]any) {
			statement["sql"] = respellMySQLView(t, statement["sql"].(string), "`harness_differs_view_invoker_body_mysql`.`differs_notes_view`")
		},
		"unquoted": func(t *testing.T, statement map[string]any) {
			statement["sql"] = respellMySQLView(t, statement["sql"].(string), "differs_notes_view")
		},
		"as ALTER VIEW": func(t *testing.T, statement map[string]any) {
			replaceHead("ALTER SQL SECURITY INVOKER VIEW ")(t, statement)
			statement["effects"].([]any)[0].(map[string]any)["action"] = "alter"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			edited := editStatement(t, loadCapture(t, keptInvoker), func(statement map[string]any) { edit(t, statement) })
			decoded, err := dataplane.DecodePlan(edited, "MySQL")
			if err != nil {
				t.Fatalf("DecodePlan() error = %v", err)
			}
			sql := mysqlFromSQL(t, edited)
			if !slices.Contains(sql, "SecurityDefiner") {
				t.Fatalf("the SQL reads %q, want SecurityDefiner, so a row that read the SQL would be seen", sql)
			}
			if want := withoutSecurityDefiner(sql); !slices.Equal(decoded.PrivilegeChanges, want) {
				t.Fatalf("PrivilegeChanges = %q, want the SQL's %q without SecurityDefiner", decoded.PrivilegeChanges, want)
			}
		})
	}
}
