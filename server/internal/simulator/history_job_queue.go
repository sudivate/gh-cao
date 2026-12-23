package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyJobQueueMillis is the bounded empirical quantile table of the Actions
// runner queue time of the agent job (created_at to started_at). Ranks are
// 0, .05, .25, .5, .75, .95 and 1. It pools two evidence windows of one
// canonical gh-aw repository (55 and 40 agent jobs, 2026-12-22); real values
// are whole seconds with p5/p50/p95 of about 2/6/18 s and a heavy right tail
// when runners are scarce.
var (
	historyJobQueueRanks  = [...]float64{0, .05, .25, .5, .75, .95, 1}
	historyJobQueueMillis = [...]float64{2000, 2000, 2600, 6000, 7000, 18000, 22000}
)

// historyJobQueueDelay draws the whole-second runner queue time of one attempt's
// agent job. It uses its own PRNG stream so no other history draw changes.
func historyJobQueueDelay(run HistoricalRun, seed int64) time.Duration {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x9e0ab2ee, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	return historyJobQueueQuantile(rng.Float64())
}

// historyJobQueueQuantile inverts the piecewise-linear empirical CDF and rounds
// to whole seconds, the resolution of GitHub job timestamps.
func historyJobQueueQuantile(rank float64) time.Duration {
	last := len(historyJobQueueRanks) - 1
	for i := 1; i <= last; i++ {
		if rank <= historyJobQueueRanks[i] || i == last {
			lo, hi := historyJobQueueRanks[i-1], historyJobQueueRanks[i]
			fraction := (min(max(rank, lo), hi) - lo) / (hi - lo)
			millis := historyJobQueueMillis[i-1] + fraction*(historyJobQueueMillis[i]-historyJobQueueMillis[i-1])
			return time.Duration(math.Round(millis/1000)) * time.Second
		}
	}
	return 0
}
