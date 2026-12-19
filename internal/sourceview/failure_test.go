package sourceview_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/stokaro/ptah-operator/internal/sourcerefusal"
	"github.com/stokaro/ptah-operator/internal/sourceview"
	"github.com/stokaro/ptah-operator/internal/statusview"
	"github.com/stokaro/ptah-operator/internal/workload"
)

const (
	refusal      = "source refused: the source policy refuses this source: allowedS3Buckets does not name objects.example.com/orders"
	gitRefused   = "git_source_refused: the remote refused the ref"
	policyRefuse = "Verification policy refused the artifact with 1 finding(s): signature"
)

var (
	missingConfigMap = fmt.Errorf("%w: ConfigMap %q does not exist", sourcerefusal.Err, "orders-migrations").Error()
	stepExited       = workload.InitStepExit("fetch-git-source", 128)
	runnerExited     = workload.InitStepExit("install-runner", 1)
	accessRefused    = workload.InitStepRefusal("fetch-s3-source", "invalid_s3_access: the S3 credential is not granted for the source's endpoint")
)

func condition(conditionType, status, reason, message string) statusview.Condition {
	return statusview.Condition{Type: conditionType, Status: status, Reason: reason, Message: message}
}

func TestSchemaFailureNamesTheSourcesFailure(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name       string
		conditions []statusview.Condition
		want       sourceview.Failure
		wantText   string
	}{
		{
			// The specific failure is on ReconciliationFailed; ArtifactResolved
			// says it is the source's.
			name: "a first read that failed",
			conditions: []statusview.Condition{
				condition("ReconciliationFailed", "True", "ConfigurationError", refusal),
				condition("ArtifactResolved", "False", "ResolveFailed", "The S3 source could not be read"),
			},
			want:     sourceview.Failure{Condition: "ArtifactResolved", Reason: "ResolveFailed", Message: refusal},
			wantText: "ResolveFailed: " + refusal,
		},
		{
			name: "a later read that failed",
			conditions: []statusview.Condition{
				condition("ArtifactResolved", "Unknown", "RefreshFailed", "The Git ref could not be resolved again"),
				condition("ReconciliationFailed", "True", "OperationFailed", gitRefused),
			},
			want:     sourceview.Failure{Condition: "ArtifactResolved", Reason: "RefreshFailed", Message: gitRefused, Retained: true},
			wantText: "RefreshFailed: " + gitRefused + "; the source above is the one resolved before",
		},
		{
			// A Resolve whose source access check refused the credential.
			name: "a Resolve a source step stopped",
			conditions: []statusview.Condition{
				condition("ArtifactResolved", "False", "ResolveFailed", "The S3 object could not be read"),
				condition("ReconciliationFailed", "True", "OperationFailed", accessRefused),
			},
			want:     sourceview.Failure{Condition: "ArtifactResolved", Reason: "ResolveFailed", Message: accessRefused},
			wantText: "ResolveFailed: " + accessRefused,
		},
		{
			// The source resolved, and the Observe that fetched it again
			// stopped in the step that fetches it.
			name: "a fetch by a later operation that failed",
			conditions: []statusview.Condition{
				condition("ArtifactResolved", "True", "DownloadVerified", "The object matched its digest"),
				condition("ReconciliationFailed", "True", "OperationFailed", accessRefused),
			},
			want:     sourceview.Failure{Condition: "ReconciliationFailed", Reason: "OperationFailed", Message: accessRefused},
			wantText: "OperationFailed: " + accessRefused,
		},
		{
			// ReconciliationFailed no longer holds, so the source's own
			// condition is the only message there is.
			name: "a failed read with no failure recorded beside it",
			conditions: []statusview.Condition{
				condition("ReconciliationFailed", "False", "Succeeded", "The latest operation completed"),
				condition("ArtifactResolved", "False", "ResolveFailed", "The Git ref could not be resolved"),
			},
			want:     sourceview.Failure{Condition: "ArtifactResolved", Reason: "ResolveFailed", Message: "The Git ref could not be resolved"},
			wantText: "ResolveFailed: The Git ref could not be resolved",
		},
		{
			name: "an artifact the verification policy refused",
			conditions: []statusview.Condition{
				condition("ArtifactResolved", "True", "DigestPinned", "The reference resolved to a digest"),
				condition("ArtifactVerified", "False", "PolicyRefused", policyRefuse),
			},
			want:     sourceview.Failure{Condition: "ArtifactVerified", Reason: "PolicyRefused", Message: policyRefuse},
			wantText: "PolicyRefused: " + policyRefuse,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := sourceview.SchemaFailure(row.conditions)
			if got == nil || !reflect.DeepEqual(*got, row.want) {
				t.Fatalf("failure = %+v, want %+v", got, row.want)
			}
			if text := got.Text(); text != row.wantText {
				t.Fatalf("text = %q, want %q", text, row.wantText)
			}
		})
	}
}

