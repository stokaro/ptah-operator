package e2e

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/test/e2e/s3fixture"
)

// The S3 source phase's fixtures. It runs on the data plane's PostgreSQL
// server, on databases no other phase touches, and serves its objects from
// MinIO, built into the fixture image, inside the test namespace.
const (
	s3Server       = "e2e-s3"
	s3ServerSecret = "e2e-s3-server"
	s3RootSecret   = "e2e-s3-root"
	s3CAConfigMap  = "e2e-s3-ca"
	s3RootUser     = "e2e-root"
	s3Region       = "us-east-1"
	s3FetchInit    = "fetch-s3-source"
	// s3Interval is long enough that no periodic Resolve lands inside the
	// phase: every Resolve the phase sees is one it caused.
	s3Interval = "1h"

	// The buckets. The private one keeps versions and is read signed; the
	// public one keeps versions and lets anyone read; the plain one keeps
	// none and lets anyone read. No object is ever stored in the other one:
	// it is the bucket a key pair is granted for that no source names.
	s3PrivateBucket = "e2e-s3-private"
	s3PublicBucket  = "e2e-s3-public"
	s3PlainBucket   = "e2e-s3-plain"
	s3OtherBucket   = "e2e-s3-other"

	// The keys. Each refused row names a key no other row reads, so the
	// trace shows whether a request for it arrived.
	s3SchemaKey       = "inventory/schema.sql"
	s3MigrationKey    = "orders/orders-1.0.tar.gz"
	s3ZipKey          = "app/app-1.0.zip"
	s3LargestKey      = "app/app-largest.zip"
	s3TooLargeKey     = "app/app-too-large.zip"
	s3GrownKey        = "app/app-grown.zip"
	s3BucketGrantKey  = "refused/bucket-grant.sql"
	s3FetchRefusedKey = "refused/fetch.sql"
	s3CAPinKey        = "refused/ca-pin.sql"
	s3WrongSecretKey  = "refused/wrong-secret.sql"
	s3PolicyKey       = "refused/policy.sql"

	// The key pairs' Secrets. Every one holds the root user's key pair but
	// the wrong secret's, and grants it the server and the phase's CA.
	s3PrivateKeys      = "e2e-s3-private-keys"
	s3OtherBucketKeys  = "e2e-s3-other-bucket"
	s3FetchRefusedKeys = "e2e-s3-fetch-refused"
	s3CAPinKeys        = "e2e-s3-ca-pin"
	s3WrongSecretKeys  = "e2e-s3-wrong-secret"
	s3ElsewhereHost    = "objects.example.com"

	// The resources that apply, each into a database of its own.
	s3Schema            = "e2e-s3-schema"
	s3SchemaDatabase    = "ptah_e2e_s3_schema"
	s3SchemaSecret      = "e2e-s3-schema-database"
	s3Migration         = "e2e-s3-migration"
	s3MigrationDatabase = "ptah_e2e_s3_migrations"
	s3MigrationSecret   = "e2e-s3-migration-database"
	s3ZipSchema         = "e2e-s3-zip"
	s3ZipDatabase       = "ptah_e2e_s3_zip"
	s3ZipSecret         = "e2e-s3-zip-database"
	s3LargestSchema     = "e2e-s3-largest"
	s3LargestDatabase   = "ptah_e2e_s3_largest"
	s3LargestSecret     = "e2e-s3-largest-database"
	s3CAPinSchema       = "e2e-s3-ca-pin"
	s3CAPinDatabase     = "ptah_e2e_s3_ca_pin"
	s3CAPinSecret       = "e2e-s3-ca-pin-database"

	// The sources refused before anything reads a database. They take one
	// realm of their own, one at a time, so none blocks a schema in sync.
	s3RefusedKey         = "ptah_e2e_s3_refused"
	s3TooLargeSchema     = "e2e-s3-too-large"
	s3BucketGrantSchema  = "e2e-s3-bucket-grant"
	s3WrongSecretSchema  = "e2e-s3-wrong-secret"
	s3PolicySchema       = "e2e-s3-policy"
	s3BucketPolicy       = "e2e-s3-source-policy"
	s3FetchRefusedSchema = "e2e-s3-fetch-refused"
	s3GrownSchema        = "e2e-s3-grown"

	// The fetch rows' database Secrets, which the kubelet waits for while
	// the object or the grant moves, and their realms. The databases the
	// URLs name are never created: the fetch refuses before anything reads
	// them.
	s3FetchRefusedSecret = "e2e-s3-fetch-refused-database"
	s3FetchRefusedRealm  = "ptah_e2e_s3_fetch_refused"
	s3GrownSecret        = "e2e-s3-grown-database"
	s3GrownRealm         = "ptah_e2e_s3_grown"
)

