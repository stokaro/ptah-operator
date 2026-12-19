package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"time"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// DriftAdviceNotChecked says why a history read that ran the check for the
// reviewer has no finding to report. The set is closed: the manager reads
// each member as a reason of its own.
type DriftAdviceNotChecked string

const (
	// DriftAdviceTimedOut is a check that was not over by the instant
	// EnvDriftAdviceNotAfter named, or that could not start before it.
	DriftAdviceTimedOut DriftAdviceNotChecked = "timed_out"
	// DriftAdviceFailed is a check that ended without a report this runner
	// accepts: the child could not run, printed no document or one that
	// fails strict validation, or exited with a status its check does not
	// explain.
	DriftAdviceFailed DriftAdviceNotChecked = "failed"
	// DriftAdviceHistoryMoved is a check whose dry run read another history
	// than the read did: someone changed the revision table between the
	// two, so what the check found is not about the history the plan names.
	DriftAdviceHistoryMoved DriftAdviceNotChecked = "history_moved"
)

// DriftAdvice is the drift check a migration history read ran for the
// reviewer of the plan it may publish. Exactly one of Check and NotChecked is
// set.
type DriftAdvice struct {
	// Check is what the check found, in the terms a frame carries: the
	// outcome, Ptah's stage and reason codes for an unable check, and
	// counts. Ptah's sentences and the objects it names stay out.
	Check *dataplane.MigrationDriftSummary `json:"check,omitempty"`
	// NotChecked says why the read reports no finding.
	NotChecked DriftAdviceNotChecked `json:"notChecked,omitempty"`
}

// Validate holds the advice to one of its two shapes.
func (a DriftAdvice) Validate() error {
	if a.Check != nil {
		if a.NotChecked != "" {
			return errors.New("drift advice reports a check and a reason it was not checked")
		}
		return a.Check.Validate()
	}
	switch a.NotChecked {
	case DriftAdviceTimedOut, DriftAdviceFailed, DriftAdviceHistoryMoved:
		return nil
	default:
		return fmt.Errorf("drift advice reports neither a check nor a reason this runner knows (%q)", a.NotChecked)
	}
}

