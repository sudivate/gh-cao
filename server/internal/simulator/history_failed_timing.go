package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// Bounded empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1)
// for failed (driver exit) agent attempts. They pool four mined windows of one
// workflow cohort, 2026-12-26 to 2026-12-29 UTC: the session wall (agent
// session start to the engine outcome) over 147 attempts and the run lead and
// tail over 207. Pooling averages the quantile functions weighted by sample size.
var (
	historyFailedWallMillis = [7]int{21_200, 26_400, 31_000, 36_000, 43_500, 80_400, 99_900}
	historyFailedLeadMillis = [7]int{221_000, 240_200, 280_600, 328_400, 422_700, 585_900, 707_800}
	historyFailedTailMillis = [7]int{188_600, 203_900, 219_900, 237_000, 260_600, 307_200, 398_200}
)

// historyFailedWallRho is the Gaussian copula coefficient between the session
// wall and the request count (measured Spearman 0.79 in the latest window).
const historyFailedWallRho = 0.8

// historyIsFailed reports a recorded driver-exit style failure. Other
// conclusions keep their own timing.
func historyIsFailed(run HistoricalRun) bool {
	return run.Conclusion != nil && *run.Conclusion == "failure"
}

// historyFailedSessionWall draws the session wall of a failed attempt. A
// longer request chain takes longer, so the wall shares rank with the request
// count; a separate PRNG leaves every other draw of the session unchanged.
func historyFailedSessionWall(run HistoricalRun, seed int64, requests int) time.Duration {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed11, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	rank := historyConditionalRank(rng, historyRequestCountRank(requests, rng.Float64()), historyFailedWallRho)
	return time.Duration(historyClockQuantile(rank, historyFailedWallMillis)) * time.Millisecond
}

// historyFailedOverhead draws the Actions time before the agent session (the
// activation chain) and after it (detection and failure handling). Lead and
// tail are nearly uncorrelated with each other and with the wall (|rho| < .15).
func historyFailedOverhead(run HistoricalRun, seed int64) (lead, tail time.Duration) {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed12, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	lead = time.Duration(historyClockQuantile(rng.Float64(), historyFailedLeadMillis)) * time.Millisecond
	tail = time.Duration(historyClockQuantile(rng.Float64(), historyFailedTailMillis)) * time.Millisecond
	return lead, tail
}

// fitLatency rescales the request latencies so their sum is budget, keeping
// their relative proportions. Cumulative rounding preserves every millisecond;
// each request keeps at least one.
func (w *historyWorkload) fitLatency(requests, budget int) {
	budget = max(budget, requests)
	var sum, running, assigned int
	for _, r := range w.requests[:requests] {
		sum += r.latency
	}
	if sum <= 0 {
		return
	}
	for i := range requests {
		running += w.requests[i].latency
		cumulative := int(math.Round(float64(running) * float64(budget) / float64(sum)))
		w.requests[i].latency = max(1, cumulative-assigned)
		assigned += w.requests[i].latency
	}
	w.proxyMillis = assigned
}
