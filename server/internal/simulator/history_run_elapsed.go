package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

type historySessionTiming struct {
	start, end, completion, issue time.Time
}

func historyRunUpdatedAt(run HistoricalRun, seed int64) time.Time {
	if run.cancelledBeforeAgent() {
		return run.startedAt()
	}
	// Only runs with a recorded conclusion have a session. The queue and
	// overhead fit covers successful runs; other conclusions end when their
	// session ends, so GitHub never reports a completed run that finished
	// before its own agent session.
	if run.Conclusion == nil {
		return run.CreatedAt
	}
	_, times, _ := buildHistorySession("", run, seed, false)
	return times.completion
}

func historyPlanSessionTiming(run HistoricalRun, seed int64, wall time.Duration) historySessionTiming {
	start := run.startedAt().UTC()
	times := historySessionTiming{start: start, end: start.Add(wall), completion: run.CreatedAt}
	if run.Conclusion == nil {
		return times
	}
	if *run.Conclusion != "success" {
		// The fitted queue and overhead cohort is successful runs only. Other
		// conclusions end with their session, except failures, which have their
		// own fitted setup lead and teardown tail.
		if *run.Conclusion == "failure" {
			lead, tail := historyFailedRunOverhead(run, seed)
			times.start = times.start.Add(lead)
			times.end = times.end.Add(lead)
			times.completion = times.end.Add(tail)
			return times
		}
		times.completion = times.end
		return times
	}
	remainder := historyRunRemainder(run, seed)
	times.completion = times.end.Add(remainder)
	before := historyPreSessionDelay(run, seed, remainder)
	if historySafeOutputKind(run, seed) == "create_issue" {
		// Keep the independently fitted issue delivery clock. On runs with
		// little slack, leave enough room after the agent for delivery.
		times.issue = historyIssuePublishedAt(run, seed, times.end, times.completion)
		before = min(before, times.issue.Sub(times.end)-time.Millisecond)
	}
	times.start = times.start.Add(before)
	times.end = times.end.Add(before)
	return times
}

func historyPreSessionDelay(run HistoricalRun, seed int64, remainder time.Duration) time.Duration {
	// Bounded empirical share of non-session time before the root session
	// (parts per thousand): 20 matched successful Copilot attempts from two
	// workflow cohorts, 2026-12-10 01:00–10:00 UTC. Split the existing total
	// rather than fitting two independent delays and changing run duration.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x70a5e570, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	share := historyClockQuantile(rng.Float64(), [7]int{443, 453, 472, 501, 525, 549, 598})
	return time.Duration(remainder.Milliseconds()*int64(share)/1000) * time.Millisecond
}

func historyRunRemainder(run HistoricalRun, seed int64) time.Duration {
	// Actions elapsed time less root-session wall time includes time on both
	// sides of the session, not a separate job. Mix bounded empirical fits
	// from three disjoint UTC windows: 24 early and 35 later on 2026-12-09,
	// and 21 more on 2026-12-09/10, all matched successful attempts. Keep the
	// older heavy tail without treating it as typical of the newest window.
	windowRNG := rand.New(rand.NewPCG(uint64(seed)^0xdec09ec, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	rng := rand.New(rand.NewPCG(uint64(seed)^0xe1a95ed, uint64(run.ID)))       // #nosec G115,G404 -- reproducible simulation, not security.
	rank := rng.Float64()
	// Use a separate window draw to preserve the old remainder for runs
	// assigned to either retained component.
	if windowRNG.IntN(80) < 21 {
		return time.Duration(historyClockQuantile(rank,
			[7]int{387_000, 402_000, 428_000, 439_000, 468_000, 532_000, 534_000})) * time.Millisecond
	}
	const earlyShare = 24.0 / 59
	if rank < earlyShare {
		return time.Duration(historyClockQuantile(rank/earlyShare,
			[7]int{367_000, 393_000, 427_000, 460_000, 472_000, 501_000, 549_000})) * time.Millisecond
	}
	return time.Duration(historyClockQuantile((rank-earlyShare)/(1-earlyShare),
		[7]int{407_000, 414_000, 463_000, 491_000, 528_000, 749_000, 940_000})) * time.Millisecond
}

// historyFailedRunOverhead returns the time between run creation and the root
// session (job queue, activation, setup) and between the session and run
// completion (detection, safe outputs, teardown) of a failed run. Bounded
// empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1) from
// failed driver-exit runs of one workflow in two disjoint UTC windows: 60 runs
// on 2026-12-27 and 53 on 2026-12-28. A window draw mixes them by sample size;
// a Gaussian copula (rho 0.2, pooled Pearson 0.39 in the second window, 0 in
// the first) keeps the longer-setup runs mildly tied to longer teardowns.
func historyFailedRunOverhead(run HistoricalRun, seed int64) (lead, tail time.Duration) {
	// #nosec G115,G404 -- reproducible simulation, not security.
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed0e, uint64(run.ID)))
	window := rng.Float64() < 60.0/113
	z1, z2 := rng.NormFloat64(), rng.NormFloat64()
	const rho = 0.2
	rankLead := historyNormalCDF(z1)
	rankTail := historyNormalCDF(rho*z1 + math.Sqrt(1-rho*rho)*z2)
	leadTable := [7]int{262_000, 277_000, 310_000, 345_000, 409_000, 496_000, 571_000}
	tailTable := [7]int{195_000, 205_000, 228_000, 241_000, 267_000, 328_000, 413_000}
	if window {
		leadTable = [7]int{221_000, 232_000, 253_000, 276_000, 333_000, 429_000, 522_000}
		tailTable = [7]int{196_000, 205_000, 216_000, 226_000, 246_000, 295_000, 315_000}
	}
	return time.Duration(historyClockQuantile(rankLead, leadTable)) * time.Millisecond,
		time.Duration(historyClockQuantile(rankTail, tailTable)) * time.Millisecond
}

func historyNormalCDF(z float64) float64 { return 0.5 * math.Erfc(-z/math.Sqrt2) }
