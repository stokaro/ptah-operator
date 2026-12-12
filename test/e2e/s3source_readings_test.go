package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/test/e2e/s3fixture"
)

// The documents the s3-sources phase printed on one kind run, which
// testdata/e2e/readings/README.md dates: the statuses its waits matched, the
// fetch step's terminated state, and the requests MinIO traced. MinIO was
// served under the test namespace that run made.
const (
	s3ReadingHost     = "e2e-s3.ptah-test-a-1-36-4-local-a9143a3165-49912-6667f02f65.svc"
	s3ReadingEndpoint = "https://" + s3ReadingHost

	s3OverwrittenReading      = "s3-overwritten-refused-schema.json"
	s3TooLargeReading         = "s3-too-large-refused-schema.json"
	s3GrownStepReading        = "s3-grown-fetch-step.json"
	s3GrownReading            = "s3-grown-refused-schema.json"
	s3BucketGrantReading      = "s3-bucket-grant-refused-schema.json"
	s3FetchRefusedReading     = "s3-endpoint-grant-refused-at-fetch-schema.json"
	s3ResolveRefusedReading   = "s3-endpoint-grant-refused-at-resolve-schema.json"
	s3CAPinRefusedReading     = "s3-ca-pin-refused-schema.json"
	s3CAPinRecoveredReading   = "s3-ca-pin-recovered-schema.json"
	s3WrongSecretReading      = "s3-wrong-secret-refused-schema.json"
	s3PolicyReading           = "s3-policy-refused-schema.json"
	s3TraceReading            = "s3-minio-trace.json"
	s3ReadingSchemaVersion    = "d70ce7fe-65b7-4e8d-aeed-c266aaa36805"
	s3ReadingWrittenOver      = "291eebcb-cfc6-40d7-84ea-fb7035975096"
	s3ReadingMigrationVersion = "5cafd18f-195e-47f4-ab63-275167cecfed"
)

// s3SchemaReadings is every status the phase printed.
var s3SchemaReadings = []string{
	s3OverwrittenReading, s3TooLargeReading, s3GrownReading, s3BucketGrantReading, s3FetchRefusedReading,
	s3ResolveRefusedReading, s3CAPinRefusedReading, s3CAPinRecoveredReading, s3WrongSecretReading, s3PolicyReading,
}

