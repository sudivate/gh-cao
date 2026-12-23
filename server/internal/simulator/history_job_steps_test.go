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

func historyJobStepRun(id int64, conclusion string) HistoricalRun {
	created := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(id) * 7 * time.Minute)
	return HistoricalRun{ID: id, Attempt: 1, CreatedAt: created, Status: "completed", Conclusion: &conclusion}
}

func historyQuantiles(values []float64, ranks ...float64) []float64 {
	slices.Sort(values)
	out := make([]float64, len(ranks))
	for i, rank := range ranks {
		out[i] = values[int(rank*float64(len(values)-1)+0.5)]
	}
	return out
}

func TestHistoryAgentJobDeterministicAndOrdered(t *testing.T) {
	run := historyJobStepRun(11, "success")
	first, ok := historyAgentJobFor(run, 42)
	again, _ := historyAgentJobFor(run, 42)
	other, _ := historyAgentJobFor(run, 43)
	if !ok || len(first.steps) != len(historyAgentSteps) || first.steps[0].start != again.steps[0].start ||
		first.completed != again.completed || first.created == other.created && first.completed == other.completed {
		t.Fatalf("job must be reproducible per seed and vary across seeds: %v %v %v", first.created, again.created, other.created)
	}
	_, times, _ := buildHistorySession("", run, 42, false)
	execute := first.steps[historyExecuteStep]
	if execute.name != "Execute GitHub Copilot CLI" || execute.start.After(times.start) || execute.end.Before(times.end) {
		t.Fatalf("engine step must contain the root session: %+v session=%+v", execute, times)
	}
	if first.created.Before(run.startedAt()) || first.created.After(first.started) || first.started.After(first.steps[0].start) ||
		first.completed.Before(first.steps[len(first.steps)-1].end) || first.completed.After(times.completion) {
		t.Fatalf("job window is outside its run or steps: %+v", first)
	}
	for i := 1; i < len(first.steps); i++ {
		if !first.steps[i].start.Equal(first.steps[i-1].end) || first.steps[i].end.Before(first.steps[i].start) {
			t.Fatalf("steps must be contiguous: %d %+v %+v", i, first.steps[i-1], first.steps[i])
		}
	}
	main := len(historyAgentSteps) - historyPostSteps
	if first.steps[main-1].number != main || first.steps[main].number != 2*main-3 ||
		first.steps[len(first.steps)-1].name != "Complete job" {
		t.Fatalf("unexpected step numbering: %d %d", first.steps[main-1].number, first.steps[main].number)
	}
}

func TestHistoryAgentJobNonSuccess(t *testing.T) {
	failed := historyJobStepRun(5, "failure")
	job, ok := historyAgentJobFor(failed, 7)
	_, times, _ := buildHistorySession("", failed, 7, false)
	if !ok || job.created.Before(failed.startedAt()) || job.completed.After(times.completion) ||
		job.steps[historyExecuteStep].conclusion != "failure" || job.steps[0].conclusion != "success" {
		t.Fatalf("failed job must stay inside the run and mark the engine step: %+v", job)
	}
	for _, conclusion := range []string{"skipped"} {
		if _, ok := historyAgentJobFor(historyJobStepRun(5, conclusion), 7); ok {
			t.Fatalf("%s runs have no session and no steps", conclusion)
		}
	}
	if _, ok := historyAgentJobFor(HistoricalRun{ID: 5, Attempt: 1, Status: "completed"}, 7); ok {
		t.Fatal("a run without an outcome has no steps")
	}
}

