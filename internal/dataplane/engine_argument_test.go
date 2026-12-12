package dataplane_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// engineArgument is, for each function of this package that holds a document
// or a reading to an engine, the index of its engine argument.
var engineArgument = map[string]int{
	"DialectMatches":          0,
	"DecodePlan":              1,
	"DecodeNotePlan":          1,
	"SchemaSourceProblem":     1,
	"SchemaStructuralProblem": 1,
}

// engineFolds are the calls that turn a spelling of spec.target.engine into its
// family. postgres, pgx and mariadb are spellings these functions do not know,
// so an engine that reaches them unfolded refuses a resource the support gate
// admitted.
var engineFolds = []string{"fingerprint.DatabaseEngineFamily", "fingerprint.DatabaseEngineName"}

// foldedFields are the fields that hold an engine already folded where they
// are set. TestTheRunnersEngineFieldIsFoldedWhereItIsSet holds each to that.
var foldedFields = []string{"ExpectedDatabaseEngine"}

// engineCheckedPackages are the packages that pass spec.target.engine, or the
// Job's copy of it, to this package, with the calls each makes. A count that
// moves is a call added or removed: read it, then move the count.
var engineCheckedPackages = map[string]int{"controller": 3, "controllerwrite": 1, "runner": 7}

// packageFiles parses the non-test Go files of a package beside this one.
func packageFiles(t *testing.T, name string) []*ast.File {
	t.Helper()
	directory := filepath.Join("..", name)
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	// One file set, so a position names one place in the package: enclosing
	// finds a call's function by position.
	fileSet := token.NewFileSet()
	var files []*ast.File
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileSet, filepath.Join(directory, entry.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatalf("package %s has no Go files", name)
	}
	return files
}

// dataplaneImport is this package's import path.
const dataplaneImport = "github.com/stokaro/ptah-operator/internal/dataplane"

// parseEngineSource parses a sample file. A sample that imports nothing is
// given this package under its own name, so a row writes only what it tests.
func parseEngineSource(t *testing.T, source string) []*ast.File {
	t.Helper()
	if !strings.Contains(source, "import") {
		source = strings.Replace(source, "\n", "\nimport \""+dataplaneImport+"\"\n", 1)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "source.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %q: %v", source, err)
	}
	return []*ast.File{file}
}

func selectorName(expression ast.Expr) string {
	selector, ok := expression.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if receiver, ok := selector.X.(*ast.Ident); ok {
		return receiver.Name + "." + selector.Sel.Name
	}
	return ""
}

// engineReader walks one package's files for the engines it hands this
// package.
type engineReader struct {
	files []*ast.File
}

// functions are the package's functions and methods by name. A method and a
// function of one name are the same entry: the walk is by name.
func (r engineReader) functions() map[string][]*ast.FuncDecl {
	functions := map[string][]*ast.FuncDecl{}
	for _, file := range r.files {
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Body != nil {
				functions[function.Name.Name] = append(functions[function.Name.Name], function)
			}
		}
	}
	return functions
}

// parameterIndex is the position of name among function's parameters, or -1.
func parameterIndex(function *ast.FuncDecl, name string) int {
	index := 0
	for _, field := range function.Type.Params.List {
		if len(field.Names) == 0 {
			index++
			continue
		}
		for _, parameter := range field.Names {
			if parameter.Name == name {
				return index
			}
			index++
		}
	}
	return -1
}

// assignments are the values function gives the local name, and false when one
// of them cannot be read: a multi-value call, or a declaration with no value.
func assignments(function *ast.FuncDecl, name string) ([]ast.Expr, bool) {
	var values []ast.Expr
	readable := true
	ast.Inspect(function.Body, func(node ast.Node) bool {
		switch statement := node.(type) {
		case *ast.AssignStmt:
			for index, left := range statement.Lhs {
				if identifier, ok := left.(*ast.Ident); ok && identifier.Name == name {
					if len(statement.Rhs) != len(statement.Lhs) {
						readable = false
						continue
					}
					values = append(values, statement.Rhs[index])
				}
			}
		case *ast.ValueSpec:
			for index, identifier := range statement.Names {
				if identifier.Name == name {
					if len(statement.Values) != len(statement.Names) {
						readable = false
						continue
					}
					values = append(values, statement.Values[index])
				}
			}
		}
		return true
	})
	return values, readable
}

