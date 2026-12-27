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

// roomyTiming leaves ample time on both sides of a 3-minute session so the
// drawn queue, setup and teardown durations are not scaled down.
func roomyTiming(run HistoricalRun) historySessionTiming {
	start := run.startedAt().Add(20 * time.Minute)
	end := start.Add(3 * time.Minute)
	return historySessionTiming{start: start, end: end, completion: end.Add(20 * time.Minute)}
}

func historyJobRun(id int64, conclusion string) HistoricalRun {
	return HistoricalRun{ID: id, Attempt: 1, CreatedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Status: "completed", Conclusion: &conclusion}
}

func historyJobQuantile(values []float64, q float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return sorted[int(q*float64(len(sorted)-1))]
}

func TestHistoryAgentJobTimelineDeterministic(t *testing.T) {
	run := historyJobRun(7, "success")
	first := historyAgentJobTimeline(run, 42, roomyTiming(run))
	if second := historyAgentJobTimeline(run, 42, roomyTiming(run)); !slices.Equal(first.Steps, second.Steps) || first.CreatedAt != second.CreatedAt || first.CompletedAt != second.CompletedAt {
		t.Fatal("timeline depends on call order")
	}
	if other := historyAgentJobTimeline(run, 43, roomyTiming(run)); slices.Equal(first.Steps, other.Steps) {
		t.Fatal("timeline ignores the seed")
	}
	if len(first.Steps) != len(historyJobSteps) {
		t.Fatalf("got %d steps", len(first.Steps))
	}
}

func TestHistoryAgentJobTimelineMatchesFittedQuantiles(t *testing.T) {
	const samples = 6000
	var queue, setup, teardown []float64
	for id := int64(1); id <= samples; id++ {
		run := historyJobRun(id, "success")
		timing := roomyTiming(run)
		timeline := historyAgentJobTimeline(run, 42, timing)
		execute := timeline.Steps[historyJobExecuteStep-1]
		if execute.Name != "Execute GitHub Copilot CLI" || execute.Conclusion != "success" {
			t.Fatalf("unexpected engine step %+v", execute)
		}
		queue = append(queue, timeline.StartedAt.Sub(timeline.CreatedAt).Seconds())
		setup = append(setup, execute.StartedAt.Sub(timeline.StartedAt).Seconds())
		teardown = append(teardown, timeline.CompletedAt.Sub(execute.CompletedAt).Seconds())
	}
	// Fitted p50 and p95 in seconds: queue from 91 agent jobs, setup (job start
	// to the engine step) and teardown (engine step end to job end; p50 12s and
	// p95 18s over the 33 step-level jobs). The
	// start-up lead of the engine step is excluded from setup, as in the data.
	for _, check := range []struct {
		name         string
		values       []float64
		p50, p95, ab float64
	}{
		{"queue", queue, 6.3, 19, 1.5},
		{"setup", setup, 81.7, 100, 1.5},
		{"teardown", teardown, 12, 18, 1.5},
	} {
		for i, want := range []float64{check.p50, check.p95} {
			got := historyJobQuantile(check.values, []float64{0.5, 0.95}[i])
			if math.Abs(got-want) > math.Max(0.15*want, check.ab) {
				t.Errorf("%s p%d = %.1fs, want %.1fs within 15%%", check.name, []int{50, 95}[i], got, want)
			}
		}
	}
	t.Logf("queue p5/50/95 %.1f/%.1f/%.1f setup %.1f/%.1f/%.1f teardown %.1f/%.1f/%.1f",
		historyJobQuantile(queue, .05), historyJobQuantile(queue, .5), historyJobQuantile(queue, .95),
		historyJobQuantile(setup, .05), historyJobQuantile(setup, .5), historyJobQuantile(setup, .95),
		historyJobQuantile(teardown, .05), historyJobQuantile(teardown, .5), historyJobQuantile(teardown, .95))
}

func TestHistoryAgentJobTimelineFitsInsideTheRun(t *testing.T) {
	scenario := Scenario{Name: "job-window", Seed: 9, Repositories: 1, History: &History{Days: 2, RunsPerDay: 200, AsOf: "2026-10-01T12:00:00Z"}}
	var modeled, compressed int
	for offset := range 400 {
		run := scenario.HistoricalRun(0, offset)
		if !historyJobWindowModeled(run) {
			continue
		}
		modeled++
		_, timing, _ := buildHistorySession("", run, scenario.Seed, false)
		timeline := historyAgentJobTimeline(run, scenario.Seed, timing)
		if timeline.CreatedAt.Before(run.startedAt().Truncate(time.Second)) || timeline.CompletedAt.After(timing.completion) ||
			timeline.StartedAt.Before(timeline.CreatedAt) || timeline.CompletedAt.Before(timeline.StartedAt) {
			t.Fatalf("run %d job leaves the run: %+v run %v..%v", run.ID, timeline, run.startedAt(), timing.completion)
		}
		previous := timeline.StartedAt
		for i, step := range timeline.Steps {
			if step.StartedAt.Before(previous) || step.CompletedAt.Before(step.StartedAt) {
				t.Fatalf("run %d step %d (%s) is out of order", run.ID, i, step.Name)
			}
			previous = step.CompletedAt
		}
		if timeline.CompletedAt.Before(previous) {
			t.Fatalf("run %d job ends before its last step", run.ID)
		}
		execute := timeline.Steps[historyJobExecuteStep-1]
		if !execute.CompletedAt.Equal(timing.end.Truncate(time.Second)) || execute.StartedAt.After(timing.start) {
			t.Fatalf("run %d engine step %v..%v does not wrap session %v..%v", run.ID, execute.StartedAt, execute.CompletedAt, timing.start, timing.end)
		}
		if execute.StartedAt.Equal(timeline.StartedAt) {
			compressed++
		}
	}
	if modeled < 100 || compressed == modeled {
		t.Fatalf("modeled=%d compressed=%d", modeled, compressed)
	}
}

func TestHistoryAttemptJobsListSteps(t *testing.T) {
	scenario := Scenario{Name: "attempt-job-steps", Seed: 42, Repositories: 1, History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var withSteps int
	for offset := range 32 {
		id := scenario.HistoricalRun(0, offset).ID
		path := "/api/v3/repos/simulator/repo-00001/actions/runs/" + strconv.FormatInt(id, 10) + "/attempts/1/jobs"
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var body struct {
			Jobs []struct {
				CreatedAt, StartedAt, CompletedAt string
				Steps                             []struct {
					Name   string `json:"name"`
					Number int    `json:"number"`
				} `json:"steps"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Jobs) != 1 || body.Jobs[0].Steps == nil {
			t.Fatalf("run %d: invalid jobs %s (%v)", id, response.Body, err)
		}
		if len(body.Jobs[0].Steps) > 0 {
			withSteps++
			last := body.Jobs[0].Steps[len(body.Jobs[0].Steps)-1]
			if last.Name != "Complete job" || last.Number != 2*historyJobMainSteps-3+len(historyJobSteps)-historyJobMainSteps {
				t.Fatalf("run %d: last step %+v", id, last)
			}
		}
	}
	if withSteps == 0 {
		t.Fatal("no job listed steps")
	}
}