// Each row holds a failure that is not the source's, or a source condition
// that is not a failure, and the view must not call it one.
func TestSchemaFailureRecordsNoneWithoutASourceFailure(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name       string
		conditions []statusview.Condition
	}{
		{
			// The source was read and the database refused the credentials.
			name: "a target failure",
			conditions: []statusview.Condition{
				condition("ReconciliationFailed", "True", "OperationFailed", "authentication_failed: the target database refused the credentials"),
				condition("ArtifactResolved", "True", "SnapshotTaken", "ConfigMap app was copied into snapshot ptah-src-0a"),
			},
		},
		{
			// The step that installs the runner reads no source.
			name: "an init container that reads no source",
			conditions: []statusview.Condition{
				condition("ReconciliationFailed", "True", "OperationFailed", runnerExited),
				condition("ArtifactResolved", "True", "CommitResolved", "The Git ref resolved"),
			},
		},
		{
			// Every failed Resolve moves ArtifactResolved, and this one
			// stopped before anything read the source.
			name: "a Resolve the runner's install stopped",
			conditions: []statusview.Condition{
				condition("ArtifactResolved", "Unknown", "RefreshFailed", "The Git ref could not be resolved again"),
				condition("ReconciliationFailed", "True", "OperationFailed", runnerExited),
			},
		},
		{
			name: "a Resolve a runner of another protocol refused",
			conditions: []statusview.Condition{
				condition("ArtifactResolved", "False", "ResolveFailed", "The S3 object could not be read"),
				condition("ReconciliationFailed", "True", "RunnerProtocolMismatch", "runner_protocol_mismatch: the runner speaks protocol 2"),
			},
		},
		{
			name: "a read under way",
			conditions: []statusview.Condition{
				condition("ArtifactResolved", "Unknown", "Refreshing", "Refreshing the Git ref"),
			},
		},
		{
			name: "an artifact not verified yet",
			conditions: []statusview.Condition{
				condition("ArtifactVerified", "False", "Pending", "Resolved content has not been verified"),
			},
		},
		{name: "no conditions"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := sourceview.SchemaFailure(row.conditions); got != nil {
				t.Fatalf("failure = %+v, want none", got)
			}
		})
	}
}

func TestMigrationFailureNamesTheSourcesFailure(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name       string
		conditions []statusview.Condition
		operation  string
		retained   bool
		want       sourceview.Failure
	}{
		{
			name:       "a Resolve that failed and is tried again",
			conditions: []statusview.Condition{condition("Progressing", "True", "OperationFailed", gitRefused)},
			operation:  "Resolve", retained: true,
			want: sourceview.Failure{Condition: "Progressing", Reason: "OperationFailed", Message: gitRefused, Retained: true},
		},
		{
			// A History read fetches the source again, and it stopped there.
			name:       "a fetch by a History read that failed",
			conditions: []statusview.Condition{condition("Progressing", "True", "OperationFailed", stepExited)},
			operation:  "History", retained: true,
			want: sourceview.Failure{Condition: "Progressing", Reason: "OperationFailed", Message: stepExited},
		},
		{
			// The controller refused the source before it claimed the
			// Resolve, and nothing was resolved before.
			name:       "a ConfigMap refused before a claim",
			conditions: []statusview.Condition{condition("Progressing", "False", "OperationFailed", missingConfigMap)},
			want:       sourceview.Failure{Condition: "Progressing", Reason: "OperationFailed", Message: missingConfigMap},
		},
		{
			// The source policy changed after the source resolved, and the
			// next claim was refused.
			name:       "a source policy that refused a later claim",
			conditions: []statusview.Condition{condition("Progressing", "False", "OperationFailed", refusal)},
			retained:   true,
			want:       sourceview.Failure{Condition: "Progressing", Reason: "OperationFailed", Message: refusal, Retained: true},
		},
		{
			name:       "an artifact the verification policy refused",
			conditions: []statusview.Condition{condition("ArtifactVerified", "False", "PolicyRefused", policyRefuse)},
			want:       sourceview.Failure{Condition: "ArtifactVerified", Reason: "PolicyRefused", Message: policyRefuse},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := sourceview.MigrationFailure(row.conditions, row.operation, row.retained)
			if got == nil || !reflect.DeepEqual(*got, row.want) {
				t.Fatalf("failure = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestMigrationFailureRecordsNoneWithoutASourceFailure(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name       string
		conditions []statusview.Condition
		operation  string
	}{
		{
			// The same condition, about the target.
			name:       "a History read that failed",
			conditions: []statusview.Condition{condition("Progressing", "True", "OperationFailed", "authentication_failed")},
			operation:  "History",
		},
		{
			name:       "an init container that reads no source",
			conditions: []statusview.Condition{condition("Progressing", "True", "OperationFailed", runnerExited)},
			operation:  "Apply",
		},
		{
			// The Resolve stopped before anything read the source.
			name:       "a Resolve the runner's install stopped",
			conditions: []statusview.Condition{condition("Progressing", "True", "OperationFailed", runnerExited)},
			operation:  "Resolve",
		},
		{
			name:       "a Resolve a runner of another protocol refused",
			conditions: []statusview.Condition{condition("Progressing", "True", "RunnerProtocolMismatch", "runner_protocol_mismatch: the runner speaks protocol 2")},
			operation:  "Resolve",
		},
		{
			// A source step's failure retried under another reason is not
			// a failure Progressing records as OperationFailed.
			name:       "a History read waiting for its shadow",
			conditions: []statusview.Condition{condition("Progressing", "True", "ShadowDatabaseUnavailable", stepExited)},
			operation:  "History",
		},
		{
			// A claim refused for a reason that is not the source's.
			name:       "a claim the controller refused for another reason",
			conditions: []statusview.Condition{condition("Progressing", "False", "OperationFailed", "the artifact has not been resolved to a digest")},
		},
		{
			name:       "a Resolve under way",
			conditions: []statusview.Condition{condition("Progressing", "True", "OperationDispatched", "Resolve Job created")},
			operation:  "Resolve",
		},
		{
			name:       "a Resolve that ended",
			conditions: []statusview.Condition{condition("Progressing", "True", "SnapshotTaken", "the history is read next")},
			operation:  "Resolve",
		},
		{
			name:       "an artifact not verified yet",
			conditions: []statusview.Condition{condition("ArtifactVerified", "Unknown", "DigestPinned", "not verified yet")},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := sourceview.MigrationFailure(row.conditions, row.operation, true); got != nil {
				t.Fatalf("failure = %+v, want none", got)
			}
		})
	}
}
