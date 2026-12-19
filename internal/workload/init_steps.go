package workload

import (
	"fmt"
	"strings"
)

// The words the operator records when an init container ends an operation's
// Pod before the runner starts. The controller writes them and `kubectl ptah`
// reads the step back out of a condition's message, so both are here, beside
// the step names they carry.
const (
	initStepLead    = "the "
	initStepRefused = " step refused the source's access, so the run never started: "
	initStepExited  = " step exited "
	initStepUnrun   = ", so the run never started"
)

// InitStepRefusal is the failure of an init container that refused the
// source's access, with the runner's record of the refusal.
func InitStepRefusal(step, refusal string) string {
	return initStepLead + step + initStepRefused + refusal
}

// InitStepExit is the failure of an init container that exited with a
// status other than zero, named by its exit status alone.
func InitStepExit(step string, exitCode int32) string {
	return fmt.Sprintf("%s%s%s%d%s", initStepLead, step, initStepExited, exitCode, initStepUnrun)
}

// FailedInitStep is the init container a message written by InitStepRefusal
// or InitStepExit names, and false for any other message.
func FailedInitStep(message string) (string, bool) {
	rest, found := strings.CutPrefix(message, initStepLead)
	if !found {
		return "", false
	}
	if step, _, refused := strings.Cut(rest, initStepRefused); refused && !strings.Contains(step, " ") {
		return step, true
	}
	step, status, exited := strings.Cut(rest, initStepExited)
	if !exited || strings.Contains(step, " ") || !strings.Contains(status, initStepUnrun) {
		return "", false
	}
	return step, true
}

// SourceStep reports whether an init container reads, checks or copies the
// operation's source: the OCI guard and fetches, the ConfigMap snapshot copy,
// and the Git, HTTPS and S3 fetches. The container that installs the runner
// reads no source, and a name no builder gives is none of these.
func SourceStep(container string) bool {
	switch container {
	case guardContainerName, fetchContainerName, migrationFetchContainerName, snapshotContainerName,
		gitFetchContainerName, httpsFetchContainerName, s3FetchContainerName:
		return true
	default:
		return false
	}
}
