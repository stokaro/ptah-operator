package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The stop at the cluster is an early exit the scan would otherwise refuse, so
// the exemption is held to what makes it safe: it ends as a pass, with its stage
// closed and the run's identity written, and it leaves the cleanup trap armed.
func TestAuditClusterHandoff(t *testing.T) {
	t.Parallel()
	sound := []byte(strings.Join([]string{
		"#!/bin/sh",
		"set -eu",
		clusterHandoffOpener,
		"\ttiming_end pass",
		"\twrite_timing_context",
		"\tPHASE_COMPLETED=1",
		"\tprintf 'e2e: cluster %s stops here\\n' \"$CLUSTER_NAME\"",
		"\texit 0",
		"fi",
		"printf 'e2e: registry\\n'",
		"",
	}, "\n"))

	masked, err := auditClusterHandoff("harness", sound)
	if err != nil {
		t.Fatalf("auditClusterHandoff refused a sound hand-off: %v", err)
	}
	if bytes.Contains(masked, []byte("exit 0")) {
		t.Fatal("the audited block was not masked, so the scan still sees its exit")
	}
	if bytes.Count(masked, []byte("\n")) != bytes.Count(sound, []byte("\n")) {
		t.Fatal("masking changed the line count, so a reported line number would name the wrong line")
	}

	tests := []struct {
		name    string
		mutate  func(string) string
		problem string
	}{
		{
			name:    "the stage is left open",
			mutate:  func(s string) string { return strings.Replace(s, "\ttiming_end pass\n", "", 1) },
			problem: "does not timing_end pass",
		},
		{
			name:    "the stage closes as a failure",
			mutate:  func(s string) string { return strings.Replace(s, "timing_end pass", "timing_end fail", 1) },
			problem: "does not timing_end pass",
		},
		{
			name:    "the run's identity is not written",
			mutate:  func(s string) string { return strings.Replace(s, "\twrite_timing_context\n", "", 1) },
			problem: "does not write_timing_context",
		},
		{
			// Without the latch the cleanup reports the exit as a failure, which
			// is what a stop by signal printed before this mode existed.
			name:    "the run is not latched as complete",
			mutate:  func(s string) string { return strings.Replace(s, "\tPHASE_COMPLETED=1\n", "", 1) },
			problem: "does not PHASE_COMPLETED=1",
		},
		{
			name: "the cleanup trap is released",
			mutate: func(s string) string {
				return strings.Replace(s, "\tPHASE_COMPLETED=1\n", "\tPHASE_COMPLETED=1\n\ttrap - EXIT HUP INT TERM\n", 1)
			},
			problem: "releases the cleanup trap",
		},
		{
			name:    "the block does not end with its exit",
			mutate:  func(s string) string { return strings.Replace(s, "\texit 0\nfi", "\texit 0\n\tls\nfi", 1) },
			problem: "ends with",
		},
		{
			name:    "a second exit hides inside it",
			mutate:  func(s string) string { return strings.Replace(s, "\ttiming_end", "\texit 1\n\ttiming_end", 1) },
			problem: "holds 2 exits",
		},
		{
			name:    "the opener is gone",
			mutate:  func(s string) string { return strings.Replace(s, clusterHandoffOpener, "if true; then", 1) },
			problem: "audited opener",
		},
		{
			name:    "the opener appears twice",
			mutate:  func(s string) string { return s + clusterHandoffOpener + "\n\texit 0\nfi\n" },
			problem: "appears more than once",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if _, err := auditClusterHandoff("harness", []byte(test.mutate(string(sound)))); err == nil {
				t.Fatalf("auditClusterHandoff accepted %s", test.name)
			} else if !strings.Contains(err.Error(), test.problem) {
				t.Fatalf("auditClusterHandoff said %q, which does not carry %q", err, test.problem)
			}
		})
	}
}

// The harness itself, which is the only file the exemption is written for.
func TestHarnessClusterHandoffIsAudited(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", e2eHarnessPath)
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if _, err := auditClusterHandoff(e2eHarnessPath, contents); err != nil {
		t.Fatalf("the harness's stop at the cluster is not audited: %v", err)
	}
}
