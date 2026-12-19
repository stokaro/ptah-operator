package runnerharness

import (
	"errors"
	"fmt"
	"slices"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// DecodeDocument reads what a child printed with the decoder the runner uses for
// that command, so a release that moves a contract fails here as it would in a
// Pod. A command that prints no document under this runner's arguments, the OCI
// fetch and a refused Git pull, has nothing to read.
func DecodeDocument(args []string, exit int, stdout []byte) error {
	command := CommandWords(args)
	switch command {
	case "oci resolve":
		_, err := dataplane.DecodeResolve(stdout)
		return err
	case "oci verify":
		// A verification Ptah could not run stops before its report, and says
		// why on standard error. A verdict always has a report.
		if exit != 0 && len(stdout) == 0 {
			return nil
		}
		_, err := dataplane.DecodeVerify(stdout)
		return err
	case "oci inspect":
		_, err := dataplane.DecodeInspect(stdout)
		return err
	case "schema drift":
		if exit != 0 && exit != 1 {
			_, err := dataplane.DecodeDriftFailure(stdout)
			return err
		}
		_, err := dataplane.DecodeDrift(stdout, exit)
		return err
	case "schema plan":
		_, err := dataplane.DecodeSchemaPlan(stdout)
		return err
	case "schema apply", "schema apply --dry-run":
		_, err := dataplane.DecodeSchemaApply(stdout)
		return err
	case "migrations status":
		if exit != 0 {
			_, err := dataplane.DecodeMigrationStatusFailure(stdout)
			return err
		}
		_, err := dataplane.DecodeMigrationStatus(stdout)
		return err
	case "migrations up":
		report, err := dataplane.DecodeMigrationRun(stdout)
		if err == nil && report.DriftCheck != nil {
			return errors.New("a run nobody asked to check reports a drift check")
		}
		return err
	case "migrations up --check-drift":
		// The runner accepts a requested run with no check only when it
		// stopped before the check; every run this harness asks to check
		// reaches it, so a missing check is a release that stopped reporting
		// it.
		report, err := dataplane.DecodeMigrationRun(stdout)
		if err == nil && report.DriftCheck == nil {
			return errors.New("a run asked to check for drift reports no drift check")
		}
		return err
	case "migrations up --dry-run --check-drift":
		// The check a history read runs for the reviewer: a dry run, which
		// takes no lock and runs nothing, and which Ptah reports as dry-run
		// however the check ended, with the check beside it.
		report, err := dataplane.DecodeMigrationRun(stdout)
		if err != nil {
			return err
		}
		if report.DriftCheck == nil {
			return errors.New("a dry run asked to check for drift reports no drift check")
		}
		if report.Outcome != dataplane.MigrationOutcomeDryRun || len(report.Applied) != 0 || len(report.AppliedRepeatables) != 0 {
			return fmt.Errorf("a dry run asked to check for drift reports outcome %q with migrations applied", report.Outcome)
		}
		return nil
	case "schema validate":
		// Text for a person, which SchemaSourceProblem and
		// SchemaStructuralProblem read for one shape each. A
		// release that changes it is a change of shape, not a refusal.
		return nil
	case "schema pull", "migrations pull":
		if !slices.Contains(args, "--json") {
			return nil
		}
		if exit != 0 {
			if len(stdout) != 0 {
				return errors.New("a refused pull printed a document")
			}
			return nil
		}
		asked, err := pullAsked(args)
		if err != nil {
			return err
		}
		_, err = dataplane.DecodeSourcePull(stdout, asked)
		return err
	default:
		return fmt.Errorf("no decoder for `ptah %s`", command)
	}
}

// pullAsked reads what a pull's arguments ask: the reference, the path and,
// for a download, its format. A pull with --format is an HTTPS one; Ptah
// takes the flag for nothing else.
func pullAsked(args []string) (dataplane.PullRequest, error) {
	value := func(name string) (string, bool) {
		flag := slices.Index(args, name)
		if flag < 0 || flag+1 >= len(args) {
			return "", false
		}
		return args[flag+1], true
	}
	selected, found := value("--path")
	if len(args) < 3 || !found {
		return dataplane.PullRequest{}, fmt.Errorf("%q is not a pull of a path", args)
	}
	asked := dataplane.PullRequest{Source: dataplane.PullSourceGit, Reference: args[2], Path: selected}
	if format, download := value("--format"); download {
		asked.Source, asked.Format = dataplane.PullSourceHTTPS, format
	}
	return asked, nil
}
