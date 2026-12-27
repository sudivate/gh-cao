package simulator

import (
	"math"
	"math/rand/v2"
)

// Failed agent sessions are short and cheap, unlike the successful workload the
// rest of the session model is calibrated on. The fit pools failed attempts
// whose agent job ended with a driver exit: 57 attempts with a recorded
// per-request token ledger, 2026-12-27 UTC (request counts additionally pool
// 60 attempts of 2026-12-26 UTC, as a mixture of the two windows). The
// evidence is one workflow's cohort, so the opening prompt carries a small
// regularizing log-normal spread instead of the single observed constant.
//
// Fitted structure (all quantile grids use historyFailedRanks):
//   - request count: mixture of two bounded empirical tables;
//   - opening request: ~3.2k fresh prompt tokens, ~13k cache-write prefix,
//     a narrow output; every later request adds 2 fresh tokens;
//   - later requests: a bounded empirical output table keyed to the shared,
//     latency-correlated output slot, and an independent cache-write table;
//   - cache reads are the running sum of earlier cache writes (no violations
//     in 377 later-request observations);
//   - AI Credits are token-priced per request (10/50/1/12 credits per million
//     fresh/output/cache-read/cache-write tokens, ratio 1.00 in 491 requests).
var historyFailedRanks = [...]float64{0, .05, .10, .25, .50, .75, .90, .95, .99, 1}

var (
	historyFailedRequestsRecent  = [...]int{6, 6, 6, 7, 8, 10, 12, 12, 14, 22}
	historyFailedRequestsEarlier = [...]int{8, 9, 9, 9, 10, 13, 16, 17, 21, 23}
	historyFailedFirstOutput     = [...]int{168, 194, 204, 219, 247, 290, 312, 333, 343, 401}
	historyFailedLaterOutput     = [...]int{69, 118, 190, 321, 440, 822, 1472, 1942, 4008, 9425}
	historyFailedLaterCacheWrite = [...]int{122, 382, 488, 735, 1133, 2240, 5369, 5642, 6724, 9860}
)

const (
	historyFailedEarlierShare   = 60.0 / 117 // earlier-window share of pooled attempts
	historyFailedPrompt         = 3152
	historyFailedPrefix         = 12992
	historyFailedPromptLogSigma = 0.06
)

func historyRunFailed(run HistoricalRun) bool {
	return run.Conclusion != nil && *run.Conclusion == "failure"
}

// historyFailedQuantile interpolates a bounded empirical grid. Interpolating in
// the log domain keeps the heavy upper tails smooth without extrapolating.
func historyFailedQuantile(table [10]int, rank float64) float64 {
	rank = min(1, max(0, rank))
	for i := 1; i < len(historyFailedRanks); i++ {
		if rank <= historyFailedRanks[i] {
			lo, hi := historyFailedRanks[i-1], historyFailedRanks[i]
			fraction := (rank - lo) / (hi - lo)
			return math.Exp(math.Log(float64(table[i-1])) + fraction*(math.Log(float64(table[i]))-math.Log(float64(table[i-1]))))
		}
	}
	return float64(table[len(table)-1])
}

// historyFailedRequestCount maps the workload rank shared with tool scheduling
// through the pooled request-count mixture, so the coupling is unchanged.
func historyFailedRequestCount(run HistoricalRun, seed int64, rank float64) int {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	table := historyFailedRequestsRecent
	if rng.Float64() < historyFailedEarlierShare {
		table = historyFailedRequestsEarlier
	}
	return int(min(historyMaxRequests, max(1, math.Round(historyFailedQuantile(table, rank)))))
}

// fitFailedUsage replaces the planned token profile of a failed session. The
// request count, latencies and output slots stay as drawn, so timing and the
// other streams are unchanged.
func (w *historyWorkload) fitFailedUsage(run HistoricalRun, seed int64, requests int) {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11e5, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	scale := math.Exp(historyFailedPromptLogSigma * rng.NormFloat64())
	var context, total int
	for i := range requests {
		r := &w.requests[i]
		slotRank := historyOutputRank(r.outputSlot, rng.Float64())
		if i == 0 {
			r.input = int(math.Round(historyFailedPrompt * scale))
			r.cacheRead, r.cacheWrite = 0, int(math.Round(historyFailedPrefix*scale))
			r.output = int(math.Round(historyFailedQuantile(historyFailedFirstOutput, slotRank)))
		} else {
			r.input = 2
			r.cacheRead = context
			r.cacheWrite = int(math.Round(historyFailedQuantile(historyFailedLaterCacheWrite, rng.Float64())))
			r.output = int(math.Round(historyFailedQuantile(historyFailedLaterOutput, slotRank)))
		}
		context += r.cacheWrite
		r.aicUnits = (r.input*10 + r.output*50 + r.cacheRead + r.cacheWrite*12 + 50) / 100
		total += r.aicUnits
	}
	w.failedAICUnits = total
}
