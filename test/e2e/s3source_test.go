package e2e

import (
	"slices"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/sourcebinding"
	"github.com/stokaro/ptah-operator/test/e2e/s3fixture"
)

const (
	testS3Host     = "e2e-s3.ptah-e2e.svc"
	testS3Endpoint = "https://" + testS3Host
	testS3Version  = "0c4b9f3e-6a1d-4f8a-9b7e-1d2c3b4a5f60"
)

var (
	testS3Object  = "sha256:" + strings.Repeat("a", 64)
	testS3Content = "sha256:" + strings.Repeat("b", 64)
	testS3Other   = "sha256:" + strings.Repeat("c", 64)
)

func testS3Pinned() s3Pinned {
	return s3Pinned{
		endpoint: testS3Endpoint, bucket: s3PrivateBucket, key: s3SchemaKey, version: testS3Version,
		digest: testS3Object, path: s3fixture.SchemaFile, content: testS3Content, format: ptahv1alpha1.HTTPSFormatFile,
	}
}

func testS3Revision() *ptahv1alpha1.S3SourceRevision {
	return &ptahv1alpha1.S3SourceRevision{
		Endpoint: testS3Endpoint, Region: s3Region, Bucket: s3PrivateBucket, Key: s3SchemaKey, VersionID: testS3Version,
		Format: ptahv1alpha1.HTTPSFormatFile, Path: s3fixture.SchemaFile, Digest: testS3Object, ContentDigest: testS3Content,
	}
}

func TestS3ResolvedToHoldsEveryField(t *testing.T) {
	t.Parallel()
	if err := s3ResolvedTo(testS3Revision(), testS3Pinned()); err != nil {
		t.Fatalf("s3ResolvedTo refused the resolution the row pinned: %v", err)
	}
	binding := &ptahv1alpha1.S3SourceBinding{
		Endpoint: testS3Endpoint, Region: s3Region, Bucket: s3PrivateBucket, Key: s3SchemaKey, VersionID: testS3Version,
		Format: ptahv1alpha1.HTTPSFormatFile, Path: s3fixture.SchemaFile, Digest: testS3Object, ContentDigest: testS3Content,
	}
	if err := s3BindingResolvedTo(binding, testS3Pinned()); err != nil {
		t.Fatalf("s3BindingResolvedTo refused the binding the row pinned: %v", err)
	}
	if s3BindingResolvedTo(nil, testS3Pinned()) == nil {
		t.Error("s3BindingResolvedTo accepted no binding")
	}
	for name, change := range map[string]func(*ptahv1alpha1.S3SourceRevision){
		"another endpoint":     func(r *ptahv1alpha1.S3SourceRevision) { r.Endpoint = "https://" + s3ElsewhereHost },
		"another region":       func(r *ptahv1alpha1.S3SourceRevision) { r.Region = "auto" },
		"another bucket":       func(r *ptahv1alpha1.S3SourceRevision) { r.Bucket = s3OtherBucket },
		"another key":          func(r *ptahv1alpha1.S3SourceRevision) { r.Key = s3BucketGrantKey },
		"another format":       func(r *ptahv1alpha1.S3SourceRevision) { r.Format = ptahv1alpha1.HTTPSFormatZip },
		"another path":         func(r *ptahv1alpha1.S3SourceRevision) { r.Path = "other.sql" },
		"no version":           func(r *ptahv1alpha1.S3SourceRevision) { r.VersionID = "" },
		"the version after it": func(r *ptahv1alpha1.S3SourceRevision) { r.VersionID = "another" },
		"another object":       func(r *ptahv1alpha1.S3SourceRevision) { r.Digest = testS3Other },
		"another content":      func(r *ptahv1alpha1.S3SourceRevision) { r.ContentDigest = testS3Other },
	} {
		revision := testS3Revision()
		change(revision)
		if s3ResolvedTo(revision, testS3Pinned()) == nil {
			t.Errorf("s3ResolvedTo accepted %s", name)
		}
	}
	if s3ResolvedTo(nil, testS3Pinned()) == nil {
		t.Error("s3ResolvedTo accepted no resolution")
	}
}

