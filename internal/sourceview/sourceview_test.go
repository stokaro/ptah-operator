package sourceview_test

import (
	"reflect"
	"testing"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/sourceview"
)

const (
	commit        = "3f1c2b0a9d8e7f6a5b4c3d2e1f0a9b8c7d6e5f4a"
	contentDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	policyDigest  = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	ociDigest     = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	download      = "sha256:4444444444444444444444444444444444444444444444444444444444444444"
)

var policy = &operatorv1alpha1.SourcePolicyBinding{UID: "policy-uid", Digest: policyDigest}

func TestFromSchemaNamesTheKindItResolvedAndWhatItResolvedTo(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name   string
		status operatorv1alpha1.SchemaSourceStatus
		want   []sourceview.Field
	}{
		{
			name: "a Git branch under a source policy",
			status: operatorv1alpha1.SchemaSourceStatus{
				Git: &operatorv1alpha1.GitSourceRevision{
					URL: "https://git.example.com/acme/app.git", Ref: operatorv1alpha1.GitRef{Branch: "main"},
					Path: "db/schema.sql", Commit: commit, ContentDigest: contentDigest,
				},
				SourcePolicy: policy,
			},
			want: []sourceview.Field{
				{"Source", "Git https://git.example.com/acme/app.git"},
				{"Ref", "branch main"},
				{"Path", "db/schema.sql"},
				{"Commit", commit},
				{"Content", contentDigest},
				{"Source policy", policyDigest},
			},
		},
		{
			name: "an HTTPS file under a source policy",
			status: operatorv1alpha1.SchemaSourceStatus{
				HTTPS: &operatorv1alpha1.HTTPSSourceRevision{
					URL: "https://artifacts.example.com/acme/schema.sql", Format: operatorv1alpha1.HTTPSFormatFile,
					Path: "schema.sql", Digest: download, ContentDigest: contentDigest,
				},
				SourcePolicy: policy,
			},
			want: []sourceview.Field{
				{"Source", "HTTPS https://artifacts.example.com/acme/schema.sql"},
				{"Format", "File"},
				{"Path", "schema.sql"},
				{"Download", download},
				{"Content", contentDigest},
				{"Source policy", policyDigest},
			},
		},
		{
			name: "a versioned S3 archive under a source policy",
			status: operatorv1alpha1.SchemaSourceStatus{
				S3: &operatorv1alpha1.S3SourceRevision{
					Endpoint: "https://objects.example.com:9000", Region: "us-east-1", Bucket: "app-releases",
					Key: "app/1.4.0/app.tar.gz", VersionID: "3HL4kqtJlcpXroDTDmJ+rmSpXd3dIbrHY",
					Format: operatorv1alpha1.HTTPSFormatTarGzip, Path: "app/db/schema.hcl", Digest: download, ContentDigest: contentDigest,
				},
				SourcePolicy: policy,
			},
			want: []sourceview.Field{
				{"Source", "S3 s3://app-releases/app/1.4.0/app.tar.gz"},
				{"Endpoint", "https://objects.example.com:9000"},
				{"Region", "us-east-1"},
				{"Version", "3HL4kqtJlcpXroDTDmJ+rmSpXd3dIbrHY"},
				{"Format", "TarGzip"},
				{"Path", "app/db/schema.hcl"},
				{"Object", download},
				{"Content", contentDigest},
				{"Source policy", policyDigest},
			},
		},
		{
			// A bucket that keeps no versions leaves the field empty, as a
			// policy that is not there leaves its own.
			name: "an unversioned S3 file",
			status: operatorv1alpha1.SchemaSourceStatus{
				S3: &operatorv1alpha1.S3SourceRevision{
					Endpoint: "https://objects.example.com", Region: "auto", Bucket: "app-schemas", Key: "schema.sql",
					Format: operatorv1alpha1.HTTPSFormatFile, Path: "schema.sql", Digest: download, ContentDigest: contentDigest,
				},
			},
			want: []sourceview.Field{
				{"Source", "S3 s3://app-schemas/schema.sql"},
				{"Endpoint", "https://objects.example.com"},
				{"Region", "auto"},
				{"Version", ""},
				{"Format", "File"},
				{"Path", "schema.sql"},
				{"Object", download},
				{"Content", contentDigest},
				{"Source policy", ""},
			},
		},
		{
			// The UID is the revision a plan binds, and the file is the one
			// the schema reads out of the snapshot.
			name: "a ConfigMap and its snapshot",
			status: operatorv1alpha1.SchemaSourceStatus{
				ConfigMap: &operatorv1alpha1.ConfigMapSourceRevision{Name: "app-schema", UID: "cm-uid", ResourceVersion: "4711"},
				Snapshot: &operatorv1alpha1.SourceSnapshotBinding{
					Name: "ptah-src-0a1b2c3d4e5f6a7b8c9d0e1f", ContentDigest: contentDigest, SchemaFile: "db/schema.sql",
				},
			},
			want: []sourceview.Field{
				{"Source", "ConfigMap app-schema"},
				{"Revision", "cm-uid, resourceVersion 4711"},
				{"File", "db/schema.sql"},
				{"Snapshot", "ptah-src-0a1b2c3d4e5f6a7b8c9d0e1f"},
				{"Content", contentDigest},
				{"Source policy", ""},
			},
		},
		{
			// The reference the resolution answered is the request, and the
			// artifact what it resolved to.
			name: "a verified OCI artifact",
			status: operatorv1alpha1.SchemaSourceStatus{
				RequestedReference: "oci://registry.example/acme/app:v1.4.0",
				ResolvedReference:  "oci://registry.example/acme/app@" + ociDigest, Digest: ociDigest, Verified: true,
			},
			want: []sourceview.Field{
				{"Source", "OCI oci://registry.example/acme/app:v1.4.0"},
				{"Artifact", "oci://registry.example/acme/app@" + ociDigest},
				{"Verified", "true"},
			},
		},
		{
			// A request that does not parse once its user information is
			// left out prints nothing of itself, and the repository the
			// artifact is in names the source.
			name: "an OCI request that does not parse",
			status: operatorv1alpha1.SchemaSourceStatus{
				RequestedReference: "oci://robot:s3/cret@registry.example/acme/app:v1.4.0",
				ResolvedReference:  "oci://registry.example/acme/app@" + ociDigest, Digest: ociDigest,
			},
			want: []sourceview.Field{
				{"Source", "OCI oci://registry.example/acme/app"},
				{"Artifact", "oci://registry.example/acme/app@" + ociDigest},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := sourceview.FromSchema(row.status).Fields(); !reflect.DeepEqual(got, row.want) {
				t.Fatalf("fields = %q, want %q", got, row.want)
			}
		})
	}
}

