// Package sourceview reduces the source a PtahSchema or a PtahMigration last
// resolved to what `kubectl ptah` prints: which kind of source it is, where it
// was read from, what was asked for, and what it resolved to. It also says
// which content a plan, an applied plan or a run was computed from, measured
// against the source resolved now, and why the last read or verification of
// the source failed when it did.
//
// Everything comes from the resource's status and conditions, which record no
// credential, and a migration's spec reference. Every address a view holds is
// passed through SafeURL, so a view prints no user information, query or
// fragment even where the API would have admitted one, and an OCI reference
// is printed only when what is left parses as one.
package sourceview

import (
	"strings"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/ocireference"
	"github.com/stokaro/ptah-operator/internal/statusview"
)

// Kind is the kind of source a resource resolved.
type Kind string

const (
	// KindOCI is an artifact in an OCI registry.
	KindOCI Kind = "OCI"
	// KindConfigMap is a ConfigMap in the resource's namespace.
	KindConfigMap Kind = "ConfigMap"
	// KindGit is a commit of a Git repository.
	KindGit Kind = "Git"
	// KindHTTPS is a download pinned by its digest.
	KindHTTPS Kind = "HTTPS"
	// KindS3 is an object of an S3-compatible bucket pinned by its digest.
	KindS3 Kind = "S3"
)

// View is one resolved source. The fields of the other kinds stay empty.
type View struct {
	Kind Kind `json:"kind"`

	// Requested is the OCI reference a schema's resolution answered, as its
	// status records it. A migration's status records none, so it is empty
	// for a migration.
	Requested string `json:"requested,omitempty"`
	// Reference is an OCI artifact with its tag replaced by the digest it
	// resolved to, and Digest that digest on its own.
	Reference string `json:"reference,omitempty"`
	Digest    string `json:"digest,omitempty"`
	// SpecReference is the OCI reference a migration's spec asks for now,
	// when it is not the reference Reference was resolved as. Nothing
	// records which reference the artifact answered, so the artifact can be
	// the answer to an earlier one until a Resolve of this one succeeds.
	SpecReference string `json:"specReference,omitempty"`
	// Verified says an OCI artifact's verification policy accepted it.
	Verified bool `json:"verified,omitempty"`

	// ConfigMap is the ConfigMap the files were read from, and Snapshot the
	// immutable copy every operation reads. ConfigMapUID and
	// ConfigMapResourceVersion are the object and the version of it that was
	// read: a ConfigMap deleted and created again under the same name has
	// another UID. File is the one file a schema reads; a migration reads
	// the whole snapshot.
	ConfigMap                string `json:"configMap,omitempty"`
	ConfigMapUID             string `json:"configMapUID,omitempty"`
	ConfigMapResourceVersion string `json:"configMapResourceVersion,omitempty"`
	File                     string `json:"file,omitempty"`
	Snapshot                 string `json:"snapshot,omitempty"`

	// Repository, Ref and Path are what a Git source asked for, and Commit
	// what the ref named when it resolved.
	Repository string                   `json:"repository,omitempty"`
	Ref        *operatorv1alpha1.GitRef `json:"ref,omitempty"`
	Path       string                   `json:"path,omitempty"`
	Commit     string                   `json:"commit,omitempty"`

	// URL, Format and DownloadDigest are the download an HTTPS source names
	// and the digest its bytes were held to; Path is what it selects. An S3
	// source has a Format, a Path and a DownloadDigest too, the digest of
	// the object's bytes.
	URL            string `json:"url,omitempty"`
	Format         string `json:"format,omitempty"`
	DownloadDigest string `json:"downloadDigest,omitempty"`

	// Endpoint, Region, Bucket and Key are the object an S3 source names,
	// and VersionID the version every operation reads, when the bucket keeps
	// versions.
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Key       string `json:"key,omitempty"`
	VersionID string `json:"versionId,omitempty"`

	// ContentDigest is the digest of a ConfigMap, Git, HTTPS or S3 source's
	// selected files, the content a plan computed from them is bound to.
	ContentDigest string `json:"contentDigest,omitempty"`
	// SourcePolicyDigest is the content of the source policy the resolution
	// was checked against, when the resource names one.
	SourcePolicyDigest string `json:"sourcePolicyDigest,omitempty"`
}

// Field is one line of the text a view prints.
type Field struct {
	Name, Value string
}

