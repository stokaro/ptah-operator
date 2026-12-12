package e2e

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
)

// A line smoke counts as evidence for a line because it runs the rows the
// baseline's acceptance runs, not rows written beside them. The migration
// smoke and the migration lifecycle reach the gate and apply through the
// same two helpers, and the schema smoke and the engine lifecycle approve and
// settle through the same data-plane helpers. Each caller is read from its
// source, so a lifecycle that inlines a helper again, or a smoke that grows a
// step of its own in its place, fails here.
func TestLineSmokeRunsTheLifecycleHelpers(t *testing.T) {
	t.Parallel()
	calls := methodCalls(t, "migrations_lifecycle_e2e_test.go", "line_smoke_e2e_test.go", "dataplane_lifecycle_e2e_test.go")
	for _, test := range []struct {
		caller  string
		helpers []string
	}{
		{"migrationRun.engineMigrations", []string{"migrationAtTheGate", "approvedMigrationApplied"}},
		{"migrationRun.lineMigrationApplied", []string{"migrationAtTheGate", "approvedMigrationApplied"}},
		{"dataPlane.runEngineLifecycle", []string{"publishSchema", "createSchemaResource", "assertPlan", "createExactApproval", "waitForOneNewJob", "waitForInSync", "assertApprovalConsumed"}},
		{"dataPlane.lineSchemaApplied", []string{"publishSchema", "createSchemaResource", "assertPlan", "createExactApproval", "waitForOneNewJob", "waitForInSync", "assertApprovalConsumed"}},
	} {
		if err := callsInOrder(calls[test.caller], test.helpers); err != nil {
			t.Errorf("%s: %v", test.caller, err)
		}
	}
	// What the two migration helpers wrap is theirs alone: a caller that
	// makes one of these calls itself has a second copy of the lifecycle.
	wrapped := []string{"createMigrationResource", "waitForPhase", "assertAwaitingApproval", "assertPlanSequence",
		"approveAsAPerson", "assertApprovalStamped", "assertInSync", "assertRunProvenance", "assertDatabaseMigrated"}
	for _, caller := range []string{"migrationRun.engineMigrations", "migrationRun.lineMigrationApplied"} {
		for _, call := range calls[caller] {
			if slices.Contains(wrapped, call) && !(caller == "migrationRun.engineMigrations" && call == "waitForPhase") {
				t.Errorf("%s calls %s itself, which only the shared helpers may", caller, call)
			}
		}
	}
}

// The order check refuses what a regression would look like: a helper the
// caller dropped, or two it calls the other way round.
func TestCallsInOrderRefusesAMissingOrReorderedHelper(t *testing.T) {
	t.Parallel()
	helpers := []string{"migrationAtTheGate", "approvedMigrationApplied"}
	if err := callsInOrder([]string{"migrationPolicy", "migrationAtTheGate", "approvalName", "approvedMigrationApplied"}, helpers); err != nil {
		t.Errorf("callsInOrder() refused the smoke's own sequence: %v", err)
	}
	for name, calls := range map[string][]string{
		"inlined":   {"createDatabase", "createMigrationResource", "approveAsAPerson", "approvedMigrationApplied"},
		"reordered": {"approvedMigrationApplied", "migrationAtTheGate"},
		"empty":     nil,
	} {
		if err := callsInOrder(calls, helpers); err == nil {
			t.Errorf("callsInOrder() accepted the %s sequence %v", name, calls)
		}
	}
	// A method of another type with the same name is not the helper: the
	// reader keys calls by receiver type and method.
	calls := methodCallsIn(t, "smoke.go", `package e2e
func (m *migrationRun) lineMigrationApplied() { m.other.migrationAtTheGate(); m.approvedMigrationApplied("a") }
func (d *dataPlane) lineMigrationApplied() { d.migrationAtTheGate() }
`)
	if got := calls["migrationRun.lineMigrationApplied"]; !slices.Equal(got, []string{"approvedMigrationApplied"}) {
		t.Errorf("methodCallsIn() = %v, want only the receiver's own call", got)
	}
	if got := calls["dataPlane.lineMigrationApplied"]; !slices.Equal(got, []string{"migrationAtTheGate"}) {
		t.Errorf("methodCallsIn() = %v, want the data plane's call under its own type", got)
	}
}

// callsInOrder is nil when calls holds every helper, in the helpers' order.
func callsInOrder(calls, helpers []string) error {
	at := 0
	for _, helper := range helpers {
		index := slices.Index(calls[at:], helper)
		if index < 0 {
			return fmt.Errorf("does not call %s after %s, in %v", helper, strings.Join(helpers[:slices.Index(helpers, helper)], ", "), calls)
		}
		at += index + 1
	}
	return nil
}

// methodCalls reads the files and returns, for each method by receiver type
// and name, the methods it calls on its own receiver, in source order.
func methodCalls(t *testing.T, files ...string) map[string][]string {
	t.Helper()
	calls := map[string][]string{}
	for _, file := range files {
		for method, called := range methodCallsIn(t, file, nil) {
			calls[method] = called
		}
	}
	if len(calls) == 0 {
		t.Fatalf("no method was read from %v", files)
	}
	return calls
}

func methodCallsIn(t *testing.T, file string, source any) map[string][]string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][]string{}
	for _, declaration := range parsed.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Recv == nil || len(function.Recv.List) != 1 || len(function.Recv.List[0].Names) != 1 {
			continue
		}
		star, ok := function.Recv.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		receiverType, ok := star.X.(*ast.Ident)
		if !ok {
			continue
		}
		receiver := function.Recv.List[0].Names[0].Name
		key := receiverType.Name + "." + function.Name.Name
		calls[key] = []string{}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
				if identifier, ok := selector.X.(*ast.Ident); ok && identifier.Name == receiver {
					calls[key] = append(calls[key], selector.Sel.Name)
				}
			}
			return true
		})
	}
	return calls
}
