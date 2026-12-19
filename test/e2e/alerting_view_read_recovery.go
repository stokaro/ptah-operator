package e2e

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const alViewListDurationMetric = "ptah_operator_unresolved_view_list_duration_seconds"

// alViewReadRecoveryMetrics are the series a failed resolution wait reads
// back: the failure counter, and the count and sum of the leader's List
// durations. A List that fails after the grant returned moves the counter. A
// List that succeeds moves the count and sum without moving the counter.
func alViewReadRecoveryMetrics() []string {
	return []string{alViewReadMetric, alViewListDurationMetric + "_count", alViewListDurationMetric + "_sum"}
}

// alViewReadRecovery renders, for every manager series, the samples from two
// scrapes before the grant was restored through the end of the wait. Offsets
// are seconds from the restore, so a negative offset is a scrape before it. A
// value is followed by its step from the previous sample, which separates
// "Lists kept failing" (counter steps at a positive offset) from "the window
// was draining" (no step after the restore). The Pod label names the manager;
// the scrape instance is left out.
func alViewReadRecovery(body []byte, leader string, restored, through time.Time) ([]string, error) {
	groups, err := alSplitHistorySnapshot(body, alScrapeJob, alViewReadRecoveryMetrics())
	if err != nil {
		return nil, err
	}
	type line struct{ key, text string }
	var lines []line
	for _, metric := range alViewReadRecoveryMetrics() {
		series, err := alAdmissionNativeMatrix(groups[metric])
		if err != nil {
			return nil, err
		}
		for _, item := range series {
			pod, kind := item.Metric["pod"], item.Metric["kind"]
			role := "follower"
			if pod == leader {
				role = "leader"
			}
			var points []string
			previous := math.NaN()
			for _, raw := range item.Values {
				var timestamp float64
				var number string
				if len(raw) != 2 || json.Unmarshal(raw[0], &timestamp) != nil || json.Unmarshal(raw[1], &number) != nil {
					return nil, fmt.Errorf("%s has an unreadable sample", metric)
				}
				value, err := strconv.ParseFloat(number, 64)
				if err != nil {
					return nil, fmt.Errorf("%s has an unreadable value: %w", metric, err)
				}
				seconds, fraction := math.Modf(timestamp)
				at := time.Unix(int64(seconds), int64(math.Round(fraction*float64(time.Second)))).UTC()
				step := value - previous
				previous = value
				if at.Before(restored.Add(-2*alScrapeInterval)) || at.After(through) {
					continue
				}
				point := fmt.Sprintf("%+.1fs=%s", at.Sub(restored).Seconds(), number)
				if !math.IsNaN(step) && step != 0 {
					point += fmt.Sprintf("(%+g)", step)
				}
				points = append(points, point)
			}
			lines = append(lines, line{
				key:  metric + "/" + pod + "/" + kind,
				text: fmt.Sprintf("%s pod=%s role=%s kind=%q: %s", metric, pod, role, kind, strings.Join(points, " ")),
			})
		}
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("the snapshot holds no manager series")
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].key < lines[j].key })
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.text
	}
	return out, nil
}