// What the refused rows match in a condition message: the runner's words, as
// internal/runner and internal/s3source write them, and MinIO's error code.
const (
	s3AccessRefused       = runner.CodeInvalidS3Access + ": "
	s3SourceRefused       = runner.CodeS3SourceRefused + ": "
	s3BucketGrantRefusal  = `the S3 credential is granted for the bucket "` + s3OtherBucket + `", not the source's`
	s3HostGrantRefusal    = "the S3 credential is not granted for the source's endpoint"
	s3CAPinRefusal        = "the credential's Secret pins caSHA256, so the source has to select that CA in transport.caFrom"
	s3SignatureRefusal    = "SignatureDoesNotMatch"
	s3ObjectDigestRefusal = "object digest differs"
	s3TooLargeRefusal     = "object too large"
	s3NoSpace             = "no space left on device"
)

// s3CredentialVariables are the variables a key pair could reach a process
// through. No container of the operator's Jobs carries one: the runner reads
// the key pair from files and signs the request itself.
var s3CredentialVariables = []string{
	runner.EnvS3AccessKeyID, runner.EnvS3SecretAccessKey, runner.EnvS3SessionToken,
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
}

// s3Pinned is what a row pins and expects a resolution to record.
type s3Pinned struct {
	endpoint, bucket, key, version, digest, path, content string
	format                                                ptahv1alpha1.HTTPSFormat
}

// s3ResolvedTo holds a schema's S3 status to the object the row pinned, the
// version the server gave it, and the content its selected files give.
func s3ResolvedTo(status *ptahv1alpha1.S3SourceRevision, want s3Pinned) error {
	switch {
	case status == nil:
		return errors.New("no S3 resolution is recorded")
	case status.Endpoint != want.endpoint || status.Region != s3Region || status.Bucket != want.bucket || status.Key != want.key:
		return fmt.Errorf("the resolution read %s %s s3://%s/%s, not %s %s s3://%s/%s",
			status.Endpoint, status.Region, status.Bucket, status.Key, want.endpoint, s3Region, want.bucket, want.key)
	case status.Format != want.format || status.Path != want.path:
		return fmt.Errorf("the resolution selected %s %s, not %s %s", status.Format, status.Path, want.format, want.path)
	case status.VersionID != want.version:
		return fmt.Errorf("the resolution recorded the version %q, not %q", status.VersionID, want.version)
	case status.Digest != want.digest:
		return fmt.Errorf("the resolution read the object %s, not %s", status.Digest, want.digest)
	case status.ContentDigest != want.content:
		return fmt.Errorf("the resolution read content %s, not %s", status.ContentDigest, want.content)
	}
	return nil
}

// s3BindingResolvedTo is s3ResolvedTo for a migration, whose status records
// the binding every later operation reads.
func s3BindingResolvedTo(binding *ptahv1alpha1.S3SourceBinding, want s3Pinned) error {
	if binding == nil {
		return errors.New("no S3 binding is recorded")
	}
	return s3ResolvedTo(&ptahv1alpha1.S3SourceRevision{
		Endpoint: binding.Endpoint, Region: binding.Region, Bucket: binding.Bucket, Key: binding.Key, VersionID: binding.VersionID,
		Format: binding.Format, Path: binding.Path, Digest: binding.Digest, ContentDigest: binding.ContentDigest,
	}, want)
}

// s3PlanBound holds a plan to the S3 source it was computed from: contract
// version 2, the endpoint, bucket, key and path as the revision, and the
// content, and nothing of an OCI artifact or a verification policy. Neither
// the object digest nor the version is bound.
func s3PlanBound(contract int32, artifactDigest, policyUID string, source *ptahv1alpha1.PlanSourceBinding, want s3Pinned) error {
	switch {
	case contract != 2:
		return fmt.Errorf("contract version %d, want 2", contract)
	case artifactDigest != "" || policyUID != "":
		return errors.New("the plan binds an artifact or a verification policy")
	case source == nil || source.Kind != ptahv1alpha1.SourceKindS3:
		return fmt.Errorf("the plan binds the source %+v, not an S3 one", source)
	case source.Revision != sourcebinding.S3Revision(want.endpoint, want.bucket, want.key, want.path):
		return errors.New("the plan's revision is not its endpoint, bucket, key and path")
	case source.ContentDigest != want.content:
		return fmt.Errorf("the plan binds content %s, not %s", source.ContentDigest, want.content)
	}
	return nil
}

