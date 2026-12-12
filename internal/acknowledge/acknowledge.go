// Package acknowledge creates the PtahMigrationRunAcknowledgment behind
// kubectl ptah acknowledge, and waits for the operator's answer to it.
//
// An acknowledgment is a person's statement that the run a PtahMigration
// recorded in status.unresolvedRun is accounted for. Everything it names comes
// from the status Load read: the migration by name and UID, and the run by its
// operation ID. Nothing is typed in by hand. An operation the caller names
// binds the write to the run they investigated, and a record that names
// another run is answered with no write.
//
// It decides nothing the operator does not. Admission checks the same binding
// against the live migration and stamps who made the statement, Kubernetes
// RBAC decides who may create it, and the controller answers it: Consumed when
// it settles the run, Stale when it names a run the migration no longer waits
// on.
package acknowledge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/apirefusal"
	"github.com/stokaro/ptah-operator/internal/statusview"
)

// Kind is the kind of the object this package creates.
const Kind = "PtahMigrationRunAcknowledgment"

// operationID is the form of an operation ID, as the API holds it.
var operationID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidOperation reports whether value has the form of an operation ID, as
// status.unresolvedRun.operationID and spec.operationID hold one.
func ValidOperation(value string) bool { return operationID.MatchString(value) }

// ErrDeleting is a migration being deleted. Admission refuses an
// acknowledgment of it, so nothing is sent.
var ErrDeleting = errors.New("the migration is being deleted")

// NoRunError is a migration that records no unresolved run: no run is
// waiting to be settled. Nothing is sent.
type NoRunError struct {
	Namespace, Name string
	// Resolved is how the most recent unresolved run was settled, when one
	// was.
	Resolved *operatorv1alpha1.ResolvedMigrationRunStatus
}

func (e *NoRunError) Error() string {
	return fmt.Sprintf("ptahmigration/%s in namespace %s records no unresolved run: no run is waiting to be settled",
		e.Name, e.Namespace)
}

// OtherRunError is an operation the caller named that is not the run the
// migration records as unresolved. Nothing is sent: the person investigated
// another run than the one an acknowledgment would settle.
type OtherRunError struct {
	Review Review
	// Given is the operation the caller named.
	Given string
}

func (e *OtherRunError) Error() string {
	return fmt.Sprintf("ptahmigration/%s in namespace %s is waiting on operation %s, not the %s given",
		e.Review.Name, e.Review.Namespace, e.Review.Run.OperationID, statusview.Clean(e.Given))
}

// Review is the unresolved run Load read, and the migration it read it from.
type Review struct {
	Namespace string
	Name      string
	// UID is the migration's: one deleted and created again under the same
	// name is another migration.
	UID types.UID
	// Run is the record the acknowledgment settles.
	Run operatorv1alpha1.UnresolvedMigrationRunStatus
	// Migration is the resource as it was read.
	Migration *operatorv1alpha1.PtahMigration
}

// Load reads the migration and the run it records as unresolved. It returns
// the API server's error for a migration it could not read, which
// apierrors.IsNotFound recognizes for one that is not there, ErrDeleting for
// one being deleted, and a *NoRunError for one that records no unresolved run.
func Load(ctx context.Context, reader client.Reader, namespace, name string) (Review, error) {
	migration := &operatorv1alpha1.PtahMigration{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, migration); err != nil {
		return Review{}, fmt.Errorf("read ptahmigration/%s in namespace %s: %w", name, namespace, err)
	}
	if migration.DeletionTimestamp != nil {
		return Review{}, fmt.Errorf("ptahmigration/%s in namespace %s: %w", name, namespace, ErrDeleting)
	}
	run := migration.Status.UnresolvedRun
	if run == nil {
		return Review{}, &NoRunError{Namespace: namespace, Name: name, Resolved: migration.Status.ResolvedRun}
	}
	return Review{Namespace: namespace, Name: name, UID: migration.UID, Run: *run.DeepCopy(), Migration: migration}, nil
}