// callers are the calls in the package to a function or method named name.
func (r engineReader) callers(name string) []*ast.CallExpr {
	var calls []*ast.CallExpr
	for _, file := range r.files {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch callee := call.Fun.(type) {
			case *ast.Ident:
				if callee.Name == name {
					calls = append(calls, call)
				}
			case *ast.SelectorExpr:
				if callee.Sel.Name == name {
					calls = append(calls, call)
				}
			}
			return true
		})
	}
	return calls
}

// folded reports whether an engine argument written in function is folded to
// its family: a fold call, a field folded where it is set, or a local or a
// parameter every value of which is one of those. depth bounds the walk from a
// parameter to its callers.
func (r engineReader) folded(function *ast.FuncDecl, expression ast.Expr, depth int) error {
	switch value := expression.(type) {
	case *ast.ParenExpr:
		return r.folded(function, value.X, depth)
	case *ast.CallExpr:
		if slices.Contains(engineFolds, selectorName(value.Fun)) {
			return nil
		}
	case *ast.SelectorExpr:
		if slices.Contains(foldedFields, value.Sel.Name) {
			return nil
		}
	case *ast.Ident:
		if function == nil {
			return fmt.Errorf("%s is read at package scope", value.Name)
		}
		if depth == 0 {
			return fmt.Errorf("%s is not followed further", value.Name)
		}
		if index := parameterIndex(function, value.Name); index >= 0 {
			if uses := r.valueUses(function.Name.Name); uses != 0 {
				return fmt.Errorf("%s, whose parameter %s is the engine, is used as a value %d times, whose arguments the rule cannot read",
					function.Name.Name, value.Name, uses)
			}
			calls := r.callers(function.Name.Name)
			if len(calls) == 0 {
				return fmt.Errorf("parameter %s of %s has no caller in the package", value.Name, function.Name.Name)
			}
			for _, call := range calls {
				if index >= len(call.Args) {
					return fmt.Errorf("a call to %s passes no argument %d", function.Name.Name, index)
				}
				caller := r.enclosing(call)
				if caller == nil {
					return fmt.Errorf("a call to %s outside a function", function.Name.Name)
				}
				if err := r.folded(caller, call.Args[index], depth-1); err != nil {
					return fmt.Errorf("%s passes %s: %w", caller.Name.Name, function.Name.Name, err)
				}
			}
			return nil
		}
		values, readable := assignments(function, value.Name)
		if !readable || len(values) == 0 {
			return fmt.Errorf("%s in %s has no value the rule can read", value.Name, function.Name.Name)
		}
		for _, assigned := range values {
			if err := r.folded(function, assigned, depth); err != nil {
				return fmt.Errorf("%s = %w", value.Name, err)
			}
		}
		return nil
	}
	return fmt.Errorf("%s is not folded", describe(expression))
}

// describe names an expression for a refusal.
func describe(expression ast.Expr) string {
	switch value := expression.(type) {
	case *ast.CallExpr:
		if name := selectorName(value.Fun); name != "" {
			return name + "(...)"
		}
		if identifier, ok := value.Fun.(*ast.Ident); ok {
			return identifier.Name + "(...)"
		}
	case *ast.SelectorExpr:
		return "..." + value.Sel.Name
	case *ast.Ident:
		return value.Name
	}
	return fmt.Sprintf("%T", expression)
}

// enclosing is the function whose body holds call.
func (r engineReader) enclosing(call *ast.CallExpr) *ast.FuncDecl {
	for _, functions := range r.functions() {
		for _, function := range functions {
			if function.Body.Pos() <= call.Pos() && call.End() <= function.Body.End() {
				return function
			}
		}
	}
	return nil
}

// inspectWithParent walks node and hands visit each node with its parent.
func inspectWithParent(node ast.Node, visit func(node, parent ast.Node)) {
	var stack []ast.Node
	ast.Inspect(node, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		var parent ast.Node
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}
		visit(node, parent)
		stack = append(stack, node)
		return true
	})
}

// calledAs reports whether expression is the function of the call parent.
func calledAs(expression ast.Expr, parent ast.Node) bool {
	call, ok := parent.(*ast.CallExpr)
	return ok && call.Fun == expression
}