// driftAdvice runs the check a history read was asked to run for the reviewer,
// after the read itself succeeded, and says what it found. Nothing it meets
// fails the read: every way the check can end without a report is a reason it
// was not checked.
//
// It runs only where the answer can reach a plan. A read that holds no shadow
// has none to check against, and the manager refuses that read for a policy
// that asks for a check. A history that leaves nothing to run publishes no
// plan, so its read replays nothing.
//
// The child is bounded by notAfter, which the builder places well inside the
// Job's deadline. A child still running then is stopped as any child is:
// SIGTERM, then a kill after the stop delay. Ptah answers SIGTERM by
// emptying the shadow, so a check stopped in time leaves it as it found it.
//
// Its standard error is discarded: it lists what the check found by name, and
// what the shadow's server answered. The document is read into the summary a
// frame carries, and its error into the Pod log, as an Apply's check is.
func driftAdvice(
	ctx context.Context,
	config Config,
	environment []string,
	values map[string]string,
	inputs Inputs,
	history dataplane.MigrationStatusReport,
	shadowHeld bool,
	redactor Redactor,
) *DriftAdvice {
	if !shadowHeld || len(history.Pending()) == 0 && len(history.PendingRepeatables()) == 0 {
		return nil
	}
	notChecked := func(reason DriftAdviceNotChecked, why string) *DriftAdvice {
		writeDiagnostic(config.Diagnostics, "ptah-runner: the drift check for the reviewer did not run to a report ("+
			string(reason)+"): "+why+"\n")
		return &DriftAdvice{NotChecked: reason}
	}
	notAfter, err := time.Parse(time.RFC3339Nano, inputs.DriftAdviceNotAfter)
	if err != nil {
		return notChecked(DriftAdviceFailed, EnvDriftAdviceNotAfter+" is not an RFC 3339 instant")
	}
	now := time.Now()
	if config.Clock != nil {
		now = config.Clock()
	}
	if !now.Before(notAfter) {
		return notChecked(DriftAdviceTimedOut, "the instant it had to be over by had passed before it started")
	}
	spec, err := BuildDriftAdviceCommand(config.PtahBinary, inputs)
	if err != nil {
		return notChecked(DriftAdviceFailed, "its command could not be built")
	}
	spec.Env = append(childEnvironment(environment), EnvShadowDatabaseURL+"="+values[EnvShadowDatabaseURL])
	if err := ensureNoCredentialsInArguments(spec.Args, values); err != nil {
		return notChecked(DriftAdviceFailed, "its arguments would carry a credential")
	}
	checkContext, cancel := context.WithDeadline(ctx, notAfter)
	defer cancel()
	outcome := executeReportCommand(checkContext, config, spec, config.MaxResultBytes)
	if outcome.err != nil {
		if errors.Is(outcome.err, context.DeadlineExceeded) && ctx.Err() == nil {
			return notChecked(DriftAdviceTimedOut, "it was stopped at the instant it had to be over by")
		}
		return notChecked(DriftAdviceFailed, "the ptah process could not be completed")
	}
	if outcome.stdout.dropped() != 0 {
		return notChecked(DriftAdviceFailed, "its document exceeded the result limit")
	}
	report, err := dataplane.DecodeMigrationRun(outcome.stdout.bytes())
	if err != nil {
		return notChecked(DriftAdviceFailed, "its document failed strict validation")
	}
	logReportedError(report.Error, redactor, config.Diagnostics)
	check := report.DriftCheck.Summary()
	if report.Outcome != dataplane.MigrationOutcomeDryRun || check == nil ||
		len(report.Applied) != 0 || len(report.AppliedRepeatables) != 0 || report.Failure != nil {
		return notChecked(DriftAdviceFailed, fmt.Sprintf("the dry run reports %s with no check, or with work done", report.Outcome))
	}
	if !driftExitExplained(check.Outcome, outcome.exitCode) {
		return notChecked(DriftAdviceFailed, fmt.Sprintf("ptah exited with code %d after a %s check", outcome.exitCode, check.Outcome))
	}
	if report.Status == nil {
		return notChecked(DriftAdviceFailed, "the dry run reports no history")
	}
	status := *report.Status
	redactMigrationHistoryError(&status)
	cleanListedRepeatables(&status, redactor)
	if !sameHistory(history, status) {
		return notChecked(DriftAdviceHistoryMoved, "the dry run read another history than the read did")
	}
	return &DriftAdvice{Check: check}
}

// driftExitExplained holds the exit status to what the check found, as Ptah
// v0.35.2 exits: 0 after a clean check, 1 after a drifted one, and another
// failure status after one that could not decide.
func driftExitExplained(outcome string, exitCode int) bool {
	switch outcome {
	case dataplane.MigrationDriftClean:
		return exitCode == 0
	case dataplane.MigrationDriftDrifted:
		return exitCode == 1
	default:
		return exitCode != 0 && exitCode != 1
	}
}

// sameHistory reports two readings of the revision table that say the same.
// It compares every record whole, which is stricter than the history
// fingerprint a plan binds: two readings this accepts have one fingerprint.
// The read and the dry run read the same rows of the same database, so the
// times and durations they report agree as well, and a difference is a
// history somebody moved between the two.
func sameHistory(read, dryRun dataplane.MigrationStatusReport) bool {
	return read.CurrentVersion == dryRun.CurrentVersion &&
		read.CheckpointVersion == dryRun.CheckpointVersion &&
		read.TotalMigrations == dryRun.TotalMigrations &&
		reflect.DeepEqual(read.Migrations, dryRun.Migrations) &&
		reflect.DeepEqual(read.DirtyRevision, dryRun.DirtyRevision) &&
		reflect.DeepEqual(read.Repeatables, dryRun.Repeatables)
}

func writeDiagnostic(diagnostics io.Writer, line string) {
	if diagnostics != nil {
		_, _ = io.WriteString(diagnostics, line)
	}
}
