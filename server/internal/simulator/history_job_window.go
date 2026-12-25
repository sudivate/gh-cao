package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyAgentJobWindow is the Actions view of the agent job. Its queue wait
// and runner setup precede the root session; artifact upload and runner
// teardown follow it.
type historyAgentJobWindow struct {
	created, started, completed time.Time
}

// Bounded empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1)
// for successful agent jobs of the copilot cohort. Evidence: 91 agent jobs from
// github/gh-aw runs, 2026-12-22..24 UTC. Setup is agent-job start to the root
// session start; teardown is the session end to job completion. A shared
// runner-load latent (loading 0.43) couples the three waits, which is the
// share of rank correlation measured between queue and setup.
var (
	historyJobQueueMillis    = [7]int{1_900, 2_000, 2_800, 6_300, 7_300, 19_000, 23_000}
	historyJobSetupMillis    = [7]int{60_000, 66_000, 75_000, 81_700, 88_000, 100_000, 115_000}
	historyJobTeardownMillis = [7]int{9_000, 10_000, 12_000, 14_600, 16_400, 18_200, 20_000}
)

const historyRunnerLoadLoading = 0.43

// historyAgentJobTimes places the agent job around the modeled root session
// without moving the session, the run clock or any other draw. Runs without a
// recorded conclusion are still queued or executing and keep a zero-width job.
func historyAgentJobTimes(run HistoricalRun, seed int64, times historySessionTiming) historyAgentJobWindow {
	runStart := run.startedAt().UTC()
	if run.Conclusion == nil {
		return historyAgentJobWindow{created: runStart, started: runStart, completed: runStart}
	}
	queue, setup, teardown := historyAgentJobWaits(run, seed)

	// The fitted lead is successful runs only. Other conclusions have no
	// modeled time before the session, so the job starts with the run and the
	// waits compress (job-steps-lead-nonsuccess); they also end with the session.
	if room := times.start.Sub(runStart); queue+setup > room {
		scale := float64(max(room, 0)) / float64(queue+setup)
		queue, setup = time.Duration(float64(queue)*scale), time.Duration(float64(setup)*scale)
	}
	// GitHub reports whole seconds.
	started := times.start.Add(-setup).Truncate(time.Second)
	created := started.Add(-queue.Round(time.Second))
	if created.Before(runStart) {
		created = runStart.Truncate(time.Second)
		if started.Before(created) {
			started = created
		}
	}
	completed := times.end.Add(teardown).Round(time.Second)
	if latest := times.completion; completed.After(latest) {
		completed = latest
	}
	if !times.issue.IsZero() {
		// The issue is delivered by a job that follows the agent job.
		if latest := times.issue.Add(-time.Millisecond); completed.After(latest) {
			completed = latest
		}
	}
	if completed.Before(times.end) {
		completed = times.end
	}
	return historyAgentJobWindow{created: created, started: started, completed: completed}
}

func historyAgentSessionTiming(run HistoricalRun, seed int64) historySessionTiming {
	if run.Conclusion == nil {
		return historySessionTiming{}
	}
	_, times, _ := buildHistorySession("", run, seed, false)
	return times
}

// historyAgentJobWaits draws the queue, runner setup and teardown durations of
// the agent job. The session plan shares the teardown draw so an issue
// delivered by the following job still lands after the agent job completes.
func historyAgentJobWaits(run HistoricalRun, seed int64) (queue, setup, teardown time.Duration) {
	// A separate stream per job keeps every other draw unchanged.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a0b71e5, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	load := rng.NormFloat64()
	rank := func() float64 {
		z := historyRunnerLoadLoading*load + math.Sqrt(1-historyRunnerLoadLoading*historyRunnerLoadLoading)*rng.NormFloat64()
		return 0.5 * (1 + math.Erf(z/math.Sqrt2))
	}
	queue = time.Duration(historyClockQuantile(rank(), historyJobQueueMillis)) * time.Millisecond
	setup = time.Duration(historyClockQuantile(rank(), historyJobSetupMillis)) * time.Millisecond
	teardown = time.Duration(historyClockQuantile(rank(), historyJobTeardownMillis)) * time.Millisecond
	return queue, setup, teardown
}