func TestS3PlanBoundHoldsTheRevisionAndTheContent(t *testing.T) {
	t.Parallel()
	pinned := testS3Pinned()
	bound := sourcebinding.S3PlanSource(pinned.endpoint, pinned.bucket, pinned.key, pinned.path, pinned.content)
	if err := s3PlanBound(2, "", "", bound, pinned); err != nil {
		t.Fatalf("s3PlanBound refused what the operator binds: %v", err)
	}
	for _, row := range []struct {
		name             string
		contract         int32
		artifact, policy string
		source           *ptahv1alpha1.PlanSourceBinding
	}{
		{name: "contract 1", contract: 1, source: bound},
		{name: "an artifact digest", contract: 2, artifact: testS3Object, source: bound},
		{name: "a verification policy", contract: 2, policy: "uid", source: bound},
		{name: "no source", contract: 2},
		{name: "an HTTPS source", contract: 2, source: &ptahv1alpha1.PlanSourceBinding{Kind: ptahv1alpha1.SourceKindHTTPS, Revision: bound.Revision, ContentDigest: pinned.content}},
		{name: "another key", contract: 2, source: sourcebinding.S3PlanSource(pinned.endpoint, pinned.bucket, s3ZipKey, pinned.path, pinned.content)},
		{name: "another content", contract: 2, source: sourcebinding.S3PlanSource(pinned.endpoint, pinned.bucket, pinned.key, pinned.path, testS3Other)},
	} {
		if s3PlanBound(row.contract, row.artifact, row.policy, row.source, pinned) == nil {
			t.Errorf("s3PlanBound accepted %s", row.name)
		}
	}
}

func TestS3ObjectVerifiedSaysWhichVersionIsRead(t *testing.T) {
	t.Parallel()
	// The controller's words, as internal/controller's s3ResolvedMessage
	// writes them.
	said := func(version string) string {
		read := "the bucket keeps no version of it, so a later write replaces what every operation reads"
		if version != "" {
			read = "every operation reads version " + version
		}
		return "The object " + testS3Object + " matched its digest; the selected files give " + testS3Content + "; " + read
	}
	condition := func(status metav1.ConditionStatus, reason ptahv1alpha1.ConditionReason, message string) []metav1.Condition {
		return []metav1.Condition{{Type: ptahv1alpha1.ConditionArtifactResolved, Status: status, Reason: string(reason), Message: message}}
	}
	unversioned := testS3Pinned()
	unversioned.version = ""
	if err := s3ObjectVerified(condition(metav1.ConditionTrue, ptahv1alpha1.ReasonDownloadVerified, said(testS3Version)), testS3Pinned()); err != nil {
		t.Fatalf("s3ObjectVerified refused a versioned resolution: %v", err)
	}
	if err := s3ObjectVerified(condition(metav1.ConditionTrue, ptahv1alpha1.ReasonDownloadVerified, said("")), unversioned); err != nil {
		t.Fatalf("s3ObjectVerified refused an unversioned resolution: %v", err)
	}
	for name, row := range map[string]struct {
		conditions []metav1.Condition
		want       s3Pinned
	}{
		"no condition":                 {want: testS3Pinned()},
		"not resolved":                 {condition(metav1.ConditionFalse, ptahv1alpha1.ReasonDownloadVerified, said(testS3Version)), testS3Pinned()},
		"a commit resolved":            {condition(metav1.ConditionTrue, ptahv1alpha1.ReasonCommitResolved, said(testS3Version)), testS3Pinned()},
		"another version read":         {condition(metav1.ConditionTrue, ptahv1alpha1.ReasonDownloadVerified, said("another")), testS3Pinned()},
		"no version where one is kept": {condition(metav1.ConditionTrue, ptahv1alpha1.ReasonDownloadVerified, said("")), testS3Pinned()},
		"a version where none is kept": {condition(metav1.ConditionTrue, ptahv1alpha1.ReasonDownloadVerified, said(testS3Version)), unversioned},
		"no object digest": {condition(metav1.ConditionTrue, ptahv1alpha1.ReasonDownloadVerified,
			strings.ReplaceAll(said(testS3Version), testS3Object, testS3Other)), testS3Pinned()},
	} {
		if s3ObjectVerified(row.conditions, row.want) == nil {
			t.Errorf("s3ObjectVerified accepted %s", name)
		}
	}
}