// Real Copilot agent jobs, 2026-12-23 (n=33, 57 common steps; queue pooled
// n=133): quantiles in seconds at p5/p50/p95.
func TestHistoryAgentJobMatchesFittedQuantiles(t *testing.T) {
	const samples = 3000
	var queue, setup, teardown, setupSteps []float64
	for id := int64(1); id <= samples; id++ {
		run := historyJobStepRun(id, "success")
		job, ok := historyAgentJobFor(run, 20261223)
		if !ok {
			t.Fatal("success run must have a job")
		}
		queue = append(queue, job.started.Sub(job.created).Seconds())
		var sum time.Duration
		for _, step := range job.steps[:historyExecuteStep] {
			sum += step.end.Sub(step.start)
		}
		setupSteps = append(setupSteps, sum.Seconds())
		setup = append(setup, job.steps[historyExecuteStep].start.Sub(job.started).Seconds())
		teardown = append(teardown, job.completed.Sub(job.steps[historyExecuteStep].end).Seconds())
	}
	if correlation := historyCorrelation(queue, teardown); correlation < 0.2 {
		t.Fatalf("queue and teardown should share runner load, correlation %.2f", correlation)
	}
	for _, check := range []struct {
		name        string
		got         []float64
		p50, p95    float64
		slack       float64
		p5, p5Slack float64
	}{
		{"queue", queue, 6.3, 18.7, 1, 2, 1},
		{"setup steps", setupSteps, 80, 94, 3, 62, 4},
		{"setup window", setup, 81, 95, 3, 63, 4},
		{"teardown", teardown, 12, 18, 2, 9, 2},
	} {
		q := historyQuantiles(slices.Clone(check.got), 0.05, 0.5, 0.95)
		within := func(got, want, slack float64) bool { return math.Abs(got-want) <= math.Max(0.15*want, slack) }
		if !within(q[0], check.p5, check.p5Slack) || !within(q[1], check.p50, check.slack) || !within(q[2], check.p95, check.slack) {
			t.Errorf("%s p5/p50/p95 = %.1f/%.1f/%.1f, want %.1f/%.1f/%.1f", check.name, q[0], q[1], q[2], check.p5, check.p50, check.p95)
		}
	}
}

func historyCorrelation(a, b []float64) float64 {
	var ma, mb float64
	for i := range a {
		ma += a[i]
		mb += b[i]
	}
	ma, mb = ma/float64(len(a)), mb/float64(len(b))
	var cov, va, vb float64
	for i := range a {
		cov += (a[i] - ma) * (b[i] - mb)
		va += (a[i] - ma) * (a[i] - ma)
		vb += (b[i] - mb) * (b[i] - mb)
	}
	return cov / math.Sqrt(va*vb)
}

func TestHistoryAttemptJobsListSteps(t *testing.T) {
	scenario := Scenario{Name: "attempt-job-steps", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var withSteps int
	for id := 1; id <= 32; id++ {
		path := fmt.Sprintf("/api/v3/repos/simulator/repo-00001/actions/runs/%d/attempts/1/jobs", id)
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var body struct {
			Jobs []struct {
				Conclusion *string `json:"conclusion"`
				Created    string  `json:"created_at"`
				Started    string  `json:"started_at"`
				Completed  string  `json:"completed_at"`
				Steps      []struct {
					Name   string `json:"name"`
					Status string `json:"status"`
					Number int    `json:"number"`
				} `json:"steps"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Jobs) != 1 || body.Jobs[0].Steps == nil {
			t.Fatalf("run %d: invalid job listing: %v %s", id, err, response.Body)
		}
		job := body.Jobs[0]
		if len(job.Steps) == 0 {
			continue
		}
		withSteps++
		created, _ := time.Parse(time.RFC3339, job.Created)
		started, _ := time.Parse(time.RFC3339, job.Started)
		completed, _ := time.Parse(time.RFC3339, job.Completed)
		if len(job.Steps) != len(historyAgentSteps) || job.Steps[0].Name != "Set up job" || job.Steps[0].Status != "completed" ||
			created.After(started) || started.After(completed) {
			t.Fatalf("run %d: invalid job: %+v", id, job)
		}
	}
	if withSteps == 0 {
		t.Fatal("no run produced a step inventory")
	}
}