func TestFromSchemaKeepsEachKindToItsOwnFields(t *testing.T) {
	t.Parallel()

	// The SSH user name is user information, and a view keeps none.
	git := sourceview.FromSchema(operatorv1alpha1.SchemaSourceStatus{
		Git: &operatorv1alpha1.GitSourceRevision{
			URL: "ssh://git@git.example.com/acme/app.git", Ref: operatorv1alpha1.GitRef{Tag: "v1.4.0"},
			Path: "db/schema.sql", Commit: commit, ContentDigest: contentDigest,
		},
	})
	want := &sourceview.View{
		Kind: sourceview.KindGit, Repository: "ssh://git.example.com/acme/app.git",
		Ref: &operatorv1alpha1.GitRef{Tag: "v1.4.0"}, Path: "db/schema.sql", Commit: commit, ContentDigest: contentDigest,
	}
	if !reflect.DeepEqual(git, want) {
		t.Fatalf("view = %+v, want %+v", git, want)
	}
	if got := sourceview.FromSchema(operatorv1alpha1.SchemaSourceStatus{}); got != nil {
		t.Fatalf("an unresolved schema has a source view: %+v", got)
	}
	var unresolved *sourceview.View
	if fields := unresolved.Fields(); fields != nil {
		t.Fatalf("an absent view printed %q", fields)
	}
}

