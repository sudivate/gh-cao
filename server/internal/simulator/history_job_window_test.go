package simulator

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"testing"
	"time"
)

func jobWindowScenario(runs int) Scenario {
	return Scenario{Name: "job-window", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: runs, AsOf: "2026-10-01T12:00:00Z"}}
}

func TestHistoryAgentJobWindowIsDeterministicAndOrdered(t *testing.T) {
	scenario := jobWindowScenario(400)
	for offset := range 400 {
		run := scenario.HistoricalRun(0, offset)
		if run.Conclusion == nil {
			continue
		}
		first, second := historyAgentJobWindow(run, scenario.Seed), historyAgentJobWindow(run, scenario.Seed)
		if first != second {
			t.Fatalf("run %d window is not deterministic: %+v vs %+v", run.ID, first, second)
		}
		_, times, _ := buildHistorySession("", run, scenario.Seed, false)
		if first.created.Before(run.startedAt()) || first.started.Before(first.created) ||
			first.started.After(times.start) || first.completed.Before(times.end) || first.completed.After(times.completion) {
			t.Fatalf("run %d window %+v escapes run %v..%v / session %v..%v", run.ID, first, run.startedAt(), times.completion, times.start, times.end)
		}
	}
	if other := historyAgentJobWindow(scenario.HistoricalRun(0, 0), 43); other == historyAgentJobWindow(scenario.HistoricalRun(0, 0), 42) {
		t.Fatal("a different seed must change the window")
	}
}

func TestHistoryAgentJobWindowMatchesFittedQuantiles(t *testing.T) {
	const runs = 6000
	scenario := jobWindowScenario(runs)
	var queue, setup, teardown []float64
	for offset := range runs {
		run := scenario.HistoricalRun(0, offset)
		if run.Conclusion == nil || *run.Conclusion != "success" {
			continue
		}
		_, times, _ := buildHistorySession("", run, scenario.Seed, false)
		window := historyAgentJobWindow(run, scenario.Seed)
		queue = append(queue, window.started.Sub(window.created).Seconds())
		setup = append(setup, times.start.Sub(window.started).Seconds())
		teardown = append(teardown, window.completed.Sub(times.end).Seconds())
	}
	if len(queue) < 1000 {
		t.Fatalf("too few successful runs: %d", len(queue))
	}
	// The shared runner-load latent makes the stages positively correlated.
	if c := pearson(setup, teardown); c < 0.08 || c > 0.3 {
		t.Fatalf("setup/teardown correlation %.3f, want the shared runner-load effect (~0.18)", c)
	}
	for _, check := range []struct {
		name         string
		sample       []float64
		table        [7]int
		p50Tolerance float64
		p95Tolerance float64
	}{
		// The short queue is dominated by 1 s quantization on the real side.
		{"queue", queue, historyJobQueueMillis, 0.15, 0.15},
		{"setup", setup, historyJobSetupMillis, 0.15, 0.15},
		{"teardown", teardown, historyJobTeardownMillis, 0.15, 0.15},
	} {
		slices.Sort(check.sample)
		for _, rank := range []struct {
			p         float64
			tolerance float64
		}{{0.5, check.p50Tolerance}, {0.95, check.p95Tolerance}} {
			got := check.sample[int(rank.p*float64(len(check.sample)))]
			want := float64(historyClockQuantile(rank.p, check.table)) / 1000
			t.Logf("%s p%.0f: simulated %.1fs, fitted %.1fs (n=%d)", check.name, rank.p*100, got, want, len(check.sample))
			if math.Abs(got-want)/want > rank.tolerance {
				t.Errorf("%s p%.0f = %.1fs, want %.1fs +/-%.0f%%", check.name, rank.p*100, got, want, rank.tolerance*100)
			}
		}
	}
}

func pearson(a, b []float64) float64 {
	n := float64(min(len(a), len(b)))
	var sa, sb, saa, sbb, sab float64
	for i := range int(n) {
		sa, sb, saa, sbb, sab = sa+a[i], sb+b[i], saa+a[i]*a[i], sbb+b[i]*b[i], sab+a[i]*b[i]
	}
	return (n*sab - sa*sb) / math.Sqrt((n*saa-sa*sa)*(n*sbb-sb*sb))
}

func TestHistoryAttemptJobsExposeAgentWindow(t *testing.T) {
	scenario := jobWindowScenario(40)
	api := newHistoryJobsAPI(t, scenario)
	var wide int
	for offset := range 40 {
		run := scenario.HistoricalRun(0, offset)
		path := fmt.Sprintf("/repos/simulator/repo-00001/actions/runs/%d/attempts/1/jobs", run.ID)
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var page struct {
			Jobs []struct {
				Created   string  `json:"created_at"`
				Started   string  `json:"started_at"`
				Completed *string `json:"completed_at"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Jobs) != 1 || page.Jobs[0].Completed == nil {
			t.Fatalf("invalid job page: %s (%v)", response.Body, err)
		}
		created, _ := time.Parse(time.RFC3339, page.Jobs[0].Created)
		started, _ := time.Parse(time.RFC3339, page.Jobs[0].Started)
		completed, _ := time.Parse(time.RFC3339, *page.Jobs[0].Completed)
		if started.Before(created) || completed.Before(started) {
			t.Fatalf("job timestamps out of order: %+v", page.Jobs[0])
		}
		if completed.Sub(started) > time.Minute {
			wide++
		}
	}
	if wide == 0 {
		t.Fatal("the agent job must span its root session, not a zero-width window")
	}
}
