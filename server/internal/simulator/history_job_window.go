package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// Agent job window around the root session. The agent job is not the session:
// it waits for a runner, sets up the workspace and the agent runtime before the
// session starts, and uploads artifacts and tears down after it ends. Bounded
// empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1) fitted
// to 91 Copilot agent jobs from one public gh-aw upstream: 71 from
// 2026-12-22..2026-12-24 and 20 from 2026-12-24T06Z..14Z.
//
//   - queue is created_at to started_at, setup is started_at to the start of the
//     engine's Execute step, and teardown is the end of that step to
//     completed_at.
//   - The three delays share a weak runner-load latent (Spearman 0.2-0.3 across
//     pairs, so a loading of 0.43 on one normal draw), not a constant.
//   - The pi cohort is faster (queue p50 2 s, setup 60 s, teardown 12 s) and is
//     not modelled here because the simulator's engine is copilot.
var (
	historyJobQueueMillis    = [7]int{1_900, 2_000, 2_800, 6_300, 7_300, 19_000, 23_000}
	historyJobSetupMillis    = [7]int{60_000, 66_000, 75_000, 81_700, 88_000, 100_000, 115_000}
	historyJobTeardownMillis = [7]int{9_000, 10_000, 12_000, 14_600, 16_400, 18_200, 20_000}
)

const historyJobRunnerLoading = 0.43

// historyJobWindow is the timestamp triple of one job listing entry.
type historyJobWindow struct {
	created, started, completed time.Time
}

// historyAgentJobWindow places the agent job so that the root session lies
// inside [started, completed] and the job lies inside the run's lifetime.
// Runs without a conclusion have no session and keep a zero-length window.
func historyAgentJobWindow(run HistoricalRun, seed int64) historyJobWindow {
	runStart := run.startedAt().UTC()
	if run.Conclusion == nil {
		return historyJobWindow{runStart, runStart, runStart}
	}
	_, times, _ := buildHistorySession("", run, seed, false)
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f6277696e, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	latent := rng.NormFloat64()
	draw := func(table [7]int) time.Duration {
		z := historyJobRunnerLoading*latent + math.Sqrt(1-historyJobRunnerLoading*historyJobRunnerLoading)*rng.NormFloat64()
		rank := 0.5 * math.Erfc(-z/math.Sqrt2)
		return time.Duration(historyClockQuantile(rank, table)) * time.Millisecond
	}
	queue, setup, teardown := draw(historyJobQueueMillis), draw(historyJobSetupMillis), draw(historyJobTeardownMillis)

	// Non-success runs end with their session and start it at the run start
	// (no pre-session lead is modelled for them), so the lead and the trailing
	// teardown compress to whatever room the run leaves.
	started := maxTime(times.start.Add(-setup), runStart)
	created := maxTime(started.Add(-queue), runStart)
	completed := minTime(times.end.Add(teardown), maxTime(times.completion, times.end))
	return historyJobWindow{created, started, completed}
}