func TestS3RefusalsNeedTheRunnersWords(t *testing.T) {
	t.Parallel()
	object := "s3://" + s3PlainBucket + "/" + s3ZipKey + " at " + testS3Host
	digest := s3SourceRefused + "object digest differs: " + object + " gave " + testS3Other + ", not " + testS3Object
	if err := s3ObjectRefused(digest, testS3Other, testS3Object); err != nil {
		t.Fatalf("s3ObjectRefused refused the runner's words: %v", err)
	}
	for name, message := range map[string]string{
		"no code":            strings.TrimPrefix(digest, s3SourceRefused),
		"an access refusal":  s3AccessRefused + strings.TrimPrefix(digest, s3SourceRefused),
		"the content digest": strings.Replace(digest, "object digest", "content digest", 1),
		"no served digest":   strings.Replace(digest, testS3Other, "", 1),
		"no pinned digest":   strings.Replace(digest, testS3Object, "", 1),
	} {
		if s3ObjectRefused(message, testS3Other, testS3Object) == nil {
			t.Errorf("s3ObjectRefused accepted %s", name)
		}
	}

	large := "ptah-runner: " + s3SourceRefused + "object too large: s3://" + s3PlainBucket + "/" + s3TooLargeKey + " at " + testS3Host +
		" declares 67108865 bytes, more than 67108864\n"
	if err := s3FetchRefusedForSize(&corev1.ContainerStateTerminated{ExitCode: 2, Message: large}); err != nil {
		t.Fatalf("s3FetchRefusedForSize refused the runner's line: %v", err)
	}
	if err := s3TooLarge(strings.TrimPrefix(strings.TrimSpace(large), "ptah-runner: ")); err != nil {
		t.Fatalf("s3TooLarge refused the status's words: %v", err)
	}
	streamed := "ptah-runner: " + s3SourceRefused + "object too large: s3://" + s3PlainBucket + "/" + s3TooLargeKey + " gave more than 67108864 bytes"
	if err := s3FetchRefusedForSize(&corev1.ContainerStateTerminated{ExitCode: 2, Message: streamed}); err != nil {
		t.Fatalf("s3FetchRefusedForSize refused the streamed bound: %v", err)
	}
	for name, terminated := range map[string]*corev1.ContainerStateTerminated{
		"not terminated":    nil,
		"another status":    {ExitCode: 1, Message: large},
		"no space left":     {ExitCode: 2, Message: "ptah-runner: " + s3SourceRefused + "read s3://e2e-s3-plain/app at host: write /fetch-work/object: " + s3NoSpace},
		"no code":           {ExitCode: 2, Message: strings.Replace(large, s3SourceRefused, "", 1)},
		"another bound":     {ExitCode: 2, Message: strings.Replace(large, "more than 67108864", "more than 671088640", 1)},
		"an access refusal": {ExitCode: 2, Message: "ptah-runner: " + s3SourceRefused + s3AccessRefused + s3HostGrantRefusal},
	} {
		if s3FetchRefusedForSize(terminated) == nil {
			t.Errorf("s3FetchRefusedForSize accepted %s", name)
		}
	}
	pod := &corev1.Pod{Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{
		{Name: "install-runner", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}},
		{Name: s3FetchInit, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Message: large}}},
	}}}
	if terminated := s3FetchTerminated(pod); terminated == nil || terminated.Message != large {
		t.Errorf("s3FetchTerminated read %+v, not the fetch step's state", terminated)
	}
	pod.Status.InitContainerStatuses = pod.Status.InitContainerStatuses[:1]
	if terminated := s3FetchTerminated(pod); terminated != nil {
		t.Errorf("s3FetchTerminated read %+v from a Pod with no fetch step", terminated)
	}
}

