package simulator

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestHistoryAgentJobWindowIsDeterministicAndContained(t *testing.T) {
	scenario := Scenario{Name: "job-window", Seed: 7, Repositories: 1,
		History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-10-01T12:00:00Z"}}
	var compressed, successes int
	for i := range 1000 {
		run := scenario.HistoricalRun(0, i)
		window, err := historyAgentJobWindow(run, scenario.Seed)
		again, _ := historyAgentJobWindow(run, scenario.Seed)
		if err != nil || window != again {
			t.Fatalf("run %d: window is not reproducible: %+v %+v %v", run.ID, window, again, err)
		}
		if run.Conclusion == nil {
			if window.created != window.completed {
				t.Fatalf("run %d: unfinished run must keep a zero-width job: %+v", run.ID, window)
			}
			continue
		}
		_, times, _ := buildHistorySession("", run, scenario.Seed, false)
		if window.created.Before(run.startedAt()) || window.started.Before(window.created) || times.start.Before(window.started) ||
			window.completed.Before(times.end) || window.completed.After(historyRunUpdatedAt(run, scenario.Seed)) {
			t.Fatalf("run %d: job window %+v does not enclose session %+v inside run", run.ID, window, times)
		}
		if !times.issue.IsZero() && !window.completed.Before(times.issue) {
			t.Fatalf("run %d: job completes after its issue was published", run.ID)
		}
		if *run.Conclusion == "success" {
			successes++
			if window.created.Equal(run.startedAt()) {
				compressed++
			}
		}
	}
	if successes < 500 || compressed*10 > successes {
		t.Fatalf("too many successful windows compressed to the run start: %d of %d", compressed, successes)
	}
	other := scenario
	other.Seed = 8
	differs := false
	for i := range 20 {
		run := scenario.HistoricalRun(0, i)
		a, _ := historyAgentJobWindow(run, scenario.Seed)
		b, _ := historyAgentJobWindow(other.HistoricalRun(0, i), other.Seed)
		differs = differs || a != b
	}
	if !differs {
		t.Fatal("job windows do not depend on the scenario seed")
	}
}

func TestHistoryAgentJobWindowMatchesFittedQuantiles(t *testing.T) {
	scenario := Scenario{Name: "job-window-fit", Seed: 42, Repositories: 1,
		History: &History{Days: 30, RunsPerDay: 400, AsOf: "2026-10-01T12:00:00Z"}}
	var queue, setup, teardown []float64
	for i := range 12000 {
		run := scenario.HistoricalRun(0, i)
		if run.Conclusion == nil || *run.Conclusion != "success" {
			continue
		}
		window, err := historyAgentJobWindow(run, scenario.Seed)
		if err != nil {
			t.Fatal(err)
		}
		_, times, _ := buildHistorySession("", run, scenario.Seed, false)
		// Compressed windows (run start or issue bound) are a minority that
		// the fitted tables do not describe.
		clamped := window.completed.Equal(times.completion) || (!times.issue.IsZero() && window.completed.Equal(times.issue.Add(-time.Millisecond)))
		if window.created.Equal(run.startedAt()) || window.started.Equal(run.startedAt()) || clamped {
			continue
		}
		queue = append(queue, window.started.Sub(window.created).Seconds())
		setup = append(setup, times.start.Sub(window.started).Seconds())
		teardown = append(teardown, window.completed.Sub(times.end).Seconds())
	}
	if len(queue) < 5000 {
		t.Fatalf("too few successful windows: %d", len(queue))
	}
	check := func(name string, values []float64, knots [7]int, rank float64, tol float64) {
		slices.Sort(values)
		got := values[int(rank*float64(len(values)-1))]
		want := float64(historyClockQuantile(rank, knots)) / 1000
		// Whole-second job timestamps add up to 1 s of resolution error.
		if diff := got - want; diff < -tol*want-1 || diff > tol*want+1 {
			t.Errorf("%s p%.0f: got %.1fs, want %.1fs within %.0f%%", name, rank*100, got, want, tol*100)
		}
		t.Logf("%s p%.0f: got %.1fs want %.1fs (n=%d)", name, rank*100, got, want, len(values))
	}
	for _, rank := range []float64{0.5, 0.95} {
		check("queue", queue, historyJobQueueKnots, rank, 0.15)
		check("setup", setup, historyJobSetupKnots, rank, 0.15)
		check("teardown", teardown, historyJobTeardownKnots, rank, 0.15)
	}
}

func TestHistoryAttemptJobsServeWindow(t *testing.T) {
	scenario := Scenario{Name: "attempt-jobs-window", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	for _, id := range []string{"1", "2", "3", "4", "5", "6", "7", "8"} {
		response := requestHistoryJobs(t, api, http.MethodGet, "/api/v3/repos/simulator/repo-00001/actions/runs/"+id+"/attempts/1/jobs", "", http.StatusOK)
		var raw struct {
			Jobs []struct {
				Created   time.Time `json:"created_at"`
				Started   time.Time `json:"started_at"`
				Completed time.Time `json:"completed_at"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil || len(raw.Jobs) != 1 {
			t.Fatalf("run %s: invalid jobs: %v %s", id, err, response.Body)
		}
		job := raw.Jobs[0]
		if job.Started.Before(job.Created) || job.Completed.Before(job.Started) {
			t.Fatalf("run %s: job timestamps are out of order: %+v", id, job)
		}
	}
}