// FromSchema is the source a schema last resolved, or nil before the first
// resolution.
func FromSchema(status operatorv1alpha1.SchemaSourceStatus) *View {
	var view *View
	switch {
	case status.Git != nil:
		view = gitView(status.Git.URL, status.Git.Ref, status.Git.Path, status.Git.Commit, status.Git.ContentDigest)
	case status.HTTPS != nil:
		view = httpsView(status.HTTPS.URL, status.HTTPS.Format, status.HTTPS.Path, status.HTTPS.Digest, status.HTTPS.ContentDigest)
	case status.S3 != nil:
		object := status.S3
		view = s3View(object.Endpoint, object.Region, object.Bucket, object.Key, object.VersionID,
			object.Format, object.Path, object.Digest, object.ContentDigest)
	case status.Snapshot != nil || status.ConfigMap != nil:
		view = configMapView(status.ConfigMap, status.Snapshot)
		if status.Snapshot != nil {
			view.File = status.Snapshot.SchemaFile
		}
	case status.ResolvedReference != "" || status.Digest != "":
		return &View{
			Kind: KindOCI, Requested: ociReference(status.RequestedReference), Reference: ociReference(status.ResolvedReference),
			Digest: status.Digest, Verified: status.Verified,
		}
	default:
		return nil
	}
	view.SourcePolicyDigest = policyDigest(status.SourcePolicy)
	return view
}

// FromMigration is the source a migration last resolved, or nil before the
// first resolution. A migration's verification is a condition rather than a
// status field, so an OCI view says nothing about it. specReference is the
// OCI reference the migration's spec names, read only for an OCI artifact.
func FromMigration(
	artifact *operatorv1alpha1.SourceAccessBinding,
	configMap *operatorv1alpha1.ConfigMapSourceRevision,
	policy *operatorv1alpha1.SourcePolicyBinding,
	specReference string,
) *View {
	if artifact == nil {
		return nil
	}
	var view *View
	switch {
	case artifact.Git != nil:
		view = gitView(artifact.Git.URL, artifact.Git.Ref, artifact.Git.Path, artifact.Git.Commit, artifact.Git.ContentDigest)
	case artifact.HTTPS != nil:
		view = httpsView(artifact.HTTPS.URL, artifact.HTTPS.Format, artifact.HTTPS.Path, artifact.HTTPS.Digest, artifact.HTTPS.ContentDigest)
	case artifact.S3 != nil:
		object := artifact.S3
		view = s3View(object.Endpoint, object.Region, object.Bucket, object.Key, object.VersionID,
			object.Format, object.Path, object.Digest, object.ContentDigest)
	case artifact.Snapshot != nil:
		view = configMapView(configMap, artifact.Snapshot)
	default:
		return &View{
			Kind: KindOCI, Reference: ociReference(artifact.ResolvedReference), Digest: artifact.Digest,
			SpecReference: otherSpecReference(specReference, artifact.ResolvedReference),
		}
	}
	view.SourcePolicyDigest = policyDigest(policy)
	return view
}

func gitView(url string, ref operatorv1alpha1.GitRef, path, commit, contentDigest string) *View {
	return &View{Kind: KindGit, Repository: SafeURL(url), Ref: &ref, Path: path, Commit: commit, ContentDigest: contentDigest}
}

func httpsView(url string, format operatorv1alpha1.HTTPSFormat, path, digest, contentDigest string) *View {
	return &View{Kind: KindHTTPS, URL: SafeURL(url), Format: string(format), Path: path, DownloadDigest: digest, ContentDigest: contentDigest}
}

func s3View(endpoint, region, bucket, key, versionID string, format operatorv1alpha1.HTTPSFormat, path, digest, contentDigest string) *View {
	return &View{
		Kind: KindS3, Endpoint: SafeURL(endpoint), Region: region, Bucket: bucket, Key: key, VersionID: versionID,
		Format: string(format), Path: path, DownloadDigest: digest, ContentDigest: contentDigest,
	}
}

func configMapView(revision *operatorv1alpha1.ConfigMapSourceRevision, snapshot *operatorv1alpha1.SourceSnapshotBinding) *View {
	view := &View{Kind: KindConfigMap}
	if revision != nil {
		view.ConfigMap = revision.Name
		view.ConfigMapUID, view.ConfigMapResourceVersion = string(revision.UID), revision.ResourceVersion
	}
	if snapshot != nil {
		view.Snapshot, view.ContentDigest = snapshot.Name, snapshot.ContentDigest
	}
	return view
}

func policyDigest(policy *operatorv1alpha1.SourcePolicyBinding) string {
	if policy == nil {
		return ""
	}
	return policy.Digest
}