func s3StepExitedFixture(message string) *ptahv1alpha1.PtahSchema {
	return &ptahv1alpha1.PtahSchema{
		ObjectMeta: metav1.ObjectMeta{Generation: 1},
		Status: ptahv1alpha1.PtahSchemaStatus{
			Source:          ptahv1alpha1.SchemaSourceStatus{S3: testS3Revision()},
			ActiveOperation: &ptahv1alpha1.ActiveOperationStatus{Type: ptahv1alpha1.OperationObserve, JobName: "e2e-s3-grown-observe-2"},
			Conditions: []metav1.Condition{{
				Type: ptahv1alpha1.ConditionReconciliationFailed, Status: metav1.ConditionTrue, ObservedGeneration: 1,
				Reason: string(ptahv1alpha1.ReasonOperationFailed), Message: message,
			}},
		},
	}
}

func TestS3StepExitedNamesOnlyTheStep(t *testing.T) {
	t.Parallel()
	exited := "the fetch-s3-source step exited 2, so the run never started"
	if err := s3StepExited(s3StepExitedFixture(exited), 1); err != nil {
		t.Fatalf("s3StepExited refused the manager's sentence: %v", err)
	}
	for name, schema := range map[string]func() *ptahv1alpha1.PtahSchema{
		"a refused access": func() *ptahv1alpha1.PtahSchema {
			return s3StepExitedFixture(accessStepRefusal(s3FetchInit, s3AccessRefused+s3HostGrantRefusal))
		},
		"another exit status": func() *ptahv1alpha1.PtahSchema {
			return s3StepExitedFixture(strings.Replace(exited, "exited 2", "exited 1", 1))
		},
		"another step": func() *ptahv1alpha1.PtahSchema {
			return s3StepExitedFixture(strings.Replace(exited, s3FetchInit, httpsFetchInit, 1))
		},
		"the Resolve's refusal": func() *ptahv1alpha1.PtahSchema {
			return s3StepExitedFixture(s3SourceRefused + s3TooLargeRefusal)
		},
		"an earlier generation": func() *ptahv1alpha1.PtahSchema {
			schema := s3StepExitedFixture(exited)
			schema.Status.Conditions[0].ObservedGeneration = 0
			return schema
		},
		"another reason": func() *ptahv1alpha1.PtahSchema {
			schema := s3StepExitedFixture(exited)
			schema.Status.Conditions[0].Reason = string(ptahv1alpha1.ReasonSucceeded)
			return schema
		},
		"no failure": func() *ptahv1alpha1.PtahSchema {
			schema := s3StepExitedFixture(exited)
			schema.Status.Conditions[0].Status = metav1.ConditionFalse
			return schema
		},
		"a source no Resolve recorded": func() *ptahv1alpha1.PtahSchema {
			schema := s3StepExitedFixture(exited)
			schema.Status.Source.S3 = nil
			return schema
		},
		"a Resolve claimed": func() *ptahv1alpha1.PtahSchema {
			schema := s3StepExitedFixture(exited)
			schema.Status.ActiveOperation.Type = ptahv1alpha1.OperationResolve
			return schema
		},
	} {
		if s3StepExited(schema(), 1) == nil {
			t.Errorf("s3StepExited accepted %s", name)
		}
	}
	// The access refusal at the same step is the shared predicate's, which
	// now knows the S3 fetch's code.
	resolveRefusal := s3AccessRefused + s3HostGrantRefusal
	if err := refusedAtFetch(s3StepExitedFixture(accessStepRefusal(s3FetchInit, resolveRefusal)), 1, s3FetchInit, resolveRefusal); err != nil {
		t.Errorf("refusedAtFetch refused the S3 fetch's access refusal: %v", err)
	}
	if refusedAtFetch(s3StepExitedFixture(exited), 1, s3FetchInit, resolveRefusal) == nil {
		t.Error("refusedAtFetch accepted the step named by its exit status")
	}
}

