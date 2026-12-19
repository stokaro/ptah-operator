package planview_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/planview"
	"github.com/stokaro/ptah-operator/pkg/planread"
	"github.com/stokaro/ptah-operator/pkg/planread/planreadtest"
)

// loadForDisplay reads a plan a newer Ptah could have written, the way the plan
// command does.
func loadForDisplay(t *testing.T, statements []string) planread.DisplayPlan {
	t.Helper()
	lab := planreadtest.NewLab(t, "storefront")
	lab.SetCurrent(t, lab.PublishDocument(t, planreadtest.DocumentWithUnreadFields(t, statements), "v1"))
	plan, err := planread.LoadForDisplay(context.Background(), lab.Client(), planreadtest.Namespace, "storefront", planread.Current)
	if err != nil {
		t.Fatalf("LoadForDisplay() error = %v", err)
	}
	return plan
}

// The reader is told which fields went unread, by name, and is told to read the
// plan whole before approving it. The statements read as they always do.
func TestRenderTextNamesUnreadFieldsAndPrintsNoValue(t *testing.T) {
	t.Parallel()
	view := loadForDisplay(t, []string{"CREATE TABLE customers (id BIGINT PRIMARY KEY)"})

	var rendered bytes.Buffer
	if err := planview.RenderDisplay(&rendered, view); err != nil {
		t.Fatalf("RenderDisplay() error = %v", err)
	}

	for _, want := range []string{
		"Unread fields:  provider_options, statements[].inputs (",
		"read this plan with a plugin at the operator's version before you approve it",
		"Statement 1 of 1: safe\nCREATE TABLE customers (id BIGINT PRIMARY KEY);\n",
	} {
		if !strings.Contains(rendered.String(), want) {
			t.Fatalf("the text output does not carry %q:\n%s", want, rendered.String())
		}
	}
	if strings.Contains(rendered.String(), planreadtest.UnreadValue) {
		t.Fatalf("the text output prints a value it did not read:\n%s", rendered.String())
	}
}

// A plan with nothing unread has no such line, so the line says something when
// it is there.
func TestRenderTextHasNoUnreadLineForAPlanItReadsWhole(t *testing.T) {
	t.Parallel()
	lab := planreadtest.NewLab(t, "storefront")
	plan, _ := lab.Publish(t, []string{"CREATE TABLE customers (id BIGINT PRIMARY KEY)"}, "v1")
	lab.SetCurrent(t, plan)

	var rendered bytes.Buffer
	if err := planview.Render(&rendered, load(t, lab, planread.Current), planview.Text); err != nil {
		t.Fatalf("Render(text) error = %v", err)
	}
	if strings.Contains(rendered.String(), "Unread") {
		t.Fatalf("the text output speaks of unread fields on a plan it read whole:\n%s", rendered.String())
	}
}

// A plan read whole prints one text through either read, which is what lets the
// plan command take the display read for it and approve take Load.
func TestRenderPrintsTheSameTextThroughEitherRead(t *testing.T) {
	t.Parallel()
	lab := planreadtest.NewLab(t, "storefront")
	plan, _ := lab.Publish(t, []string{"CREATE TABLE customers (id BIGINT PRIMARY KEY)"}, "v1")
	lab.SetCurrent(t, plan)
	shown, err := planread.LoadForDisplay(context.Background(), lab.Client(), planreadtest.Namespace, "storefront", planread.Current)
	if err != nil {
		t.Fatalf("LoadForDisplay() error = %v", err)
	}

	var whole, displayed bytes.Buffer
	if err := planview.Render(&whole, load(t, lab, planread.Current), planview.Text); err != nil {
		t.Fatalf("Render(text) error = %v", err)
	}
	if err := planview.RenderDisplay(&displayed, shown); err != nil {
		t.Fatalf("RenderDisplay() error = %v", err)
	}
	if whole.Len() == 0 || whole.String() != displayed.String() {
		t.Fatalf("the two reads print\n%s\nand\n%s", whole.String(), displayed.String())
	}
}

