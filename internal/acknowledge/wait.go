package acknowledge

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/operate"
)

// WaitOptions bound a wait for the operator's answer.
type WaitOptions struct {
	// Timeout bounds the wait. It is required.
	Timeout time.Duration
	// Interval is the time between reads; operate.DefaultInterval when zero.
	Interval time.Duration
}

// Answered is the operator's answer to an acknowledgment.
type Answered struct {
	Answer Answer
	// Condition is the condition that carries the answer.
	Condition metav1.Condition
	// Acknowledgment is the document that carried the answer.
	Acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment
	// Resolved is the migration's status.resolvedRun when it names this
	// acknowledgment, read once the answer was. A migration that could not be
	// read then leaves it nil.
	Resolved *operatorv1alpha1.ResolvedMigrationRunStatus
}

// StopError is a wait nothing will answer: the acknowledgment or the migration
// it names was deleted, or replaced under its name.
type StopError struct {
	Name string
	// Reason says what happened, as a clause.
	Reason string
}

func (e *StopError) Error() string {
	return fmt.Sprintf("nothing will answer acknowledgment %s: %s", e.Name, e.Reason)
}

// TimeoutError is a wait whose timeout passed before the operator answered.
type TimeoutError struct {
	Name   string
	Waited time.Duration
	// Phase and Running are the migration's phase and the operation it had in
	// flight, as the last read of it found them. The operator answers an
	// acknowledgment between operations.
	Phase, Running string
	// LastError is the error of the last read, when it failed and was
	// retried.
	LastError error
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("the operator did not answer acknowledgment %s within %s", e.Name, e.Waited.Round(time.Second))
}

// Wait reads the acknowledgment Submit stored until the operator answers it,
// Consumed or Stale, and returns the answer. While there is none it reads the
// migration too, since a migration deleted or replaced under its name answers
// nothing.
//
// It returns a *StopError when the acknowledgment or the migration goes away,
// a *TimeoutError when the timeout passes first, and the API server's error
// for a read of either it refuses. A failed read the server may answer next
// time is retried until the timeout (operate.Retryable).
func Wait(ctx context.Context, reader client.Reader, review Review,
	stored *operatorv1alpha1.PtahMigrationRunAcknowledgment, options WaitOptions,
) (Answered, error) {
	if options.Timeout <= 0 {
		return Answered{}, fmt.Errorf("a wait needs a timeout longer than zero, not %s", options.Timeout)
	}
	interval := options.Interval
	if interval <= 0 {
		interval = operate.DefaultInterval
	}
	start := time.Now()
	deadline := start.Add(options.Timeout)
	key := client.ObjectKeyFromObject(stored)
	var phase, running string
	var lastErr error
	for {
		current := &operatorv1alpha1.PtahMigrationRunAcknowledgment{}
		err := get(ctx, reader, key, current, deadline)
		switch {
		case err == nil && current.UID != stored.UID:
			return Answered{}, &StopError{Name: key.Name,
				Reason: "it was deleted, and another acknowledgment holds its name now"}
		case err == nil:
			lastErr = nil
			setKind(current)
			if answer, condition := AnswerOf(current); condition != nil {
				return Answered{Answer: answer, Condition: *condition, Acknowledgment: current,
					Resolved: resolvedBy(ctx, reader, review, current, deadline)}, nil
			}
			if current.DeletionTimestamp != nil {
				return Answered{}, &StopError{Name: key.Name, Reason: "it is being deleted"}
			}
			stop, err := migrationGone(ctx, reader, review, deadline, &phase, &running)
			switch {
			case stop != "":
				return Answered{}, &StopError{Name: key.Name, Reason: stop}
			case err != nil && !operate.Retryable(err):
				return Answered{}, err
			case err != nil:
				lastErr = err
			}
		case ctx.Err() != nil:
			return Answered{}, fmt.Errorf("wait for acknowledgment %s: %w", key.Name, ctx.Err())
		case errors.Is(err, context.DeadlineExceeded) && !time.Now().Before(deadline):
			// The read carried the wait's own deadline and ran into it. The
			// timeout below reports what the reads before it found.
		case apierrors.IsNotFound(err):
			return Answered{}, &StopError{Name: key.Name, Reason: "it was deleted"}
		case !operate.Retryable(err):
			return Answered{}, fmt.Errorf("read acknowledgment %s: %w", key.Name, err)
		default:
			lastErr = err
		}
		now := time.Now()
		if !now.Before(deadline) {
			return Answered{}, &TimeoutError{Name: key.Name, Waited: now.Sub(start),
				Phase: phase, Running: running, LastError: lastErr}
		}
		select {
		case <-ctx.Done():
			return Answered{}, fmt.Errorf("wait for acknowledgment %s: %w", key.Name, ctx.Err())
		case <-time.After(min(interval, deadline.Sub(now))):
		}
	}
}

// migrationGone reads the migration the acknowledgment names and says why
// nothing will answer it, or "" while something may. The operator answers an
// acknowledgment from the migration's own reconcile, so one deleted, being
// deleted or replaced under its name never does. It records the phase and
// the operation in flight for a timeout to report. A read that fails says
// nothing about the migration, and its error is returned for the timeout.
func migrationGone(ctx context.Context, reader client.Reader, review Review, deadline time.Time, phase, running *string) (string, error) {
	migration := &operatorv1alpha1.PtahMigration{}
	err := get(ctx, reader, client.ObjectKey{Namespace: review.Namespace, Name: review.Name}, migration, deadline)
	switch {
	case apierrors.IsNotFound(err):
		return fmt.Sprintf("ptahmigration/%s was deleted", review.Name), nil
	case err != nil:
		if errors.Is(err, context.DeadlineExceeded) {
			return "", nil
		}
		return "", fmt.Errorf("read ptahmigration/%s: %w", review.Name, err)
	case migration.UID != review.UID:
		return fmt.Sprintf("ptahmigration/%s was deleted and created again under the same name", review.Name), nil
	case migration.DeletionTimestamp != nil:
		return fmt.Sprintf("ptahmigration/%s is being deleted", review.Name), nil
	}
	*phase, *running = string(migration.Status.Phase), ""
	if operation := migration.Status.ActiveOperation; operation != nil {
		*running = string(operation.Type)
	}
	return "", nil
}

// resolvedBy reads how the migration records the run as settled, when that
// record names this acknowledgment. The operator writes it before it answers
// the acknowledgment, so a Consumed answer finds it unless a later record
// replaced it.
func resolvedBy(ctx context.Context, reader client.Reader, review Review,
	acknowledgment *operatorv1alpha1.PtahMigrationRunAcknowledgment, deadline time.Time,
) *operatorv1alpha1.ResolvedMigrationRunStatus {
	migration := &operatorv1alpha1.PtahMigration{}
	if get(ctx, reader, client.ObjectKey{Namespace: review.Namespace, Name: review.Name}, migration, deadline) != nil ||
		migration.UID != review.UID {
		return nil
	}
	resolved := migration.Status.ResolvedRun
	if resolved == nil || resolved.AcknowledgmentRef == nil || resolved.AcknowledgmentRef.UID != acknowledgment.UID {
		return nil
	}
	return resolved.DeepCopy()
}

// get reads one object, bounded by the wait's deadline.
func get(ctx context.Context, reader client.Reader, key client.ObjectKey, object client.Object, deadline time.Time) error {
	bounded, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return reader.Get(bounded, key, object)
}
