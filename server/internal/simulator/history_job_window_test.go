package simulator

import (
	"math"
	"slices"
	"testing"
	"time"
)

func historyJobQuantile(values []float64, q float64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[int(q*float64(len(sorted)-1))]
}

func TestHistoryAgentJobPhasesMatchFittedQuantiles(t *testing.T) {
	var queue, setup, teardown []float64
	for id := range 6000 {
		q, s, d := historyJobPhases(HistoricalRun{ID: int64(id + 1)}, 7)
		queue, setup, teardown = append(queue, q.Seconds()), append(setup, s.Seconds()), append(teardown, d.Seconds())
	}
	for name, check := range map[string]struct {
		values []float64
		table  [7]int
	}{"queue": {queue, historyJobQueueMillis}, "setup": {setup, historyJobSetupMillis}, "teardown": {teardown, historyJobTeardownMillis}} {
		for _, rank := range []float64{0.5, 0.95} {
			want := float64(historyClockQuantile(rank, check.table)) / 1000
			got := historyJobQuantile(check.values, rank)
			if got < want*0.85 || got > want*1.15 {
				t.Errorf("%s p%.0f = %.1fs, want %.1fs +/-15%%", name, rank*100, got, want)
			}
		}
	}
	// Shared runner load keeps setup and teardown positively correlated.
	if corr := historyJobCorrelation(setup, teardown); corr < 0.1 || corr > 0.4 {
		t.Errorf("setup/teardown correlation %.2f outside fitted 0.15-0.25", corr)
	}
}

func historyJobCorrelation(a, b []float64) float64 {
	var ma, mb float64
	for i := range a {
		ma, mb = ma+a[i], mb+b[i]
	}
	ma, mb = ma/float64(len(a)), mb/float64(len(b))
	var cov, va, vb float64
	for i := range a {
		cov, va, vb = cov+(a[i]-ma)*(b[i]-mb), va+(a[i]-ma)*(a[i]-ma), vb+(b[i]-mb)*(b[i]-mb)
	}
	return cov / (math.Sqrt(va) * math.Sqrt(vb))
}

func TestHistoryAgentJobWindowIsDeterministicAndBounded(t *testing.T) {
	scenario := Scenario{Name: "job-window", Seed: 42, Repositories: 1,
		History: &History{Days: 3, RunsPerDay: 80, AsOf: "2026-10-01T12:00:00Z"}}
	scenario.defaults()
	var queue, wall []float64
	windowed := 0
	for index := range 240 {
		run := scenario.HistoricalRun(0, index)
		if run.Conclusion == nil {
			continue
		}
		window := historyAgentJobWindow(run, scenario.Seed)
		if again := historyAgentJobWindow(run, scenario.Seed); again != window {
			t.Fatalf("run %d window changed for a fixed seed: %+v != %+v", run.ID, window, again)
		}
		if window.created.Before(run.startedAt().Truncate(time.Second)) || window.started.Before(window.created) ||
			window.completed.Before(window.started) || window.completed.After(historyRunUpdatedAt(run, scenario.Seed)) {
			t.Fatalf("run %d job window escapes its run: %+v run=%v updated=%v", run.ID, window, run.startedAt(), historyRunUpdatedAt(run, scenario.Seed))
		}
		if *run.Conclusion != "success" {
			continue
		}
		windowed++
		queue = append(queue, window.started.Sub(window.created).Seconds())
		wall = append(wall, window.completed.Sub(window.started).Seconds())
	}
	if windowed < 100 {
		t.Fatalf("only %d successful runs in the sample", windowed)
	}
	// Setup, session and teardown make a job much longer than the former
	// zero-length window, and the scheduler wait stays in the fitted range.
	if got := historyJobQuantile(wall, 0.5); got < 120 {
		t.Errorf("job duration p50 %.0fs, want at least setup plus teardown", got)
	}
	if got := historyJobQuantile(queue, 0.95); got < 5 || got > 30 {
		t.Errorf("queue p95 %.0fs outside fitted range", got)
	}
	q1, s1, d1 := historyJobPhases(HistoricalRun{ID: 9}, 1)
	q2, s2, d2 := historyJobPhases(HistoricalRun{ID: 9}, 2)
	if q1 == q2 && s1 == s2 && d1 == d2 {
		t.Error("phase draws ignore the scenario seed")
	}
}
