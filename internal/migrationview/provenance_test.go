package migrationview_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/migrationview"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/sourcerefusal"
	"github.com/stokaro/ptah-operator/internal/workload"
)

// loadAndRender reads one migration and its plan and prints them both ways.
func loadAndRender(t *testing.T, migration *operatorv1alpha1.PtahMigration, plan *operatorv1alpha1.PtahMigrationPlan) (migrationview.View, string, string) {
	t.Helper()
	view, err := migrationview.Load(context.Background(), readerWith(t, migration, plan), "team-a", "orders")
	if err != nil {
		t.Fatal(err)
	}
	return view, render(t, view, migrationview.Text), render(t, view, migrationview.JSON)
}

// gitMigration is the fixture under a Git source, its plan computed from the
// files resolved now and its last run from other files of the same path.
func gitMigration() (*operatorv1alpha1.PtahMigration, *operatorv1alpha1.PtahMigrationPlan, string) {
	content := "sha256:" + strings.Repeat("b", 64)
	older := "sha256:" + strings.Repeat("c", 64)
	migration, plan := fixture()
	migration.Status.Artifact = &operatorv1alpha1.SourceAccessBinding{Git: &operatorv1alpha1.GitSourceBinding{
		URL: "https://git.example.com/acme/orders.git", Ref: operatorv1alpha1.GitRef{Tag: "v1.4.0"},
		Commit: strings.Repeat("3f1c", 10), Path: "db/migrations", ContentDigest: content,
	}}
	plan.Spec.Source = sourcebinding.GitPlanSource("https://git.example.com/acme/orders.git", "db/migrations", content)
	migration.Status.LastRun.Source = sourcebinding.GitPlanSource("https://git.example.com/acme/orders.git", "db/migrations", older)
	return migration, plan, older
}

// The plan says it was computed from the files resolved now, and the last run
// says it ran other files of the same source, in the text and in the JSON.
func TestRenderSaysWhatThePlanAndTheLastRunWereComputedFrom(t *testing.T) {
	t.Parallel()

	migration, plan, older := gitMigration()
	_, text, document := loadAndRender(t, migration, plan)
	for _, want := range []string{
		"  3                    add the orders index\n  computed from the content resolved now\n",
		"  Source:             other content of the same Git source, " + older + "\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text view is missing %q:\n%s", want, text)
		}
	}
	var decoded migrationview.View
	if err := json.Unmarshal([]byte(document), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Plan == nil || decoded.Plan.Origin == nil || !decoded.Plan.Origin.Resolved {
		t.Fatalf("json plan origin = %+v", decoded.Plan)
	}
	if decoded.LastRun == nil || decoded.LastRun.Origin == nil || decoded.LastRun.Origin.Resolved ||
		decoded.LastRun.Origin.Source == nil || decoded.LastRun.Origin.Source.ContentDigest != older {
		t.Fatalf("json last run origin = %+v", decoded.LastRun)
	}
}