// Fields are the lines a view prints, in order: the kind and where the source
// is, what was asked of it, what it resolved to, and the content. An OCI
// source has no content digest of its own: the artifact's digest is what a
// plan computed from it binds. Without a requested reference, an OCI source
// is named by the repository its artifact is in.
func (v *View) Fields() []Field {
	if v == nil {
		return nil
	}
	var fields []Field
	switch v.Kind {
	case KindOCI:
		source := v.Requested
		if source == "" {
			source = ociRepository(v.Reference)
		}
		fields = append(fields,
			Field{"Source", joinNonEmpty("OCI", source)},
			Field{"Artifact", v.Reference})
		if v.SpecReference != "" {
			fields = append(fields, Field{"Spec reference", v.SpecReference})
		}
		if v.Verified {
			fields = append(fields, Field{"Verified", "true"})
		}
		return cleaned(fields)
	case KindConfigMap:
		fields = append(fields,
			Field{"Source", joinNonEmpty("ConfigMap", v.ConfigMap)},
			Field{"Revision", configMapRevision(v.ConfigMapUID, v.ConfigMapResourceVersion)},
			Field{"File", v.File},
			Field{"Snapshot", v.Snapshot})
	case KindGit:
		fields = append(fields,
			Field{"Source", joinNonEmpty("Git", v.Repository)},
			Field{"Ref", refText(v.Ref)},
			Field{"Path", v.Path},
			Field{"Commit", v.Commit})
	case KindHTTPS:
		fields = append(fields,
			Field{"Source", joinNonEmpty("HTTPS", v.URL)},
			Field{"Format", v.Format},
			Field{"Path", v.Path},
			Field{"Download", v.DownloadDigest})
	case KindS3:
		fields = append(fields,
			Field{"Source", "S3 s3://" + v.Bucket + "/" + v.Key},
			Field{"Endpoint", v.Endpoint},
			Field{"Region", v.Region},
			Field{"Version", v.VersionID},
			Field{"Format", v.Format},
			Field{"Path", v.Path},
			Field{"Object", v.DownloadDigest})
	}
	return cleaned(append(fields,
		Field{"Content", v.ContentDigest},
		Field{"Source policy", v.SourcePolicyDigest}))
}

// cleaned makes every value safe to print on one terminal line.
func cleaned(fields []Field) []Field {
	for index := range fields {
		fields[index].Value = statusview.Clean(fields[index].Value)
	}
	return fields
}

// configMapRevision names the ConfigMap object that was read: its UID, which
// is the revision a plan computed from it binds, and the version of it.
func configMapRevision(uid, resourceVersion string) string {
	switch {
	case uid == "":
		return ""
	case resourceVersion == "":
		return uid
	default:
		return uid + ", resourceVersion " + resourceVersion
	}
}

// ociReference is an OCI reference with its user information, query and
// fragment left out, or nothing when what is left does not parse as one. The
// parse is the resolution's own, which refuses credentials, so a reference
// SafeURL cannot take apart, such as user information that holds a slash, is
// not printed at all.
func ociReference(raw string) string {
	safe := SafeURL(raw)
	if _, err := ocireference.Parse(safe); err != nil {
		return ""
	}
	return safe
}

// ociRepository is the repository an OCI reference names, with no tag or
// digest, or nothing when it does not parse.
func ociRepository(reference string) string {
	parsed, err := ocireference.Parse(reference)
	if err != nil {
		return ""
	}
	return "oci://" + parsed.Registry + "/" + parsed.Repository
}

// otherSpecReference is the reference a migration's spec asks for, when it
// parses and is neither the resolved reference nor the repository the
// artifact is in, which the Source line already names.
func otherSpecReference(spec, resolved string) string {
	asked := ociReference(spec)
	if asked == "" || asked == ociReference(resolved) || asked == ociRepository(resolved) {
		return ""
	}
	return asked
}

// SafeURL is an address with its user information, query and fragment left
// out: what remains says where a source is and carries no credential and no
// signature. A value with no scheme is read as an authority and a path.
func SafeURL(raw string) string {
	if cut := strings.IndexAny(raw, "?#"); cut >= 0 {
		raw = raw[:cut]
	}
	prefix, rest := "", raw
	if scheme, after, found := strings.Cut(raw, "://"); found {
		prefix, rest = scheme+"://", after
	}
	authority := rest
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		authority = rest[:slash]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		rest = rest[at+1:]
	}
	return prefix + rest
}

func refText(ref *operatorv1alpha1.GitRef) string {
	switch {
	case ref == nil:
		return ""
	case ref.Branch != "":
		return "branch " + ref.Branch
	case ref.Tag != "":
		return "tag " + ref.Tag
	case ref.Commit != "":
		return "commit " + ref.Commit
	default:
		return ""
	}
}

func joinNonEmpty(kind, name string) string {
	if name == "" {
		return kind
	}
	return kind + " " + name
}
