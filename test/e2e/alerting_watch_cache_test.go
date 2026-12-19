package e2e

import (
	"strings"
	"testing"
)

const watchCacheHeader = "# HELP apiserver_watch_cache_consistent_read_total Counter for consistent reads from cache.\n" +
	"# TYPE apiserver_watch_cache_consistent_read_total counter\n"

func TestAlWatchCacheStepsNameTheFallbackOfTheOperatorGroup(t *testing.T) {
	t.Parallel()
	before := watchCacheHeader +
		`apiserver_watch_cache_consistent_read_total{fallback="false",group="operator.ptah.run",resource="ptahschemas",success="true"} 40` + "\n" +
		`apiserver_watch_cache_consistent_read_total{fallback="true",group="operator.ptah.run",resource="ptahschemas",success="true"} 2` + "\n" +
		`apiserver_watch_cache_consistent_read_total{fallback="true",group="",resource="pods",success="true"} 7` + "\n"
	after := watchCacheHeader +
		`apiserver_watch_cache_consistent_read_total{fallback="false",group="operator.ptah.run",resource="ptahschemas",success="true"} 43` + "\n" +
		`apiserver_watch_cache_consistent_read_total{fallback="true",group="operator.ptah.run",resource="ptahschemas",success="true"} 5` + "\n" +
		`apiserver_watch_cache_consistent_read_total{fallback="true",group="operator.ptah.run",resource="ptahmigrations",success="true"} 1` + "\n" +
		`apiserver_watch_cache_consistent_read_total{fallback="true",group="",resource="pods",success="true"} 99` + "\n"
	lines, err := alWatchCacheSteps([]byte(before), []byte(after))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		`resource=ptahschemas success=true fallback=true: 2 -> 5 (+3)`,
		`resource=ptahschemas success=true fallback=false: 40 -> 43 (+3)`,
		`resource=ptahmigrations success=true fallback=true: 0 -> 1 (+1)`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("steps lack %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "pods") {
		t.Errorf("a series of another group is in the report:\n%s", joined)
	}
	if len(lines) != 3 {
		t.Errorf("got %d lines, want 3:\n%s", len(lines), joined)
	}
}

func TestAlWatchCacheStepsReportAnAbsentMetricAsNoSeries(t *testing.T) {
	t.Parallel()
	lines, err := alWatchCacheSteps([]byte("up 1\n"), []byte("up 1\n"))
	if err != nil || len(lines) != 0 {
		t.Errorf("got %v, %v; want no lines and no error", lines, err)
	}
}

func TestAlWatchCacheStepsRefuseUnreadableText(t *testing.T) {
	t.Parallel()
	valid := watchCacheHeader + `apiserver_watch_cache_consistent_read_total{group="operator.ptah.run",resource="ptahschemas",success="true",fallback="true"} 1` + "\n"
	for name, c := range map[string]struct{ before, after string }{
		"start is not an exposition": {"<html>not metrics</html>", valid},
		"end is not an exposition":   {valid, "apiserver_watch_cache_consistent_read_total{group= 1\n"},
		"metric is not a counter":    {valid, "# TYPE apiserver_watch_cache_consistent_read_total gauge\napiserver_watch_cache_consistent_read_total{group=\"operator.ptah.run\"} 1\n"},
	} {
		t.Run(name, func(t *testing.T) {
			lines, err := alWatchCacheSteps([]byte(c.before), []byte(c.after))
			if err == nil {
				t.Errorf("got lines %v and no error", lines)
			}
		})
	}
}
