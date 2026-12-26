package simulator

import (
	"math"
	"math/rand/v2"
)

// Failed agent sessions have their own token and AI Credit profile. The
// evidence is 60 failed Pi-engine attempts of one workflow (driver exit), mined
// 2026-12-26 18:00 UTC to 2026-12-27 UTC, with 698 main-agent proxy requests
// (routing classification excluded). Fresh input is a few tokens per request
// because prompt caching serves the context: each request reads what the
// previous request wrote. AI Credits are exactly linear in the token classes
// (R^2 = 1.0): 10, 50, 1 and 12 credits per million fresh input, output,
// cache-read and cache-write tokens.
//
// The cohort is a single workflow. The first-request prompt and cache-prefix
// sizes were identical in every attempt, so they are drawn log-normally around
// the observed value with a prior spread rather than held constant.

// Percentile grid shared by the bounded empirical tables below.
var historyFailedQuantileRanks = [...]float64{0, .05, .1, .25, .5, .75, .9, .95, .99, 1}

var (
	// Per-request output tokens of ordinary requests (652 of 698, at most 1,500).
	historyFailedOutputTokens = [...]float64{92, 117, 120, 210, 310, 438, 694, 872, 1296, 1493}
	// Output tokens of the 46 long-generation requests (above 1,500). Output is
	// bimodal across sessions: 22 of 60 sessions have one to three of these.
	historyFailedLongOutputTokens = [...]float64{1525, 1599, 1799, 2095, 3066, 3887, 4744, 5364, 5527, 5527}
	// Cache-write tokens of requests after the first, excluding the context
	// rebuild. Rank correlation with output tokens is about 0.35.
	historyFailedCacheWrites = [...]float64{122, 245, 284, 484, 916, 2005, 4794, 5225, 6241, 7170}
	// Main-agent requests per failed session.
	historyFailedRequests = [...]float64{8, 9, 9, 9, 10, 13, 16, 17, 21, 23}
)

const (
	historyFailedPromptTokens     = 3152
	historyFailedPrefixTokens     = 12992
	historyFailedPromptLogSigma   = 0.25
	historyFailedOutputCopulaRho  = 0.36
	historyFailedLongShare        = 0.07 // long-generation share of requests, ranks the copula
	historyFailedRebuildFreshProb = 0.6  // share of context rebuilds that start from an empty cache
)

// Price weights in 1e-7 AI Credits per token.
const (
	historyFailedInputWeight      = 100
	historyFailedOutputWeight     = 500
	historyFailedCacheReadWeight  = 10
	historyFailedCacheWriteWeight = 120
	historyFailedWeightPerAIC     = 10_000_000
	// USD per price-weight unit: the engine's estimate is about 0.0075 USD per credit.
	historyFailedUSDPerWeight = 7.5e-10
)

type historyFailedRequestUsage struct {
	input, output, cacheRead, cacheWrite int
}

// historyFailedSession reports whether the run uses the failed-session profile.
func historyFailedSession(run HistoricalRun) bool {
	return run.Conclusion != nil && *run.Conclusion == "failure"
}

// historyInterpolateLog interpolates a positive percentile table in log space.
func historyInterpolateLog(rank float64, values *[len(historyFailedQuantileRanks)]float64) float64 {
	ranks := historyFailedQuantileRanks
	for i := 1; i < len(ranks); i++ {
		if rank <= ranks[i] {
			fraction := (rank - ranks[i-1]) / (ranks[i] - ranks[i-1])
			return math.Exp(math.Log(values[i-1]) + (math.Log(values[i])-math.Log(values[i-1]))*fraction)
		}
	}
	return values[len(values)-1]
}

func historyFailedRequestCount(rank float64) int {
	return int(math.Round(historyInterpolateLog(rank, &historyFailedRequests)))
}

// historyFailedUsage draws the per-request token classes of a failed session.
// Each request after the first reads the cache the previous request wrote; one
// request, usually the third from last, rebuilds a larger context.
func historyFailedUsage(run HistoricalRun, seed int64, requests int) []historyFailedRequestUsage {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	usage := make([]historyFailedRequestUsage, requests)
	prompt := int(math.Round(historyFailedPromptTokens * math.Exp(historyFailedPromptLogSigma*rng.NormFloat64())))
	prefix := int(math.Round(historyFailedPrefixTokens * math.Exp(historyFailedPromptLogSigma*rng.NormFloat64())))
	fromEnd := historyFailedRebuildFromEnd(run, seed)
	rebuild := max(1, requests-1-fromEnd)
	// Long sessions (12 or more requests) are long-generation sessions in 21 of
	// 25 cases, shorter ones in 1 of 35. These sessions have 1, 2 or 3 such
	// requests (3, 14 and 5 of 22), placed before the context rebuild.
	long := make([]bool, requests)
	if share := map[bool]float64{true: 21.0 / 25, false: 1.0 / 35}[requests >= 12]; rng.Float64() < share {
		count := 2
		switch draw := rng.Float64(); {
		case draw < 3.0/22:
			count = 1
		case draw >= 17.0/22:
			count = 3
		}
		window := rng.Perm(max(1, rebuild-1))
		for _, slot := range window[:min(count, len(window))] {
			long[slot+1] = true
		}
	}
	for i := range usage {
		u := &usage[i]
		outputRank := rng.Float64()
		if long[i] {
			u.output = int(math.Round(historyInterpolateLog(outputRank, &historyFailedLongOutputTokens)))
			outputRank = 1 - historyFailedLongShare + historyFailedLongShare*outputRank
		} else {
			u.output = int(math.Round(historyInterpolateLog(outputRank, &historyFailedOutputTokens)))
			outputRank *= 1 - historyFailedLongShare
		}
		switch {
		case i == 0:
			u.input, u.cacheWrite = prompt, prefix
			continue
		case i == rebuild:
			u.input = 4
			if rng.Float64() >= historyFailedRebuildFreshProb {
				u.cacheRead = 2180
			}
			u.cacheWrite = 40165
			if rng.Float64() < 0.6 {
				u.cacheWrite = 42345
			}
			continue
		}
		u.input = 2
		u.cacheWrite = int(math.Round(historyInterpolateLog(historyConditionalRank(rng, outputRank, historyFailedOutputCopulaRho), &historyFailedCacheWrites)))
	}
	for i := 1; i < requests; i++ {
		if i != rebuild {
			usage[i].cacheRead = usage[i-1].cacheRead + usage[i-1].cacheWrite
		}
	}
	return usage
}

// historyFailedRebuildFromEnd is the position of the context rebuild counted
// from the last request: 41, 11 and 8 of 60 observed sessions had it third,
// fourth and second from last. The requests after the rebuild are not agent
// turns, so the reported turn count is the number of requests before it. A
// separate PRNG keeps the usage draws independent of this shared decision.
func historyFailedRebuildFromEnd(run HistoricalRun, seed int64) int {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed2, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	switch draw := rng.Float64(); {
	case draw >= 52.0/60:
		return 1
	case draw >= 41.0/60:
		return 3
	}
	return 2
}

// historyFailedTurnCount is the reported assistant turn count of a failed
// session with the given number of requests.
func historyFailedTurnCount(run HistoricalRun, seed int64, requests int) int {
	return max(1, requests-1-historyFailedRebuildFromEnd(run, seed))
}

func (u historyFailedRequestUsage) priceWeight() int {
	return u.input*historyFailedInputWeight + u.output*historyFailedOutputWeight +
		u.cacheRead*historyFailedCacheReadWeight + u.cacheWrite*historyFailedCacheWriteWeight
}
