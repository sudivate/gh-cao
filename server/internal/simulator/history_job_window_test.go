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

func quantileOf(values []float64, q float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return sorted[int(math.Round(q*float64(len(sorted)-1)))]
}

func TestHistoryJobDurationsMatchFittedQuantiles(t *testing.T) {
	scenario := Scenario{Seed: 42, History: &History{Days: 30, RunsPerDay: 400, AsOf: "2026-12-01T00:00:00Z"}}
	var queue, setup, teardown []float64
	var ranksQ, ranksS []float64
	for offset := range 12000 {
		run := scenario.HistoricalRun(0, offset)
		q, s, d := historyJobDurations(run, scenario.Seed)
		if again, _, _ := historyJobDurations(run, scenario.Seed); again != q {
			t.Fatal("job durations must replay for a fixed seed")
		}
		queue, setup, teardown = append(queue, q.Seconds()), append(setup, s.Seconds()), append(teardown, d.Seconds())
		ranksQ, ranksS = append(ranksQ, q.Seconds()), append(ranksS, s.Seconds())
	}
	// Fitted table quantiles in seconds at p50 and p95.
	for name, check := range map[string]struct {
		values   []float64
		p50, p95 float64
	}{
		"queue":    {queue, 6.3, 19},
		"setup":    {setup, 81.7, 100},
		"teardown": {teardown, 14.6, 18.2},
	} {
		for q, want := range map[float64]float64{0.5: check.p50, 0.95: check.p95} {
			if got := quantileOf(check.values, q); math.Abs(got-want) > 0.15*want {
				t.Errorf("%s p%.0f = %.1fs, want %.1fs within 15%%", name, q*100, got, want)
			}
		}
	}
	// Queue and setup share a runner-load latent: positively correlated.
	if rho := pearson(ranksQ, ranksS); rho < 0.15 || rho > 0.6 {
		t.Errorf("queue/setup correlation = %.2f, want a moderate positive value", rho)
	}
	if rho := pearson(queue, teardown); math.Abs(rho) > 0.1 {
		t.Errorf("queue/teardown correlation = %.2f, want independent draws", rho)
	}
}

func pearson(x, y []float64) float64 {
	var sx, sy, sxy, sxx, syy, n float64
	for i := range x {
		sx, sy, sxy, sxx, syy, n = sx+x[i], sy+y[i], sxy+x[i]*y[i], sxx+x[i]*x[i], syy+y[i]*y[i], n+1
	}
	return (n*sxy - sx*sy) / math.Sqrt((n*sxx-sx*sx)*(n*syy-sy*sy))
}

func TestHistoryAgentJobWindowWrapsTheSession(t *testing.T) {
	scenario := Scenario{Seed: 42, History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-12-01T00:00:00Z"}}
	var walls, queues, setups, teardowns []float64
	var successes, compressed int
	for offset := range 1000 {
		run := scenario.HistoricalRun(0, offset)
		window := historyAgentJobWindow(run, scenario.Seed)
		if window != historyAgentJobWindow(run, scenario.Seed) {
			t.Fatal("job window must replay for a fixed seed")
		}
		updated := historyRunUpdatedAt(run, scenario.Seed)
		if window.created.Before(run.startedAt().Truncate(time.Second)) || window.started.Before(window.created) ||
			window.completed.Before(window.started) || window.completed.After(updated) {
			t.Fatalf("run %d: job window %+v escapes run [%v, %v]", run.ID, window, run.startedAt(), updated)
		}
		if run.Conclusion == nil {
			if !window.completed.Equal(window.created) {
				t.Fatalf("run %d: a run without a session has a zero-duration job: %+v", run.ID, window)
			}
			continue
		}
		_, times, _ := buildHistorySession("", run, scenario.Seed, false)
		if window.completed.After(times.end.Add(21*time.Second)) || window.started.After(times.start) {
			t.Fatalf("run %d: job window %+v does not wrap session %v..%v", run.ID, window, times.start, times.end)
		}
		if *run.Conclusion != "success" {
			continue
		}
		successes++
		_, s, _ := historyJobDurations(run, scenario.Seed)
		if got := times.start.Sub(window.started); got < s-time.Second || got > s+time.Second {
			compressed++
			continue
		}
		queues, setups = append(queues, window.started.Sub(window.created).Seconds()), append(setups, times.start.Sub(window.started).Seconds())
		teardowns = append(teardowns, window.completed.Sub(times.end).Seconds())
		walls = append(walls, window.completed.Sub(window.started).Seconds())
	}
	if successes < 300 || float64(compressed) > 0.1*float64(successes) {
		t.Fatalf("successful runs %d, window compressed on %d", successes, compressed)
	}
	if p50 := quantileOf(queues, 0.5); p50 < 4 || p50 > 8.5 {
		t.Errorf("queue p50 = %.1fs, want about 6s", p50)
	}
	if p50 := quantileOf(setups, 0.5); p50 < 70 || p50 > 94 {
		t.Errorf("setup p50 = %.1fs, want about 82s", p50)
	}
	if p50 := quantileOf(walls, 0.5); p50 < 60 {
		t.Errorf("job wall p50 = %.1fs; the job must wrap the session", p50)
	}
	t.Logf("success n=%d compressed=%d queue p50/p95 %.0f/%.0f setup %.0f/%.0f teardown %.0f/%.0f wall p50/p95 %.0f/%.0f", successes, compressed,
		quantileOf(queues, 0.5), quantileOf(queues, 0.95), quantileOf(setups, 0.5), quantileOf(setups, 0.95),
		quantileOf(teardowns, 0.5), quantileOf(teardowns, 0.95), quantileOf(walls, 0.5), quantileOf(walls, 0.95))
}

func TestHistoryAttemptJobsCarryTheJobWindow(t *testing.T) {
	scenario := Scenario{Name: "job-window", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var withWindow int
	for offset := range 32 {
		run := scenario.HistoricalRun(0, offset)
		path := "/api/v3/repos/simulator/repo-00001/actions/runs/" + strconv.FormatInt(run.ID, 10) + "/attempts/1/jobs"
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var raw struct {
			Jobs []map[string]any `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil || len(raw.Jobs) != 1 {
			t.Fatalf("jobs = %s, %v", response.Body, err)
		}
		job := raw.Jobs[0]
		parse := func(key string) time.Time {
			parsed, err := time.Parse(time.RFC3339, job[key].(string))
			if err != nil {
				t.Fatalf("%s: %v", key, err)
			}
			return parsed
		}
		created, started, completed := parse("created_at"), parse("started_at"), parse("completed_at")
		if started.Before(created) || completed.Before(started) {
			t.Fatalf("job times out of order: %v", job)
		}
		if started.After(created) && completed.Sub(started) > time.Minute {
			withWindow++
		}
	}
	if withWindow == 0 {
		t.Fatal("no job reported a queue before its start and a duration")
	}
}
