package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAlViewReadRecoveryNamesTheStepsAfterTheRestore(t *testing.T) {
	t.Parallel()
	restored := time.Date(2026, time.December, 1, 10, 0, 0, 0, time.UTC)
	series := func(metric, pod, kind string, values map[int]string) alAdmissionSeries {
		row := alAdmissionSeries{Metric: map[string]string{
			"__name__": metric, "job": alScrapeJob, "pod": pod, "instance": "10.0.0.1:8080",
		}}
		if kind != "" {
			row.Metric["kind"] = kind
		}
		for offset := -30; offset <= 20; offset += 5 {
			value, ok := values[offset]
			if !ok {
				continue
			}
			stamp, err := json.Marshal(float64(restored.Add(time.Duration(offset)*time.Second).UnixNano()) / 1e9)
			if err != nil {
				t.Fatal(err)
			}
			number, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			row.Values = append(row.Values, []json.RawMessage{stamp, number})
		}
		return row
	}
	body := alAdmissionHistoryBodyForTest(t, []alAdmissionSeries{
		// The leader's counter steps once after the restore, at +5s.
		series(alViewReadMetric, "manager-a", "", map[int]string{-30: "3", -10: "4", -5: "5", 0: "5", 5: "6", 10: "6", 20: "6"}),
		series(alViewReadMetric, "manager-b", "", map[int]string{-10: "0", 0: "0", 10: "0"}),
		series(alViewListDurationMetric+"_count", "manager-a", "PtahMigration", map[int]string{0: "7", 10: "8"}),
		series(alViewListDurationMetric+"_sum", "manager-a", "PtahMigration", map[int]string{0: "0.5", 10: "0.75"}),
	})
	lines, err := alViewReadRecovery(body, "manager-a", restored, restored.Add(20*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		`pod=manager-a role=leader kind="": -10.0s=4(+1) -5.0s=5(+1) +0.0s=5 +5.0s=6(+1) +10.0s=6 +20.0s=6`,
		`pod=manager-b role=follower kind="": -10.0s=0 +0.0s=0 +10.0s=0`,
		`kind="PtahMigration": +0.0s=7 +10.0s=8(+1)`,
		`+0.0s=0.5 +10.0s=0.75(+0.25)`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("history lacks %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "10.0.0.1") || strings.Contains(joined, "-30.0s") {
		t.Errorf("history names an instance or a scrape older than two intervals:\n%s", joined)
	}
	if len(lines) != 4 {
		t.Errorf("got %d series lines, want 4:\n%s", len(lines), joined)
	}
}

func TestAlViewReadRecoveryRefusesAnEmptyOrForeignSnapshot(t *testing.T) {
	t.Parallel()
	restored := time.Now().UTC()
	for name, body := range map[string][]byte{
		"empty":   alAdmissionHistoryBodyForTest(t, nil),
		"foreign": alAdmissionHistoryBodyForTest(t, []alAdmissionSeries{{Metric: map[string]string{"__name__": "up", "job": alScrapeJob}}}),
	} {
		if lines, err := alViewReadRecovery(body, "manager-a", restored, restored); err == nil {
			t.Errorf("%s snapshot produced %v", name, fmt.Sprint(lines))
		}
	}
}
