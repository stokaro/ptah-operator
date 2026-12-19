package sourceview_test

import (
	"testing"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/internal/sourceview"
)

const (
	otherContent = "sha256:5555555555555555555555555555555555555555555555555555555555555555"
	otherDigest  = "sha256:6666666666666666666666666666666666666666666666666666666666666666"
)

// gitStatus is a schema that resolved the main branch of one repository.
func gitStatus(policy *operatorv1alpha1.SourcePolicyBinding) operatorv1alpha1.SchemaSourceStatus {
	return operatorv1alpha1.SchemaSourceStatus{
		Git: &operatorv1alpha1.GitSourceRevision{
			URL: "https://git.example.com/acme/app.git", Ref: operatorv1alpha1.GitRef{Branch: "main"},
			Path: "db/schema.sql", Commit: commit, ContentDigest: contentDigest,
		},
		SourcePolicy: policy,
	}
}

// gitPlan is what a plan computed from a Git source binds.
func gitPlan(repository, path, content string, policy *operatorv1alpha1.SourcePolicyBinding) *operatorv1alpha1.PlanSourceBinding {
	source := sourcebinding.GitPlanSource(repository, path, content)
	source.Policy = policy
	return source
}

// Each row changes one thing the operator compares, and the words name that
// thing, so a plan computed from content that is not the source resolved now
// says which part moved.
func TestSchemaOriginSaysHowTheRecordedContentRelatesToTheSourceResolvedNow(t *testing.T) {
	t.Parallel()

	otherPolicy := &operatorv1alpha1.SourcePolicyBinding{UID: "policy-uid", Digest: otherDigest}
	oci := operatorv1alpha1.SchemaSourceStatus{ResolvedReference: "oci://registry.example/acme/app@" + ociDigest, Digest: ociDigest}
	for _, row := range []struct {
		name         string
		status       operatorv1alpha1.SchemaSourceStatus
		artifact     string
		source       *operatorv1alpha1.PlanSourceBinding
		wantResolved bool
		want         string
	}{
		{
			name: "the Git content resolved now", status: gitStatus(policy),
			source:       gitPlan("https://git.example.com/acme/app.git", "db/schema.sql", contentDigest, policy),
			wantResolved: true, want: "the content resolved now",
		},
		{
			name: "the OCI artifact resolved now", status: oci, artifact: ociDigest,
			wantResolved: true, want: "the content resolved now",
		},
		{
			name: "another commit with other files", status: gitStatus(policy),
			source: gitPlan("https://git.example.com/acme/app.git", "db/schema.sql", otherContent, policy),
			want:   "other content of the same Git source, " + otherContent,
		},
		{
			name: "the same files at another path", status: gitStatus(policy),
			source: gitPlan("https://git.example.com/acme/app.git", "schema.sql", contentDigest, policy),
			want:   "the same content, read from another repository or path",
		},
		{
			name: "other files in another repository", status: gitStatus(policy),
			source: gitPlan("https://git.example.com/acme/other.git", "db/schema.sql", otherContent, policy),
			want:   "Git content " + otherContent + ", read from another repository or path",
		},
		{
			name: "another source policy", status: gitStatus(policy),
			source: gitPlan("https://git.example.com/acme/app.git", "db/schema.sql", contentDigest, otherPolicy),
			want:   "the content resolved now, checked against another source policy",
		},
		{
			name: "a source policy named since", status: gitStatus(policy),
			source: gitPlan("https://git.example.com/acme/app.git", "db/schema.sql", contentDigest, nil),
			want:   "the content resolved now, checked against no source policy, where one applies now",
		},
		{
			// A status record has no rule against naming both, and the
			// source policy and content match: without its own case the
			// record would read as checked against another source policy.
			name: "a record that names an artifact and a source", status: gitStatus(policy), artifact: ociDigest,
			source: gitPlan("https://git.example.com/acme/app.git", "db/schema.sql", contentDigest, policy),
			want:   "OCI artifact " + ociDigest + " and Git content " + contentDigest + ", not the content resolved now",
		},
		{
			name: "a source policy no longer named", status: gitStatus(nil),
			source: gitPlan("https://git.example.com/acme/app.git", "db/schema.sql", contentDigest, policy),
			want:   "the content resolved now, checked against a source policy the resource no longer names",
		},
		{
			name: "another kind of source", status: gitStatus(policy),
			source: sourcebinding.HTTPSPlanSource("https://artifacts.example.com/schema.sql", "schema.sql", contentDigest),
			want:   "HTTPS content " + contentDigest + ", not the Git source resolved now",
		},
		{
			name: "an OCI artifact under a Git source", status: gitStatus(policy), artifact: ociDigest,
			want: "OCI artifact " + ociDigest + ", not the Git source resolved now",
		},
		{
			name: "a Git source under an OCI artifact", status: oci,
			source: gitPlan("https://git.example.com/acme/app.git", "db/schema.sql", contentDigest, nil),
			want:   "Git content " + contentDigest + ", not the OCI artifact resolved now",
		},
		{
			name: "another OCI artifact", status: oci, artifact: otherDigest,
			want: "another OCI artifact, " + otherDigest,
		},
		{
			name: "nothing resolved now", artifact: ociDigest,
			want: "OCI artifact " + ociDigest + "; no source is resolved now",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := sourceview.SchemaOrigin(row.status, row.artifact, row.source)
			if got == nil {
				t.Fatal("a record that names its content has no origin")
			}
			if got.Relation != row.want || got.Resolved != row.wantResolved {
				t.Fatalf("origin = %q, resolved %t; want %q, resolved %t", got.Relation, got.Resolved, row.want, row.wantResolved)
			}
			if got.ArtifactDigest != row.artifact || !sourcebinding.Equal(got.Source, row.source) {
				t.Fatalf("origin restates %q and %+v, want %q and %+v", got.ArtifactDigest, got.Source, row.artifact, row.source)
			}
		})
	}
}

