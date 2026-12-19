package workload_test

import (
	"testing"

	"github.com/stokaro/ptah-operator/internal/workload"
)

// What the controller writes for a failed init container, the plugin reads
// the container back out of, for either wording.
func TestFailedInitStepReadsTheStepEachWordingNames(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name, message, want string
	}{
		{name: "an exit", message: workload.InitStepExit("fetch-s3-source", 2), want: "fetch-s3-source"},
		{
			name:    "a refused access",
			message: workload.InitStepRefusal("fetch-git-source", "invalid_git_access: the Git credential is granted for another host"),
			want:    "fetch-git-source",
		},
		{name: "the runner's install", message: workload.InitStepExit("install-runner", 1), want: "install-runner"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, named := workload.FailedInitStep(row.message)
			if !named || got != row.want {
				t.Fatalf("FailedInitStep(%q) = %q, %t; want %q", row.message, got, named, row.want)
			}
		})
	}
}

// Each row is a failure message no init container wrote, though it starts
// like one, and none of them names a step.
func TestFailedInitStepNamesNoStepInAnotherMessage(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name, message string
	}{
		{name: "a runner code", message: "invalid_s3_access: the S3 credential is not granted for the source's endpoint"},
		{name: "a Job that failed", message: "the Observe Job failed"},
		{name: "a step that exited and ran", message: "the fetch-s3-source step exited 2"},
		{name: "words in place of a step", message: "the S3 source step exited 2, so the run never started"},
		{name: "empty"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got, named := workload.FailedInitStep(row.message); named {
				t.Fatalf("FailedInitStep(%q) named %q", row.message, got)
			}
		})
	}
}

// The names are the init containers the Job builders give, which the
// controller-object admission guard lists too.
func TestSourceStepSetsTheRunnerInstallApart(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]bool{
		"validate-source-authority": true,
		"fetch-schema":              true,
		"fetch-migrations":          true,
		"copy-source-snapshot":      true,
		"fetch-git-source":          true,
		"fetch-https-source":        true,
		"fetch-s3-source":           true,
		"install-runner":            false,
		"ptah":                      false,
		"":                          false,
	} {
		if got := workload.SourceStep(name); got != want {
			t.Errorf("SourceStep(%q) = %t, want %t", name, got, want)
		}
	}
}