func TestFromMigrationReadsTheArtifactBindingAndTheConfigMapBesideIt(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name      string
		artifact  *operatorv1alpha1.SourceAccessBinding
		configMap *operatorv1alpha1.ConfigMapSourceRevision
		policy    *operatorv1alpha1.SourcePolicyBinding
		spec      string
		want      *sourceview.View
	}{
		{
			name: "a pinned Git commit",
			artifact: &operatorv1alpha1.SourceAccessBinding{Git: &operatorv1alpha1.GitSourceBinding{
				URL: "https://git.example.com/acme/orders.git", Ref: operatorv1alpha1.GitRef{Commit: commit},
				Commit: commit, Path: "db/migrations", ContentDigest: contentDigest,
			}},
			policy: policy,
			want: &sourceview.View{
				Kind: sourceview.KindGit, Repository: "https://git.example.com/acme/orders.git",
				Ref: &operatorv1alpha1.GitRef{Commit: commit}, Path: "db/migrations", Commit: commit,
				ContentDigest: contentDigest, SourcePolicyDigest: policyDigest,
			},
		},
		{
			// The binding names no OCI digest, so a view that fell through
			// to OCI would print an empty artifact.
			name: "an HTTPS archive",
			artifact: &operatorv1alpha1.SourceAccessBinding{HTTPS: &operatorv1alpha1.HTTPSSourceBinding{
				URL: "https://artifacts.example.com/acme/orders-1.4.0.tar.gz", Digest: download,
				Format: operatorv1alpha1.HTTPSFormatTarGzip, Path: "orders-1.4.0/db/migrations", ContentDigest: contentDigest,
				AuthFrom: &operatorv1alpha1.HTTPSAuthSource{Name: "orders-artifacts"},
			}},
			policy: policy,
			want: &sourceview.View{
				Kind: sourceview.KindHTTPS, URL: "https://artifacts.example.com/acme/orders-1.4.0.tar.gz",
				Format: "TarGzip", Path: "orders-1.4.0/db/migrations", DownloadDigest: download,
				ContentDigest: contentDigest, SourcePolicyDigest: policyDigest,
			},
		},
		{
			// The binding names no OCI digest and no download URL, so a
			// view that fell through to either would print an empty source.
			name: "an S3 archive",
			artifact: &operatorv1alpha1.SourceAccessBinding{S3: &operatorv1alpha1.S3SourceBinding{
				Endpoint: "https://objects.example.com:9000", Region: "us-east-1", Bucket: "orders-releases",
				Key: "orders/1.4.0.tar.gz", VersionID: "v7", Digest: download,
				Format: operatorv1alpha1.HTTPSFormatTarGzip, Path: "orders-1.4.0/db/migrations", ContentDigest: contentDigest,
				AuthFrom: &operatorv1alpha1.S3AuthSource{Name: "orders-keys"},
			}},
			policy: policy,
			want: &sourceview.View{
				Kind: sourceview.KindS3, Endpoint: "https://objects.example.com:9000", Region: "us-east-1",
				Bucket: "orders-releases", Key: "orders/1.4.0.tar.gz", VersionID: "v7",
				Format: "TarGzip", Path: "orders-1.4.0/db/migrations", DownloadDigest: download,
				ContentDigest: contentDigest, SourcePolicyDigest: policyDigest,
			},
		},
		{
			name:      "a ConfigMap snapshot",
			artifact:  &operatorv1alpha1.SourceAccessBinding{Snapshot: &operatorv1alpha1.SourceSnapshotBinding{Name: "ptah-src-ffffffffffffffffffffffff", ContentDigest: contentDigest}},
			configMap: &operatorv1alpha1.ConfigMapSourceRevision{Name: "orders-migrations", UID: "cm-uid", ResourceVersion: "4711"},
			// A spec reference is an OCI source's request, and a ConfigMap
			// source has none.
			spec: "oci://registry.example/acme/orders:v1.4.0",
			want: &sourceview.View{
				Kind: sourceview.KindConfigMap, ConfigMap: "orders-migrations", ConfigMapUID: "cm-uid", ConfigMapResourceVersion: "4711",
				Snapshot: "ptah-src-ffffffffffffffffffffffff", ContentDigest: contentDigest,
			},
		},
		{
			// The status records no requested reference, so the spec's is
			// kept apart from what the artifact answered.
			name:     "an OCI artifact",
			artifact: &operatorv1alpha1.SourceAccessBinding{ResolvedReference: "oci://registry.example/acme/orders@" + ociDigest, Digest: ociDigest},
			spec:     "oci://registry.example/acme/orders:v1.4.0",
			want: &sourceview.View{
				Kind: sourceview.KindOCI, SpecReference: "oci://registry.example/acme/orders:v1.4.0",
				Reference: "oci://registry.example/acme/orders@" + ociDigest, Digest: ociDigest,
			},
		},
		{
			name:     "an OCI artifact the spec pins by its digest",
			artifact: &operatorv1alpha1.SourceAccessBinding{ResolvedReference: "oci://registry.example/acme/orders@" + ociDigest, Digest: ociDigest},
			spec:     "oci://registry.example/acme/orders@" + ociDigest,
			want: &sourceview.View{
				Kind: sourceview.KindOCI, Reference: "oci://registry.example/acme/orders@" + ociDigest, Digest: ociDigest,
			},
		},
		{
			name:     "an OCI artifact the spec names by its repository",
			artifact: &operatorv1alpha1.SourceAccessBinding{ResolvedReference: "oci://registry.example/acme/orders@" + ociDigest, Digest: ociDigest},
			spec:     "oci://registry.example/acme/orders",
			want: &sourceview.View{
				Kind: sourceview.KindOCI, Reference: "oci://registry.example/acme/orders@" + ociDigest, Digest: ociDigest,
			},
		},
		{name: "nothing resolved yet"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := sourceview.FromMigration(row.artifact, row.configMap, row.policy, row.spec); !reflect.DeepEqual(got, row.want) {
				t.Fatalf("view = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestFieldsSpellTheRefTheSourceAskedFor(t *testing.T) {
	t.Parallel()

	for ref, want := range map[operatorv1alpha1.GitRef]string{
		{Branch: "main"}:   "branch main",
		{Tag: "v1.4.0"}:    "tag v1.4.0",
		{Commit: commit}:   "commit " + commit,
		{Branch: "v1.4.0"}: "branch v1.4.0",
	} {
		view := sourceview.FromSchema(operatorv1alpha1.SchemaSourceStatus{Git: &operatorv1alpha1.GitSourceRevision{
			URL: "https://git.example.com/acme/app.git", Ref: ref, Path: "db/schema.sql", Commit: commit, ContentDigest: contentDigest,
		}})
		var got string
		for _, field := range view.Fields() {
			if field.Name == "Ref" {
				got = field.Value
			}
		}
		if got != want {
			t.Errorf("ref %+v printed %q, want %q", ref, got, want)
		}
	}
}