// A raised severity still says whose each rating is when the plan has unread
// fields, though the plan comes with no document to read Ptah's rating from.
func TestRenderTextSaysWhoRatedAStatementOfAPlanWithUnreadFields(t *testing.T) {
	t.Parallel()
	view := loadForDisplay(t, []string{`ALTER TABLE "customers" ALTER COLUMN "email" DROP DEFAULT`})

	var rendered bytes.Buffer
	if err := planview.RenderDisplay(&rendered, view); err != nil {
		t.Fatalf("RenderDisplay() error = %v", err)
	}
	if want := "destructive as this plugin reads it; Ptah rated it safe"; !strings.Contains(rendered.String(), want) {
		t.Fatalf("the text output does not carry %q:\n%s", want, rendered.String())
	}
}

// load reads a schema's plan the way the plugin does before rendering it.
func load(t *testing.T, lab *planreadtest.Lab, selection planread.Selection) planread.Plan {
	t.Helper()
	plan, err := planread.Load(context.Background(), lab.Client(), planreadtest.Namespace, "storefront", selection)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	return plan
}

// The SQL a reader pipes somewhere else is the SQL the plan holds: the same
// statements, in the same order, with nothing re-split on a semicolon. A
// function body, a string literal and a comment all carry semicolons that are
// not statement boundaries.
func TestRenderSQLKeepsTheStatementsThePlanHolds(t *testing.T) {
	t.Parallel()
	statements := []string{
		"CREATE TABLE customers (id BIGINT PRIMARY KEY)",
		"CREATE FUNCTION touch() RETURNS trigger AS $$ BEGIN NEW.seen := now(); RETURN NEW; END; $$ LANGUAGE plpgsql",
		"COMMENT ON TABLE customers IS 'one; two; three'",
		"-- a comment with a semicolon;\nALTER TABLE customers ADD COLUMN email TEXT",
	}
	lab := planreadtest.NewLab(t, "storefront")
	plan, _ := lab.Publish(t, statements, "v1")
	lab.SetCurrent(t, plan)
	view := load(t, lab, planread.Current)

	var rendered bytes.Buffer
	if err := planview.Render(&rendered, view, planview.SQL); err != nil {
		t.Fatalf("Render(sql) error = %v", err)
	}

	// Each statement comes out whole, in order, terminated once. Written as
	// equality because the semicolons inside these statements are exactly what
	// a renderer that re-split would cut on, and a looser assertion would not
	// see the difference.
	var want strings.Builder
	for _, statement := range statements {
		want.WriteString(statement)
		want.WriteString(";\n")
	}
	if rendered.String() != want.String() {
		t.Fatalf("the rendered SQL is\n%s\nand the plan holds\n%s", rendered.String(), want.String())
	}
}

// The JSON a reader saves is the document the store verified, so it still
// matches the content digest printed beside it.
func TestRenderJSONIsTheStoredDocument(t *testing.T) {
	t.Parallel()
	lab := planreadtest.NewLab(t, "storefront")
	plan, document := lab.Publish(t, []string{"CREATE TABLE customers (id BIGINT PRIMARY KEY)"}, "v1")
	lab.SetCurrent(t, plan)
	view := load(t, lab, planread.Current)

	var rendered bytes.Buffer
	if err := planview.Render(&rendered, view, planview.JSON); err != nil {
		t.Fatalf("Render(json) error = %v", err)
	}

	// One trailing newline is the only difference a terminal needs.
	if got := bytes.TrimSuffix(rendered.Bytes(), []byte("\n")); !bytes.Equal(got, document) {
		t.Fatalf("the JSON output is %d bytes and the stored document is %d", len(got), len(document))
	}
}