// A migration resolved :v3, and its spec now asks for :v4, which does not
// resolve. The claim moved observedGeneration, so no Status for line says the
// status is behind, and the artifact is still the one :v3 named. The view names
// the source by the repository the artifact is in, prints the spec's reference
// on a line of its own, and the Resolve's failure beside the source resolved
// before. It never prints :v4 as the source the artifact and the plan came
// from.
func TestRenderKeepsTheSpecReferenceApartFromTheResolvedArtifact(t *testing.T) {
	t.Parallel()

	migration, plan := fixture()
	v3 := migration.Status.Artifact.Digest
	plan.Spec.ArtifactDigest = v3
	migration.Generation, migration.Status.ObservedGeneration = 4, 4
	migration.Spec.Artifact.OCIRef = "oci://registry.example/acme/orders-migrations:v4"
	migration.Status.ActiveOperation = &operatorv1alpha1.MigrationOperationStatus{Type: operatorv1alpha1.MigrationOperationResolve, Attempt: 2}
	refused := "resolve oci://registry.example/acme/orders-migrations:v4: not found"
	migration.Status.Conditions = append(migration.Status.Conditions, metav1.Condition{
		Type: operatorv1alpha1.ConditionMigrationProgressing, Status: metav1.ConditionTrue,
		Reason: string(operatorv1alpha1.ReasonOperationFailed), Message: refused,
	})
	view, text, document := loadAndRender(t, migration, plan)
	for _, want := range []string{
		"Source:               OCI oci://registry.example/acme/orders-migrations\n",
		"Artifact:             oci://registry.example/acme/orders-migrations@" + v3 + "\n",
		"Spec reference:       oci://registry.example/acme/orders-migrations:v4\n",
		"Source failure:       OperationFailed: " + refused + "; the source above is the one resolved before\n",
		"  computed from the content resolved now\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text view is missing %q:\n%s", want, text)
		}
	}
	for _, refusedLine := range []string{"Source:               OCI oci://registry.example/acme/orders-migrations:v4", "Status for:"} {
		if strings.Contains(text, refusedLine) {
			t.Fatalf("text view prints %q:\n%s", refusedLine, text)
		}
	}
	if view.Artifact.Requested != "" || view.Artifact.SpecReference != migration.Spec.Artifact.OCIRef {
		t.Fatalf("artifact view = %+v", view.Artifact)
	}
	var decoded migrationview.View
	if err := json.Unmarshal([]byte(document), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Artifact == nil || decoded.Artifact.SpecReference != migration.Spec.Artifact.OCIRef {
		t.Fatalf("json artifact = %+v", decoded.Artifact)
	}
}

// The spec pattern admits user information and a query in an OCI reference.
// The view prints a reference only as what is left without them, and only
// when that parses as an OCI reference: user information that holds a slash
// cannot be taken apart from the path, so nothing of that reference prints.
func TestRenderPrintsNoCredentialOfTheSpecReference(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name, reference, want string
		refused               []string
	}{
		{
			name:      "user information and a signed query",
			reference: "oci://robot:s3cret@registry.example/acme/orders-migrations:v3?X-Amz-Signature=deadbeef",
			want:      "Spec reference:       oci://registry.example/acme/orders-migrations:v3\n",
			refused:   []string{"robot", "s3cret", "X-Amz-Signature", "deadbeef"},
		},
		{
			name:      "user information that holds a slash",
			reference: "oci://robot:s3/cret@registry.example/acme/orders-migrations:v3",
			refused:   []string{"robot", "s3/cret", "cret@", "Spec reference"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migration, plan := fixture()
			migration.Spec.Artifact.OCIRef = row.reference
			_, text, document := loadAndRender(t, migration, plan)
			if !strings.Contains(text, "Source:               OCI oci://registry.example/acme/orders-migrations\n") {
				t.Fatalf("text view does not name the artifact's repository:\n%s", text)
			}
			if row.want != "" && !strings.Contains(text, row.want) {
				t.Fatalf("text view is missing %q:\n%s", row.want, text)
			}
			for _, printed := range []string{text, document} {
				for _, refused := range row.refused {
					if strings.Contains(printed, refused) {
						t.Fatalf("the view prints %q:\n%s", refused, printed)
					}
				}
			}
		})
	}
}

// A Resolve that failed and is tried again prints its failure beside the
// source it retained, and a History read that stopped in the step that
// fetches the source prints its own. A History read that failed on the target
// is not the source's, and neither is the step that installs the runner.
func TestRenderSaysWhyTheLastReadOfTheSourceFailed(t *testing.T) {
	t.Parallel()

	refused := "git_source_refused: the remote refused the ref"
	exited := workload.InitStepExit("fetch-git-source", 128)
	for _, row := range []struct {
		name      string
		operation operatorv1alpha1.MigrationOperationType
		message   string
		want      string
	}{
		{
			name: "a Resolve", operation: operatorv1alpha1.MigrationOperationResolve, message: refused,
			want: "Source failure:       OperationFailed: " + refused + "; the source above is the one resolved before\n",
		},
		{
			name: "a fetch by a History read", operation: operatorv1alpha1.MigrationOperationHistory, message: exited,
			want: "Source failure:       OperationFailed: " + exited + "\n",
		},
		{name: "a History read the target refused", operation: operatorv1alpha1.MigrationOperationHistory, message: "authentication_failed"},
		{
			name: "the runner's install", operation: operatorv1alpha1.MigrationOperationApply,
			message: workload.InitStepExit("install-runner", 1),
		},
		{
			// A failed Resolve is the source's unless what stopped it reads
			// no source.
			name: "a Resolve the runner's install stopped", operation: operatorv1alpha1.MigrationOperationResolve,
			message: workload.InitStepExit("install-runner", 1),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migration, plan, _ := gitMigration()
			migration.Status.ActiveOperation = &operatorv1alpha1.MigrationOperationStatus{Type: row.operation, Attempt: 2}
			migration.Status.Conditions = append(migration.Status.Conditions, metav1.Condition{
				Type: operatorv1alpha1.ConditionMigrationProgressing, Status: metav1.ConditionTrue,
				Reason: string(operatorv1alpha1.ReasonOperationFailed), Message: row.message,
			})
			view, text, _ := loadAndRender(t, migration, plan)
			if got := sourceFailureLine(text); got != row.want {
				t.Fatalf("source failure line = %q, want %q:\n%s", got, row.want, text)
			}
			if (view.SourceFailure != nil) != (row.want != "") {
				t.Fatalf("source failure = %+v", view.SourceFailure)
			}
		})
	}
}

