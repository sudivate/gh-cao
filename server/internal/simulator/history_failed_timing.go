package simulator

import (
	"math/rand/v2"
	"time"
)

// Bounded empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1)
// of failed agent-run attempts (driver exit) pooled over five UTC windows:
// 207 attempts on 2026-12-26..29 and 62 more on 2026-12-31, merged as a
// sample-size weighted mixture (269 attempts, one workflow cohort).
//   - wall: root session from session start to the agent outcome.
//   - lead: run start to session start (setup before the agent).
//   - tail: agent outcome to the run's last update (detection, safe outputs,
//     failure handling).
var (
	historyFailedWallMillis = [7]int{21_200, 26_537, 31_022, 36_145, 43_351, 78_077, 99_900}
	historyFailedLeadMillis = [7]int{221_000, 243_225, 284_427, 322_415, 399_160, 573_680, 707_800}
	historyFailedTailMillis = [7]int{188_600, 204_061, 219_681, 236_068, 257_767, 304_718, 398_200}
)

// The failed session wall tracks the request count (Spearman 0.69-0.79 per
// window, pooled about 0.76), a Gaussian copula coefficient of 0.78. Lead,
// tail and wall are otherwise independent (|rho| <= 0.12).
const historyFailedWallRho = 0.78

func historyFailed(run HistoricalRun) bool {
	return run.Conclusion != nil && *run.Conclusion == "failure"
}

// historyFailedWall draws the root-session wall of a failed attempt, coupled to
// the request count through its rank. A separate PRNG keeps every other draw
// of the session unchanged.
func historyFailedWall(run HistoricalRun, seed int64, requests int) int {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed0, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	rank := historyRequestCountRank(requests, rng.Float64())
	return historyClockQuantile(historyConditionalRank(rng, rank, historyFailedWallRho), historyFailedWallMillis)
}

// historyFailedOverhead draws the run time before and after the root session of
// a failed attempt. The two draws are independent.
func historyFailedOverhead(run HistoricalRun, seed int64) (lead, tail time.Duration) {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed1, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	lead = time.Duration(historyClockQuantile(rng.Float64(), historyFailedLeadMillis)) * time.Millisecond
	tail = time.Duration(historyClockQuantile(rng.Float64(), historyFailedTailMillis)) * time.Millisecond
	return lead, tail
}

// fitWall rescales every duration of the planned session so its wall equals
// target. Request and tool durations keep their relative shares and one
// millisecond floor; the clock only stretches, so ordering and event counts are
// unchanged.
func (w *historyWorkload) fitWall(idle *historyIdle, slots, requests, target int) {
	natural := idle.startup + idle.wrapup + w.proxyMillis
	for _, t := range w.turns[:slots] {
		natural += t.toolDuration
	}
	if w.toolCalls > 0 {
		natural += idle.between
	}
	if natural <= 0 {
		return
	}
	scale := func(v int) int { return int((int64(v)*int64(target) + int64(natural)/2) / int64(natural)) }
	w.proxyMillis = 0
	for i := range w.requests[:requests] {
		w.requests[i].latency = max(1, scale(w.requests[i].latency))
		w.proxyMillis += w.requests[i].latency
	}
	for i := range w.turns[:slots] {
		if w.turns[i].tool != "" {
			w.turns[i].toolDuration = max(1, scale(w.turns[i].toolDuration))
		}
	}
	idle.startup, idle.between, idle.wrapup = scale(idle.startup), scale(idle.between), scale(idle.wrapup)
}
