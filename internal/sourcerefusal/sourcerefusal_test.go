package sourcerefusal_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stokaro/ptah-operator/internal/sourcerefusal"
)

// A refusal the controller wrapped is recognized from its text alone, the
// way a condition message carries it.
func TestInRecognizesAWrappedRefusal(t *testing.T) {
	t.Parallel()

	for name, failure := range map[string]error{
		"a missing ConfigMap": fmt.Errorf("%w: ConfigMap %q does not exist", sourcerefusal.Err, "orders"),
		"a source policy":     fmt.Errorf("%w: %w", sourcerefusal.Err, errors.New("the source policy refuses this source: allowedS3Buckets does not name objects.example.com/orders")),
	} {
		if !sourcerefusal.In(failure.Error()) {
			t.Errorf("%s: In(%q) = false", name, failure.Error())
		}
	}
}

// Each message names a source or a refusal without being one the controller
// wrapped.
func TestInRefusesAnotherMessage(t *testing.T) {
	t.Parallel()

	for _, message := range []string{
		"source refused",
		"source refusedx: ConfigMap \"orders\" does not exist",
		"the source refused: ConfigMap \"orders\" does not exist",
		"the artifact has not been resolved to a digest",
		"",
	} {
		if sourcerefusal.In(message) {
			t.Errorf("In(%q) = true", message)
		}
	}
}