// s3ObjectVerified holds ArtifactResolved to the reason an S3 resolution
// writes, with a message that names the object and the content digest and
// says which version every operation reads, or that there is none.
func s3ObjectVerified(conditions []metav1.Condition, want s3Pinned) error {
	resolved := meta.FindStatusCondition(conditions, ptahv1alpha1.ConditionArtifactResolved)
	version := "the bucket keeps no version of it"
	if want.version != "" {
		version = "every operation reads version " + want.version
	}
	switch {
	case resolved == nil || resolved.Status != metav1.ConditionTrue:
		return fmt.Errorf("ArtifactResolved is %+v", resolved)
	case resolved.Reason != string(ptahv1alpha1.ReasonDownloadVerified):
		return fmt.Errorf("ArtifactResolved has the reason %s, want DownloadVerified", resolved.Reason)
	case !strings.Contains(resolved.Message, want.digest) || !strings.Contains(resolved.Message, want.content) ||
		!strings.Contains(resolved.Message, version):
		return fmt.Errorf("ArtifactResolved says %q, which does not name %s and %s and say %q", resolved.Message, want.digest, want.content, version)
	}
	return nil
}

// s3ObjectRefused holds a refusal message to the runner's words for an
// object whose bytes are not the pinned ones, naming what the server served
// and the digest the spec pins.
func s3ObjectRefused(message, served, pinned string) error {
	if !strings.HasPrefix(message, s3SourceRefused) || !strings.Contains(message, s3ObjectDigestRefusal) ||
		!strings.Contains(message, served) || !strings.Contains(message, pinned) {
		return fmt.Errorf("the refusal %q does not say %q under %q naming %s and %s", message, s3ObjectDigestRefusal, s3SourceRefused, served, pinned)
	}
	return nil
}

// s3TooLarge holds a refusal to the runner's words for an object past the
// bound, naming the bound, under the code the endpoint's refusals take.
func s3TooLarge(message string) error {
	message = strings.TrimSpace(message)
	bound := "more than " + strconv.Itoa(s3fixture.MaxObjectBytes)
	// The bound ends the declared-length sentence and is followed by
	// " bytes" in the streamed one, so a longer number is another bound.
	named := strings.HasSuffix(message, bound) || strings.Contains(message, bound+" bytes")
	if !strings.Contains(message, s3SourceRefused+s3TooLargeRefusal) || !named || strings.Contains(message, s3NoSpace) {
		return fmt.Errorf("%q does not say %q naming %q", message, s3SourceRefused+s3TooLargeRefusal, bound)
	}
	return nil
}

// s3RefusedAt holds a schema's conditions to a refusal the edit that made
// generation caused: ReconciliationFailed True with reason, observed at that
// generation, saying what refused accepts. A refusal left from an earlier
// generation says nothing of the edit. A Resolve's refusal is
// OperationFailed; a source policy's, made before any Job, is
// ConfigurationError.
func s3RefusedAt(conditions []metav1.Condition, generation int64, reason ptahv1alpha1.ConditionReason, refused func(string) error) error {
	failed := meta.FindStatusCondition(conditions, ptahv1alpha1.ConditionReconciliationFailed)
	switch {
	case failed == nil || failed.Status != metav1.ConditionTrue:
		return fmt.Errorf("ReconciliationFailed is %+v", failed)
	case failed.ObservedGeneration != generation:
		return fmt.Errorf("ReconciliationFailed is of generation %d, not %d: %s", failed.ObservedGeneration, generation, failed.Message)
	case failed.Reason != string(reason):
		return fmt.Errorf("ReconciliationFailed has the reason %s, want %s: %s", failed.Reason, reason, failed.Message)
	}
	return refused(failed.Message)
}

