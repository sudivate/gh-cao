package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyJobWindow is the agent job's lifetime around its root session.
type historyJobWindow struct {
	created, started, completed time.Time
}

// Bounded empirical tables (ms at ranks 0,.05,.25,.5,.75,.95,1) for the agent
// job's Actions-scheduler wait (created to started), runner setup (job start to
// the engine Execute step) and teardown (Execute step end to job completion).
// Evidence: 33 matched Copilot agent jobs, 2026-12-23T19:34Z/2026-12-24T00:09Z,
// pooled with the earlier 2026-12-22/23 agent-job windows (queue n=133).
var (
	historyJobQueueMillis    = [7]int{1_900, 2_000, 2_800, 6_200, 7_200, 18_800, 23_000}
	historyJobSetupMillis    = [7]int{60_000, 67_000, 76_000, 81_500, 88_000, 99_000, 112_000}
	historyJobTeardownMillis = [7]int{9_000, 10_000, 12_000, 14_500, 16_500, 18_200, 20_000}
)

// Runner load shared by the three phases: pairwise Spearman rho 0.15-0.24
// (queue/setup 0.15, queue/teardown 0.16, setup/teardown 0.24) gives a Gaussian
// copula loading of about 0.43.
const historyJobRunnerLoading = 0.43

func historyNormalRank(z float64) float64 {
	return 0.5 * (1 + math.Erf(z/math.Sqrt2))
}

// historyJobPhases draws the three phase durations from one latent runner draw.
func historyJobPhases(run HistoricalRun, seed int64) (queue, setup, teardown time.Duration) {
	rng := rand.New(rand.NewPCG(uint64(run.sessionSeed(seed))^0x6a0b3d1f, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	latent := rng.NormFloat64()
	idio := math.Sqrt(1 - historyJobRunnerLoading*historyJobRunnerLoading)
	draw := func(table [7]int) time.Duration {
		rank := historyNormalRank(historyJobRunnerLoading*latent + idio*rng.NormFloat64())
		return time.Duration(historyClockQuantile(rank, table)) * time.Millisecond
	}
	return draw(historyJobQueueMillis), draw(historyJobSetupMillis), draw(historyJobTeardownMillis)
}

// historyAgentJobWindow places the agent job around the root session: it is
// created and queued, sets up its runner, then runs the session and tears down.
// Runs without a recorded conclusion have no session, so they keep the legacy
// zero-length window at the attempt start.
func historyAgentJobWindow(run HistoricalRun, seed int64) historyJobWindow {
	runStart := run.startedAt().UTC().Truncate(time.Second)
	if run.Conclusion == nil {
		return historyJobWindow{created: runStart, started: runStart, completed: runStart}
	}
	_, times, _ := buildHistorySession("", run, seed, false)
	queue, setup, teardown := historyJobPhases(run, seed)
	// Non-success runs have no modeled lead before their session, so compress
	// the queue and setup proportionally into the available time.
	if lead, need := times.start.Sub(run.startedAt()), queue+setup; need > lead {
		queue = time.Duration(float64(queue) * float64(lead) / float64(need))
		setup = lead - queue
	}
	created := times.start.Add(-setup - queue).UTC().Truncate(time.Second)
	if created.Before(runStart) {
		created = runStart
	}
	started := times.start.Add(-setup).UTC().Truncate(time.Second)
	if started.Before(created) {
		started = created
	}
	// A job cannot outlive its run, and teardown cannot start before the
	// session ends; non-success runs end with their session.
	completed := times.end.Add(teardown)
	if completed.After(times.completion) {
		completed = times.completion
	}
	return historyJobWindow{created: created, started: started, completed: completed.UTC().Truncate(time.Second)}
}
