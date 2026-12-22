package simulator

import (
	"math/rand/v2"
	"time"
)

// historyJobQueueDelay is the time the agent job waits for a runner between
// created_at and started_at. GitHub reports whole seconds, so the fitted
// empirical quantile table (ms at ranks 0, .05, .25, .5, .75, .95, 1) is
// sampled and truncated to whole seconds. Evidence: 55 agent jobs from the
// github/gh-aw workflow cohort, 2026-12-22 15:29-19:18 UTC run creations; observed
// p5/p50/p95 were 2/6/15.5s, minimum 2s and maximum 22s. Queue time showed no
// material difference between conclusions, so one draw is conclusion-free. The
// separate PRNG stream keeps every other fitted draw unchanged.
func historyJobQueueDelay(run HistoricalRun, seed int64) time.Duration {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a0b9e0e, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	millis := historyClockQuantile(rng.Float64(), [7]int{2000, 2000, 3000, 6000, 7000, 15_500, 22_000})
	return time.Duration(millis/1000) * time.Second
}
