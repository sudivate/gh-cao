package simulator

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"
)

func historyJobSample(t *testing.T) (queue, setup, teardown []float64, nonSuccess int) {
	t.Helper()
	scenario := Scenario{Seed: 42, History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-12-01T00:00:00Z"}}
	for repo := range 8 {
		for offset := range 1000 {
			run := scenario.HistoricalRun(repo, offset)
			if run.Conclusion == nil || run.cancelledBeforeAgent() {
				continue
			}
			times := historyAgentSessionTiming(run, scenario.Seed)
			window := historyAgentJobTimes(run, scenario.Seed, times)
			if replay := historyAgentJobTimes(run, scenario.Seed, times); replay != window {
				t.Fatalf("job window did not replay: %+v vs %+v", window, replay)
			}
			start := run.startedAt().UTC().Truncate(time.Second)
			if window.created.Before(start) || window.started.Before(window.created) || window.started.After(times.start) ||
				window.completed.Before(times.end) || window.completed.After(times.completion) ||
				(!times.issue.IsZero() && !window.completed.Before(times.issue)) {
				t.Fatalf("job window %+v does not wrap session %+v of run %d", window, times, run.ID)
			}
			if *run.Conclusion != "success" {
				nonSuccess++
				if !window.completed.Equal(times.end) {
					t.Fatalf("a %s run must end its job with its session", *run.Conclusion)
				}
				continue
			}
			queue = append(queue, window.started.Sub(window.created).Seconds())
			setup = append(setup, times.start.Sub(window.started).Seconds())
			teardown = append(teardown, window.completed.Sub(times.end).Seconds())
		}
	}
	return queue, setup, teardown, nonSuccess
}

func TestHistoryAgentJobWindowMatchesFittedQuantiles(t *testing.T) {
	queue, setup, teardown, nonSuccess := historyJobSample(t)
	if len(queue) < 3000 || nonSuccess == 0 {
		t.Fatalf("sample too small: %d successful, %d other", len(queue), nonSuccess)
	}
	quantile := func(xs []float64, p float64) float64 {
		slices.Sort(xs)
		return xs[int(p*float64(len(xs)-1))]
	}
	// Whole-second timestamps blur sub-second differences, so compare in
	// seconds with a floor of one second.
	check := func(name string, xs []float64, p50, p95 float64) {
		for _, want := range []struct{ p, seconds float64 }{{0.5, p50}, {0.95, p95}} {
			got := quantile(xs, want.p)
			if math.Abs(got-want.seconds) > math.Max(0.15*want.seconds, 1.5) {
				t.Errorf("%s p%.0f = %.1fs, want %.1fs ±15%%", name, want.p*100, got, want.seconds)
			}
		}
	}
	check("queue", queue, 6.3, 19)
	check("setup", setup, 81.7, 100)
	check("teardown", teardown, 14.6, 18.2)

	// Issue delivery must not squeeze the teardown of the agent job.
	if short := countBelow(teardown, 8); short > len(teardown)/50 {
		t.Errorf("%d of %d teardowns are below 8s", short, len(teardown))
	}

	// The shared runner-load latent makes slow queues coincide with slow setup.
	var sumX, sumY, sumXY, sumXX, sumYY float64
	for i := range queue {
		x, y := queue[i], setup[i]
		sumX, sumY, sumXY, sumXX, sumYY = sumX+x, sumY+y, sumXY+x*y, sumXX+x*x, sumYY+y*y
	}
	n := float64(len(queue))
	if r := (n*sumXY - sumX*sumY) / math.Sqrt((n*sumXX-sumX*sumX)*(n*sumYY-sumY*sumY)); r < 0.1 {
		t.Errorf("queue and setup are uncorrelated: r=%.2f", r)
	}
}

func TestHistoryAgentJobWindowSeedsDiffer(t *testing.T) {
	scenario := Scenario{Seed: 42, History: &History{Days: 1, RunsPerDay: 50, AsOf: "2026-12-01T00:00:00Z"}}
	run := scenario.HistoricalRun(0, 3)
	run.Conclusion = new("success")
	times := historyAgentSessionTiming(run, scenario.Seed)
	if times.start.IsZero() {
		t.Fatal("no session timing")
	}
	a := historyAgentJobTimes(run, 1, times)
	b := historyAgentJobTimes(run, 2, times)
	if a == b {
		t.Fatal("job window ignored the scenario seed")
	}
}

func TestHistoryAttemptJobsReportsJobWindow(t *testing.T) {
	scenario := Scenario{Name: "job-window", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 64, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	checked := 0
	for id := 1; id <= 64; id++ {
		run := scenario.HistoricalRun(0, id-1)
		if run.Conclusion == nil || *run.Conclusion != "success" {
			continue
		}
		path := "/api/v3/repos/simulator/repo-00001/actions/runs/" + strconv.Itoa(id) + "/attempts/1/jobs"
		response := requestHistoryJobs(t, api, "GET", path, "", 200)
		var body struct {
			Jobs []struct {
				Created   time.Time `json:"created_at"`
				Started   time.Time `json:"started_at"`
				Completed time.Time `json:"completed_at"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Jobs) != 1 {
			t.Fatalf("invalid jobs: %v %s", err, response.Body)
		}
		job := body.Jobs[0]
		if job.Created.Before(run.CreatedAt.Truncate(time.Second)) || !job.Started.After(job.Created.Add(-time.Nanosecond)) ||
			job.Completed.Sub(job.Started) < time.Minute || job.Completed.After(historyRunUpdatedAt(run, scenario.Seed)) {
			t.Fatalf("implausible job window for run %d: %+v", id, job)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no successful run checked")
	}
}

func countBelow(xs []float64, limit float64) (count int) {
	for _, x := range xs {
		if x < limit {
			count++
		}
	}
	return count
}
