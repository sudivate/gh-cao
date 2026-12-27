package simulator

import (
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"
)

func historyJobStepsScenario(runsPerDay int) Scenario {
	s := Scenario{Name: "job-steps", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: runsPerDay, AsOf: "2026-12-20T00:00:00Z"}}
	s.defaults()
	return s
}

func historyJobStepsQuantile(values []float64, rank float64) float64 {
	slices.Sort(values)
	return values[int(rank*float64(len(values)-1))]
}

func requireHistoryJobWithin(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.15*want {
		t.Errorf("%s = %.2f, want %.2f within 15%%", name, got, want)
	}
}

func TestHistoryAgentJobStepsAreDeterministicAndOrdered(t *testing.T) {
	s := historyJobStepsScenario(64)
	checked, seedSensitive := 0, 0
	for i := range 64 {
		run := s.HistoricalRun(0, i)
		if !historyModelsJobSteps(run) {
			continue
		}
		_, times, err := buildHistorySession("", run, s.Seed, false)
		if err != nil {
			t.Fatal(err)
		}
		window := historyAgentJob(run, s.Seed, times)
		if again := historyAgentJob(run, s.Seed, times); !slices.Equal(window.steps, again.steps) || !window.created.Equal(again.created) {
			t.Fatalf("run %d: window is not deterministic", run.ID)
		}
		if other := historyAgentJob(run, s.Seed+1, times); !slices.Equal(window.steps, other.steps) {
			seedSensitive++
		}
		if window.created.Before(run.startedAt()) || window.created.After(window.started) || window.started.After(window.executeStart) ||
			window.executeStart.After(window.executeEnd) || window.executeEnd.After(window.completed) || window.completed.After(times.completion) {
			t.Fatalf("run %d: job window is not ordered inside the run: %+v completion %v", run.ID, window, times.completion)
		}
		if !window.executeEnd.Equal(times.end) {
			t.Fatalf("run %d: Execute step must end with the root session", run.ID)
		}
		previous := time.Time{}
		for j, step := range window.steps {
			started, err1 := time.Parse(time.RFC3339, step.StartedAt)
			completed, err2 := time.Parse(time.RFC3339, step.CompletedAt)
			if err1 != nil || err2 != nil || completed.Before(started) || started.Before(previous) || step.Status != "completed" {
				t.Fatalf("run %d step %d %+v is not a sequential completed step", run.ID, j, step)
			}
			previous = completed
			wantConclusion := "success"
			if step.Name == historyExecuteStepName && *run.Conclusion != "success" {
				wantConclusion = "failure"
			}
			if step.Conclusion != wantConclusion {
				t.Fatalf("run %d: step %q concluded %q, want %q", run.ID, step.Name, step.Conclusion, wantConclusion)
			}
		}
		checked++
	}
	if checked < 20 || seedSensitive < checked/2 {
		t.Fatalf("only %d runs checked, %d depended on the seed", checked, seedSensitive)
	}
}

func TestHistoryAgentJobStepNumbering(t *testing.T) {
	s := historyJobStepsScenario(8)
	run := s.HistoricalRun(0, 0)
	for i := 0; !historyModelsJobSteps(run) || *run.Conclusion != "success"; i++ {
		run = s.HistoricalRun(0, i)
	}
	_, times, _ := buildHistorySession("", run, s.Seed, false)
	steps := historyAgentJob(run, s.Seed, times).steps
	if len(steps) != 57 || steps[0].Name != "Set up job" || steps[0].Number != 1 || steps[len(steps)-1].Name != "Complete job" {
		t.Fatalf("unexpected step inventory: %d steps", len(steps))
	}
	numbers := map[string]int{}
	for _, step := range steps {
		numbers[step.Name] = step.Number
	}
	// 53 main steps: Complete job is 2N+1 and a post step of main step k is 2N+2-k.
	if numbers["Upload agent artifacts"] != 53 || numbers["Complete job"] != 107 ||
		numbers["Post Checkout actions folder"] != 106 || numbers["Post Setup Scripts"] != 105 ||
		numbers["Post Checkout repository (gh-aw default)"] != 102 {
		t.Fatalf("unexpected step numbers: %v", numbers)
	}
}

