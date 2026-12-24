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

func TestHistoryAgentJobWindowMatchesFittedQuantiles(t *testing.T) {
	scenario := Scenario{Seed: 42, History: &History{Days: 10, RunsPerDay: 200, AsOf: "2026-12-01T00:00:00Z"}}
	var queue, setup, teardown, wall []float64
	var other int
	for repo := range 3 {
		for offset := range 2000 {
			run := scenario.HistoricalRun(repo, offset)
			if run.Conclusion == nil || *run.Conclusion != "success" {
				other++
				continue
			}
			window := historyAgentJobWindow(run, scenario.Seed)
			_, times, _ := buildHistorySession("", run, scenario.Seed, false)
			if window != historyAgentJobWindow(run, scenario.Seed) {
				t.Fatalf("run %d window did not replay", run.ID)
			}
			// The job contains the root session and the run contains the job.
			if window.created.Before(run.startedAt()) || window.started.Before(window.created) ||
				window.started.After(times.start) || window.completed.Before(times.end) ||
				window.completed.After(historyRunUpdatedAt(run, scenario.Seed)) {
				t.Fatalf("run %d job window %+v does not wrap session %+v", run.ID, window, times)
			}
			queue = append(queue, window.started.Sub(window.created).Seconds())
			setup = append(setup, times.start.Sub(window.started).Seconds())
			teardown = append(teardown, window.completed.Sub(times.end).Seconds())
			wall = append(wall, window.completed.Sub(window.started).Seconds())
		}
	}
	if len(queue) < 2000 || other == 0 {
		t.Fatalf("sample too small: %d successful, %d other", len(queue), other)
	}
	check := func(label string, sample []float64, table [7]int) {
		t.Helper()
		slices.Sort(sample)
		for _, rank := range []float64{0.5, 0.95} {
			got := sample[int(rank*float64(len(sample)-1))]
			want := float64(historyClockQuantile(rank, table)) / 1000
			if math.Abs(got-want)/want > 0.15 {
				t.Errorf("%s p%.0f = %.1fs, want %.1fs +-15%%", label, rank*100, got, want)
			}
		}
	}
	check("queue", queue, historyJobQueueMillis)
	check("setup", setup, historyJobSetupMillis)
	check("teardown", teardown, historyJobTeardownMillis)
	// Real Copilot agent job wall includes the session; the window alone is
	// never shorter than the three fitted lower bounds.
	if wall[0] < 70 {
		t.Errorf("shortest job wall %.1fs lacks setup and teardown", wall[0])
	}
}

func TestHistoryAgentJobWindowNonSuccessEndsWithRun(t *testing.T) {
	scenario := Scenario{Seed: 7, History: &History{Days: 5, RunsPerDay: 200, AsOf: "2026-12-01T00:00:00Z"}}
	var failures, pending int
	for offset := range 1000 {
		run := scenario.HistoricalRun(0, offset)
		window := historyAgentJobWindow(run, scenario.Seed)
		switch {
		case run.Conclusion == nil:
			pending++
			if !window.created.Equal(run.startedAt()) || !window.started.Equal(window.created) || !window.completed.Equal(window.created) {
				t.Fatalf("run %d without a session has window %+v", run.ID, window)
			}
		case *run.Conclusion != "success":
			failures++
			if window.completed.After(historyRunUpdatedAt(run, scenario.Seed)) || window.created.Before(run.startedAt()) {
				t.Fatalf("run %d window %+v escapes its run", run.ID, window)
			}
		}
	}
	if failures == 0 {
		t.Fatalf("no non-success runs sampled (%d pending)", pending)
	}
}

func TestHistoryAgentJobWindowSeedChangesDraws(t *testing.T) {
	scenario := Scenario{Seed: 1, History: &History{Days: 1, RunsPerDay: 50, AsOf: "2026-12-01T00:00:00Z"}}
	var differing int
	for offset := range 50 {
		run := scenario.HistoricalRun(0, offset)
		if run.Conclusion == nil || *run.Conclusion != "success" {
			continue
		}
		a, b := historyAgentJobWindow(run, 1), historyAgentJobWindow(run, 2)
		if a != b {
			differing++
		}
	}
	if differing == 0 {
		t.Fatal("seed does not influence the job window")
	}
}

func TestHistoryAttemptJobsListWindowAroundSession(t *testing.T) {
	scenario := Scenario{Name: "job-window", Seed: 42, Repositories: 1, History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var wrapped int
	for id := 1; id <= 32; id++ {
		path := fmt.Sprintf("/api/v3/repos/simulator/repo-00001/actions/runs/%d/attempts/1", id)
		var job struct {
			Jobs []struct {
				CreatedAt   time.Time `json:"created_at"`
				StartedAt   time.Time `json:"started_at"`
				CompletedAt time.Time `json:"completed_at"`
			} `json:"jobs"`
		}
		var run struct {
			CreatedAt time.Time `json:"created_at"`
			UpdatedAt time.Time `json:"updated_at"`
		}
		if err := json.Unmarshal(requestHistoryJobs(t, api, http.MethodGet, path+"/jobs", "", http.StatusOK).Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK).Body.Bytes(), &run); err != nil {
			t.Fatal(err)
		}
		if len(job.Jobs) != 1 {
			continue
		}
		j := job.Jobs[0]
		if j.CreatedAt.Before(run.CreatedAt.Truncate(time.Second)) || j.StartedAt.Before(j.CreatedAt) || j.CompletedAt.Before(j.StartedAt) ||
			j.CompletedAt.After(run.UpdatedAt.Add(time.Second)) {
			t.Fatalf("run %d job %+v escapes run %+v", id, j, run)
		}
		if j.CompletedAt.Sub(j.StartedAt) > 60*time.Second {
			wrapped++
		}
	}
	if wrapped == 0 {
		t.Fatal("no job listing carries a setup and session window")
	}
}