// s3EndpointRefused is the endpoint's own refusal of a signed request, in
// the Resolve's words: under the code the endpoint's refusals take, naming
// the status and the error code it answered with.
func s3EndpointRefused(status, code string) func(string) error {
	return func(message string) error {
		answered := "answered " + status + ", " + code
		if !strings.HasPrefix(message, s3SourceRefused+"the S3 endpoint refused the object: GET ") || !strings.Contains(message, answered) {
			return fmt.Errorf("%q is not the endpoint's refusal that %s", message, answered)
		}
		return nil
	}
}

// s3AccessRefusal is a refusal of the source's access in a Resolve's words:
// under the code the access check refuses with, saying words.
func s3AccessRefusal(words string) func(string) error {
	return func(message string) error {
		if !strings.HasPrefix(message, s3AccessRefused) || !strings.Contains(message, words) {
			return fmt.Errorf("%q does not say %q under %q", message, words, s3AccessRefused)
		}
		return nil
	}
}

// s3RefusalCleared holds a schema's conditions at generation to a source
// the refusal words named no longer stops: ReconciliationFailed False with
// Succeeded, observed at that generation, and no condition still saying
// words.
func s3RefusalCleared(conditions []metav1.Condition, generation int64, words string) error {
	failed := meta.FindStatusCondition(conditions, ptahv1alpha1.ConditionReconciliationFailed)
	switch {
	case failed == nil || failed.Status != metav1.ConditionFalse || failed.Reason != string(ptahv1alpha1.ReasonSucceeded):
		return fmt.Errorf("ReconciliationFailed is %+v", failed)
	case failed.ObservedGeneration != generation:
		return fmt.Errorf("ReconciliationFailed is of generation %d, not %d", failed.ObservedGeneration, generation)
	}
	for _, condition := range conditions {
		if strings.Contains(condition.Message, words) {
			return fmt.Errorf("%s still says %q", condition.Type, condition.Message)
		}
	}
	return nil
}

// s3StepExited holds a schema at generation to the failure of its Observe's
// fetch-s3-source step for a reason other than its access: the manager names
// the step and its exit status and nothing else, the source is still
// resolved and the Observe still claimed, so it is the fetch's failure and
// not a later Resolve's.
func s3StepExited(schema *ptahv1alpha1.PtahSchema, generation int64) error {
	failed := meta.FindStatusCondition(schema.Status.Conditions, ptahv1alpha1.ConditionReconciliationFailed)
	operation := schema.Status.ActiveOperation
	want := "the " + s3FetchInit + " step exited 2, so the run never started"
	switch {
	case failed == nil || failed.Status != metav1.ConditionTrue:
		return fmt.Errorf("ReconciliationFailed is %+v", failed)
	case failed.ObservedGeneration != generation:
		return fmt.Errorf("ReconciliationFailed is of generation %d, not %d: %s", failed.ObservedGeneration, generation, failed.Message)
	case failed.Reason != string(ptahv1alpha1.ReasonOperationFailed):
		return fmt.Errorf("ReconciliationFailed has the reason %s, want OperationFailed: %s", failed.Reason, failed.Message)
	case failed.Message != want:
		return fmt.Errorf("ReconciliationFailed says %q, want %q", failed.Message, want)
	case schema.Status.Source.S3 == nil:
		return errors.New("the source is no longer resolved, so a Resolve may have refused it")
	case operation == nil || operation.Type != ptahv1alpha1.OperationObserve:
		return fmt.Errorf("the active operation is %+v, not the Observe whose fetch failed", operation)
	}
	return nil
}

// s3FetchTerminated is the fetch-s3-source step's terminated state in pod,
// if it has terminated.
func s3FetchTerminated(pod *corev1.Pod) *corev1.ContainerStateTerminated {
	for _, status := range pod.Status.InitContainerStatuses {
		if status.Name == s3FetchInit {
			return status.State.Terminated
		}
	}
	return nil
}

// s3FetchRefusedForSize holds the fetch step's terminated state to the
// refusal a size past the bound is: exit status 2 and a termination message
// that is the runner's refusal naming the bound, never a write that found no
// space. The step falls back to its log for the message, which is the line
// the runner writes for a refusal.
func s3FetchRefusedForSize(terminated *corev1.ContainerStateTerminated) error {
	switch {
	case terminated == nil:
		return errors.New("the fetch step has not terminated")
	case terminated.ExitCode != 2:
		return fmt.Errorf("the fetch step exited %d, not 2: %s", terminated.ExitCode, terminated.Message)
	}
	return s3TooLarge(strings.TrimPrefix(strings.TrimSpace(terminated.Message), "ptah-runner: "))
}

