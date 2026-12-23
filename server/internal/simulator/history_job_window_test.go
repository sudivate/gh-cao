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

func historyJobWindowSample(n int) (queue, setup, teardown []float64) {
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	times := historySessionTiming{start: base.Add(10 * time.Minute), end: base.Add(15 * time.Minute), completion: base.Add(25 * time.Minute)}
	for id := int64(1); id <= int64(n); id++ {
		run := HistoricalRun{ID: id, Attempt: 1, CreatedAt: base, Status: "completed", Conclusion: new("success")}
		window := historyPlanAgentJobWindow(run, 42, times)
		queue = append(queue, window.started.Sub(window.created).Seconds())
		setup = append(setup, times.start.Sub(window.started).Seconds())
		teardown = append(teardown, window.completed.Sub(times.end).Seconds())
	}
	return queue, setup, teardown
}

func historySampleQuantile(values []float64, rank float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return sorted[int(rank*float64(len(sorted)-1))]
}

func TestHistoryAgentJobWindowDeterministic(t *testing.T) {
	a1, b1, c1 := historyJobWindowSample(64)
	a2, b2, c2 := historyJobWindowSample(64)
	if !slices.Equal(a1, a2) || !slices.Equal(b1, b2) || !slices.Equal(c1, c2) {
		t.Fatal("job window must be reproducible for a fixed seed")
	}
	run := HistoricalRun{ID: 7, Attempt: 1, Status: "completed", Conclusion: new("success")}
	times := historySessionTiming{start: time.Unix(1000, 0), end: time.Unix(1300, 0), completion: time.Unix(1700, 0)}
	if historyPlanAgentJobWindow(run, 42, times) == historyPlanAgentJobWindow(run, 43, times) {
		t.Fatal("job window must depend on the scenario seed")
	}
}

// The fitted tables are bounded empirical quantiles, so a large sample must
// reproduce their p50 and p95 (within 15% plus the whole-second timestamp
// resolution) and the runner-speed correlation between the three components.
func TestHistoryAgentJobWindowMatchesFit(t *testing.T) {
	queue, setup, teardown := historyJobWindowSample(20000)
	for _, check := range []struct {
		name   string
		sample []float64
		table  [7]int
	}{
		{"queue", queue, historyJobQueueMillis},
		{"setup", setup, historyJobSetupMillis},
		{"teardown", teardown, historyJobTeardownMillis},
	} {
		for _, rank := range []float64{0.5, 0.95} {
			want := float64(historyClockQuantile(rank, check.table)) / 1000
			got := historySampleQuantile(check.sample, rank)
			t.Logf("%s p%.0f: simulated %.1fs, fitted %.1fs", check.name, rank*100, got, want)
			if math.Abs(got-want) > 0.15*want+1 {
				t.Errorf("%s p%.0f = %.1fs, want %.1fs within 15%%", check.name, rank*100, got, want)
			}
		}
	}
	ranks := func(values []float64) []float64 {
		index := make([]int, len(values))
		for i := range index {
			index[i] = i
		}
		slices.SortStableFunc(index, func(a, b int) int {
			switch {
			case values[a] < values[b]:
				return -1
			case values[a] > values[b]:
				return 1
			}
			return 0
		})
		out := make([]float64, len(values))
		for rank, i := range index {
			out[i] = float64(rank)
		}
		return out
	}
	correlation := func(a, b []float64) float64 {
		ra, rb := ranks(a), ranks(b)
		n := float64(len(a))
		var sum float64
		for i := range ra {
			d := ra[i] - rb[i]
			sum += d * d
		}
		return 1 - 6*sum/(n*(n*n-1))
	}
	if rho := correlation(setup, teardown); rho < 0.4 || rho > 0.75 {
		t.Errorf("setup/teardown rank correlation = %.2f, want about 0.58", rho)
	}
}

func TestHistoryAgentJobWindowClampsToRun(t *testing.T) {
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	run := HistoricalRun{ID: 3, Attempt: 1, CreatedAt: base, Status: "completed", Conclusion: new("failure")}
	// A non-success attempt has no lead before the session and ends with it.
	times := historySessionTiming{start: base, end: base.Add(90 * time.Second), completion: base.Add(90*time.Second + 400*time.Millisecond)}
	window := historyPlanAgentJobWindow(run, 42, times)
	if window.created.Before(base) || window.started.Before(base) || window.completed.Before(times.end) || window.completed.After(times.completion) {
		t.Fatalf("job window escaped the run: %+v", window)
	}
}

func TestHistoryAttemptJobsWindowWrapsSession(t *testing.T) {
	scenario := Scenario{Name: "job-window", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 200, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var durations []float64
	for id := range 200 {
		path := fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", repositoryName(0), id+1)
		var page struct {
			Jobs []struct {
				Status      string  `json:"status"`
				Conclusion  *string `json:"conclusion"`
				CreatedAt   string  `json:"created_at"`
				StartedAt   string  `json:"started_at"`
				CompletedAt *string `json:"completed_at"`
			} `json:"jobs"`
		}
		response := requestHistoryJobs(t, api, http.MethodGet, "/api/v3"+path, "", http.StatusOK)
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Jobs) != 1 {
			t.Fatalf("invalid job page: %v %s", err, response.Body)
		}
		job := page.Jobs[0]
		run := scenario.HistoricalRun(0, id)
		created, _ := time.Parse(time.RFC3339, job.CreatedAt)
		started, _ := time.Parse(time.RFC3339, job.StartedAt)
		if started.Before(created) || created.Before(run.CreatedAt.Truncate(time.Second)) {
			t.Fatalf("run %d: job starts before its queue or run: %+v", run.ID, job)
		}
		if run.Conclusion == nil {
			if job.CompletedAt != nil {
				t.Fatalf("run %d: in-progress job must not report completed_at", run.ID)
			}
			continue
		}
		if job.CompletedAt == nil {
			t.Fatalf("run %d: completed job lacks completed_at", run.ID)
		}
		completed, err := time.Parse(time.RFC3339Nano, *job.CompletedAt)
		_, times, _ := buildHistorySession("", run, scenario.Seed, false)
		if err != nil || completed.Before(times.end) || completed.After(historyRunUpdatedAt(run, scenario.Seed)) || completed.Before(started) {
			t.Fatalf("run %d: job window does not wrap the session: %+v end=%v err=%v", run.ID, job, times.end, err)
		}
		if *run.Conclusion == "success" {
			durations = append(durations, completed.Sub(started).Seconds())
		}
	}
	if len(durations) < 50 {
		t.Fatalf("too few successful runs: %d", len(durations))
	}
	if p50 := historySampleQuantile(durations, 0.5); p50 < 100 {
		t.Fatalf("agent job duration p50 = %.0fs; it must cover setup, session and teardown", p50)
	}
}