// The builder's fixtures pin these objects and versions: s3FileSpec and the
// migration's archive in internal/workload.
var (
	builtS3FileObject    = "sha256:" + strings.Repeat("d", 64)
	builtS3ArchiveObject = "sha256:" + strings.Repeat("e", 64)
)

// unsignedS3Job is a signed fetch Job with its key pair taken away: no grant,
// no key pair file and no credential volume, as the builder leaves a source
// with no authFrom.
func unsignedS3Job(job *batchv1.Job) *batchv1.Job {
	fetch := &job.Spec.Template.Spec.InitContainers[1]
	fetch.Env = slices.DeleteFunc(fetch.Env, func(variable corev1.EnvVar) bool {
		return variable.ValueFrom != nil || strings.HasSuffix(variable.Name, "_FILE") && strings.Contains(variable.Name, "_S3_") &&
			variable.Name != runner.EnvS3CASourceFile
	})
	fetch.VolumeMounts = slices.DeleteFunc(fetch.VolumeMounts, func(mount corev1.VolumeMount) bool { return mount.Name == "s3-credentials" })
	return job
}

func TestS3JobFiltersAcceptWhatTheBuilderWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		golden, digest, version string
	}{
		{"schema-plan-s3-file", builtS3FileObject, "served-version"},
		{"migration-apply-s3-archive-keys", builtS3ArchiveObject, "3HL4kqtJlcpXroDTDmJ+rmSpXd3dIbrHY"},
	} {
		if err := s3FetchJob(builtJob(t, row.golden), true, row.digest, row.version); err != nil {
			t.Errorf("%s: s3FetchJob refused it signed: %v", row.golden, err)
		}
		if err := s3FetchJob(unsignedS3Job(builtJob(t, row.golden)), false, row.digest, row.version); err != nil {
			t.Errorf("%s: s3FetchJob refused it unsigned: %v", row.golden, err)
		}
		if s3FetchJob(builtJob(t, row.golden), false, row.digest, row.version) == nil {
			t.Errorf("%s: s3FetchJob accepted a signed fetch as unsigned", row.golden)
		}
		if s3FetchJob(unsignedS3Job(builtJob(t, row.golden)), true, row.digest, row.version) == nil {
			t.Errorf("%s: s3FetchJob accepted an unsigned fetch as signed", row.golden)
		}
		if s3FetchJob(builtJob(t, row.golden), true, row.digest, "") == nil {
			t.Errorf("%s: s3FetchJob accepted a fetch of a version where none was recorded", row.golden)
		}
		if s3FetchJob(builtJob(t, row.golden), true, testS3Other, row.version) == nil {
			t.Errorf("%s: s3FetchJob accepted a fetch of another object", row.golden)
		}
	}
	for _, golden := range []string{"schema-resolve-s3-file", "migration-resolve-s3-archive"} {
		if err := s3ResolveJob(builtJob(t, golden)); err != nil {
			t.Errorf("%s: s3ResolveJob refused it: %v", golden, err)
		}
		if s3FetchJob(builtJob(t, golden), false, builtS3FileObject, "") == nil {
			t.Errorf("%s: s3FetchJob accepted a Resolve", golden)
		}
	}
	if s3ResolveJob(builtJob(t, "schema-plan-s3-file")) == nil {
		t.Error("s3ResolveJob accepted a Plan")
	}
}