func readS3Reading(t *testing.T, name string, into any) {
	t.Helper()
	body, err := os.ReadFile("../../testdata/e2e/readings/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, into); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
}

func readS3Trace(t *testing.T) []s3fixture.Request {
	t.Helper()
	var reading struct {
		Status []s3fixture.Request `json:"status"`
	}
	readS3Reading(t, s3TraceReading, &reading)
	if len(reading.Status) == 0 {
		t.Fatalf("%s holds no request", s3TraceReading)
	}
	return reading.Status
}

// Each refusal the phase waits for with s3RefusedAt accepts the status its
// row's wait matched, and refuses every other status the phase printed: the
// predicates are told apart by documents the operator wrote, not only by
// copies with one field changed.
func TestS3RefusedAtTellsTheRowsReadingsApart(t *testing.T) {
	t.Parallel()
	first, err := s3fixture.SchemaZip("first")
	if err != nil {
		t.Fatal(err)
	}
	again, err := s3fixture.SchemaZip("again")
	if err != nil {
		t.Fatal(err)
	}
	policy := "allowedS3Buckets does not name " + s3ReadingHost + "/" + s3PrivateBucket
	rows := map[string]struct {
		generation int64
		reason     ptahv1alpha1.ConditionReason
		refused    func(string) error
	}{
		// The digests are the fixture's, so the row and the objects the run
		// served are the same bytes.
		s3OverwrittenReading: {2, ptahv1alpha1.ReasonOperationFailed, func(message string) error {
			return s3ObjectRefused(message, s3fixture.Digest(again), s3fixture.Digest(first))
		}},
		s3TooLargeReading:     {1, ptahv1alpha1.ReasonOperationFailed, s3TooLarge},
		s3BucketGrantReading:  {1, ptahv1alpha1.ReasonOperationFailed, s3AccessRefusal(s3BucketGrantRefusal)},
		s3CAPinRefusedReading: {1, ptahv1alpha1.ReasonOperationFailed, s3AccessRefusal(s3CAPinRefusal)},
		s3WrongSecretReading:  {1, ptahv1alpha1.ReasonOperationFailed, s3EndpointRefused("403 Forbidden", s3SignatureRefusal)},
		s3PolicyReading: {1, ptahv1alpha1.ReasonConfigurationError, func(message string) error {
			if !strings.Contains(message, policy) {
				return fmt.Errorf("%q does not say %q", message, policy)
			}
			return nil
		}},
	}
	statuses := make(map[string]*ptahv1alpha1.PtahSchema, len(s3SchemaReadings))
	for _, name := range s3SchemaReadings {
		statuses[name] = readSchemaReading(t, name)
	}
	for name, row := range rows {
		if err := s3RefusedAt(statuses[name].Status.Conditions, row.generation, row.reason, row.refused); err != nil {
			t.Errorf("the row of %s refused its own reading: %v", name, err)
		}
		refusedOthers := 0
		for other, schema := range statuses {
			if other == name {
				continue
			}
			if s3RefusedAt(schema.Status.Conditions, row.generation, row.reason, row.refused) == nil {
				t.Errorf("the row of %s accepted %s", name, other)
				continue
			}
			refusedOthers++
		}
		if refusedOthers != len(s3SchemaReadings)-1 {
			t.Errorf("the row of %s refused %d readings, want %d", name, refusedOthers, len(s3SchemaReadings)-1)
		}
	}
}

// The two refusals at an Observe's fetch: an object grown past the bound,
// which the status reports by the step's exit status and the step's own
// message by the bound, and a key pair whose grant moved, which the status
// reports in the Resolve's words. Both schemas were created at generation 1
// and not edited before their fetch.
func TestS3FetchReadingsNameTheStepAndItsCause(t *testing.T) {
	t.Parallel()
	var step struct {
		Status corev1.ContainerStateTerminated `json:"status"`
	}
	readS3Reading(t, s3GrownStepReading, &step)
	if err := s3FetchRefusedForSize(&step.Status); err != nil {
		t.Errorf("s3FetchRefusedForSize refused the step's state: %v", err)
	}

	grown := readSchemaReading(t, s3GrownReading)
	fetchRefused := readSchemaReading(t, s3FetchRefusedReading)
	resolveRefusal := s3AccessRefused + s3HostGrantRefusal
	if err := s3StepExited(grown, 1); err != nil {
		t.Errorf("s3StepExited refused the grown schema: %v", err)
	}
	if err := refusedAtFetch(fetchRefused, 1, s3FetchInit, resolveRefusal); err != nil {
		t.Errorf("refusedAtFetch refused the schema whose grant moved: %v", err)
	}
	if s3StepExited(fetchRefused, 1) == nil {
		t.Error("s3StepExited accepted the access refusal at the same step")
	}
	if refusedAtFetch(grown, 1, s3FetchInit, resolveRefusal) == nil {
		t.Error("refusedAtFetch accepted the step named by its exit status")
	}
	for _, name := range s3SchemaReadings {
		if name == s3GrownReading || name == s3FetchRefusedReading {
			continue
		}
		schema := readSchemaReading(t, name)
		if s3StepExited(schema, 1) == nil {
			t.Errorf("s3StepExited accepted %s", name)
		}
		if refusedAtFetch(schema, 1, s3FetchInit, resolveRefusal) == nil {
			t.Errorf("refusedAtFetch accepted %s", name)
		}
	}
}

// The CA pin row's second wait matched the plan once the source selected the
// CA: the refusal is cleared at generation 2, and the source and its
// verification name the version MinIO traced the signed reads of.
func TestS3CAPinRecoveredReadingNamesTheTracedVersion(t *testing.T) {
	t.Parallel()
	recovered := readSchemaReading(t, s3CAPinRecoveredReading)
	refused := readSchemaReading(t, s3CAPinRefusedReading)
	if err := s3RefusalCleared(recovered.Status.Conditions, 2, s3CAPinRefusal); err != nil {
		t.Errorf("s3RefusalCleared refused the recovered schema: %v", err)
	}
	for _, generation := range []int64{1, 2} {
		if s3RefusalCleared(refused.Status.Conditions, generation, s3CAPinRefusal) == nil {
			t.Errorf("s3RefusalCleared accepted the refusal at generation %d", generation)
		}
	}

	path := "/" + s3PrivateBucket + "/" + s3CAPinKey
	version := ""
	for _, request := range s3Reads(readS3Trace(t), s3ReadingHost, path) {
		if request.VersionID != "" {
			version = request.VersionID
		}
	}
	if version == "" {
		t.Fatalf("the trace holds no read of a version of %s", path)
	}
	content, err := s3fixture.SchemaContent()
	if err != nil {
		t.Fatal(err)
	}
	want := s3Pinned{
		endpoint: s3ReadingEndpoint, bucket: s3PrivateBucket, key: s3CAPinKey, version: version,
		digest: s3fixture.Digest([]byte(s3fixture.Schema)), path: s3fixture.SchemaFile, content: content, format: ptahv1alpha1.HTTPSFormatFile,
	}
	if err := s3ResolvedTo(recovered.Status.Source.S3, want); err != nil {
		t.Errorf("s3ResolvedTo refused the recovered source: %v", err)
	}
	if err := s3ObjectVerified(recovered.Status.Conditions, want); err != nil {
		t.Errorf("s3ObjectVerified refused the recovered schema: %v", err)
	}
	other := want
	other.version = s3ReadingSchemaVersion
	if s3ResolvedTo(recovered.Status.Source.S3, other) == nil || s3ObjectVerified(recovered.Status.Conditions, other) == nil {
		t.Error("the recovered schema was accepted under another object's version")
	}
}

// The trace MinIO kept for the whole phase holds what each row claimed of
// it: the versions the two applied sources were read at after the writes
// over them, a signed read refused with 403, a key no Pod read, and the one
// read of the key whose grant moved, the Resolve's, with nothing from the
// fetch that refused it.
func TestS3TraceReadingHoldsWhatTheRowsRead(t *testing.T) {
	t.Parallel()
	trace := readS3Trace(t)
	private := func(key string) string { return "/" + s3PrivateBucket + "/" + key }
	schema := private(s3SchemaKey)
	migration := "/" + s3PublicBucket + "/" + s3MigrationKey

	if err := s3ReadTheVersionAfterTheWrite(trace, s3ReadingHost, schema, s3ReadingSchemaVersion, true); err != nil {
		t.Errorf("the schema's reads: %v", err)
	}
	if s3ReadTheVersionAfterTheWrite(trace, s3ReadingHost, schema, s3ReadingWrittenOver, true) == nil {
		t.Error("s3ReadTheVersionAfterTheWrite accepted the version written over the schema")
	}
	if err := s3ReadTheVersionAfterTheWrite(trace, s3ReadingHost, migration, s3ReadingMigrationVersion, false); err != nil {
		t.Errorf("the migration's reads: %v", err)
	}
	if s3ReadTheVersionAfterTheWrite(trace, s3ReadingHost, migration, s3ReadingMigrationVersion, true) == nil {
		t.Error("s3ReadTheVersionAfterTheWrite accepted the public bucket's unsigned reads as signed")
	}

	if err := s3SignedReadAnswered(trace, s3ReadingHost, private(s3WrongSecretKey), http.StatusForbidden); err != nil {
		t.Errorf("the wrong secret's read: %v", err)
	}
	if s3SignedReadAnswered(trace, s3ReadingHost, private(s3WrongSecretKey), http.StatusOK) == nil {
		t.Error("s3SignedReadAnswered accepted the refused read as answered")
	}
	if err := s3NoReadFor(trace, s3ReadingHost, private(s3PolicyKey)); err != nil {
		t.Errorf("the policy's key: %v", err)
	}
	// The bucket grant and CA pin rows were refused before any request and
	// read their keys once they recovered, which the trace of the whole
	// phase holds.
	for _, key := range []string{s3BucketGrantKey, s3CAPinKey} {
		if s3NoReadFor(trace, s3ReadingHost, private(key)) == nil {
			t.Errorf("s3NoReadFor accepted %s, which the recovered row read", key)
		}
		if err := s3SignedReadAnswered(trace, s3ReadingHost, private(key), http.StatusOK); err != nil {
			t.Errorf("the recovered read of %s: %v", key, err)
		}
	}
	if reads := s3Reads(trace, s3ReadingHost, private(s3FetchRefusedKey)); len(reads) != 1 || reads[0].VersionID != "" {
		t.Errorf("the key whose grant moved was read %+v, not once by its Resolve", reads)
	}
}