// A source policy that refuses the source before the next claim leaves
// Progressing False with OperationFailed and no claim. The view prints the
// refusal as the source's, beside the source resolved before it; a claim
// refused for another reason prints none.
func TestRenderSaysWhyTheSourceWasRefusedBeforeAClaim(t *testing.T) {
	t.Parallel()

	refused := fmt.Errorf("%w: the source policy refuses this source: allowedGitHosts does not name git.example.com", sourcerefusal.Err).Error()
	for _, row := range []struct {
		name    string
		message string
		want    string
	}{
		{
			name: "a source policy", message: refused,
			want: "Source failure:       OperationFailed: " + refused + "; the source above is the one resolved before\n",
		},
		{name: "another reason", message: "the artifact has not been resolved to a digest"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migration, plan, _ := gitMigration()
			migration.Status.ActiveOperation = nil
			for _, conditionType := range []string{operatorv1alpha1.ConditionMigrationReady, operatorv1alpha1.ConditionMigrationProgressing} {
				migration.Status.Conditions = append(migration.Status.Conditions, metav1.Condition{
					Type: conditionType, Status: metav1.ConditionFalse,
					Reason: string(operatorv1alpha1.ReasonOperationFailed), Message: row.message,
				})
			}
			_, text, _ := loadAndRender(t, migration, plan)
			if got := sourceFailureLine(text); got != row.want {
				t.Fatalf("source failure line = %q, want %q:\n%s", got, row.want, text)
			}
		})
	}
}

// sourceFailureLine is the text view's source failure line, or nothing.
func sourceFailureLine(text string) string {
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "Source failure:") {
			return line
		}
	}
	return ""
}

// Statuses the e2e suite captured: a migration whose artifact a verification
// policy refused prints the refusal as the source's failure, and a migration
// whose History read failed on the target or on its shadow prints none.
func TestRenderNamesTheSourceFailureCapturedStatusesRecord(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		reading string
		want    string
	}{
		{
			reading: "native-refusal-migration.json",
			want:    "Source failure:       PolicyRefused: Verification policy refused the artifact with 1 finding(s): artifact_types\n",
		},
		{reading: "configmap-refused-migration.json"},
		{reading: "secret-store-shadow-refused-migration.json"},
	} {
		t.Run(row.reading, func(t *testing.T) {
			t.Parallel()
			migration := &operatorv1alpha1.PtahMigration{}
			readReading(t, row.reading, migration)
			if len(migration.Status.Conditions) == 0 {
				t.Fatalf("%s holds no conditions", row.reading)
			}
			migration.ObjectMeta = metav1.ObjectMeta{Namespace: "team-a", Name: "orders", UID: "migration-uid"}
			view, err := migrationview.Load(context.Background(), readerWith(t, migration), "team-a", "orders")
			if err != nil {
				t.Fatal(err)
			}
			text := render(t, view, migrationview.Text)
			if got := sourceFailureLine(text); got != row.want {
				t.Fatalf("source failure line = %q, want %q:\n%s", got, row.want, text)
			}
		})
	}
}