func TestS3FetchJobRefusesAKeyPairOutsideTheFetch(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*corev1.PodSpec){
		"a key pair variable in the operation container": func(spec *corev1.PodSpec) {
			spec.Containers[0].Env = append(spec.Containers[0].Env, corev1.EnvVar{Name: runner.EnvS3SecretAccessKey})
		},
		"an AWS variable in the fetch": func(spec *corev1.PodSpec) {
			spec.InitContainers[1].Env = append(spec.InitContainers[1].Env, corev1.EnvVar{Name: "AWS_SECRET_ACCESS_KEY"})
		},
		"the object in the operation container": func(spec *corev1.PodSpec) {
			spec.Containers[0].Env = append(spec.Containers[0].Env, corev1.EnvVar{Name: runner.EnvS3Endpoint, Value: testS3Endpoint})
		},
		"the key pair mounted in the operation container": func(spec *corev1.PodSpec) {
			spec.Containers[0].VolumeMounts = append(spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "s3-credentials", ReadOnly: true})
		},
		"a writable source": func(spec *corev1.PodSpec) {
			for index := range spec.Containers[0].VolumeMounts {
				if spec.Containers[0].VolumeMounts[index].Name == "schema-source" {
					spec.Containers[0].VolumeMounts[index].ReadOnly = false
				}
			}
		},
		"grants of two Secrets": func(spec *corev1.PodSpec) {
			for index := range spec.InitContainers[1].Env {
				if variable := &spec.InitContainers[1].Env[index]; variable.Name == runner.EnvS3BucketGrant {
					variable.ValueFrom.SecretKeyRef.Name = "another"
				}
			}
		},
		"no fetch":       func(spec *corev1.PodSpec) { spec.InitContainers = spec.InitContainers[:1] },
		"an HTTPS fetch": func(spec *corev1.PodSpec) { spec.InitContainers[1].Name = httpsFetchInit },
	} {
		job := builtJob(t, "schema-plan-s3-file")
		change(&job.Spec.Template.Spec)
		if s3FetchJob(job, true, builtS3FileObject, "served-version") == nil {
			t.Errorf("s3FetchJob accepted %s", name)
		}
	}
}

// testS3Trace is what MinIO traces for a versioned row: the Resolve's read of
// the current object, the Plan's of the version it recorded, the phase's own
// write over the key through the port forward, and the reads after it.
func testS3Trace() []s3fixture.Request {
	path := "/" + s3PrivateBucket + "/" + s3SchemaKey
	return []s3fixture.Request{
		{API: "s3.PutObject", Method: "PUT", Host: "127.0.0.1:41234", Path: path, Signed: true, Status: 200, VersionID: ""},
		{API: "s3.GetObject", Method: "GET", Host: testS3Host, Path: path, Signed: true, Status: 200},
		{API: "s3.GetObject", Method: "GET", Host: testS3Host, Path: path, Signed: true, Status: 200, VersionID: testS3Version},
		{API: "s3.PutObject", Method: "PUT", Host: "127.0.0.1:41234", Path: path, Signed: true, Status: 200},
		{API: "s3.GetObject", Method: "GET", Host: testS3Host, Path: path, Signed: true, Status: 200, VersionID: testS3Version},
		{API: "s3.GetObject", Method: "GET", Host: testS3Host, Path: path, Signed: true, Status: 200, VersionID: testS3Version},
	}
}

