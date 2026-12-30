package simulator

import (
	"math/rand/v2"
	"time"
)

// historyJobWindow is the agent job's lifecycle around the root session.
type historyJobWindow struct {
	created, started, completed time.Time
}

// historyJobQueueQuantiles, historyJobSetupQuantiles and
// historyJobTeardownQuantiles are bounded empirical tables (ms at ranks
// 0, .05, .25, .5, .75, .95, 1) for the Copilot agent job: queue is
// created_at to started_at, setup is job start to the engine step, and
// teardown is the engine step end to job completion. Evidence: 91 agent jobs
// from one repository on 2026-12-22..24, confirmed by 9 more on 2026-12-29/30
// (p50 5/78/12 s). Non-agent chain jobs are not modeled here.
var (
	historyJobQueueQuantiles    = [7]int{1_900, 2_000, 2_800, 6_300, 7_300, 19_000, 23_000}
	historyJobSetupQuantiles    = [7]int{60_000, 66_000, 75_000, 81_700, 88_000, 100_000, 115_000}
	historyJobTeardownQuantiles = [7]int{9_000, 10_000, 12_000, 14_600, 16_400, 18_200, 20_000}
)

// historyRunnerLoadRho couples queue and setup through a shared runner-load
// latent (Gaussian-copula coefficient fitted on the 91 pooled jobs).
const historyRunnerLoadRho = 0.43

// historyJobDurations draws the unclamped queue, setup and teardown of the
// agent job. A separate PRNG stream keeps every other draw unchanged.
func historyJobDurations(run HistoricalRun, seed int64) (queue, setup, teardown time.Duration) {
	rng := rand.New(rand.NewPCG(uint64(run.sessionSeed(seed))^0x10b71d0, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	load := rng.Float64()
	setupRank := historyConditionalRank(rng, load, historyRunnerLoadRho)
	teardownRank := rng.Float64()
	ms := func(rank float64, table [7]int) time.Duration {
		return time.Duration(historyClockQuantile(rank, table)) * time.Millisecond
	}
	return ms(load, historyJobQueueQuantiles), ms(setupRank, historyJobSetupQuantiles), ms(teardownRank, historyJobTeardownQuantiles)
}

// historyAgentJobWindow places the agent job's queue and setup before the root
// session and its teardown after it, inside the run's own lifetime. Runs
// without a recorded conclusion have no session, so their job has no duration.
// Time that the run does not have before or after the session compresses.
func historyAgentJobWindow(run HistoricalRun, seed int64) historyJobWindow {
	runStart := run.startedAt().UTC()
	floor := func(t time.Time) time.Time { return t.Truncate(time.Second) }
	if run.Conclusion == nil {
		return historyJobWindow{created: floor(runStart), started: floor(runStart), completed: floor(runStart)}
	}
	_, times, _ := buildHistorySession("", run, seed, false)
	queue, setup, teardown := historyJobDurations(run, seed)
	if lead := times.start.Sub(runStart); queue+setup > lead {
		scale := float64(max(lead, 0)) / float64(queue+setup)
		queue, setup = time.Duration(float64(queue)*scale), time.Duration(float64(setup)*scale)
	}
	// The next job (safe-output delivery) starts after this one completes.
	trail := times.completion.Sub(times.end)
	if !times.issue.IsZero() {
		trail = min(trail, times.issue.Sub(times.end)-time.Millisecond)
	}
	teardown = min(teardown, max(trail, 0))
	started := times.start.Add(-setup)
	return historyJobWindow{
		created:   maxTime(floor(started.Add(-queue)), floor(runStart)),
		started:   floor(started),
		completed: floor(times.end.Add(teardown)),
	}
}
