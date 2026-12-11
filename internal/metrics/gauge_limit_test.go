package metrics

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A gauge function that returns more than MaxSeries samples writes only
// MaxSeries of them, and the samples it leaves out are counted in
// metrics_series_dropped_total, once per dropped sample and scrape.
func TestGaugeFuncSeriesLimitIsCounted(t *testing.T) {
	r := New()
	r.NewGaugeFunc("app_g", "g", []string{"v"}, func() []Sample {
		out := make([]Sample, MaxSeries+7)
		for i := range out {
			out[i] = Sample{Values: []string{strconv.Itoa(i)}, Value: 1}
		}
		return out
	})
	for scrape := 1; scrape <= 2; scrape++ {
		got := render(t, r)
		if n := strings.Count(got, "\napp_g{"); n != MaxSeries {
			t.Errorf("scrape %d: gauge samples = %d, want %d", scrape, n, MaxSeries)
		}
		want := fmt.Sprintf("metrics_series_dropped_total %d\n", 7*scrape)
		if !strings.Contains(got, want) {
			t.Errorf("scrape %d: want %q, got:\n%s", scrape, want, got[strings.LastIndex(got, "metrics_series_dropped_total"):])
		}
	}
}

// The samples are sorted before they are cut to MaxSeries, so the same
// samples are kept on every scrape, whatever order fn returns them in. The
// slice returned by fn is not changed.
func TestGaugeFuncLimitKeepsSameSamplesAndLeavesInputAlone(t *testing.T) {
	input := make([]Sample, MaxSeries+3)
	for i := range input {
		// reverse order: "9..." sorts after "1...", so an unsorted cut would
		// keep different samples
		input[i] = Sample{Values: []string{fmt.Sprintf("%05d", MaxSeries+2-i)}, Value: 1}
	}
	before := slices.Clone(input)
	r := New()
	r.NewGaugeFunc("app_g", "g", []string{"v"}, func() []Sample { return input })
	got := render(t, r)
	if !slices.EqualFunc(before, input, func(a, b Sample) bool { return a.Value == b.Value && slices.Equal(a.Values, b.Values) }) {
		t.Error("rendering changed the slice returned by the gauge function")
	}
	if !strings.Contains(got, `app_g{v="00000"} 1`) || strings.Contains(got, fmt.Sprintf(`app_g{v="%05d"} 1`, MaxSeries+2)) {
		t.Errorf("limit did not keep the first samples in label order:\n%s", got[:min(len(got), 400)])
	}
}

// Samples whose labels do not fit the metric are left out but not counted as
// dropped by the series limit.
func TestGaugeFuncWrongLabelCountNotCounted(t *testing.T) {
	r := New()
	r.NewGaugeFunc("app_g", "g", []string{"v"}, func() []Sample {
		return []Sample{{Values: []string{"a"}, Value: 1}, {Values: []string{"x", "y"}, Value: 1}}
	})
	got := render(t, r)
	if !strings.Contains(got, `app_g{v="a"} 1`) || strings.Contains(got, `v="x"`) {
		t.Errorf("unexpected samples:\n%s", got)
	}
	if !strings.Contains(got, "metrics_series_dropped_total 0\n") {
		t.Errorf("a sample with the wrong label count was counted as dropped:\n%s", got)
	}
}
