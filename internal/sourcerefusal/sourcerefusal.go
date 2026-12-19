// Package sourcerefusal holds the error that marks a source which, as
// configured, gives nothing to plan from, and recognizes it in a condition
// message, where only its text is left. The controller wraps every such
// refusal in Err, and kubectl ptah reads the condition the controller wrote,
// so both take the words from here.
package sourcerefusal

import (
	"errors"
	"strings"
)

// Err marks a source that, as configured, gives nothing to plan from: a
// missing ConfigMap or key, a path the rules refuse, a selection too large
// for one ConfigMap, or a source its source policy refuses. Reading it again
// changes nothing until somebody edits the source, the policy or the
// resource, and each of those edits wakes the resource.
var Err = errors.New("source refused")

// In reports whether a condition message is an error wrapped in Err, as
// fmt.Errorf("%w: ...", Err, ...) writes it.
func In(message string) bool {
	return strings.HasPrefix(message, Err.Error()+": ")
}
