package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// Bounded empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1)
// for failed agent attempts of one repository's driver-exit workflow, each
// pooled from window tables weighted by sample size:
//   - session wall (first session event to last): 53 attempts 2026-12-28
//     00:00–17:45 UTC (bounds extrapolated from its p5/p95) and 54 attempts
//     2026-12-28 20:40–2026-12-29 09:12 UTC;
//   - lead (run start to session start) and tail (session end to run update):
//     60 attempts 2026-12-27, 53 attempts 2026-12-28 and 54 attempts
//     2026-12-28/29. The tail maximum is capped at 420 s, below the single
//     610 s outlier, so one run does not set the interpolated top 5%.
//
// Real failed sessions last about 35 s but whole runs about ten minutes;
// the rest is Actions setup before the agent and conclusion jobs after it.
var (
	historyFailedWallMillis = [7]int{19_101, 25_520, 30_530, 35_420, 42_469, 76_449, 102_998}
	historyFailedLeadMillis = [7]int{221_003, 241_288, 283_682, 324_872, 399_664, 563_610, 679_298}
	historyFailedTailMillis = [7]int{188_703, 204_427, 219_630, 237_506, 263_693, 312_557, 419_982}
)

const (
	// Pearson correlation of log session wall with log request count in the
	// 54 failed attempts (0.83), applied as a Gaussian copula so that the
	// sampled wall keeps the fitted marginal and still grows with requests.
	historyFailedWallRequestRho = 0.83
	// Lead and tail were weakly correlated in the three windows (0, 0.39, 0.07).
	historyFailedLeadTailRho = 0.15
)

type historyFailedTiming struct {
	wall, lead, tail time.Duration
}

func historyIsFailure(run HistoricalRun) bool {
	return run.Conclusion != nil && *run.Conclusion == "failure"
}

// historyFailedSessionTiming draws the wall, lead and tail of a failed attempt
// from one dedicated stream. requests is the attempt's proxy request count;
// its rank couples the wall to the existing workload size.
func historyFailedSessionTiming(run HistoricalRun, seed int64, requests int) historyFailedTiming {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed71, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	within, zWall, zLead, zTail := rng.Float64(), rng.NormFloat64(), rng.NormFloat64(), rng.NormFloat64()
	zRequests := math.Sqrt2 * math.Erfinv(2*historyRequestCountRank(requests, within)-1)
	wallRank := historyNormalCDF(historyFailedWallRequestRho*zRequests + math.Sqrt(1-historyFailedWallRequestRho*historyFailedWallRequestRho)*zWall)
	tailRank := historyNormalCDF(historyFailedLeadTailRho*zLead + math.Sqrt(1-historyFailedLeadTailRho*historyFailedLeadTailRho)*zTail)
	return historyFailedTiming{
		wall: time.Duration(historyClockQuantile(wallRank, historyFailedWallMillis)) * time.Millisecond,
		lead: time.Duration(historyClockQuantile(historyNormalCDF(zLead), historyFailedLeadMillis)) * time.Millisecond,
		tail: time.Duration(historyClockQuantile(tailRank, historyFailedTailMillis)) * time.Millisecond,
	}
}

func historyNormalCDF(z float64) float64 { return 0.5 * (1 + math.Erf(z/math.Sqrt2)) }

// fitClock rescales the sampled request latencies, tool windows and idle gaps
// of a failed session to wall, keeping their proportions. It returns the
// resulting wall in milliseconds.
func (w *historyWorkload) fitClock(slots, requests int, idle *historyIdle, wall int) int {
	raw := w.proxyMillis + idle.startup + idle.wrapup
	for _, plan := range w.turns[:slots] {
		raw += plan.toolDuration
	}
	if w.toolCalls > 0 {
		raw += idle.between
	}
	scale := float64(wall) / float64(max(1, raw))
	scaled := func(v int) int { return max(1, int(math.Round(float64(v)*scale))) }
	w.proxyMillis = 0
	for i := range requests {
		w.requests[i].latency = scaled(w.requests[i].latency)
		w.proxyMillis += w.requests[i].latency
	}
	total := w.proxyMillis
	for i := range w.turns[:slots] {
		if w.turns[i].tool != "" {
			w.turns[i].toolDuration = scaled(w.turns[i].toolDuration)
		}
		total += w.turns[i].toolDuration
	}
	idle.startup, idle.between, idle.wrapup = scaled(idle.startup), scaled(idle.between), scaled(idle.wrapup)
	total += idle.startup + idle.wrapup
	if w.toolCalls > 0 {
		total += idle.between
	}
	return total
}
