package metrics

import (
	"strconv"
	"strings"
	"testing"
)

// Samples of a gauge beyond MaxSeries are dropped and counted in
// metrics_series_dropped_total, like new series of counters and histograms.
func TestGaugeFuncSeriesLimitIsCounted(t *testing.T) {
	r := New()
	r.NewGaugeFunc("app_g", "g", []string{"v"}, func() []Sample {
		out := make([]Sample, MaxSeries+7)
		for i := range out {
			out[i] = Sample{Values: []string{strconv.Itoa(i)}, Value: 1}
		}
		return out
	})
	got := render(t, r)
	if n := strings.Count(got, "\napp_g{"); n != MaxSeries {
		t.Errorf("gauge samples = %d, want %d", n, MaxSeries)
	}
	if !strings.Contains(got, "metrics_series_dropped_total 7\n") {
		t.Errorf("dropped samples not counted:\n%s", got[strings.LastIndex(got, "metrics_series_dropped_total"):])
	}
}