// The default output says what the plan is before it says what it does, and
// says nothing about how it is stored.
func TestRenderTextNamesThePlanAndNotItsChunks(t *testing.T) {
	t.Parallel()
	lab := planreadtest.NewLab(t, "storefront")
	plan, _ := lab.Publish(t, []string{"CREATE TABLE customers (id BIGINT PRIMARY KEY)"}, "v1")
	lab.SetApplied(t, plan)
	view := load(t, lab, planread.Applied)

	var rendered bytes.Buffer
	if err := planview.Render(&rendered, view, planview.Text); err != nil {
		t.Fatalf("Render(text) error = %v", err)
	}

	text := rendered.String()
	for _, want := range []string{
		"application/storefront",
		"applied (" + plan.Name + ")",
		plan.Spec.Fingerprint,
		plan.Spec.ContentDigest,
		"postgresql",
		"CREATE TABLE customers",
		"Applied:",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the text output does not carry %q:\n%s", want, text)
		}
	}
	// The ConfigMaps are how the plan is stored, not what it says.
	if strings.Contains(text, plan.Spec.Chunks[0].Name) {
		t.Fatalf("the text output names a chunk ConfigMap:\n%s", text)
	}
}

// The text output says which kinds of authority a plan changes, the way it
// says whether the plan is destructive, so a reviewer knows what to look for
// in the SQL below it. The recorded kinds are what held the plan; a kind only
// this plugin reads in the SQL is shown apart and marked, because a plugin and
// a manager of different builds can disagree and the manager did not wait for
// it.
func TestRenderTextNamesThePrivilegeChanges(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name       string
		statements []string
		recorded   []operatorv1alpha1.PrivilegeChange
		want       string
	}{
		{
			name:       "no privilege change",
			statements: []string{"CREATE TABLE customers (id BIGINT PRIMARY KEY)"},
			want:       "Privileges:     none\n",
		},
		{
			name: "found in the SQL",
			statements: []string{
				`GRANT SELECT ON TABLE "public"."customers" TO PUBLIC`,
				`CREATE OR REPLACE FUNCTION "public"."tenant"() RETURNS text AS $$ SELECT 'a' $$ LANGUAGE sql SECURITY DEFINER`,
			},
			recorded: []operatorv1alpha1.PrivilegeChange{
				operatorv1alpha1.PrivilegeChangeGrant, operatorv1alpha1.PrivilegeChangeSecurityDefiner,
				operatorv1alpha1.PrivilegeChangeFunctionReplacement,
			},
			want: "Privileges:     Grant, SecurityDefiner, FunctionReplacement\n",
		},
		{
			name:       "recorded by a plan object this build reads differently",
			statements: []string{"CREATE TABLE customers (id BIGINT PRIMARY KEY)"},
			recorded:   []operatorv1alpha1.PrivilegeChange{operatorv1alpha1.PrivilegeChangeOwnership},
			want:       "Privileges:     Ownership\n",
		},
		{
			name:       "found in the SQL and not recorded",
			statements: []string{`ALTER TABLE "public"."customers" OWNER TO "app"`},
			want:       "Privileges:     Ownership (read by this plugin, not recorded)\n",
		},
		{
			name: "some recorded, some not",
			statements: []string{
				`ALTER TABLE "public"."customers" OWNER TO "app"`,
				`GRANT SELECT ON TABLE "public"."customers" TO PUBLIC`,
			},
			recorded: []operatorv1alpha1.PrivilegeChange{operatorv1alpha1.PrivilegeChangeGrant},
			want:     "Privileges:     Grant; Ownership (read by this plugin, not recorded)\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			lab := planreadtest.NewLab(t, "storefront")
			plan := lab.PublishDocument(t, planreadtest.Document(t, test.statements), "v1",
				func(spec *operatorv1alpha1.PtahSchemaPlanSpec) { spec.PrivilegeChanges = test.recorded })
			lab.SetCurrent(t, plan)
			view := load(t, lab, planread.Current)
			var rendered bytes.Buffer
			if err := planview.Render(&rendered, view, planview.Text); err != nil {
				t.Fatalf("Render(text) error = %v", err)
			}
			if !strings.Contains(rendered.String(), "\n"+test.want) {
				t.Fatalf("the text output does not carry %q:\n%s", test.want, rendered.String())
			}
		})
	}
}