func TestHistoryAgentJobListingServesSteps(t *testing.T) {
	scenario := historyJobStepsScenario(32)
	api := newHistoryJobsAPI(t, scenario)
	seen := map[string]int{}
	for i := range 32 {
		run := scenario.HistoricalRun(0, i)
		path := "/api/v3/repos/simulator/repo-00001/actions/runs/" + strconv.FormatInt(run.ID, 10) + "/attempts/1/jobs"
		body := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK).Body.Bytes()
		var listing struct {
			Jobs []struct {
				CreatedAt   string           `json:"created_at"`
				StartedAt   string           `json:"started_at"`
				CompletedAt string           `json:"completed_at"`
				Steps       []historyJobStep `json:"steps"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(body, &listing); err != nil {
			t.Fatal(err)
		}
		job := listing.Jobs[0]
		if job.Steps == nil {
			t.Fatalf("run %d: steps must be an array, not null", run.ID)
		}
		key := "none"
		if run.Conclusion != nil {
			key = *run.Conclusion
		}
		if historyModelsJobSteps(run) {
			if len(job.Steps) != 57 || job.Steps[0].StartedAt != job.StartedAt || job.CreatedAt > job.StartedAt || job.Steps[56].CompletedAt > job.CompletedAt {
				t.Fatalf("run %d: invalid job window %+v", run.ID, job)
			}
		} else if len(job.Steps) != 0 {
			t.Fatalf("run %d (%s): unexpected steps", run.ID, key)
		}
		seen[key]++
	}
	if seen["success"] == 0 || seen["failure"] == 0 || seen["skipped"] == 0 {
		t.Fatalf("scenario lacks conclusions: %v", seen)
	}
}

// Fitted targets (seconds): setup steps p50 78 / p95 98; teardown steps plus tail
// p50 14 / p95 20 (real post-Execute p50 12, p95 18 incl. the last step); queue p50 6.3 / p95 19.
func TestHistoryAgentJobWindowMatchesFit(t *testing.T) {
	s := historyJobStepsScenario(4000)
	var queue, setup, teardown []float64
	for i := range 4000 {
		run := s.HistoricalRun(0, i)
		if run.Conclusion == nil || *run.Conclusion != "success" {
			continue
		}
		_, times, _ := buildHistorySession("", run, s.Seed, false)
		window := historyAgentJob(run, s.Seed, times)
		// Skip the few runs with too little slack: they compress by design.
		if window.created.Sub(run.startedAt()) < 0 || times.completion.Sub(window.completed) < 0 {
			t.Fatalf("run %d escapes the run window", run.ID)
		}
		queue = append(queue, window.started.Sub(window.created).Seconds())
		setup = append(setup, window.executeStart.Sub(window.started).Seconds())
		teardown = append(teardown, window.completed.Sub(window.executeEnd).Seconds())
	}
	if len(queue) < 1500 {
		t.Fatalf("only %d successful runs", len(queue))
	}
	requireHistoryJobWithin(t, "queue p50", historyJobStepsQuantile(queue, 0.5), 6.3)
	requireHistoryJobWithin(t, "queue p95", historyJobStepsQuantile(queue, 0.95), 19)
	requireHistoryJobWithin(t, "setup p50", historyJobStepsQuantile(setup, 0.5), 78)
	requireHistoryJobWithin(t, "setup p95", historyJobStepsQuantile(setup, 0.95), 98)
	requireHistoryJobWithin(t, "teardown p50", historyJobStepsQuantile(teardown, 0.5), 14)
	requireHistoryJobWithin(t, "teardown p95", historyJobStepsQuantile(teardown, 0.95), 20)
}
