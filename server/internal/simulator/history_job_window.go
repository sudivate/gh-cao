package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// Agent job window around the root session. Bounded empirical quantile
// tables (milliseconds at ranks 0, .05, .25, .5, .75, .95, 1) pooled from 91
// matched Copilot agent jobs from one public gh-aw upstream, 2026-12-22 to
// 2026-12-24, and confirmed on 17 more (11 success, 6 failure) from
// 2026-12-24T12Z to 20Z (queue p50 7 s, setup p50 83 s, teardown p50 13 s,
// where setup runs from job start to the Execute step and teardown from its
// end to job completion).
//
//   - queue is job created_at to started_at (runner pickup),
//   - setup is job started_at to the root session start,
//   - teardown is root session end to job completed_at.
//
// The three stages share one latent runner-load draw (loading 0.43), fitted
// on the same pooled jobs, so a slow runner is slow at every stage.
var (
	historyJobQueueMillis    = [7]int{1_900, 2_000, 2_800, 6_300, 7_300, 19_000, 23_000}
	historyJobSetupMillis    = [7]int{60_000, 66_000, 75_000, 81_700, 88_000, 100_000, 115_000}
	historyJobTeardownMillis = [7]int{9_000, 10_000, 12_000, 14_600, 16_400, 18_200, 20_000}
)

const historyJobRunnerLoading = 0.43

type historyJobWindow struct {
	created, started, completed time.Time
}

// historyAgentJobWindow places the agent job on the attempt timeline. Runs
// without a conclusion have no session and keep a zero-width window. A job
// never starts before its run, so the setup and queue of a run without
// pre-session time shrink proportionally, and the job never outlives the run.
func historyAgentJobWindow(run HistoricalRun, seed int64) historyJobWindow {
	runStart := run.startedAt().UTC()
	if run.Conclusion == nil {
		return historyJobWindow{runStart, runStart, runStart}
	}
	_, times, _ := buildHistorySession("", run, seed, false)
	rng := rand.New(rand.NewPCG(uint64(seed)^0xa9e17b0b, uint64(run.ID)<<2|uint64(run.Attempt&3))) // #nosec G115,G404 -- reproducible simulation, not security.
	latent := rng.NormFloat64()
	rank := func() float64 {
		z := historyJobRunnerLoading*latent + math.Sqrt(1-historyJobRunnerLoading*historyJobRunnerLoading)*rng.NormFloat64()
		return 0.5 * math.Erfc(-z/math.Sqrt2)
	}
	queue := time.Duration(historyClockQuantile(rank(), historyJobQueueMillis)) * time.Millisecond
	setup := time.Duration(historyClockQuantile(rank(), historyJobSetupMillis)) * time.Millisecond
	teardown := time.Duration(historyClockQuantile(rank(), historyJobTeardownMillis)) * time.Millisecond

	if lead := times.start.Sub(runStart); queue+setup > lead {
		scale := float64(max(lead, 0)) / float64(queue+setup)
		queue, setup = time.Duration(float64(queue)*scale), time.Duration(float64(setup)*scale)
	}
	window := historyJobWindow{started: times.start.Add(-setup)}
	window.created = window.started.Add(-queue)
	window.completed = minTime(times.end.Add(teardown), maxTime(times.completion, times.end))
	return window
}
