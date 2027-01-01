package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyJobWindow is the Actions-visible lifetime of the agent job. The
// root session runs inside it: the job queues, sets up the runner and
// firewall, runs the session, then tears down.
type historyJobWindow struct {
	created, started, completed time.Time
}

// Bounded empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1)
// for the agent job created->started queue, started->session start setup and
// session end->completed teardown of 100 successful Copilot agent jobs from
// one public workflow repository, 2026-12-22..2026-12-30 UTC; 3 more on
// 2026-12-31 (queue 2 s, setup 99 s, teardown 13 s at p50) agree.
var (
	historyJobQueueKnots    = [7]int{1_900, 2_000, 2_800, 6_300, 7_300, 19_000, 23_000}
	historyJobSetupKnots    = [7]int{60_000, 66_000, 75_000, 81_700, 88_000, 100_000, 115_000}
	historyJobTeardownKnots = [7]int{9_000, 10_000, 12_000, 14_600, 16_400, 18_200, 20_000}
)

// Queue and setup share a busy-runner latent: the observed Spearman rho of
// 0.43 is a Gaussian copula coefficient of about 0.44. Teardown is independent.
const historyJobRunnerRho = 0.44

// historyAgentJobWindow derives the agent job window from the already planned
// root session so job, session log and run timestamps stay consistent. A run
// without a recorded conclusion has no session yet and keeps a zero-width job.
// Non-success runs end with their session and have no pre-session lead, so
// the job is compressed to the session itself rather than moving the run.
func historyAgentJobWindow(run HistoricalRun, seed int64) (historyJobWindow, error) {
	at := run.startedAt().UTC()
	if run.Conclusion == nil {
		return historyJobWindow{at, at, at}, nil
	}
	_, times, err := buildHistorySession("", run, seed, false)
	if err != nil {
		return historyJobWindow{}, err
	}
	if *run.Conclusion != "success" {
		return historyJobWindow{at, at, times.completion}, nil
	}
	// Separate stream so no other draw of the run moves.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f6277696e64, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	zQueue := rng.NormFloat64()
	zSetup := historyJobRunnerRho*zQueue + math.Sqrt(1-historyJobRunnerRho*historyJobRunnerRho)*rng.NormFloat64()
	gaussianRank := func(z float64) float64 { return 0.5 * (1 + math.Erf(z/math.Sqrt2)) }
	queue := time.Duration(historyClockQuantile(gaussianRank(zQueue), historyJobQueueKnots)) * time.Millisecond
	setup := time.Duration(historyClockQuantile(gaussianRank(zSetup), historyJobSetupKnots)) * time.Millisecond
	teardown := time.Duration(historyClockQuantile(rng.Float64(), historyJobTeardownKnots)) * time.Millisecond

	// Stay inside the run, and finish before the issue the session publishes
	// or the run completes, whichever applies.
	latest := times.completion
	if !times.issue.IsZero() {
		latest = times.issue.Add(-time.Millisecond)
	}
	completed := times.end.Add(teardown)
	if completed.After(latest) {
		completed = latest
	}
	if completed.Before(times.end) {
		completed = times.end
	}
	started := times.start.Add(-setup)
	if started.Before(at) {
		started = at
	}
	created := started.Add(-queue)
	if created.Before(at) {
		created = at
	}
	return historyJobWindow{created, started, completed}, nil
}
