package runner

import (
	"fmt"
	"io"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// maxNotedForeignSelectors bounds how many unaccounted entries one document
// writes to the Pod log, one line each; the line after them counts the rest.
const maxNotedForeignSelectors = 8

// holdDriftCheckSelectors reads the list a drift check gives of the selectors
// that matched nothing against the --drift-exclude values the runner passed,
// and leaves summary with the parts it passed, each once and bounded. The run,
// or the reviewer's dry run, has happened by then and its outcome stands: the
// list is a record for the reader, so an entry that is no selector the runner
// passed goes to the Pod log and is left out, and the report is kept.
func holdDriftCheckSelectors(summary *dataplane.MigrationDriftSummary, inputs Inputs, redactor Redactor, diagnostics io.Writer) {
	if summary == nil {
		return
	}
	// The command was built from the same value, so it decodes here; a
	// value that did not would have passed no selector.
	given, err := driftExcludeSelectors(inputs.DriftExclude, true)
	if err != nil {
		given = nil
	}
	held := dataplane.HoldUnmatchedExclude(summary.UnmatchedExclude, given)
	noteForeignSelectors("the drift check", held.Foreign, redactor, diagnostics)
	summary.UnmatchedExclude, summary.UnmatchedExcludeOmitted = dataplane.BoundUnmatchedExclude(held.Listed)
}

// noteForeignSelectors writes to the Pod log each entry a document listed as
// an exclude selector that matched nothing where the runner passed no such
// selector. The entry is Ptah's text, so it is cleaned and redacted as other
// free text is.
func noteForeignSelectors(document string, foreign []string, redactor Redactor, diagnostics io.Writer) {
	if diagnostics == nil {
		return
	}
	for index, entry := range foreign {
		if index == maxNotedForeignSelectors {
			_, _ = fmt.Fprintf(diagnostics, "ptah-runner: %s lists %d more such selectors\n", document, len(foreign)-index)
			return
		}
		_, _ = fmt.Fprintf(diagnostics, "ptah-runner: %s lists %q as an exclude selector that matched nothing, which the runner did not pass; it is left out\n",
			document, freeText(entry, redactor, maxSelectorNoteBytes))
	}
}

// maxSelectorNoteBytes bounds one noted entry: a selector holds at most 256
// characters.
const maxSelectorNoteBytes = 1024