// s3FetchJob holds an operation Job that reads an S3 source to its shape: the
// runner install and the S3 fetch before the operation container; the fetch
// pinned to the object digest, the content digest and the version the
// resolution recorded, or none; for a signed source the endpoint, bucket and
// CA grants from the key pair's Secret and the key pair as files; no key pair
// in any container's environment; and the operation container holding none
// of it and mounting the fetched files read-only.
func s3FetchJob(job *batchv1.Job, signed bool, digest, version string) error {
	spec := job.Spec.Template.Spec
	names := make([]string, 0, len(spec.InitContainers))
	for _, container := range spec.InitContainers {
		names = append(names, container.Name)
	}
	if !slices.Equal(names, []string{"install-runner", s3FetchInit}) {
		return fmt.Errorf("init containers %v, want the runner install and the S3 fetch", names)
	}
	fetch := spec.InitContainers[1]
	pinned, content, pinnedVersion := false, false, ""
	grants := map[string]*corev1.SecretKeySelector{}
	files := 0
	for _, variable := range fetch.Env {
		switch variable.Name {
		case runner.EnvS3Digest:
			pinned = variable.Value == digest
		case runner.EnvExpectedContentDigest:
			content = strings.HasPrefix(variable.Value, "sha256:")
		case runner.EnvS3VersionID:
			pinnedVersion = variable.Value
		case runner.EnvS3HostGrant, runner.EnvS3BucketGrant, runner.EnvS3CASHA256Grant:
			if variable.ValueFrom != nil && variable.ValueFrom.SecretKeyRef != nil {
				grants[variable.Name] = variable.ValueFrom.SecretKeyRef
			}
		case runner.EnvS3AccessKeyIDFile, runner.EnvS3SecretAccessKeyFile:
			files++
		}
	}
	host, bucket, ca := grants[runner.EnvS3HostGrant], grants[runner.EnvS3BucketGrant], grants[runner.EnvS3CASHA256Grant]
	granted := host != nil && bucket != nil && ca != nil && host.Name == bucket.Name && host.Name == ca.Name &&
		host.Key == ptahv1alpha1.S3HostSecretKey && bucket.Key == ptahv1alpha1.S3BucketSecretKey && ca.Key == ptahv1alpha1.S3CASHA256SecretKey
	mounted := slices.ContainsFunc(fetch.VolumeMounts, func(mount corev1.VolumeMount) bool {
		return mount.Name == "s3-credentials" && mount.ReadOnly
	})
	switch {
	case !pinned || !content:
		return fmt.Errorf("the fetch carries the object digest %s=%v and a content digest=%v", digest, pinned, content)
	case pinnedVersion != version:
		return fmt.Errorf("the fetch reads the version %q, not the recorded %q", pinnedVersion, version)
	case granted != signed || (files == 2) != signed || mounted != signed:
		return fmt.Errorf("the fetch carries the grants of one Secret=%v, the key pair files=%d and their volume=%v; signed=%v",
			granted, files, mounted, signed)
	}
	for _, container := range slices.Concat(spec.InitContainers, spec.Containers) {
		for _, variable := range container.Env {
			if slices.Contains(credentialVariables, variable.Name) || slices.Contains(s3CredentialVariables, variable.Name) {
				return fmt.Errorf("container %s carries %s in its environment", container.Name, variable.Name)
			}
		}
	}
	if len(spec.Containers) != 1 {
		return fmt.Errorf("%d operation containers", len(spec.Containers))
	}
	for _, variable := range spec.Containers[0].Env {
		if strings.HasPrefix(variable.Name, "PTAH_OPERATOR_S3_") || strings.HasPrefix(variable.Name, "PTAH_S3_") {
			return fmt.Errorf("the operation container carries %s", variable.Name)
		}
	}
	source := false
	for _, mount := range spec.Containers[0].VolumeMounts {
		switch mount.Name {
		case "s3-credentials", "s3-ca", "fetch-work":
			return fmt.Errorf("the operation container mounts %s", mount.Name)
		case "schema-source":
			if !mount.ReadOnly {
				return errors.New("the operation container can write the fetched files")
			}
			source = true
		}
	}
	if !source {
		return errors.New("the operation container does not mount the fetched files")
	}
	return nil
}