// Bound refuses an operation that is not the run the review read. An empty
// operation binds nothing.
func (r Review) Bound(operation string) error {
	if operation == "" || operation == r.Run.OperationID {
		return nil
	}
	return &OtherRunError{Review: r, Given: operation}
}

// Object is the acknowledgment of the run the review read: the migration by
// name and UID and the run by its operation ID, and nothing else. Admission
// stamps who created it and when. Without a name the API server generates one
// from the migration's.
func (r Review) Object(name string) *operatorv1alpha1.PtahMigrationRunAcknowledgment {
	acknowledgment := &operatorv1alpha1.PtahMigrationRunAcknowledgment{
		ObjectMeta: metav1.ObjectMeta{Namespace: r.Namespace, Name: name},
		Spec: operatorv1alpha1.PtahMigrationRunAcknowledgmentSpec{
			MigrationRef: operatorv1alpha1.ImmutableObjectReference{Name: r.Name, UID: r.UID},
			OperationID:  r.Run.OperationID,
		},
	}
	if name == "" {
		acknowledgment.GenerateName = r.Name + "-"
	}
	setKind(acknowledgment)
	return acknowledgment
}

func setKind(acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment) {
	acknowledgment.GetObjectKind().SetGroupVersionKind(operatorv1alpha1.GroupVersion.WithKind(Kind))
}

// Outcome is what became of an acknowledgment Submit sent.
type Outcome string

const (
	// Admitted means the API server stored the acknowledgment, with the
	// identity admission stamped.
	Admitted Outcome = "admitted"
	// Forbidden means Kubernetes RBAC does not let this identity create it.
	// Nothing was stored.
	Forbidden Outcome = "forbidden"
	// Refused means any other definite refusal: admission, the API schema, a
	// name already taken, a credential the API server did not accept, or a
	// request it was too busy to take. Nothing was stored.
	Refused Outcome = "refused"
	// Unknown means the request was sent and no answer said whether the
	// acknowledgment was stored.
	Unknown Outcome = "unknown"
)

// Result is the outcome of one submission.
type Result struct {
	Outcome Outcome
	// Message is the API server's or admission's words, with what to do
	// next. It is empty when the acknowledgment was admitted.
	Message string
	// Acknowledgment is the object as the API server answered with it,
	// carrying the identity admission stamped: nil unless admitted.
	Acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment
}

// Options shape the acknowledgment Submit sends.
type Options struct {
	// Name is the acknowledgment's name. Empty asks the API server to
	// generate one from the migration's name.
	Name string
	// FieldManager is the field manager the create is sent under.
	FieldManager string
}

// Submit creates the acknowledgment of the run the review read. It sends one
// create and reads nothing first: the review was read a moment before, and
// admission checks the binding against the live migration, so a run settled
// or replaced in between is refused there with nothing stored.
func Submit(ctx context.Context, c client.Client, review Review, opts Options) Result {
	acknowledgment := review.Object(opts.Name)
	var options []client.CreateOption
	if opts.FieldManager != "" {
		options = append(options, client.FieldOwner(opts.FieldManager))
	}
	if err := c.Create(ctx, acknowledgment, options...); err != nil {
		return refusal(ctx, c, review, opts.Name, err)
	}
	// The typed client decodes the answer without its kind. What is printed is
	// the object as the API server holds it, kind included.
	setKind(acknowledgment)
	return Result{Outcome: Admitted, Acknowledgment: acknowledgment}
}

// Stamp is the identity admission recorded on the acknowledgment, and when.
func Stamp(acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment) (string, metav1.Time) {
	return acknowledgment.Spec.AcknowledgedBy.Username, acknowledgment.Spec.AcknowledgedAt
}

