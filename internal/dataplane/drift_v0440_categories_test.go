// Copyright 2026 The Ptah Operator Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package dataplane_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stokaro/ptah-operator/internal/dataplane"
)

// Ptah v0.44.0 keeps a table the desired schema does not declare when the
// selection excludes a part of it, and reports the drop it did not plan under
// removals_blocked. The document is what the pinned Ptah printed for `schema
// drift --exclude legacy.note`; internal/runner/testdata/removal-blocked says
// where it is from. A vocabulary without the category refuses the report.
func TestDecodeDriftReadsPtahV0440RemovalsBlockedCategory(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "runner", "testdata", "removal-blocked", "schema-drift-postgres-17.json"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := dataplane.DecodeDrift(data, 1)
	if err != nil {
		t.Fatalf("DecodeDrift() refused the captured report: %v", err)
	}
	want := []dataplane.DriftFinding{{Category: "removals_blocked", Count: 1, Severity: "destructive"}}
	if !report.Drift || report.HighestSeverity != "destructive" || !slices.Equal(report.Findings, want) {
		t.Fatalf("the captured report reads drift=%v highest=%q findings=%#v, want drift at destructive with %#v",
			report.Drift, report.HighestSeverity, report.Findings, want)
	}
	for _, category := range []string{"constraints_disabled", "denies_added", "denies_removed", "removals_blocked"} {
		if !dataplane.IsKnownDriftFindingCategory(category) {
			t.Errorf("IsKnownDriftFindingCategory(%q) = false for a category the pinned Ptah emits", category)
		}
	}
}
