package e2e

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/targetfailure"
	"github.com/stokaro/ptah-operator/internal/urlsource"
)

// The reading the https-republished row's wait ended on in CI run 48503705138:
// a Plan of generation 3, the digest pin's edit, that could not open its target.
const (
	unreachableReading    = "https-republished-unreachable-schema.json"
	unreachableGeneration = int64(3)
	unreachableSchema     = "e2e-https-zip"
)

// readSchemaStatus is the status of a schema reading the operator printed.
func readSchemaStatus(t *testing.T, file string) ptahv1alpha1.PtahSchemaStatus {
	t.Helper()
	body, err := os.ReadFile("../../testdata/e2e/readings/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var reading struct {
		Status ptahv1alpha1.PtahSchemaStatus `json:"status"`
	}
	if err := json.Unmarshal(body, &reading); err != nil {
		t.Fatalf("decode %s: %v", file, err)
	}
	if len(reading.Status.Conditions) == 0 || reading.Status.ObservedGeneration == 0 {
		t.Fatalf("%s holds no conditions or no generation, so nothing here reads it", file)
	}
	return reading.Status
}

// conditionIn is the condition of kind in status, which the reading has to hold.
func conditionIn(t *testing.T, status *ptahv1alpha1.PtahSchemaStatus, kind string) *metav1.Condition {
	t.Helper()
	condition := meta.FindStatusCondition(status.Conditions, kind)
	if condition == nil {
		t.Fatalf("the reading holds no %s condition to change", kind)
	}
	return condition
}

// unreachableURL is the Secret key the reading's schema reads its URL from.
var unreachableURL = corev1.SecretKeySelector{
	LocalObjectReference: corev1.LocalObjectReference{Name: "e2e-https-zip-database"}, Key: "url",
}

func TestFailedOnUnreachableTargetAcceptsTheOperatorsRetry(t *testing.T) {
	t.Parallel()
	status := readSchemaStatus(t, unreachableReading)
	sentence := targetfailure.Message(dataplane.TargetDatabaseUnreachable, urlsource.OfSecret(unreachableURL))
	if failed := conditionIn(t, &status, ptahv1alpha1.ConditionReconciliationFailed); failed.Message != sentence {
		t.Fatalf("ReconciliationFailed says %q, and the rows below rest on it being the operator's sentence %q", failed.Message, sentence)
	}
	reachable, unreachable := failedOnUnreachableTarget(&status, unreachableGeneration)
	if !unreachable {
		t.Fatal("the reading of a Plan whose target did not answer was refused")
	}
	if reachable.Type != ptahv1alpha1.ConditionDatabaseReachable || reachable.Message != sentence ||
		!reachable.LastTransitionTime.Equal(&metav1.Time{Time: time.Date(2026, 12, 10, 9, 36, 53, 0, time.UTC)}) {
		t.Errorf("failedOnUnreachableTarget returned %#v, want the reading's DatabaseReachable", reachable)
	}
	if _, unreachable := failedOnUnreachableTarget(&status, unreachableGeneration-1); !unreachable {
		t.Error("the reading was refused for a wait about the generation before it")
	}
}

