package schemaview_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/schemaview"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/workload"
)

// loadAndRender reads one schema and prints it both ways.
func loadAndRender(t *testing.T, schema *operatorv1alpha1.PtahSchema) (schemaview.View, string, string) {
	t.Helper()
	view, err := schemaview.Load(context.Background(), readerWith(t, schema), "team-a", "storefront")
	if err != nil {
		t.Fatal(err)
	}
	return view, renderText(t, view), renderJSON(t, view)
}

// The plan says it was computed from the artifact resolved now, and the
// applied plan says it ran another one, so a reader sees that the database
// holds content the source no longer resolves to.
func TestRenderSaysWhatThePlanAndTheApplyWereComputedFrom(t *testing.T) {
	t.Parallel()

	older := "sha256:" + strings.Repeat("c", 64)
	schema := fixture()
	schema.Status.Source.RequestedReference = "oci://registry.example/acme/storefront:v2"
	schema.Status.Plan.ArtifactDigest = schema.Status.Source.Digest
	schema.Status.Applied.ArtifactDigest = older
	view, text, document := loadAndRender(t, schema)
	for _, want := range []string{
		"Source:               OCI oci://registry.example/acme/storefront:v2\n",
		"Applied source:       another OCI artifact, " + older + "\n",
		"stored 2026-09-16T06:00:00Z\n  computed from the content resolved now\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text view is missing %q:\n%s", want, text)
		}
	}
	if view.Plan.Origin == nil || !view.Plan.Origin.Resolved || view.Applied.Origin == nil || view.Applied.Origin.Resolved {
		t.Fatalf("origins: plan %+v, applied %+v", view.Plan.Origin, view.Applied.Origin)
	}
	var decoded schemaview.View
	if err := json.Unmarshal([]byte(document), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Applied == nil || decoded.Applied.Origin == nil || decoded.Applied.Origin.ArtifactDigest != older ||
		decoded.Applied.Origin.Relation != "another OCI artifact, "+older {
		t.Fatalf("json applied origin = %+v", decoded.Applied)
	}
}

// A ConfigMap source names the object it read, by UID and version, and the
// file the schema reads; a plan computed from another ConfigMap under the
// same name says so.
func TestRenderNamesTheConfigMapObjectAndFileItRead(t *testing.T) {
	t.Parallel()

	content := "sha256:" + strings.Repeat("b", 64)
	revision := operatorv1alpha1.ConfigMapSourceRevision{Name: "storefront-schema", UID: types.UID("cm-uid-2"), ResourceVersion: "4711"}
	snapshot := operatorv1alpha1.SourceSnapshotBinding{
		Name: "ptah-src-0a1b2c3d4e5f6a7b8c9d0e1f", UID: types.UID("snapshot-uid"), ContentDigest: content, SchemaFile: "schema.sql",
	}
	schema := fixture()
	schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{ConfigMap: &revision, Snapshot: &snapshot}
	recreated := revision
	recreated.UID = "cm-uid-1"
	schema.Status.Plan.Source = sourcebinding.ConfigMapPlanSource(recreated, snapshot)
	schema.Status.Applied = nil
	_, text, _ := loadAndRender(t, schema)
	for _, want := range []string{
		"Source:               ConfigMap storefront-schema\n",
		"Revision:             cm-uid-2, resourceVersion 4711\n",
		"File:                 schema.sql\n",
		"  computed from the same content, read from another ConfigMap object\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text view is missing %q:\n%s", want, text)
		}
	}
}

// A read of the source that failed prints the failure beside the source, from
// the condition that carries it, and the JSON carries the same.
func TestRenderSaysWhyTheLastReadOfTheSourceFailed(t *testing.T) {
	t.Parallel()

	refused := "source refused: the source policy refuses this source: allowedGitHosts does not name git.example.com"
	schema := fixture()
	schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{}
	schema.Status.Plan, schema.Status.Applied = nil, nil
	schema.Status.Conditions = []metav1.Condition{
		{Type: "Ready", Status: metav1.ConditionFalse, Reason: "ConfigurationError", Message: "The Git source could not be read"},
		{Type: "ReconciliationFailed", Status: metav1.ConditionTrue, Reason: "ConfigurationError", Message: refused},
		{Type: "ArtifactResolved", Status: metav1.ConditionFalse, Reason: "ResolveFailed", Message: "The Git source could not be read"},
	}
	view, text, _ := loadAndRender(t, schema)
	if want := "Source failure:       ResolveFailed: " + refused + "\n"; !strings.Contains(text, want) {
		t.Fatalf("text view is missing %q:\n%s", want, text)
	}
	if view.SourceFailure == nil || view.SourceFailure.Condition != "ArtifactResolved" || view.SourceFailure.Message != refused {
		t.Fatalf("source failure = %+v", view.SourceFailure)
	}
}