// Since Ptah v0.30.0 a plan can carry notes beside its statements, each before
// the statement it names or after the last. The text output prints each where
// Ptah placed it, cleaned as a reason is, and -o sql prints none: a note runs
// nothing and is not SQL.
func TestRenderTextPrintsEachNoteWhereThePlanPlacesIt(t *testing.T) {
	t.Parallel()
	var decoded map[string]any
	if err := json.Unmarshal(planreadtest.Document(t, []string{
		"CREATE TABLE customers (id BIGINT PRIMARY KEY)",
		"CREATE TABLE orders (id BIGINT PRIMARY KEY)",
	}), &decoded); err != nil {
		t.Fatal(err)
	}
	decoded["annotations"] = []any{
		map[string]any{"before": 0, "text": "first note"},
		map[string]any{"before": 1, "text": "between\x1b[2J the two"},
		map[string]any{"before": 2, "text": "last note"},
	}
	document, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	lab := planreadtest.NewLab(t, "storefront")
	lab.SetCurrent(t, lab.PublishDocument(t, document, "v1"))
	view := load(t, lab, planread.Current)
	if len(view.Notes) != 3 {
		t.Fatalf("Notes = %#v, want the three the plan holds", view.Notes)
	}

	var rendered bytes.Buffer
	if err := planview.Render(&rendered, view, planview.Text); err != nil {
		t.Fatalf("Render(text) error = %v", err)
	}
	text := rendered.String()
	order := []string{
		"Notes:          3",
		"Note: first note\n",
		"Statement 1 of 2",
		`Note: between\x1b[2J the two` + "\n",
		"Statement 2 of 2",
		"Note: last note\n",
	}
	at := 0
	for _, want := range order {
		found := strings.Index(text[at:], want)
		if found < 0 {
			t.Fatalf("the text output does not carry %q after byte %d:\n%s", want, at, text)
		}
		at += found + len(want)
	}

	rendered.Reset()
	if err := planview.Render(&rendered, view, planview.SQL); err != nil {
		t.Fatalf("Render(sql) error = %v", err)
	}
	if strings.Contains(rendered.String(), "note") {
		t.Fatalf("-o sql prints a note:\n%s", rendered.String())
	}
}

// A reviewer sees each change the plan records as able to alter a value before
// the statements, with its table, column and both types, in the plan's order,
// cleaned as a note is. Text a terminal would act on is printed as text, and the
// record of a newer Ptah's display read carries the same lines. -o sql carries
// none of them.
func TestRenderTextNamesEachRounding(t *testing.T) {
	t.Parallel()
	var decoded map[string]any
	if err := json.Unmarshal(planreadtest.Document(t, []string{
		`ALTER TABLE "public"."prices" ALTER COLUMN "amount" TYPE numeric(10,2)`,
		`ALTER TABLE "public"."events" ALTER COLUMN "at" TYPE timestamp(0)`,
	}), &decoded); err != nil {
		t.Fatal(err)
	}
	decoded["roundings"] = []any{
		map[string]any{"table": "public.prices", "column": "amount", "held_type": "numeric(10,4)", "declared_type": "numeric(10,2)"},
		map[string]any{
			"table": "public.events", "column": "at", "held_type": "timestamp(6) without time zone",
			"declared_type": "timestamp(0) without time zone", "temporal": true,
		},
	}
	document, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	lab := planreadtest.NewLab(t, "storefront")
	lab.SetCurrent(t, lab.PublishDocument(t, document, "v1"))
	view := load(t, lab, planread.Current)

	var rendered bytes.Buffer
	if err := planview.Render(&rendered, view, planview.Text); err != nil {
		t.Fatalf("Render(text) error = %v", err)
	}
	text := rendered.String()
	order := []string{
		"Roundings:      2\n",
		"\nRounding 1 of 2: table public.prices, column amount, from numeric(10,4) to numeric(10,2)\n",
		"Rounding 2 of 2: table public.events, column at, from timestamp(6) without time zone to timestamp(0) without time zone\n",
		"\nStatement 1 of 2",
		"Statement 2 of 2",
	}
	at := 0
	for _, want := range order {
		found := strings.Index(text[at:], want)
		if found < 0 {
			t.Fatalf("the text output does not carry %q after byte %d:\n%s", want, at, text)
		}
		at += found + len(want)
	}

	rendered.Reset()
	if err := planview.Render(&rendered, view, planview.SQL); err != nil {
		t.Fatalf("Render(sql) error = %v", err)
	}
	if strings.Contains(rendered.String(), "Rounding") || strings.Contains(rendered.String(), "numeric(10,4)") {
		t.Fatalf("-o sql prints a rounding:\n%s", rendered.String())
	}
}

