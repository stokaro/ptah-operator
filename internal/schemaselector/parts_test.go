package schemaselector_test

import (
	"slices"
	"testing"

	"github.com/stokaro/ptah-operator/internal/schemaselector"
)

// Ptah splits each --exclude and --drift-exclude value on commas, trims each
// part and skips an empty one (stokaro/ptah internal/atlasfilter
// ExcludeSources.Add), and lists the parts it read.
func TestPartsReadsAValueAsPtahDoes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		values []string
		want   []string
	}{
		{name: "no values"},
		{name: "one selector per value", values: []string{"audit.*", "public.job_queue"}, want: []string{"audit.*", "public.job_queue"}},
		{name: "a comma-separated value", values: []string{"legacy,archive", "audit.*"}, want: []string{"legacy", "archive", "audit.*"}},
		{name: "white space around a part", values: []string{"legacy , archive"}, want: []string{"legacy", "archive"}},
		{name: "an empty part", values: []string{"legacy,,archive,"}, want: []string{"legacy", "archive"}},
		{name: "a part named twice", values: []string{"audit.*,legacy", "legacy"}, want: []string{"audit.*", "legacy"}},
		{name: "a value that is only commas", values: []string{","}},
	}
	for _, row := range tests {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := schemaselector.Parts(row.values); !slices.Equal(got, row.want) {
				t.Fatalf("Parts(%q) = %q, want %q", row.values, got, row.want)
			}
		})
	}
}