func TestS3TraceFiltersReadWhatAPodAskedFor(t *testing.T) {
	t.Parallel()
	path := "/" + s3PrivateBucket + "/" + s3SchemaKey
	if err := s3ReadTheVersionAfterTheWrite(testS3Trace(), testS3Host, path, testS3Version, true); err != nil {
		t.Fatalf("s3ReadTheVersionAfterTheWrite refused the trace a versioned row reads: %v", err)
	}
	for name, change := range map[string]func([]s3fixture.Request) []s3fixture.Request{
		"no write": func(trace []s3fixture.Request) []s3fixture.Request {
			return slices.DeleteFunc(trace, func(request s3fixture.Request) bool { return request.API == "s3.PutObject" })
		},
		"the current object after the write": func(trace []s3fixture.Request) []s3fixture.Request {
			trace[5].VersionID = ""
			return trace
		},
		"another version after the write": func(trace []s3fixture.Request) []s3fixture.Request {
			trace[4].VersionID = "written-over"
			return trace
		},
		"an unsigned read after the write": func(trace []s3fixture.Request) []s3fixture.Request {
			trace[4].Signed = false
			return trace
		},
		"a refused read after the write": func(trace []s3fixture.Request) []s3fixture.Request {
			trace[5].Status = 403
			return trace
		},
		"no read after the write": func(trace []s3fixture.Request) []s3fixture.Request { return trace[:4] },
		"no read of the current object": func(trace []s3fixture.Request) []s3fixture.Request {
			return slices.Delete(trace, 1, 2)
		},
		"reads of another key": func(trace []s3fixture.Request) []s3fixture.Request {
			for index := range trace {
				if trace[index].API == "s3.GetObject" {
					trace[index].Path = "/" + s3PrivateBucket + "/" + s3ZipKey
				}
			}
			return trace
		},
	} {
		if s3ReadTheVersionAfterTheWrite(change(testS3Trace()), testS3Host, path, testS3Version, true) == nil {
			t.Errorf("s3ReadTheVersionAfterTheWrite accepted %s", name)
		}
	}
	if s3ReadTheVersionAfterTheWrite(testS3Trace(), testS3Host, path, testS3Version, false) == nil {
		t.Error("s3ReadTheVersionAfterTheWrite accepted signed reads for an unsigned source")
	}

	refused := "/" + s3PrivateBucket + "/" + s3BucketGrantKey
	if err := s3NoReadFor(testS3Trace(), testS3Host, refused); err != nil {
		t.Fatalf("s3NoReadFor refused a trace with no read of the key: %v", err)
	}
	if s3NoReadFor(nil, testS3Host, refused) == nil {
		t.Error("s3NoReadFor accepted an empty trace")
	}
	if s3NoReadFor(testS3Trace(), testS3Host, path) == nil {
		t.Error("s3NoReadFor accepted a trace that reads the key")
	}
	// The phase's own client reads through the port forward under another
	// host, which is no Pod's request.
	forwarded := append(testS3Trace(), s3fixture.Request{API: "s3.GetObject", Host: "127.0.0.1:41234", Path: refused, Status: 200})
	if err := s3NoReadFor(forwarded, testS3Host, refused); err != nil {
		t.Errorf("s3NoReadFor counted the phase's own read: %v", err)
	}

	answered := append(testS3Trace(), s3fixture.Request{API: "s3.GetObject", Host: testS3Host, Path: refused, Signed: true, Status: 403})
	if err := s3SignedReadAnswered(answered, testS3Host, refused, 403); err != nil {
		t.Errorf("s3SignedReadAnswered refused a signed read answered 403: %v", err)
	}
	if s3SignedReadAnswered(answered, testS3Host, refused, 200) == nil {
		t.Error("s3SignedReadAnswered accepted a read answered otherwise")
	}
	answered[len(answered)-1].Signed = false
	if s3SignedReadAnswered(answered, testS3Host, refused, 403) == nil {
		t.Error("s3SignedReadAnswered accepted an unsigned read")
	}
}

