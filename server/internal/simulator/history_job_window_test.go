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

func historyJobWindowRun(id int64, conclusion string) HistoricalRun {
	run := HistoricalRun{ID: id, Attempt: 1, Status: "completed",
		CreatedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC).Add(time.Duration(id) * time.Hour)}
	if conclusion != "" {
		run.Conclusion = &conclusion
	}
	return run
}

func historyJobWindowFor(t *testing.T, run HistoricalRun, seed int64) (historyJobWindow, historySessionTiming) {
	t.Helper()
	_, times, err := buildHistorySession("", run, seed, false)
	if err != nil {
		t.Fatal(err)
	}
	return historyAgentJobWindow(run, seed, times), times
}

func historyQuantile(values []float64, q float64) float64 {
	slices.Sort(values)
	return values[int(q*float64(len(values)-1)+0.5)]
}

// The queue, setup and teardown of successful agent jobs must follow the
// fitted tables (100 real jobs) and keep their queue/setup correlation.
func TestHistoryAgentJobWindowMatchesFittedQuantiles(t *testing.T) {
	const n = 6000
	var queue, setup, teardown []float64
	for id := int64(1); id <= n; id++ {
		run := historyJobWindowRun(id, "success")
		window, times := historyJobWindowFor(t, run, 7)
		if times.start.Sub(run.startedAt()) < 2*time.Minute { // compressed to the run lifetime
			continue
		}
		queue = append(queue, window.started.Sub(window.created).Seconds())
		setup = append(setup, times.start.Sub(window.started).Seconds())
		teardown = append(teardown, window.completed.Sub(times.end).Seconds())
	}
	for _, check := range []struct {
		name          string
		got           []float64
		p50, p95, tol float64
	}{
		{"queue", queue, 6.3, 19, 0.15},
		{"setup", setup, 81.7, 100, 0.15},
		{"teardown", teardown, 14.6, 18.2, 0.15},
	} {
		t.Logf("%s n=%d p5/p50/p95 = %.0f/%.0f/%.0fs", check.name, len(check.got), historyQuantile(slices.Clone(check.got), 0.05),
			historyQuantile(slices.Clone(check.got), 0.5), historyQuantile(slices.Clone(check.got), 0.95))
		for q, want := range map[float64]float64{0.5: check.p50, 0.95: check.p95} {
			if got := historyQuantile(slices.Clone(check.got), q); math.Abs(got-want)/want > check.tol {
				t.Errorf("%s p%.0f = %.1fs, want %.1fs within %.0f%%", check.name, q*100, got, want, check.tol*100)
			}
		}
	}
	mean := func(v []float64) float64 {
		var sum float64
		for _, x := range v {
			sum += x
		}
		return sum / float64(len(v))
	}
	mq, ms := mean(queue), mean(setup)
	var cov, vq, vs float64
	for i := range queue {
		cov += (queue[i] - mq) * (setup[i] - ms)
		vq += (queue[i] - mq) * (queue[i] - mq)
		vs += (setup[i] - ms) * (setup[i] - ms)
	}
	if corr := cov / math.Sqrt(vq*vs); corr < 0.25 || corr > 0.6 {
		t.Errorf("queue/setup correlation %.2f, want ~0.43", corr)
	}
}

func TestHistoryAgentJobWindowIsDeterministicAndBounded(t *testing.T) {
	for _, conclusion := range []string{"success", "failure", "cancelled"} {
		for id := int64(1); id <= 300; id++ {
			run := historyJobWindowRun(id, conclusion)
			first, times := historyJobWindowFor(t, run, 11)
			second, _ := historyJobWindowFor(t, run, 11)
			if first != second {
				t.Fatalf("%s %d: window depends on more than seed and identity", conclusion, id)
			}
			if first.created.Before(run.startedAt()) || first.started.Before(first.created) || times.start.Before(first.started) ||
				first.completed.Before(times.end) || first.completed.After(times.completion) {
				t.Fatalf("%s %d: job %+v escapes run %v..%v or session %+v", conclusion, id, first, run.startedAt(), times.completion, times)
			}
			if !times.issue.IsZero() && first.completed.After(times.issue) {
				t.Fatalf("%s %d: job completed after safe-output delivery", conclusion, id)
			}
			if conclusion != "success" && !first.completed.Equal(times.end) {
				t.Fatalf("%s %d: runs that fail with their session keep no teardown", conclusion, id)
			}
		}
	}
	other, _ := historyJobWindowFor(t, historyJobWindowRun(5, "success"), 11)
	changed, _ := historyJobWindowFor(t, historyJobWindowRun(5, "success"), 12)
	if other == changed {
		t.Error("window ignored the scenario seed")
	}
	running := historyJobWindowRun(9, "")
	running.Status = "in_progress"
	if window, _ := historyJobWindowFor(t, running, 11); window.created != running.startedAt() || window.completed != running.startedAt() {
		t.Errorf("a run without a session must keep a single instant: %+v", window)
	}
}

func TestHistoryAttemptJobsWrapTheSession(t *testing.T) {
	scenario := Scenario{Name: "attempt-job-window", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 64, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	wrapped := 0
	for id := 1; id <= 64; id++ {
		run := scenario.HistoricalRun(0, id-1)
		if run.Conclusion == nil || *run.Conclusion != "success" {
			continue
		}
		path := "/api/v3/repos/simulator/repo-00001/actions/runs/" + strconv.Itoa(id) + "/attempts/1/jobs"
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var listing struct {
			Jobs []struct {
				Created   time.Time `json:"created_at"`
				Started   time.Time `json:"started_at"`
				Completed time.Time `json:"completed_at"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &listing); err != nil || len(listing.Jobs) != 1 {
			t.Fatalf("run %d: invalid listing %v: %s", id, err, response.Body)
		}
		job := listing.Jobs[0]
		if job.Created.Before(run.CreatedAt.Truncate(time.Second)) || job.Started.Before(job.Created) || job.Completed.Before(job.Started) {
			t.Fatalf("run %d: non-monotonic job window %+v for run created %v", id, job, run.CreatedAt)
		}
		if job.Started.After(job.Created) && job.Completed.Sub(job.Started) > time.Minute {
			wrapped++
		}
	}
	if wrapped == 0 {
		t.Fatal("no successful agent job wraps a session")
	}
}