// Each schema has a failure that is not the source's: a target that refused
// the login after the source was read, and two Resolves that stopped before
// anything read the source. A failed Resolve moves ArtifactResolved whatever
// stopped it, so the view reads the cause.
func TestRenderPrintsNoSourceFailureForAnotherFailure(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name       string
		conditions []metav1.Condition
	}{
		{
			name: "a target that refused the login",
			conditions: []metav1.Condition{
				{Type: "ReconciliationFailed", Status: metav1.ConditionTrue, Reason: "OperationFailed", Message: "authentication_failed"},
				{Type: "ArtifactResolved", Status: metav1.ConditionTrue, Reason: "DigestPinned", Message: "The reference resolved"},
			},
		},
		{
			name: "a Resolve the runner's install stopped",
			conditions: []metav1.Condition{
				{Type: "ReconciliationFailed", Status: metav1.ConditionTrue, Reason: "OperationFailed", Message: workload.InitStepExit("install-runner", 1)},
				{Type: "ArtifactResolved", Status: metav1.ConditionUnknown, Reason: "RefreshFailed", Message: "The requested OCI reference could not be refreshed"},
			},
		},
		{
			name: "a Resolve a runner of another protocol refused",
			conditions: []metav1.Condition{
				{Type: "ReconciliationFailed", Status: metav1.ConditionTrue, Reason: "RunnerProtocolMismatch", Message: "runner_protocol_mismatch: the runner speaks protocol 2"},
				{Type: "ArtifactResolved", Status: metav1.ConditionUnknown, Reason: "RefreshFailed", Message: "The requested OCI reference could not be refreshed"},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			schema := fixture()
			schema.Status.Conditions = row.conditions
			view, text, _ := loadAndRender(t, schema)
			if strings.Contains(text, "Source failure:") || view.SourceFailure != nil {
				t.Fatalf("a failure that is not the source's printed as one:\n%s", text)
			}
		})
	}
}

// The API refuses user information and a query on these addresses; the view
// prints none even when a status holds one, in either output.
func TestRenderPrintsNoUserInformationOrQueryOfTheSource(t *testing.T) {
	t.Parallel()

	content := "sha256:" + strings.Repeat("b", 64)
	schema := fixture()
	schema.Status.Source = operatorv1alpha1.SchemaSourceStatus{Git: &operatorv1alpha1.GitSourceRevision{
		URL: "https://robot:s3cret@git.example.com/acme/storefront.git?X-Amz-Signature=deadbeef#top",
		Ref: operatorv1alpha1.GitRef{Branch: "main"}, Path: "db/schema.sql", Commit: strings.Repeat("3f1c", 10), ContentDigest: content,
	}}
	_, text, document := loadAndRender(t, schema)
	if !strings.Contains(text, "Source:               Git https://git.example.com/acme/storefront.git\n") {
		t.Fatalf("text view does not name the repository:\n%s", text)
	}
	for _, printed := range []string{text, document} {
		for _, refused := range []string{"robot", "s3cret", "X-Amz-Signature", "deadbeef", "#top"} {
			if strings.Contains(printed, refused) {
				t.Fatalf("the view prints %q:\n%s", refused, printed)
			}
		}
	}
}

// Statuses the e2e suite captured, each a schema whose source failed one way
// or whose failure was something else, read through the view: the line names
// the failure the conditions hold, and is absent where the failure is not the
// source's.
func TestRenderNamesTheSourceFailureCapturedStatusesRecord(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		reading string
		want    string
	}{
		{
			// The source policy refused the bucket before any Job ran.
			reading: "s3-policy-refused-schema.json",
			want:    "Source failure:       ResolveFailed: source refused: the source policy refuses this source: allowedS3Buckets does not name ",
		},
		{
			// The Resolve Job refused the access, and nothing was resolved.
			reading: "git-ca-pin-refused-schema.json",
			want:    "Source failure:       ResolveFailed: invalid_git_access: ",
		},
		{
			// A later read found other bytes, and the schema keeps the content
			// resolved before.
			reading: "s3-overwritten-refused-schema.json",
			want:    "Source failure:       RefreshFailed: s3_source_refused: object digest differs: ",
		},
		{
			// The source resolved, and the Observe's fetch of it was refused.
			reading: "s3-endpoint-grant-refused-at-fetch-schema.json",
			want:    "Source failure:       OperationFailed: the fetch-s3-source step refused the source's access, so the run never started: invalid_s3_access: ",
		},
		{
			reading: "native-refusal-schema.json",
			want:    "Source failure:       PolicyRefused: Verification policy refused the artifact with 1 finding(s): artifact_types",
		},
		// The target refused the login, did not answer, or had no URL.
		{reading: "configmap-refused-schema.json"},
		{reading: "https-republished-unreachable-schema.json"},
		{reading: "secret-store-target-refused-schema.json"},
	} {
		t.Run(row.reading, func(t *testing.T) {
			t.Parallel()
			schema := &operatorv1alpha1.PtahSchema{}
			readReading(t, row.reading, schema)
			if len(schema.Status.Conditions) == 0 {
				t.Fatalf("%s holds no conditions", row.reading)
			}
			schema.ObjectMeta = metav1.ObjectMeta{Namespace: "team-a", Name: "storefront", UID: types.UID("schema-uid")}
			_, text, _ := loadAndRender(t, schema)
			var got string
			for line := range strings.Lines(text) {
				if strings.HasPrefix(line, "Source failure:") {
					got = line
				}
			}
			if !strings.HasPrefix(got, row.want) || (row.want == "") != (got == "") {
				t.Fatalf("source failure line = %q, want one starting %q:\n%s", got, row.want, text)
			}
		})
	}
}
