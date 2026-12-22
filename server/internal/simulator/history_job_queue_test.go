package simulator

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"
)

func TestHistoryJobQueueDelayIsDeterministic(t *testing.T) {
	scenario := Scenario{Name: "job-queue", Seed: 42, Repositories: 1, History: &History{Days: 1, RunsPerDay: 64, AsOf: "2026-10-01T12:00:00Z"}}
	scenario.defaults()
	for offset := range 64 {
		run := scenario.HistoricalRun(0, offset)
		first := historyJobQueueDelay(run, scenario.Seed)
		if again := historyJobQueueDelay(run, scenario.Seed); first != again || first < 2*time.Second || first > 22*time.Second || first%time.Second != 0 {
			t.Fatalf("run %d queue %v is not stable, whole-second and within the fitted support", run.ID, first)
		}
	}
	run := scenario.HistoricalRun(0, 3)
	other := historyJobQueueDelay(run, scenario.Seed+1)
	same := 0
	for seed := range int64(32) {
		if historyJobQueueDelay(run, seed) == other {
			same++
		}
	}
	if same == 32 {
		t.Fatal("queue delay ignored the scenario seed")
	}
}

// TestHistoryJobQueueDelayMatchesFit compares a large sample with the observed
// agent-job queue quantiles (55 jobs, 2026-12-22): p5/p50/p95 of 2/6/15.5s.
func TestHistoryJobQueueDelayMatchesFit(t *testing.T) {
	scenario := Scenario{Name: "job-queue-fit", Seed: 7, Repositories: 1, History: &History{Days: 1, RunsPerDay: 20_000, AsOf: "2026-10-01T12:00:00Z"}}
	scenario.defaults()
	seconds := make([]float64, 0, 20_000)
	for offset := range 20_000 {
		seconds = append(seconds, historyJobQueueDelay(scenario.HistoricalRun(0, offset), scenario.Seed).Seconds())
	}
	slices.Sort(seconds)
	quantile := func(rank float64) float64 { return seconds[int(rank*float64(len(seconds)-1))] }
	got := [3]float64{quantile(.05), quantile(.5), quantile(.95)}
	t.Logf("simulated agent job queue p5/p50/p95 = %v s (real 2/6/15.5)", got)
	for i, want := range [3]float64{2, 6, 15.5} {
		// Whole-second truncation moves a quantile by less than one second.
		if math.Abs(got[i]-want) > max(0.15*want, 1) {
			t.Fatalf("quantile %d = %v, want %v within tolerance", i, got[i], want)
		}
	}
}

func TestHistoryAttemptJobsReportQueueTime(t *testing.T) {
	scenario := Scenario{Name: "attempt-job-queue", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 64, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	distinct := map[time.Duration]bool{}
	for id := 1; id <= 64; id++ {
		path := fmt.Sprintf("/repos/simulator/repo-00001/actions/runs/%d/attempts/1/jobs", id)
		response := requestHistoryJobs(t, api, "GET", "/api/v3"+path, "", 200)
		var page struct {
			Jobs []struct {
				Created   string `json:"created_at"`
				Started   string `json:"started_at"`
				Completed string `json:"completed_at"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Jobs) != 1 {
			t.Fatalf("invalid jobs page for run %d: %v", id, err)
		}
		created, err1 := time.Parse(time.RFC3339, page.Jobs[0].Created)
		started, err2 := time.Parse(time.RFC3339, page.Jobs[0].Started)
		completed, err3 := time.Parse(time.RFC3339, page.Jobs[0].Completed)
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatalf("invalid job timestamps: %v %v %v", err1, err2, err3)
		}
		queue := started.Sub(created)
		if queue < 2*time.Second || queue > 22*time.Second || completed.Before(started) {
			t.Fatalf("run %d: job queue %v, created=%v started=%v completed=%v", id, queue, created, started, completed)
		}
		distinct[queue] = true
	}
	if len(distinct) < 5 {
		t.Fatalf("queue time is nearly constant: %v", distinct)
	}
}
