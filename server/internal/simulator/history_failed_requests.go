package simulator

import (
	"math"
	"math/rand/v2"
)

// A failed agent session stops early: its proxy request count is tight around
// eleven, not the wide log-normal of completed sessions. Two cohorts of
// failed-session request counts (firewall token-usage records per attempt) are kept as bounded empirical quantile tables
// and drawn as a mixture weighted by sample size:
//
//   - recent: 56 failed attempts on 2027-01-01/02 UTC (ranks 0, .05, .25, .5,
//     .75, .95, 1 = 7, 9, 10, 11, 13, 16, 19) averaged with 62 failed attempts
//     on 2026-12-31 UTC (p5 to p95 = 10, 10, 11, 13, 15; end points taken from
//     the newer window), 118 attempts in all;
//   - earlier: 113 failed attempts on 2026-12-27 and 2026-12-30 UTC.
//
// Both cohorts are one failing workflow family, so the tables describe that
// fleet's driver-exit failures rather than every failure mode.
var historyFailedRequestCohorts = [...]struct {
	weight float64
	ranks  [7]float64
	count  [7]float64
}{
	{118, [7]float64{0, .05, .25, .5, .75, .95, 1}, [7]float64{8, 9.5, 10, 11, 13, 15.5, 19}},
	{113, [7]float64{0, .05, .25, .5, .75, .95, 1}, [7]float64{5, 6, 6.5, 7.75, 9.5, 11.5, 20}},
}

// historyFailedRequestCount draws the proxy request count of a failed session.
// A separate PRNG stream keeps every other draw of the session unchanged.
func historyFailedRequestCount(run HistoricalRun, seed int64) int {
	rng := rand.New(rand.NewPCG(uint64(seed)^0xfa11ed5e, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	var total float64
	for _, cohort := range historyFailedRequestCohorts {
		total += cohort.weight
	}
	pick := rng.Float64() * total
	cohort := historyFailedRequestCohorts[len(historyFailedRequestCohorts)-1]
	for _, candidate := range historyFailedRequestCohorts {
		if pick < candidate.weight {
			cohort = candidate
			break
		}
		pick -= candidate.weight
	}
	rank := rng.Float64()
	count := cohort.count[len(cohort.count)-1]
	for i := 1; i < len(cohort.ranks); i++ {
		if rank <= cohort.ranks[i] {
			share := (rank - cohort.ranks[i-1]) / (cohort.ranks[i] - cohort.ranks[i-1])
			count = cohort.count[i-1] + (cohort.count[i]-cohort.count[i-1])*share
			break
		}
	}
	return int(min(historyMaxRequests, max(1, math.Round(count))))
}