func TestS3RefusedAtNeedsTheEditsRefusal(t *testing.T) {
	t.Parallel()
	refusal := s3AccessRefused + s3CAPinRefusal
	conditions := func(status metav1.ConditionStatus, generation int64, reason ptahv1alpha1.ConditionReason, message string) []metav1.Condition {
		return []metav1.Condition{{
			Type: ptahv1alpha1.ConditionReconciliationFailed, Status: status, ObservedGeneration: generation,
			Reason: string(reason), Message: message,
		}}
	}
	refused := s3AccessRefusal(s3CAPinRefusal)
	if err := s3RefusedAt(conditions(metav1.ConditionTrue, 2, ptahv1alpha1.ReasonOperationFailed, refusal), 2,
		ptahv1alpha1.ReasonOperationFailed, refused); err != nil {
		t.Fatalf("s3RefusedAt refused the edit's refusal: %v", err)
	}
	for name, row := range map[string][]metav1.Condition{
		"no condition":            nil,
		"no failure":              conditions(metav1.ConditionFalse, 2, ptahv1alpha1.ReasonSucceeded, refusal),
		"an earlier generation":   conditions(metav1.ConditionTrue, 1, ptahv1alpha1.ReasonOperationFailed, refusal),
		"another reason":          conditions(metav1.ConditionTrue, 2, ptahv1alpha1.ReasonConfigurationError, refusal),
		"another refusal":         conditions(metav1.ConditionTrue, 2, ptahv1alpha1.ReasonOperationFailed, s3AccessRefused+s3HostGrantRefusal),
		"the words under no code": conditions(metav1.ConditionTrue, 2, ptahv1alpha1.ReasonOperationFailed, s3CAPinRefusal),
		"the words under the endpoint's code": conditions(metav1.ConditionTrue, 2, ptahv1alpha1.ReasonOperationFailed,
			s3SourceRefused+s3CAPinRefusal),
	} {
		if s3RefusedAt(row, 2, ptahv1alpha1.ReasonOperationFailed, refused) == nil {
			t.Errorf("s3RefusedAt accepted %s", name)
		}
	}

	cleared := conditions(metav1.ConditionFalse, 3, ptahv1alpha1.ReasonSucceeded, "")
	if err := s3RefusalCleared(cleared, 3, s3CAPinRefusal); err != nil {
		t.Fatalf("s3RefusalCleared refused a cleared refusal: %v", err)
	}
	for name, row := range map[string][]metav1.Condition{
		"still refused":         conditions(metav1.ConditionTrue, 3, ptahv1alpha1.ReasonOperationFailed, refusal),
		"an earlier generation": conditions(metav1.ConditionFalse, 2, ptahv1alpha1.ReasonSucceeded, ""),
		"no condition":          nil,
		"the words elsewhere": append(conditions(metav1.ConditionFalse, 3, ptahv1alpha1.ReasonSucceeded, ""),
			metav1.Condition{Type: ptahv1alpha1.ConditionReady, Status: metav1.ConditionFalse, Message: refusal}),
	} {
		if s3RefusalCleared(row, 3, s3CAPinRefusal) == nil {
			t.Errorf("s3RefusalCleared accepted %s", name)
		}
	}
}

func TestS3EndpointRefusedNeedsTheServersAnswer(t *testing.T) {
	t.Parallel()
	// The runner's words, as internal/s3source's refusal writes them for
	// MinIO's error document.
	said := s3SourceRefused + "the S3 endpoint refused the object: GET s3://" + s3PrivateBucket + "/" + s3WrongSecretKey + " at " + testS3Host +
		" answered 403 Forbidden, SignatureDoesNotMatch: The request signature we calculated does not match the signature you provided."
	refused := s3EndpointRefused("403 Forbidden", s3SignatureRefusal)
	if err := refused(said); err != nil {
		t.Fatalf("s3EndpointRefused refused the runner's words: %v", err)
	}
	for name, message := range map[string]string{
		"another code":      strings.Replace(said, s3SignatureRefusal, "AccessDenied", 1),
		"another status":    strings.Replace(said, "403 Forbidden", "400 Bad Request", 1),
		"no error code":     strings.Split(said, ", ")[0],
		"an access refusal": s3AccessRefused + strings.TrimPrefix(said, s3SourceRefused),
		"a digest refusal":  s3SourceRefused + "object digest differs: answered 403 Forbidden, " + s3SignatureRefusal,
	} {
		if refused(message) == nil {
			t.Errorf("s3EndpointRefused accepted %s", name)
		}
	}
}
