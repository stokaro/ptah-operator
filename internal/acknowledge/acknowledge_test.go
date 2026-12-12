package acknowledge_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/acknowledge"
	"github.com/stokaro/ptah-operator/pkg/planread/planreadtest"
)

var operation = "sha256:" + strings.Repeat("a", 64)

func heldMigration() *operatorv1alpha1.PtahMigration {
	return &operatorv1alpha1.PtahMigration{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "orders", UID: "orders-uid"},
		Status: operatorv1alpha1.PtahMigrationStatus{
			Phase: operatorv1alpha1.MigrationPhaseBlocked,
			UnresolvedRun: &operatorv1alpha1.UnresolvedMigrationRunStatus{
				Outcome: operatorv1alpha1.MigrationRunOutcomePartial, OperationID: operation,
			},
		},
	}
}

func TestValidOperationTakesTheFormTheAPIHolds(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{
		operation:                                true,
		"":                                       false,
		strings.TrimPrefix(operation, "sha256:"): false,
		strings.ToUpper(operation):               false,
		operation + "a":                          false,
		"sha256:" + strings.Repeat("g", 64):      false,
	} {
		if got := acknowledge.ValidOperation(value); got != want {
			t.Errorf("ValidOperation(%q) = %t, want %t", value, got, want)
		}
	}
}

// The object carries the migration's name and UID and the run's operation,
// all from what Load read, and leaves the stamp to admission.
func TestObjectNamesWhatLoadRead(t *testing.T) {
	t.Parallel()
	reader := fake.NewClientBuilder().WithScheme(planreadtest.Scheme(t)).WithObjects(heldMigration()).Build()
	review, err := acknowledge.Load(context.Background(), reader, "team-a", "orders")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]struct{ name, generate string }{
		"":     {"", "orders-"},
		"mine": {"mine", ""},
	} {
		object := review.Object(name)
		if object.Name != want.name || object.GenerateName != want.generate || object.Namespace != "team-a" {
			t.Fatalf("Object(%q) is named %q, generated from %q, in %q", name, object.Name, object.GenerateName, object.Namespace)
		}
		spec := object.Spec
		if spec.MigrationRef != (operatorv1alpha1.ImmutableObjectReference{Name: "orders", UID: "orders-uid"}) ||
			spec.OperationID != operation || spec.AcknowledgedBy.Username != "" || !spec.AcknowledgedAt.IsZero() {
			t.Fatalf("Object(%q) carries %+v", name, spec)
		}
		if object.Kind != acknowledge.Kind || object.APIVersion != operatorv1alpha1.GroupVersion.String() {
			t.Fatalf("Object(%q) is a %s/%s", name, object.APIVersion, object.Kind)
		}
	}
	if err := review.Bound(""); err != nil {
		t.Fatalf("an empty operation binds nothing, and Bound refused it: %v", err)
	}
	if err := review.Bound(operation); err != nil {
		t.Fatalf("Bound refused the run the review read: %v", err)
	}
	var other *acknowledge.OtherRunError
	if err := review.Bound("sha256:" + strings.Repeat("b", 64)); !errors.As(err, &other) {
		t.Fatalf("Bound admitted another run: %v", err)
	}
}

// Only a condition that is True is an answer.
func TestAnswerOfReadsOnlyATrueCondition(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		conditions []metav1.Condition
		want       acknowledge.Answer
	}{
		{"none", nil, ""},
		{"Consumed", []metav1.Condition{{Type: operatorv1alpha1.ConditionAcknowledgmentConsumed, Status: metav1.ConditionTrue}}, acknowledge.Consumed},
		{"Stale", []metav1.Condition{{Type: operatorv1alpha1.ConditionAcknowledgmentStale, Status: metav1.ConditionTrue}}, acknowledge.Stale},
		{"Consumed False", []metav1.Condition{{Type: operatorv1alpha1.ConditionAcknowledgmentConsumed, Status: metav1.ConditionFalse}}, ""},
		{"Stale Unknown", []metav1.Condition{{Type: operatorv1alpha1.ConditionAcknowledgmentStale, Status: metav1.ConditionUnknown}}, ""},
		{"another type", []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue}}, ""},
	} {
		acknowledgment := &operatorv1alpha1.PtahMigrationRunAcknowledgment{}
		acknowledgment.Status.Conditions = test.conditions
		got, condition := acknowledge.AnswerOf(acknowledgment)
		if got != test.want || (condition == nil) != (test.want == "") {
			t.Errorf("%s: AnswerOf = %q, %v; want %q", test.name, got, condition, test.want)
		}
	}
}

// A read the API server may answer next time is retried, and the timeout
// says what the last one met; a read it refuses ends the wait at once.
func TestWaitRetriesOnlyWhatMayPass(t *testing.T) {
	t.Parallel()
	refused := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden,
		Reason: metav1.StatusReasonForbidden, Message: "forbidden"}}
	for _, test := range []struct {
		name    string
		readErr error
		timeout bool
	}{
		{"unavailable", apierrors.NewServiceUnavailable("the API server is restarting"), true},
		{"forbidden", refused, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stored := &operatorv1alpha1.PtahMigrationRunAcknowledgment{
					ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "orders-1", UID: "ack-uid"},
				}
				reader := fake.NewClientBuilder().WithScheme(planreadtest.Scheme(t)).WithObjects(heldMigration(), stored).
					WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey,
						object client.Object, options ...client.GetOption) error {
						if _, migration := object.(*operatorv1alpha1.PtahMigration); migration {
							return test.readErr
						}
						return c.Get(ctx, key, object, options...)
					}}).Build()
				review := acknowledge.Review{Namespace: "team-a", Name: "orders", UID: "orders-uid"}

				_, err := acknowledge.Wait(context.Background(), reader, review, stored, acknowledge.WaitOptions{Timeout: time.Minute})

				var timedOut *acknowledge.TimeoutError
				switch {
				case test.timeout && !errors.As(err, &timedOut):
					t.Fatalf("Wait = %v, want a timeout", err)
				case test.timeout && !errors.Is(timedOut.LastError, test.readErr):
					t.Fatalf("the timeout reports the last read as %v, not %v", timedOut.LastError, test.readErr)
				case !test.timeout && !errors.Is(err, test.readErr):
					t.Fatalf("Wait = %v, want the refusal %v", err, test.readErr)
				}
			})
		})
	}
}

func TestWaitNeedsATimeout(t *testing.T) {
	t.Parallel()
	_, err := acknowledge.Wait(context.Background(), nil, acknowledge.Review{}, &operatorv1alpha1.PtahMigrationRunAcknowledgment{},
		acknowledge.WaitOptions{})
	if err == nil || !strings.Contains(err.Error(), "needs a timeout") {
		t.Fatalf("Wait without a timeout = %v", err)
	}
}