// A ConfigMap's revision is its UID: the same name created again is another
// object, and the words say so.
func TestMigrationOriginNamesAnotherConfigMapObject(t *testing.T) {
	t.Parallel()

	snapshot := operatorv1alpha1.SourceSnapshotBinding{Name: "ptah-src-ffffffffffffffffffffffff", UID: "snapshot-uid", ContentDigest: contentDigest}
	artifact := &operatorv1alpha1.SourceAccessBinding{Snapshot: &snapshot}
	now := operatorv1alpha1.ConfigMapSourceRevision{Name: "orders-migrations", UID: "cm-uid-2", ResourceVersion: "12"}
	before := operatorv1alpha1.ConfigMapSourceRevision{Name: "orders-migrations", UID: "cm-uid-1", ResourceVersion: "7"}

	same := sourceview.MigrationOrigin(artifact, &now, nil, "", sourcebinding.ConfigMapPlanSource(now, snapshot))
	if same == nil || !same.Resolved || same.Relation != "the content resolved now" {
		t.Fatalf("the plan of the ConfigMap read now = %+v", same)
	}
	recreated := sourceview.MigrationOrigin(artifact, &now, nil, "", sourcebinding.ConfigMapPlanSource(before, snapshot))
	if recreated == nil || recreated.Resolved || recreated.Relation != "the same content, read from another ConfigMap object" {
		t.Fatalf("the plan of the ConfigMap read before = %+v", recreated)
	}
}

// An applied status written before the operator recorded what an apply ran
// names neither, and a view then says nothing rather than a comparison with
// nothing.
func TestOriginIsAbsentWhereTheRecordNamesNoContent(t *testing.T) {
	t.Parallel()

	if got := sourceview.SchemaOrigin(gitStatus(policy), "", nil); got != nil {
		t.Fatalf("a schema record with no content has origin %+v", got)
	}
	if got := sourceview.MigrationOrigin(&operatorv1alpha1.SourceAccessBinding{Digest: ociDigest}, nil, nil, "", nil); got != nil {
		t.Fatalf("a migration record with no content has origin %+v", got)
	}
}
