package simulator

import (
	"math"
	"math/rand/v2"
)

// Failed agent sessions (conclusion "failure") are short driver exits, not
// truncated successful sessions: a handful of main-agent requests, a fixed
// opening prefix written to the prompt cache, a cache-read chain that grows by
// exactly the previous write, and a few thousand output tokens in total.
//
// Evidence: 56 failed Pi attempts of one workflow, 2026-12-30 UTC, pooled with
// the 57 failed attempts of 2026-12-27 (equal-weight quantile averages; the
// first and second request have one window each). Main-agent requests only,
// excluding routing classification. Every request cost matched the per-million
// AI Credit rates below exactly and every cache read equalled the previous
// request's read plus write.
//
// The grids are ranks 0, 5, 10, 25, 50, 75, 90, 95, 99 and 100 percent.
var historyFailedRanks = [...]float64{0, .05, .10, .25, .50, .75, .90, .95, .99, 1}

var (
	historyFailedRequests    = [...]float64{5, 6, 6, 6.5, 7.75, 9.5, 11, 11.5, 14, 20}
	historyFailedFirstOutput = [...]float64{170, 178, 195, 217, 235, 284, 312, 327, 364, 389}
	historyFailedSecondOut   = [...]float64{284, 348, 368, 408, 487, 586, 723, 749, 870, 946}
	historyFailedLaterOut    = [...]float64{80, 117, 178, 298, 412, 807, 1344, 1683, 3396, 5625}
	historyFailedSecondWrite = [...]float64{5060, 5159, 5208, 5286, 5339, 5630, 5820, 6008, 7017, 7318}
	historyFailedLaterWrite  = [...]float64{122, 366, 441, 666, 1014, 1819, 3388, 3860, 6485, 10242}
)

const (
	// Opening request of the observed workload: 3,152 fresh input tokens and a
	// 12,992 token prefix written to the cache, identical in all 113 attempts.
	// Fleet workloads differ, so scale both by a shared log-normal factor whose
	// sigma is a prior, bounded at two sigma.
	historyFailedOpeningInput, historyFailedOpeningWrite = 3152, 12992
	historyFailedOpeningSigma                            = 0.1
)

// AI Credits per million tokens, in units of 1/historyAICUnits credit.
const (
	historyFailedPriceInput, historyFailedPriceOutput = 10, 50
	historyFailedPriceRead, historyFailedPriceWrite   = 1, 12
)

type historyFailedRequestUsage struct {
	input, output, cacheRead, cacheWrite, aic int
}

type historyFailedSessionUsage struct {
	requests [historyMaxRequests]historyFailedRequestUsage
	totalAIC int
}

// historyFailedQuantile interpolates a bounded quantile table linearly in log
// space, so the sparse tails are held at the observed extremes.
func historyFailedQuantile(grid *[10]float64, rank float64) float64 {
	for i := 1; i < len(historyFailedRanks); i++ {
		if rank <= historyFailedRanks[i] {
			lo, hi := historyFailedRanks[i-1], historyFailedRanks[i]
			share := (rank - lo) / (hi - lo)
			return math.Exp(math.Log(grid[i-1]) + share*(math.Log(grid[i])-math.Log(grid[i-1])))
		}
	}
	return grid[len(grid)-1]
}

// historyFailedRequestCount maps the shared workload rank of the session to a
// number of main-agent requests, keeping the coupling to the workload slots.
func historyFailedRequestCount(rank float64) int {
	grid := historyFailedRequests
	count := math.Round(historyFailedQuantile(&grid, min(1, max(0, rank))))
	return int(min(historyMaxRequests, max(1, count)))
}

// historyFailedUsage samples the token usage of every request of a failed
// session and prices it. It returns nil for other conclusions. A separate PRNG
// keeps every other draw of the session unchanged.
func historyFailedUsage(run HistoricalRun, seed int64, requests int) *historyFailedSessionUsage {
	if run.Conclusion == nil || *run.Conclusion != "failure" {
		return nil
	}
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed70, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	scale := math.Exp(min(2, max(-2, rng.NormFloat64())) * historyFailedOpeningSigma)
	usage := &historyFailedSessionUsage{}
	var read int
	for i := range requests {
		var u historyFailedRequestUsage
		switch i {
		case 0:
			u.input = int(math.Round(historyFailedOpeningInput * scale))
			u.output = int(math.Round(historyFailedQuantile(&historyFailedFirstOutput, rng.Float64())))
			u.cacheWrite = int(math.Round(historyFailedOpeningWrite * scale))
		case 1:
			u.input = 2
			u.output = int(math.Round(historyFailedQuantile(&historyFailedSecondOut, rng.Float64())))
			u.cacheWrite = int(math.Round(historyFailedQuantile(&historyFailedSecondWrite, rng.Float64())))
		default:
			u.input = 2
			u.output = int(math.Round(historyFailedQuantile(&historyFailedLaterOut, rng.Float64())))
			u.cacheWrite = int(math.Round(historyFailedQuantile(&historyFailedLaterWrite, rng.Float64())))
		}
		u.cacheRead = read
		read += u.cacheWrite
		cost := historyFailedPriceInput*u.input + historyFailedPriceOutput*u.output +
			historyFailedPriceRead*u.cacheRead + historyFailedPriceWrite*u.cacheWrite
		u.aic = (cost*historyAICUnits + 500_000) / 1_000_000
		usage.requests[i] = u
		usage.totalAIC += u.aic
	}
	return usage
}
