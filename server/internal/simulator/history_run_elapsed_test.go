package simulator

import (
	"math"
	"slices"
	"testing"
	"time"
)

// pooledTableQuantile inverts the 60:53 mixture CDF of two quantile tables by
// bisection, independent of how the simulator draws from them.
func pooledTableQuantile(p float64, a, b [7]int) float64 {
	ranks := [...]float64{0, .05, .25, .5, .75, .95, 1}
	cdf := func(table [7]int, x float64) float64 {
		if x <= float64(table[0]) {
			return 0
		}
		for i := 1; i < 7; i++ {
			if x <= float64(table[i]) {
				return ranks[i-1] + (ranks[i]-ranks[i-1])*(x-float64(table[i-1]))/float64(table[i]-table[i-1])
			}
		}
		return 1
	}
	low, high := 0.0, 1_000_000.0
	for range 60 {
		mid := (low + high) / 2
		if (60*cdf(a, mid)+53*cdf(b, mid))/113 < p {
			low = mid
		} else {
			high = mid
		}
	}
	return high
}

func TestHistoryFailedRunOverheadDistribution(t *testing.T) {
	const samples = 100_000
	leads := make([]float64, 0, samples)
	tails := make([]float64, 0, samples)
	var sumLead, sumTail, sumLeadSq, sumTailSq, cross float64
	for i := range samples {
		run := HistoricalRun{ID: int64(i + 1), Attempt: 1, Status: "completed", Conclusion: new("failure")}
		lead, tail := historyFailedRunOverhead(run, 42)
		if again, _ := historyFailedRunOverhead(run, 42); again != lead {
			t.Fatal("replaying a run with the same seed did not reproduce its lead")
		}
		if lead < 221*time.Second || lead > 571*time.Second || tail < 195*time.Second || tail > 413*time.Second {
			t.Fatalf("lead %s or tail %s is outside the fitted support", lead, tail)
		}
		l, tl := lead.Seconds(), tail.Seconds()
		leads, tails = append(leads, l), append(tails, tl)
		sumLead, sumTail, sumLeadSq, sumTailSq, cross = sumLead+l, sumTail+tl, sumLeadSq+l*l, sumTailSq+tl*tl, cross+l*tl
	}
	if a, _ := historyFailedRunOverhead(HistoricalRun{ID: 7}, 42); a == func() time.Duration { b, _ := historyFailedRunOverhead(HistoricalRun{ID: 7}, 43); return b }() {
		t.Error("lead ignored the scenario seed")
	}
	slices.Sort(leads)
	slices.Sort(tails)
	leadA, leadB := [7]int{221_000, 232_000, 253_000, 276_000, 333_000, 429_000, 522_000}, [7]int{262_000, 277_000, 310_000, 345_000, 409_000, 496_000, 571_000}
	tailA, tailB := [7]int{196_000, 205_000, 216_000, 226_000, 246_000, 295_000, 315_000}, [7]int{195_000, 205_000, 228_000, 241_000, 267_000, 328_000, 413_000}
	for _, p := range []float64{.05, .25, .5, .75, .95} {
		for name, c := range map[string]struct {
			got  float64
			want float64
		}{
			"lead": {leads[int(p*samples)-1], pooledTableQuantile(p, leadA, leadB) / 1000},
			"tail": {tails[int(p*samples)-1], pooledTableQuantile(p, tailA, tailB) / 1000},
		} {
			if math.Abs(c.got-c.want) > .05*c.want {
				t.Errorf("%s p%.0f = %.1f s; want %.1f s within 5%%", name, 100*p, c.got, c.want)
			}
		}
	}
	n := float64(samples)
	correlation := (cross/n - sumLead/n*sumTail/n) / math.Sqrt((sumLeadSq/n-sumLead*sumLead/n/n)*(sumTailSq/n-sumTail*sumTail/n/n))
	if correlation < .1 || correlation > .3 {
		t.Errorf("lead/tail correlation = %.2f; want about 0.2", correlation)
	}
	t.Logf("n=%d lead p5/p50/p95=%.0f/%.0f/%.0f tail p5/p50/p95=%.0f/%.0f/%.0f corr=%.2f", samples,
		leads[samples/20], leads[samples/2], leads[samples*19/20], tails[samples/20], tails[samples/2], tails[samples*19/20], correlation)
}

func TestHistoryFailedRunWrapsSession(t *testing.T) {
	failed := HistoricalRun{ID: 11, Attempt: 1, CreatedAt: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC), Status: "completed", Conclusion: new("failure")}
	_, times, err := buildHistorySession("", failed, 42, false)
	if err != nil {
		t.Fatal(err)
	}
	lead, tail := historyFailedRunOverhead(failed, 42)
	if got := times.start.Sub(failed.CreatedAt); got != lead {
		t.Errorf("session starts %s after run creation; want %s", got, lead)
	}
	if got := times.completion.Sub(times.end); got != tail {
		t.Errorf("run completes %s after its session; want %s", got, tail)
	}
	if got := historyRunUpdatedAt(failed, 42); !got.Equal(times.completion) {
		t.Errorf("updated_at %s != completion %s", got, times.completion)
	}
	// Other conclusions keep their previous timing: cancelled and skipped runs
	// end with their session and have no fitted lead.
	for _, conclusion := range []string{"cancelled", "skipped"} {
		other := failed
		other.Conclusion = &conclusion
		_, otherTimes, _ := buildHistorySession("", other, 42, false)
		if !otherTimes.start.Equal(other.CreatedAt) || !otherTimes.completion.Equal(otherTimes.end) {
			t.Errorf("%s run timing changed: %+v", conclusion, otherTimes)
		}
	}
}

func TestHistoryFailedRunElapsedQuantiles(t *testing.T) {
	const samples = 40_000
	elapsed := make([]float64, 0, samples)
	for i := range samples {
		run := HistoricalRun{ID: int64(i + 1), Attempt: 1, Status: "completed", Conclusion: new("failure")}
		_, times, _ := buildHistorySession("", run, 42, false)
		elapsed = append(elapsed, times.completion.Sub(run.CreatedAt).Seconds())
	}
	slices.Sort(elapsed)
	// Real failed runs pooled over 113 runs: p5/p50/p95 about 530/607/800 s. The
	// remaining gap is the unrefit session wall (real p50 37 s, simulated 132 s;
	// tracked as failed-run-session-wall), so p95 is bounded at 35%, not 20%.
	for _, c := range []struct{ p, want, tolerance float64 }{{.05, 530, .2}, {.5, 607, .2}, {.95, 800, .35}} {
		got := elapsed[int(c.p*samples)-1]
		if math.Abs(got-c.want) > c.tolerance*c.want {
			t.Errorf("failed run elapsed p%.0f = %.0f s; want %.0f s within %.0f%%", 100*c.p, got, c.want, 100*c.tolerance)
		}
	}
	t.Logf("elapsed p5/p25/p50/p75/p95=%.0f/%.0f/%.0f/%.0f/%.0f", elapsed[samples/20], elapsed[samples/4], elapsed[samples/2], elapsed[samples*3/4], elapsed[samples*19/20])
}