// valueUses counts the references to a function or method named name that do
// not call it: a function value, whose callers the rule cannot find.
func (r engineReader) valueUses(name string) int {
	uses := 0
	for _, file := range r.files {
		inspectWithParent(file, func(node, parent ast.Node) {
			switch reference := node.(type) {
			case *ast.SelectorExpr:
				if reference.Sel.Name == name && !calledAs(reference, parent) {
					uses++
				}
			case *ast.Ident:
				if reference.Name != name || calledAs(reference, parent) {
					return
				}
				switch parent.(type) {
				case *ast.FuncDecl, *ast.SelectorExpr:
					// The declaration's own name, or a selector's, which the
					// SelectorExpr case counts.
					return
				}
				uses++
			}
		})
	}
	return uses
}

// dataplaneName is the name a file refers to this package by, or "" when the
// file does not import it.
func dataplaneName(file *ast.File) string {
	for _, spec := range file.Imports {
		if spec.Path.Value != strconv.Quote(dataplaneImport) {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return "dataplane"
	}
	return ""
}

// refusals names each use of this package's engine-taking functions whose
// engine is not folded, and counts the uses it read. A use that is not a call
// is refused: the rule cannot see what a function value is later passed.
func (r engineReader) refusals() ([]string, int) {
	var refused []string
	read := 0
	for _, file := range r.files {
		local := dataplaneName(file)
		if local == "" {
			continue
		}
		if local == "." || local == "_" {
			refused = append(refused, fmt.Sprintf("this package imported as %q, which the rule cannot read", local))
			continue
		}
		inspectWithParent(file, func(node, parent ast.Node) {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return
			}
			receiver, ok := selector.X.(*ast.Ident)
			index, takesEngine := engineArgument[selector.Sel.Name]
			if !ok || receiver.Name != local || !takesEngine {
				return
			}
			read++
			name := "dataplane." + selector.Sel.Name
			if !calledAs(selector, parent) {
				refused = append(refused, fmt.Sprintf("%s is used as a value, whose arguments the rule cannot read", name))
				return
			}
			call := parent.(*ast.CallExpr)
			function, where := r.enclosing(call), "package scope"
			if function != nil {
				where = function.Name.Name
			}
			if index >= len(call.Args) {
				refused = append(refused, fmt.Sprintf("%s: %s has no engine argument", where, name))
				return
			}
			if err := r.folded(function, call.Args[index], 3); err != nil {
				refused = append(refused, fmt.Sprintf("%s: %s: %v", where, name, err))
			}
		})
	}
	slices.Sort(refused)
	return refused, read
}

// Every engine the controller, the manager's write admission and the runner
// hand this package is folded to its family first. dialectMatches itself does
// not fold: pkg/planread passes it the dialect a manifest recorded, where
// mariadb means MariaDB alone. A spec engine passed straight through refuses
// a target spelled pgx or mariadb that the support gate admitted, and nothing
// in the type system says so.
func TestEveryEngineReachesThisPackageFolded(t *testing.T) {
	t.Parallel()
	for name, calls := range engineCheckedPackages {
		refused, read := engineReader{files: packageFiles(t, name)}.refusals()
		if len(refused) != 0 {
			t.Errorf("internal/%s hands this package an engine it did not fold:\n%s", name, strings.Join(refused, "\n"))
		}
		if read != calls {
			t.Errorf("internal/%s makes %d calls the rule reads, want the %d it was written against", name, read, calls)
		}
	}
}