// A rounding whose text a terminal would act on is printed as text. The
// decoder refuses a control character in a record, so the display is given one
// directly.
func TestRenderTextCleansARounding(t *testing.T) {
	t.Parallel()
	var rendered bytes.Buffer
	plan := planread.DisplayPlan{
		Namespace: "shop", Schema: "storefront", Selection: planread.Current,
		Roundings: []planread.Rounding{{Table: "public.prices\x1b[2J", Column: "amount", HeldType: "numeric(10,4)", DeclaredType: "numeric(10,2)"}},
	}
	if err := planview.RenderDisplay(&rendered, plan); err != nil {
		t.Fatalf("RenderDisplay() error = %v", err)
	}
	if want := `Rounding 1 of 1: table public.prices\x1b[2J, column amount, from numeric(10,4) to numeric(10,2)` + "\n"; !strings.Contains(rendered.String(), want) {
		t.Fatalf("the text output does not carry %q:\n%s", want, rendered.String())
	}
	if strings.Contains(rendered.String(), "\x1b") {
		t.Fatalf("the text output carries an escape byte:\n%q", rendered.String())
	}
}

// The text output says what a plan was computed from, in the lines and with the
// labels a migration plan's review uses, after the plan's own digest and
// dialect: a source with its revision, the digest of its files and of the
// source policy, an OCI artifact's digest, or that the plan records neither.
// Each row is read through both reads the plugin uses. -o sql and -o json
// carry none of it: one is SQL alone, and the other is the stored document,
// which does not hold the source.
func TestRenderTextNamesWhatThePlanWasComputedFrom(t *testing.T) {
	t.Parallel()
	var (
		content  = "sha256:" + strings.Repeat("1", 64)
		policy   = "sha256:" + strings.Repeat("2", 64)
		revision = "sha256:" + strings.Repeat("3", 64)
	)
	bound := func(binding operatorv1alpha1.PlanSourceBinding) func(*operatorv1alpha1.PtahSchemaPlanSpec) {
		return func(spec *operatorv1alpha1.PtahSchemaPlanSpec) {
			// A plan computed from a source is contract 2, which binds the
			// source and no artifact or verification policy.
			spec.ContractVersion = 2
			spec.ArtifactDigest, spec.VerificationPolicyUID, spec.VerificationPolicyDigest = "", "", ""
			spec.Source = &binding
		}
	}
	underPolicy := &operatorv1alpha1.SourcePolicyBinding{UID: "uid-source-policy", Digest: policy}
	for _, test := range []struct {
		name   string
		adjust func(*operatorv1alpha1.PtahSchemaPlanSpec)
		edit   func(*operatorv1alpha1.PtahSchemaPlanSpec)
		lines  string
	}{
		{
			name:  "an OCI artifact",
			lines: "Source:         OCI artifact\nArtifact:       sha256:artifact-v1\n",
		},
		{
			name: "a ConfigMap under a source policy",
			adjust: bound(operatorv1alpha1.PlanSourceBinding{
				Kind: operatorv1alpha1.SourceKindConfigMap, Revision: "uid-storefront-schema", ContentDigest: content, Policy: underPolicy,
			}),
			lines: "Source:         ConfigMap\nRevision:       uid-storefront-schema\nContent:        " + content +
				"\nSource policy:  " + policy + "\n",
		},
		{
			name:   "a Git commit",
			adjust: bound(operatorv1alpha1.PlanSourceBinding{Kind: operatorv1alpha1.SourceKindGit, Revision: revision, ContentDigest: content}),
			lines:  "Source:         Git\nRevision:       " + revision + "\nContent:        " + content + "\n",
		},
		{
			name:   "an HTTPS download",
			adjust: bound(operatorv1alpha1.PlanSourceBinding{Kind: operatorv1alpha1.SourceKindHTTPS, Revision: revision, ContentDigest: content}),
			lines:  "Source:         HTTPS\nRevision:       " + revision + "\nContent:        " + content + "\n",
		},
		{
			name: "an S3 object under a source policy",
			adjust: bound(operatorv1alpha1.PlanSourceBinding{
				Kind: operatorv1alpha1.SourceKindS3, Revision: revision, ContentDigest: content, Policy: underPolicy,
			}),
			lines: "Source:         S3\nRevision:       " + revision + "\nContent:        " + content +
				"\nSource policy:  " + policy + "\n",
		},
		{
			// The API server refuses a plan object that records neither, and
			// the in-memory one does not, which is how a reader meets one.
			name:  "nothing recorded",
			edit:  func(spec *operatorv1alpha1.PtahSchemaPlanSpec) { spec.ArtifactDigest = "" },
			lines: "Source:         none recorded\n",
		},
		{
			// A revision is the manager's text and no pattern bounds it, so
			// it is cleaned as a reason is before it reaches a terminal.
			name: "a revision carrying an escape sequence",
			adjust: bound(operatorv1alpha1.PlanSourceBinding{
				Kind: operatorv1alpha1.SourceKindConfigMap, Revision: "uid-\x1b[2Jstorefront", ContentDigest: content,
			}),
			lines: "Source:         ConfigMap\nRevision:       uid-\\x1b[2Jstorefront\nContent:        " + content + "\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			lab := planreadtest.NewLab(t, "storefront")
			var adjust []func(*operatorv1alpha1.PtahSchemaPlanSpec)
			if test.adjust != nil {
				adjust = append(adjust, test.adjust)
			}
			plan := lab.PublishDocument(t, planreadtest.Document(t, []string{"CREATE TABLE customers (id BIGINT PRIMARY KEY)"}), "v1", adjust...)
			if test.edit != nil {
				lab.EditManifest(t, plan, test.edit)
			}
			lab.SetCurrent(t, plan)
			whole := load(t, lab, planread.Current)
			shown, err := planread.LoadForDisplay(context.Background(), lab.Client(), planreadtest.Namespace, "storefront", planread.Current)
			if err != nil {
				t.Fatalf("LoadForDisplay() error = %v", err)
			}

			// Between the dialect and the statement count, and nothing else
			// there: a source line of another kind, or a policy line where the
			// plan names no policy, breaks the run of lines.
			want := "\nDialect:        postgresql\n" + test.lines + "Statements:     1\n"
			var displayed bytes.Buffer
			if err := planview.RenderDisplay(&displayed, shown); err != nil {
				t.Fatalf("RenderDisplay() error = %v", err)
			}
			for read, text := range map[string]string{
				"Render(text)":  renderPlan(t, whole, planview.Text),
				"RenderDisplay": displayed.String(),
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s does not carry\n%s\nin\n%s", read, want, text)
				}
				if strings.ContainsRune(text, 0x1b) {
					t.Errorf("%s passed a control character through:\n%q", read, text)
				}
			}

			for _, format := range []planview.Format{planview.SQL, planview.JSON} {
				out := renderPlan(t, whole, format)
				for _, absent := range []string{"Source", "OCI artifact", "sha256:artifact-v1", revision, content, policy} {
					if strings.Contains(out, absent) {
						t.Errorf("-o %s carries %q:\n%s", format, absent, out)
					}
				}
			}
		})
	}
}