// s3ResolveJob holds a Resolve Job of an S3 source to its shape: no init
// container but the runner install, and the read in its operation container,
// which names the object and holds no database credential.
func s3ResolveJob(job *batchv1.Job) error {
	spec := job.Spec.Template.Spec
	if len(spec.InitContainers) != 1 || spec.InitContainers[0].Name != "install-runner" {
		return errors.New("a Resolve Job fetches nothing before its operation")
	}
	if len(spec.Containers) != 1 {
		return fmt.Errorf("%d operation containers", len(spec.Containers))
	}
	object, database := false, false
	for _, variable := range spec.Containers[0].Env {
		object = object || variable.Name == runner.EnvS3Endpoint
		database = database || slices.Contains(databaseURLVariables, variable.Name)
		if slices.Contains(s3CredentialVariables, variable.Name) {
			return fmt.Errorf("the Resolve carries %s in its environment", variable.Name)
		}
	}
	for _, mount := range spec.Containers[0].VolumeMounts {
		database = database || slices.Contains(databaseURLVolumes, mount.Name)
	}
	if !object || database {
		return fmt.Errorf("the Resolve Job names the object=%v and a database=%v", object, database)
	}
	return nil
}

// s3Reads are the GetObject requests in a trace that a Pod sent for path:
// those that name the server as the Service, which the phase's own client,
// reaching it through a port forward, never does.
func s3Reads(requests []s3fixture.Request, host, path string) []s3fixture.Request {
	var reads []s3fixture.Request
	for _, request := range requests {
		if request.API == "s3.GetObject" && request.Host == host && request.Path == path {
			reads = append(reads, request)
		}
	}
	return reads
}

// s3LastWrite is the index of the last PutObject for path in a trace, or -1.
func s3LastWrite(requests []s3fixture.Request, path string) int {
	last := -1
	for index, request := range requests {
		if request.API == "s3.PutObject" && request.Path == path && request.Status == 200 {
			last = index
		}
	}
	return last
}

// s3ReadTheVersionAfterTheWrite holds the trace to what the versioned rows
// claim of the requests a Pod sent for path: the first, the Resolve's, asked
// for the current object; every one after the write over the key asked for
// version, signed as signed says and answered; and there was one at least,
// since a list with none after the write would say nothing.
func s3ReadTheVersionAfterTheWrite(requests []s3fixture.Request, host, path, version string, signed bool) error {
	written := s3LastWrite(requests, path)
	if written < 0 {
		return fmt.Errorf("the trace holds no write over %s, in %d requests", path, len(requests))
	}
	resolved, after := false, 0
	for index, request := range requests {
		if request.API != "s3.GetObject" || request.Host != host || request.Path != path {
			continue
		}
		if index < written {
			if !resolved && request.VersionID == "" && request.Status == 200 && request.Signed == signed {
				resolved = true
			}
			continue
		}
		if request.VersionID != version || request.Signed != signed || request.Status != 200 {
			return fmt.Errorf("after the write a Pod asked for %s version %q, signed=%v, and got %d; want version %q, signed=%v, 200",
				path, request.VersionID, request.Signed, request.Status, version, signed)
		}
		after++
	}
	switch {
	case !resolved:
		return fmt.Errorf("no answered request for the current %s, signed=%v, came before the write", path, signed)
	case after == 0:
		return fmt.Errorf("no Pod read %s after the write over it", path)
	}
	return nil
}

// s3NoReadFor holds a trace to having no GetObject a Pod sent for path, and
// to holding some request: an empty trace cannot show that a key received
// nothing.
func s3NoReadFor(requests []s3fixture.Request, host, path string) error {
	if len(requests) == 0 {
		return errors.New("the trace holds no request at all")
	}
	if reads := s3Reads(requests, host, path); len(reads) != 0 {
		return fmt.Errorf("a Pod asked for %s %d times, the first answered %d", path, len(reads), reads[0].Status)
	}
	return nil
}

// s3SignedReadAnswered holds a trace to a signed GetObject a Pod sent for
// path that the server answered with status: the key a refused row names was
// reached once the cause was removed, or reached and refused by the server.
func s3SignedReadAnswered(requests []s3fixture.Request, host, path string, status int) error {
	for _, request := range s3Reads(requests, host, path) {
		if request.Signed && request.Status == status {
			return nil
		}
	}
	return fmt.Errorf("no signed request for %s was answered %d, in %d requests", path, status, len(requests))
}
