package sourceview_test

import (
	"encoding/json"
	"strings"
	"testing"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/sourceview"
)

func TestSafeURLLeavesOutUserInformationQueryAndFragment(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name, raw, want string
	}{
		{name: "a password", raw: "https://robot:s3cret@git.example.com/acme/app.git", want: "https://git.example.com/acme/app.git"},
		{name: "an SSH user", raw: "ssh://git@git.example.com:2222/acme/app.git", want: "ssh://git.example.com:2222/acme/app.git"},
		// The authority ends at its last @, so an @ inside the user
		// information is left out with the rest of it.
		{name: "an @ in the user information", raw: "https://user@corp:pa55@git.example.com/x", want: "https://git.example.com/x"},
		{
			name: "a signed query and a fragment",
			raw:  "https://artifacts.example.com/app.tar.gz?X-Amz-Signature=abc&X-Amz-Credential=key#part",
			want: "https://artifacts.example.com/app.tar.gz",
		},
		{
			// The @ of a digest is in the path, after the authority.
			name: "an OCI reference by digest",
			raw:  "oci://robot:s3cret@registry.example:5000/acme/app@sha256:" + strings.Repeat("3", 64),
			want: "oci://registry.example:5000/acme/app@sha256:" + strings.Repeat("3", 64),
		},
		{name: "an endpoint with no path", raw: "https://key:secret@objects.example.com:9000?sig=1", want: "https://objects.example.com:9000"},
		{name: "an IPv6 host", raw: "https://user@[2001:db8::1]:8443/app.sql", want: "https://[2001:db8::1]:8443/app.sql"},
		{name: "no scheme", raw: "robot:s3cret@registry.example/acme/app:v1?x=1", want: "registry.example/acme/app:v1"},
		{name: "nothing to leave out", raw: "https://git.example.com/acme/app.git", want: "https://git.example.com/acme/app.git"},
		{name: "empty", raw: "", want: ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := sourceview.SafeURL(row.raw); got != row.want {
				t.Fatalf("SafeURL(%q) = %q, want %q", row.raw, got, row.want)
			}
		})
	}
}

// The API refuses user information and a query on most of these fields, and
// a view does not lean on that: every address it holds, from status or from a
// migration's spec, is printed and encoded without them. Each row names the
// address it expects, so a view that dropped the address altogether would
// fail rather than pass the scan.
func TestViewsPrintNoUserInformationQueryOrFragment(t *testing.T) {
	t.Parallel()

	const secret, signature = "s3cret", "X-Amz-Signature"
	ref := operatorv1alpha1.GitRef{Branch: "main"}
	for _, row := range []struct {
		name string
		view *sourceview.View
		want []string
	}{
		{
			name: "a schema's OCI references",
			view: sourceview.FromSchema(operatorv1alpha1.SchemaSourceStatus{
				RequestedReference: "oci://robot:" + secret + "@registry.example/acme/app:v1?" + signature + "=1#x",
				ResolvedReference:  "oci://robot:" + secret + "@registry.example/acme/app@" + ociDigest,
				Digest:             ociDigest,
			}),
			want: []string{"oci://registry.example/acme/app:v1", "oci://registry.example/acme/app@" + ociDigest},
		},
		{
			// SafeURL cannot take user information that holds a slash apart
			// from the path, and what is left does not parse as an OCI
			// reference, so the source is named by the artifact's
			// repository instead.
			name: "a schema's OCI reference with a slash in its user information",
			view: sourceview.FromSchema(operatorv1alpha1.SchemaSourceStatus{
				RequestedReference: "oci://robot:s3/cret@registry.example/acme/app:v1",
				ResolvedReference:  "oci://registry.example/acme/app@" + ociDigest,
				Digest:             ociDigest,
			}),
			want: []string{"oci://registry.example/acme/app@" + ociDigest},
		},
		{
			name: "a migration's spec reference",
			view: sourceview.FromMigration(
				&operatorv1alpha1.SourceAccessBinding{ResolvedReference: "oci://registry.example/acme/orders@" + ociDigest, Digest: ociDigest},
				nil, nil, "oci://robot:"+secret+"@registry.example/acme/orders:v1?"+signature+"=1",
			),
			want: []string{"oci://registry.example/acme/orders:v1"},
		},
		{
			name: "a Git repository",
			view: sourceview.FromSchema(operatorv1alpha1.SchemaSourceStatus{Git: &operatorv1alpha1.GitSourceRevision{
				URL: "https://robot:" + secret + "@git.example.com/acme/app.git?" + signature + "=1", Ref: ref,
				Path: "db/schema.sql", Commit: commit, ContentDigest: contentDigest,
			}}),
			want: []string{"https://git.example.com/acme/app.git"},
		},
		{
			name: "an HTTPS download",
			view: sourceview.FromMigration(&operatorv1alpha1.SourceAccessBinding{HTTPS: &operatorv1alpha1.HTTPSSourceBinding{
				URL: "https://robot:" + secret + "@artifacts.example.com/orders.tar.gz?" + signature + "=1#x", Digest: download,
				Format: operatorv1alpha1.HTTPSFormatTarGzip, Path: "db/migrations", ContentDigest: contentDigest,
			}}, nil, nil, ""),
			want: []string{"https://artifacts.example.com/orders.tar.gz"},
		},
		{
			name: "an S3 endpoint",
			view: sourceview.FromSchema(operatorv1alpha1.SchemaSourceStatus{S3: &operatorv1alpha1.S3SourceRevision{
				Endpoint: "https://key:" + secret + "@objects.example.com:9000?" + signature + "=1", Region: "us-east-1",
				Bucket: "app", Key: "schema.sql", Format: operatorv1alpha1.HTTPSFormatFile, Path: "schema.sql",
				Digest: download, ContentDigest: contentDigest,
			}}),
			want: []string{"https://objects.example.com:9000"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var text strings.Builder
			for _, field := range row.view.Fields() {
				text.WriteString(field.Name + ": " + field.Value + "\n")
			}
			document, err := json.Marshal(row.view)
			if err != nil {
				t.Fatal(err)
			}
			for _, printed := range []string{text.String(), string(document)} {
				for _, want := range row.want {
					if !strings.Contains(printed, want) {
						t.Fatalf("the view does not name %q:\n%s", want, printed)
					}
				}
				for _, refused := range []string{secret, "robot", signature, "?", "#"} {
					if strings.Contains(printed, refused) {
						t.Fatalf("the view prints %q:\n%s", refused, printed)
					}
				}
			}
		})
	}
}
