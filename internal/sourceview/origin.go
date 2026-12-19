package sourceview

import (
	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
)

// Origin is the content a plan, an applied plan or a run was computed from, as
// it records it, and how that content relates to the source the resource
// resolved now.
type Origin struct {
	// ArtifactDigest is the OCI artifact, for a plan computed from one.
	ArtifactDigest string `json:"artifactDigest,omitempty"`
	// Source is the binding of a ConfigMap, Git, HTTPS or S3 source: its
	// kind, the object read, the content digest and the source policy.
	Source *operatorv1alpha1.PlanSourceBinding `json:"source,omitempty"`
	// Resolved reports that it is the content the source resolved to now,
	// checked against the same source policy: the source half of the
	// comparison the operator makes before it runs a plan. For an OCI
	// artifact the operator also compares the verification policy, which
	// this does not, so a plan can be resolved here and still be refused an
	// approval after that policy changed.
	Resolved bool `json:"resolved"`
	// Relation says the same in words, and how the content differs when it
	// does.
	Relation string `json:"relation"`
}

// SchemaOrigin is the origin of a schema plan or applied plan that records
// artifactDigest or source, measured against the source the schema resolved
// now. It is nil when the record names neither.
func SchemaOrigin(
	status operatorv1alpha1.SchemaSourceStatus,
	artifactDigest string,
	source *operatorv1alpha1.PlanSourceBinding,
) *Origin {
	nowArtifact, now := sourcebinding.SchemaPlanSource(status)
	return originOf(nowArtifact, now, artifactDigest, source)
}

// MigrationOrigin is the origin of a migration plan or run that records
// artifactDigest or source, measured against the source the migration
// resolved now. It is nil when the record names neither.
func MigrationOrigin(
	artifact *operatorv1alpha1.SourceAccessBinding,
	configMap *operatorv1alpha1.ConfigMapSourceRevision,
	policy *operatorv1alpha1.SourcePolicyBinding,
	artifactDigest string,
	source *operatorv1alpha1.PlanSourceBinding,
) *Origin {
	nowArtifact, now := sourcebinding.MigrationPlanSource(artifact, configMap, policy)
	return originOf(nowArtifact, now, artifactDigest, source)
}

func originOf(nowArtifact string, now *operatorv1alpha1.PlanSourceBinding, artifact string, source *operatorv1alpha1.PlanSourceBinding) *Origin {
	if artifact == "" && source == nil {
		return nil
	}
	return &Origin{
		ArtifactDigest: artifact,
		Source:         source.DeepCopy(),
		Resolved:       sourcebinding.SamePlanSource(nowArtifact, now, artifact, source),
		Relation:       relation(nowArtifact, now, artifact, source),
	}
}

// relation says what a record's content is, measured against the source
// resolved now. The words follow the comparison sourcebinding makes: the
// kind, the object read, the content digest and the source policy, in that
// order, so the first difference is the one named.
//
// The source resolved now is an OCI artifact or a source binding, never
// both: sourcebinding derives it so. A plan's CRD refuses a record with both,
// but a status record has no such rule, so a record that holds both is named
// as it is, before any case below that reads only one of them.
func relation(nowArtifact string, now *operatorv1alpha1.PlanSourceBinding, artifact string, source *operatorv1alpha1.PlanSourceBinding) string {
	recorded := contentOf(artifact, source)
	switch {
	case sourcebinding.SamePlanSource(nowArtifact, now, artifact, source):
		return "the content resolved now"
	case artifact != "" && source != nil:
		return "OCI artifact " + artifact + " and " + recorded + ", not the content resolved now"
	case nowArtifact == "" && now == nil:
		return recorded + "; no source is resolved now"
	case source == nil && now == nil:
		return "another OCI artifact, " + artifact
	case now == nil:
		return recorded + ", not the OCI artifact resolved now"
	case source == nil || source.Kind != now.Kind:
		return recorded + ", not the " + string(now.Kind) + " source resolved now"
	}
	sameObject := source.Revision == now.Revision
	sameContent := source.ContentDigest == now.ContentDigest
	switch {
	case sameObject && sameContent:
		return "the content resolved now, " + policyDifference(source.Policy, now.Policy)
	case sameObject:
		return "other content of the same " + string(source.Kind) + " source, " + source.ContentDigest
	case sameContent:
		return "the same content, read from another " + objectWords(source.Kind)
	default:
		return recorded + ", read from another " + objectWords(source.Kind)
	}
}

// contentOf names a record's content by kind and digest.
func contentOf(artifact string, source *operatorv1alpha1.PlanSourceBinding) string {
	if source == nil {
		return "OCI artifact " + artifact
	}
	return string(source.Kind) + " content " + source.ContentDigest
}

// policyDifference says how two source policy bindings that differ differ.
func policyDifference(recorded, now *operatorv1alpha1.SourcePolicyBinding) string {
	switch {
	case recorded == nil:
		return "checked against no source policy, where one applies now"
	case now == nil:
		return "checked against a source policy the resource no longer names"
	default:
		return "checked against another source policy"
	}
}

// objectWords names what a kind's revision binds, which is what differs when
// two bindings of one kind carry different revisions.
func objectWords(kind operatorv1alpha1.SourceKind) string {
	switch kind {
	case operatorv1alpha1.SourceKindConfigMap:
		return "ConfigMap object"
	case operatorv1alpha1.SourceKindGit:
		return "repository or path"
	case operatorv1alpha1.SourceKindHTTPS:
		return "URL or path"
	case operatorv1alpha1.SourceKindS3:
		return "endpoint, bucket, key or path"
	default:
		return "source"
	}
}
