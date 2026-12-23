package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyAgentJobWindow is the Actions-visible window of the agent job around
// the root session: runner queue, setup steps before the engine step, and
// teardown steps after it.
type historyAgentJobWindow struct {
	created, started, completed time.Time
}

// Bounded empirical quantile tables (ms at ranks 0,.05,.25,.5,.75,.95,1) of
// the agent job's runner queue (created_at to started_at), setup (job start to
// engine step start) and teardown (engine step end to job completion).
// Setup and teardown: 24 successful Copilot agent jobs from 38 matched
// attempts, one UTC window on 2026-12-23. Queue: those 38 attempts pooled
// with the 95 agent jobs fitted on 2026-12-22 (133 jobs).
var (
	historyJobQueueMillis    = [7]int{1700, 2000, 2800, 6300, 7300, 18700, 22300}
	historyJobSetupMillis    = [7]int{50000, 57500, 66200, 73000, 85000, 100000, 114000}
	historyJobTeardownMillis = [7]int{8000, 10000, 12000, 15000, 16000, 18000, 19000}
)

// Spearman rank correlation of the three components is 0.54-0.63 in the
// evidence (a slow runner is slow everywhere); a shared latent normal with
// this loading reproduces a pairwise correlation of about 0.58.
const historyJobRunnerLoading = 0.76

func historyNormalRank(z float64) float64 {
	return 0.5 * math.Erfc(-z/math.Sqrt2)
}

// historyPlanAgentJobWindow places the agent job around a planned session.
// Non-success attempts have no modeled lead before the session, so the job
// cannot start earlier than the run and its setup compresses to zero.
func historyPlanAgentJobWindow(run HistoricalRun, seed int64, times historySessionTiming) historyAgentJobWindow {
	// Separate PRNG stream: other history draws are unchanged.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f6277696e, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	shared := rng.NormFloat64()
	rank := func() float64 {
		independent := rng.NormFloat64()
		return historyNormalRank(historyJobRunnerLoading*shared + math.Sqrt(1-historyJobRunnerLoading*historyJobRunnerLoading)*independent)
	}
	queue := time.Duration(historyClockQuantile(rank(), historyJobQueueMillis)) * time.Millisecond
	setup := time.Duration(historyClockQuantile(rank(), historyJobSetupMillis)) * time.Millisecond
	teardown := time.Duration(historyClockQuantile(rank(), historyJobTeardownMillis)) * time.Millisecond

	floor := run.startedAt().UTC()
	started := times.start.Add(-setup)
	if started.Before(floor) {
		started = floor
	}
	created := started.Add(-queue)
	if created.Before(floor) {
		created = floor
	}
	// Whole-second job timestamps, rounded up so the job never completes
	// before the session it contains, but never after the run itself.
	completed := times.end.Add(teardown).Truncate(time.Second).Add(time.Second)
	if completed.After(times.completion) {
		completed = times.completion
	}
	if completed.Before(started) {
		completed = started
	}
	return historyAgentJobWindow{created: created.Truncate(time.Second), started: started.Truncate(time.Second), completed: completed}
}