// refusal turns the API server's answer to the create into a result. A status
// in the 4xx range is a definite answer: the request was judged and nothing
// was stored. A server error, a timeout or a lost connection is not, whatever
// it says, because the write may have reached storage before the answer was
// lost. The API server's and admission's own words are passed on: they are
// the answer this identity gets from kubectl too.
func refusal(ctx context.Context, c client.Reader, review Review, name string, err error) Result {
	if !apirefusal.Definite(err) {
		return Result{Outcome: Unknown, Message: unknownMessage(err, review)}
	}
	message := err.Error()
	if status := apierrors.APIStatus(nil); errors.As(err, &status) {
		message = status.Status().Message
	}
	switch {
	case apirefusal.ByRBAC(err):
		return Result{Outcome: Forbidden, Message: message + "\nNothing was written."}
	case apierrors.IsAlreadyExists(err):
		return Result{Outcome: Refused, Message: message + "\n" + taken(ctx, c, review, name)}
	case apierrors.IsUnauthorized(err):
		return Result{Outcome: Refused, Message: message + "\nThe API server did not accept your credentials. Nothing was written."}
	case apierrors.IsTooManyRequests(err):
		return Result{Outcome: Refused, Message: message + "\nThe API server was too busy to take the request, and nothing was stored. Run the command again."}
	default:
		return Result{Outcome: Refused, Message: message + "\nNothing was written. " + ShowCommand(review) +
			" shows the run the migration records now."}
	}
}

// taken says what holds the name an acknowledgment was refused for. An
// acknowledgment of the same run under that name is the statement already
// recorded, by whoever created it: an earlier run whose answer was lost, or
// someone else.
func taken(ctx context.Context, c client.Reader, review Review, name string) string {
	existing := &operatorv1alpha1.PtahMigrationRunAcknowledgment{}
	if name == "" || c.Get(ctx, client.ObjectKey{Namespace: review.Namespace, Name: name}, existing) != nil {
		return "The name is taken. Nothing was written; pass another --name."
	}
	if existing.Spec.MigrationRef.UID != review.UID || existing.Spec.OperationID != review.Run.OperationID {
		return fmt.Sprintf("%s %s names another run. Nothing was written; pass another --name.", Kind, name)
	}
	by := statusview.Clean(existing.Spec.AcknowledgedBy.Username)
	if by == "" {
		by = "nobody admission stamped"
	}
	return fmt.Sprintf("%s %s already acknowledges operation %s, from %s, and this request stored nothing. %s shows "+
		"whether the operator took it.", Kind, name, review.Run.OperationID, by, ShowCommand(review))
}

func unknownMessage(err error, review Review) string {
	var netErr net.Error
	lead := fmt.Sprintf("The answer was lost (%v).", err)
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() ||
		apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) {
		lead = "The API server did not answer in time."
	}
	return fmt.Sprintf("%s The acknowledgment may have been stored; %s lists the acknowledgments that name %s "+
		"before you acknowledge again.", lead, ShowCommand(review), review.Name)
}

// ShowCommand is the command that prints the migration, its unresolved run and
// the acknowledgments that name it.
func ShowCommand(review Review) string {
	return fmt.Sprintf("kubectl ptah migration %s -n %s", review.Name, review.Namespace)
}

// Answer is the operator's answer to an acknowledgment.
type Answer string

const (
	// Consumed is an acknowledgment that settled the run it names.
	Consumed Answer = Answer(operatorv1alpha1.ConditionAcknowledgmentConsumed)
	// Stale is an acknowledgment that named a run the migration was not
	// waiting on when the operator read it, so it settled nothing.
	Stale Answer = Answer(operatorv1alpha1.ConditionAcknowledgmentStale)
)

// AnswerOf is the answer an acknowledgment carries, and the condition that
// carries it, or "" and nil when the operator has not answered it.
func AnswerOf(acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment) (Answer, *metav1.Condition) {
	for _, answer := range []Answer{Consumed, Stale} {
		if condition := meta.FindStatusCondition(acknowledgment.Status.Conditions, string(answer)); condition != nil &&
			condition.Status == metav1.ConditionTrue {
			return answer, condition.DeepCopy()
		}
	}
	return "", nil
}
