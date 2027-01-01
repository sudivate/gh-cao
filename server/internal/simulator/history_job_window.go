package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyJobWindow is the Actions job lifetime around the root agent session:
// the job is created, waits for a runner (queue), runs checkout and setup steps
// (setup), then the session, then post-session uploads (teardown).
type historyJobWindow struct {
	created, started, completed time.Time
}

// Bounded empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1)
// of the agent job phases. Evidence: 100 successful agent jobs of gh-aw
// workflows, 2026-12-22..2026-12-24 (91) and 2026-12-29/30 (9), measured as
// created_at to started_at (queue), started_at to the start of the engine
// Execute step (setup) and the end of that step to completed_at (teardown).
// A later Pi-engine cohort (213 jobs, 2026-12-29..2027-01-01) has a faster
// setup (p50 60s) and is not modeled here; the session itself is Copilot-like.
var (
	historyJobQueueMillis    = [7]int{1_900, 2_000, 2_800, 6_300, 7_300, 19_000, 23_000}
	historyJobSetupMillis    = [7]int{60_000, 66_000, 75_000, 81_700, 88_000, 100_000, 115_000}
	historyJobTeardownMillis = [7]int{9_000, 10_000, 12_000, 14_600, 16_400, 18_200, 20_000}
)

// historyJobRunnerLoad is the correlation between queue and setup time: a busy
// runner pool queues a job longer and also slows its setup steps (Spearman ~0.43
// in the same 100 jobs). Teardown is independent of both.
const historyJobRunnerLoad = 0.43

func historyNormalCDF(z float64) float64 { return 0.5 * math.Erfc(-z/math.Sqrt2) }

// historyAgentJobWindow places the agent job around the root session. Runs
// without a recorded conclusion have no session yet and keep a single instant.
// The job never starts before its run, never completes after the run (or after
// a safe-output delivery that follows it), so short windows compress the queue
// and setup proportionally and trim the teardown. Other conclusions end with
// their session and therefore keep no teardown.
func historyAgentJobWindow(run HistoricalRun, seed int64, times historySessionTiming) historyJobWindow {
	runStart := run.startedAt().UTC()
	if run.Conclusion == nil {
		return historyJobWindow{created: runStart, started: runStart, completed: runStart}
	}
	// A separate PRNG stream per attempt leaves every other draw unchanged.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x10b71d0, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	load := rng.NormFloat64()
	mix := func() float64 {
		z := math.Sqrt(historyJobRunnerLoad)*load + math.Sqrt(1-historyJobRunnerLoad)*rng.NormFloat64()
		return historyNormalCDF(z)
	}
	queue := time.Duration(historyClockQuantile(mix(), historyJobQueueMillis)) * time.Millisecond
	setup := time.Duration(historyClockQuantile(mix(), historyJobSetupMillis)) * time.Millisecond
	teardown := time.Duration(historyClockQuantile(rng.Float64(), historyJobTeardownMillis)) * time.Millisecond

	if room := times.start.Sub(runStart); queue+setup > room {
		scale := float64(max(room, 0)) / float64(queue+setup)
		queue, setup = time.Duration(float64(queue)*scale), time.Duration(float64(setup)*scale)
	}
	limit := times.completion
	if !times.issue.IsZero() && times.issue.Before(limit) {
		limit = times.issue
	}
	teardown = min(teardown, max(limit.Sub(times.end), 0))
	started := times.start.Add(-setup)
	return historyJobWindow{created: started.Add(-queue), started: started, completed: times.end.Add(teardown)}
}