// The rule refuses each way an unfolded engine has reached, or could reach,
// one of these calls, and admits each way a folded one does.
func TestTheEngineRuleRefusesAnUnfoldedEngine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, source string
		refused      bool
	}{
		{"the spec's engine, converted", `package controller
func observe(schema *Schema) bool {
	return dataplane.DialectMatches(string(schema.Spec.Target.Engine), "postgres")
}`, true},
		{"a local holding the spec's engine", `package controller
func decode(schema *Schema, document []byte) {
	engine := schema.Spec.Target.Engine
	dataplane.DecodePlan(document, string(engine))
}`, true},
		{"a local assigned once folded and once not", `package controller
func decode(schema *Schema, document []byte) {
	engine := fingerprint.DatabaseEngineName(string(schema.Spec.Target.Engine))
	if pending != nil {
		engine = string(pending.Target.Engine)
	}
	dataplane.DecodePlan(document, engine)
}`, true},
		{"a parameter a caller fills unfolded", `package runner
func notes(plan []byte, engine string) { dataplane.DecodeNotePlan(plan, engine) }
func run(values map[string]string) { notes(nil, values["PTAH_EXPECTED_DATABASE_ENGINE"]) }`, true},
		{"a parameter nothing calls", `package runner
func notes(plan []byte, engine string) { dataplane.DecodeNotePlan(plan, engine) }`, true},
		{"the Job's variable read raw", `package runner
func check(stdout []byte, values map[string]string) {
	dataplane.SchemaSourceProblem(stdout, values["PTAH_EXPECTED_DATABASE_ENGINE"])
}`, true},
		{"a call through an import alias", `package controller
import plane "github.com/stokaro/ptah-operator/internal/dataplane"
func observe(schema *Schema) bool {
	return plane.DialectMatches(string(schema.Spec.Target.Engine), "postgres")
}`, true},
		{"a function value", `package controller
func decode(schema *Schema, document []byte) {
	decodePlan := dataplane.DecodePlan
	decodePlan(document, string(schema.Spec.Target.Engine))
}`, true},
		{"a call at package scope", `package controller
var matches = dataplane.DialectMatches(string(defaultEngine), "postgres")`, true},
		{"a helper reached through a function value", `package runner
func notes(plan []byte, engine string) { dataplane.DecodeNotePlan(plan, engine) }
func run(inputs Inputs) {
	notes(nil, inputs.ExpectedDatabaseEngine)
	report := notes
	report(nil, values["PTAH_EXPECTED_DATABASE_ENGINE"])
}`, true},
		{"the spec's engine folded", `package controller
func observe(schema *Schema) bool {
	return dataplane.DialectMatches(fingerprint.DatabaseEngineFamily(string(schema.Spec.Target.Engine)), "postgres")
}`, false},
		{"a local holding the folded engine", `package controller
func observe(schema *Schema) bool {
	family := fingerprint.DatabaseEngineName(string(schema.Spec.Target.Engine))
	return dataplane.DialectMatches(family, "postgres")
}`, false},
		{"the runner's folded field through a parameter", `package runner
func notes(plan []byte, engine string) { dataplane.DecodeNotePlan(plan, engine) }
func run(inputs Inputs) { notes(nil, inputs.ExpectedDatabaseEngine) }`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refused, read := engineReader{files: parseEngineSource(t, row.source)}.refusals()
			if read != 1 {
				t.Fatalf("the rule read %d calls, want 1", read)
			}
			if row.refused != (len(refused) == 1) {
				t.Fatalf("refused = %q, want refused %v", refused, row.refused)
			}
		})
	}
}

// The runner's field is admitted by name, so the rule holds every place that
// sets it: each value is a fold.
func TestTheRunnersEngineFieldIsFoldedWhereItIsSet(t *testing.T) {
	t.Parallel()
	refused, set := foldedFieldRefusals(packageFiles(t, "runner"))
	if len(refused) != 0 {
		t.Errorf("internal/runner sets a folded field to a value it did not fold:\n%s", strings.Join(refused, "\n"))
	}
	if set == 0 {
		t.Error("internal/runner sets ExpectedDatabaseEngine nowhere; the rule has gone stale")
	}
	unfolded := parseEngineSource(t, `package runner
func InputsFromEnvironment(values map[string]string) Inputs {
	return Inputs{ExpectedDatabaseEngine: values[envExpectedDatabaseEngine]}
}`)
	if refused, set := foldedFieldRefusals(unfolded); set != 1 || len(refused) != 1 {
		t.Fatalf("an unfolded field set %d times was refused as %q", set, refused)
	}
}

// foldedFieldRefusals names each place a folded field is set to anything but a
// fold call, and counts the places it is set.
func foldedFieldRefusals(files []*ast.File) ([]string, int) {
	var refused []string
	set := 0
	check := func(field string, value ast.Expr) {
		set++
		if call, ok := value.(*ast.CallExpr); !ok || !slices.Contains(engineFolds, selectorName(call.Fun)) {
			refused = append(refused, fmt.Sprintf("%s set to %s", field, describe(value)))
		}
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch value := node.(type) {
			case *ast.KeyValueExpr:
				if key, ok := value.Key.(*ast.Ident); ok && slices.Contains(foldedFields, key.Name) {
					check(key.Name, value.Value)
				}
			case *ast.AssignStmt:
				for index, left := range value.Lhs {
					if selector, ok := left.(*ast.SelectorExpr); ok && slices.Contains(foldedFields, selector.Sel.Name) &&
						len(value.Rhs) == len(value.Lhs) {
						check(selector.Sel.Name, value.Rhs[index])
					}
				}
			}
			return true
		})
	}
	return refused, set
}