func TestFailedOnUnreachableTargetRefusesEveryOtherReading(t *testing.T) {
	t.Parallel()
	refused := readSchemaStatus(t, caPinRefusedReading)
	refusal := conditionIn(t, &refused, ptahv1alpha1.ConditionReconciliationFailed).Message
	sentence := func(kind dataplane.TargetFailureKind) string {
		return targetfailure.Message(kind, urlsource.OfSecret(unreachableURL))
	}
	reasons := map[dataplane.TargetFailureKind]ptahv1alpha1.ConditionReason{
		dataplane.TargetAuthenticationFailed: ptahv1alpha1.ReasonAuthenticationFailed,
		dataplane.TargetDatabaseNotFound:     ptahv1alpha1.ReasonDatabaseNotFound,
		dataplane.TargetPermissionDenied:     ptahv1alpha1.ReasonPermissionDenied,
		dataplane.TargetTLSFailed:            ptahv1alpha1.ReasonTLSFailed,
	}
	reachable := func(status *ptahv1alpha1.PtahSchemaStatus) *metav1.Condition {
		return meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionDatabaseReachable)
	}
	failed := func(status *ptahv1alpha1.PtahSchemaStatus) *metav1.Condition {
		return meta.FindStatusCondition(status.Conditions, ptahv1alpha1.ConditionReconciliationFailed)
	}
	mistakes := map[string]func(*ptahv1alpha1.PtahSchemaStatus){
		"a claim at its first attempt, beside an earlier claim's failure": func(status *ptahv1alpha1.PtahSchemaStatus) {
			status.ActiveOperation.Attempt = 1
		},
		"no claim": func(status *ptahv1alpha1.PtahSchemaStatus) {
			status.ActiveOperation = nil
		},
		"no next attempt scheduled": func(status *ptahv1alpha1.PtahSchemaStatus) {
			status.NextReconciliationTime = nil
		},
		"no DatabaseReachable condition": func(status *ptahv1alpha1.PtahSchemaStatus) {
			meta.RemoveStatusCondition(&status.Conditions, ptahv1alpha1.ConditionDatabaseReachable)
		},
		"DatabaseReachable=True": func(status *ptahv1alpha1.PtahSchemaStatus) {
			reachable(status).Status = metav1.ConditionTrue
		},
		"DatabaseUnreachable of an older generation": func(status *ptahv1alpha1.PtahSchemaStatus) {
			reachable(status).ObservedGeneration = unreachableGeneration - 1
		},
		"DatabaseReachable naming another kind beside the unreachable failure": func(status *ptahv1alpha1.PtahSchemaStatus) {
			reachable(status).Reason = string(ptahv1alpha1.ReasonAuthenticationFailed)
		},
		"no ReconciliationFailed condition": func(status *ptahv1alpha1.PtahSchemaStatus) {
			meta.RemoveStatusCondition(&status.Conditions, ptahv1alpha1.ConditionReconciliationFailed)
		},
		"ReconciliationFailed=False": func(status *ptahv1alpha1.PtahSchemaStatus) {
			failed(status).Status = metav1.ConditionFalse
		},
		"a failure of an older generation": func(status *ptahv1alpha1.PtahSchemaStatus) {
			failed(status).ObservedGeneration = unreachableGeneration - 1
		},
		// What an Apply that could not open its target records: nothing
		// retries it.
		"an Apply whose outcome is unknown": func(status *ptahv1alpha1.PtahSchemaStatus) {
			failed(status).Reason = string(ptahv1alpha1.ReasonApplyOutcomeUnknown)
		},
		// A later attempt failed for a cause that names no kind, which leaves
		// DatabaseReachable as the earlier attempt wrote it.
		"another failure beside an earlier unreachable attempt": func(status *ptahv1alpha1.PtahSchemaStatus) {
			failed(status).Message = refusal
		},
	}
	for kind, reason := range reasons {
		mistakes["a target failure of kind "+string(kind)] = func(status *ptahv1alpha1.PtahSchemaStatus) {
			reachable(status).Reason, reachable(status).Message = string(reason), sentence(kind)
			failed(status).Message = sentence(kind)
		}
	}
	for name, mistake := range mistakes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			status := readSchemaStatus(t, unreachableReading)
			conditionIn(t, &status, ptahv1alpha1.ConditionDatabaseReachable)
			conditionIn(t, &status, ptahv1alpha1.ConditionReconciliationFailed)
			mistake(&status)
			if _, unreachable := failedOnUnreachableTarget(&status, unreachableGeneration); unreachable {
				t.Errorf("a reading with %s was accepted", name)
			}
		})
	}
	// Failed attempts the operator printed for other causes, at generation 1.
	for name, file := range map[string]string{
		"credentials the target refused":      "configmap-refused-schema.json",
		"a refusal with no DatabaseReachable": caPinRefusedReading,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			status := readSchemaStatus(t, file)
			if !schemaReadRetried(&status) {
				t.Fatalf("%s reads %s with claim %+v, and this row is about a retried read", file, status.Phase, status.ActiveOperation)
			}
			if _, unreachable := failedOnUnreachableTarget(&status, 1); unreachable {
				t.Errorf("the reading of %s was accepted", name)
			}
		})
	}
}

func TestUnreachableTargetWaitLogsEachAttemptOnce(t *testing.T) {
	t.Parallel()
	scanner, err := newCredentialScanner("NEVER_MATCH_UNREACHABLE_TARGET")
	if err != nil {
		t.Fatal(err)
	}
	schema := &ptahv1alpha1.PtahSchema{
		ObjectMeta: metav1.ObjectMeta{Name: unreachableSchema, Generation: unreachableGeneration},
		Status:     readSchemaStatus(t, unreachableReading),
	}
	wait := unreachableTargetWait{scanner: scanner}
	note, retrying := wait.retrying(schema, unreachableGeneration)
	if !retrying {
		t.Fatal("the wait did not go on through the reading")
	}
	for _, want := range []string{
		unreachableSchema + " failed at generation 3 ", "tries again at 2026-12-10T09:37:23Z",
		"DatabaseReachable is False since 2026-12-10T09:36:53Z: database_unreachable: the target database did not answer",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("the note %q does not say %q", note, want)
		}
	}
	// The message runs past what a failed wait prints of a condition.
	if strings.Contains(note, "accepts connections from this namespace") {
		t.Errorf("the note %q carries the whole message", note)
	}
	if again, retrying := wait.retrying(schema, unreachableGeneration); !retrying || again != "" {
		t.Errorf("the second poll of the same attempt = %q, %v, want no note and the wait going on", again, retrying)
	}
	later := metav1.NewTime(schema.Status.NextReconciliationTime.Add(55 * time.Second))
	schema.Status.NextReconciliationTime = &later
	if next, retrying := wait.retrying(schema, unreachableGeneration); !retrying || !strings.Contains(next, "tries again at 2026-12-10T09:38:18Z") {
		t.Errorf("the next attempt's poll = %q, %v, want a note of its own", next, retrying)
	}
	schema.Status.ActiveOperation = nil
	if refused, retrying := wait.retrying(schema, unreachableGeneration); retrying || refused != "" {
		t.Errorf("a reading the predicate refuses = %q, %v, want no note and no going on", refused, retrying)
	}
}

func TestUnreachableTargetNoteWithholdsWhatTheScannerRefuses(t *testing.T) {
	t.Parallel()
	status := readSchemaStatus(t, unreachableReading)
	reachable := conditionIn(t, &status, ptahv1alpha1.ConditionDatabaseReachable)
	matching, err := newCredentialScanner(unreachableURL.Name)
	if err != nil {
		t.Fatal(err)
	}
	for name, scanner := range map[string]credentialScanner{
		"a message carrying a protected pattern": matching,
		"a scanner never built":                  {},
	} {
		note := unreachableTargetNote(scanner, unreachableSchema, unreachableGeneration, reachable, status.NextReconciliationTime)
		if strings.Contains(note, unreachableURL.Name) || !strings.Contains(note, "its message is withheld") {
			t.Errorf("%s: the note %q was not withheld", name, note)
		}
	}
}
