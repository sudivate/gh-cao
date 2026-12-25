package simulator

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"time"
)

// A successful gh-aw run is a chain of Actions jobs around the root agent
// session: pre_activation, activation, an optional prefilter, the agent job,
// detection, safe_outputs, an optional evals pair and a final conclusion job.
// Queue (created_at to started_at) and run (started_at to completed_at) times
// come from bounded empirical quantile tables (ms at ranks 0, .05, .25, .5,
// .75, .95, 1). Each table pools two evidence windows: 53 successful attempts
// from three PR-review workflows on 2026-12-22 00:48Z-04:12Z, and 57-60
// attempts of one workflow on 2026-12-25 15:00Z-23:00Z whose job timings are
// used regardless of run conclusion (that window's weight is capped at the
// older sample size). Jobs of the same run showed no queue or duration
// correlation (mean pairwise Spearman rho 0.01, n=58), so every segment is an
// independent draw.
type historyChainSegment struct{ queue, duration [7]int }

var historyChainSegments = map[string]historyChainSegment{
	"pre_activation":   {queue: [7]int{2000, 2000, 2000, 3000, 4000, 8300, 10600}, duration: [7]int{12000, 13000, 16000, 21200, 26400, 38000, 47400}},
	"activation":       {queue: [7]int{2000, 2000, 2900, 3000, 4900, 7800, 16900}, duration: [7]int{47000, 49000, 57000, 66000, 85800, 115600, 157000}},
	"prefilter":        {queue: [7]int{5000, 5000, 6000, 6500, 7800, 18000, 22000}, duration: [7]int{41900, 43400, 53000, 60600, 93000, 111000, 130000}},
	"detection":        {queue: [7]int{5000, 5000, 6000, 6200, 9900, 19700, 22000}, duration: [7]int{75000, 81000, 87000, 97000, 103800, 112000, 115400}},
	"safe_outputs":     {queue: [7]int{2000, 2000, 2000, 3000, 3800, 6500, 8600}, duration: [7]int{14000, 16000, 19000, 25000, 32100, 49700, 59800}},
	"evals":            {queue: [7]int{5000, 5000, 6000, 6100, 7000, 18000, 21000}, duration: [7]int{15000, 16800, 19000, 23200, 29000, 31400, 34000}},
	"push_evals_state": {queue: [7]int{2000, 2000, 2200, 3000, 4400, 7700, 16800}, duration: [7]int{29000, 30000, 35100, 41000, 50000, 73900, 204000}},
	"conclusion":       {queue: [7]int{2000, 2000, 3000, 3000, 4000, 32000, 66400}, duration: [7]int{26200, 26900, 32600, 38900, 46300, 64300, 70500}},
}

// Agent job wrapper (queue, setup before the root session, teardown after it):
// 91 copilot agent jobs, 2026-12-22 to 2026-12-24.
var (
	historyAgentQueueMillis    = [7]int{1900, 2000, 2800, 6300, 7300, 19000, 23000}
	historyAgentSetupMillis    = [7]int{60000, 66000, 75000, 81700, 88000, 100000, 115000}
	historyAgentTeardownMillis = [7]int{9000, 10000, 12000, 14600, 16400, 18200, 20000}
)

// Job-set structure weights: 17 core, 22 with evals, 67 with evals and
// prefilter (the single-workflow window is capped at 53 attempts). A dependent
// job is created 1 s after its dependency completes on 29% of edges, else at
// once. The first job follows run creation by 0, 1 or 2 s (3, 44, 6 of 53) and
// the run finishes 1 s after its last job on 37 of 52 attempts, else at once.
const (
	historyChainCore, historyChainEvals, historyChainPrefilter = 17, 22, 67
	historyChainGapShare                                       = 0.29
)

// The existing run-overhead fit has a heavier upper tail than the fitted job
// chain. Stretch or compress the jobs by at most this factor to fill their
// window; a longer window is run-level scheduling delay before the first job or
// after the last, so per-job queue and run-time fits stay faithful.
const historyChainMinScale, historyChainMaxScale = 0.6, 1.15

// historyChainMinWindow is the shortest pre-session window that holds the
// lead, the shortest fitted pre-session jobs and the agent queue and setup at
// their compression limits.
const historyChainMinWindow = 90 * time.Second

// historyChainJobIDBase keeps non-agent job IDs disjoint from run, receipt and
// second-attempt IDs. The agent job keeps its attempt resource ID.
const historyChainJobIDBase int64 = 1 << 30

var historyChainJobNames = [...]string{"agent", "pre_activation", "activation", "prefilter", "detection", "safe_outputs", "evals", "push_evals_state", "conclusion"}

func historyChainJobID(run HistoricalRun, index int) int64 {
	if index == 0 {
		return run.attemptResourceID()
	}
	return historyChainJobIDBase + run.attemptResourceID()*16 + int64(index)
}

// historyChainJobRun inverts historyChainJobID for a non-agent job.
func historyChainJobRun(id int64) (runID int64, index int, ok bool) {
	if id <= historyChainJobIDBase {
		return 0, 0, false
	}
	attempt, index := (id-historyChainJobIDBase)/16, int((id-historyChainJobIDBase)%16)
	return attempt, index, index > 0 && index < len(historyChainJobNames)
}

type historyJobSpan struct {
	ID                      int64
	Name                    string
	Created, Started, Ended time.Time
	Status                  string
	Conclusion              *string
}

// historyChainRun reports whether the attempt has the modeled full job chain.
// Only first attempts that finished successfully have a fitted pre- and
// post-session window; other attempts end with their session.
func historyChainRun(run HistoricalRun) bool {
	return run.Attempt == 1 && run.rerunStartedAt.IsZero() && run.Conclusion != nil && *run.Conclusion == "success"
}

func historyChainSeconds(rng *rand.Rand, millis [7]int) float64 {
	return float64(historyClockQuantile(rng.Float64(), millis)) / 1000
}

type historyChainPlan struct {
	evals, prefilter                   bool
	lead, tail, teardown               float64
	agentQueue, setup                  float64
	queue, duration                    map[string]float64
	gapPre, gapDetection               []float64
	gapSafe, gapEvals, gapPush, gapEnd float64
}

func historyDrawChain(run HistoricalRun, seed int64) historyChainPlan {
	// Separate stream from every session, issue and window draw.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f6263686e, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	gap := func() float64 {
		if rng.Float64() < historyChainGapShare {
			return 1
		}
		return 0
	}
	pick := rng.IntN(historyChainCore + historyChainEvals + historyChainPrefilter)
	plan := historyChainPlan{evals: pick >= historyChainCore, prefilter: pick >= historyChainCore+historyChainEvals,
		queue: map[string]float64{}, duration: map[string]float64{}}
	switch n := rng.IntN(53); {
	case n >= 47:
		plan.lead = 2
	case n >= 3:
		plan.lead = 1
	}
	if rng.IntN(52) >= 15 {
		plan.tail = 1
	}
	for _, name := range historyChainJobNames[1:] {
		segment := historyChainSegments[name]
		plan.queue[name] = historyChainSeconds(rng, segment.queue)
		plan.duration[name] = historyChainSeconds(rng, segment.duration)
	}
	plan.agentQueue = historyChainSeconds(rng, historyAgentQueueMillis)
	plan.setup = historyChainSeconds(rng, historyAgentSetupMillis)
	plan.teardown = historyChainSeconds(rng, historyAgentTeardownMillis)
	plan.gapPre = []float64{gap(), gap(), gap()} // activation, prefilter, agent
	plan.gapDetection, plan.gapSafe, plan.gapEvals, plan.gapPush, plan.gapEnd = []float64{gap()}, gap(), gap(), gap(), gap()
	return plan
}

// historyAttemptJobs lists the jobs of one attempt in creation order.
func historyAttemptJobs(run HistoricalRun, seed int64) []historyJobSpan {
	if run.cancelledBeforeAgent() {
		return nil
	}
	_, times, err := buildHistorySession("", run, seed, false)
	if err != nil {
		return nil
	}
	// Runs whose safe-output delivery clock leaves no room before the session
	// cannot hold the fitted pre-session chain; list the agent job alone for them
	// rather than compress every job to nothing.
	if !historyChainRun(run) || times.start.Sub(run.startedAt()) < historyChainMinWindow {
		// Other attempts have no fitted lead, so the agent job covers the session.
		end := times.end
		if run.Conclusion == nil {
			end = times.start
		}
		return []historyJobSpan{{ID: historyChainJobID(run, 0), Name: "agent", Created: times.start, Started: times.start, Ended: end,
			Status: run.Status, Conclusion: run.Conclusion}}
	}
	plan := historyDrawChain(run, seed)
	d := func(seconds float64) time.Duration { return time.Duration(seconds * float64(time.Second)) }
	success := func() *string { return new("success") }
	spans := make([]historyJobSpan, 0, len(historyChainJobNames))
	add := func(name string, created time.Time, scale float64) time.Time {
		started := created.Add(d(plan.queue[name] * scale))
		ended := started.Add(d(plan.duration[name] * scale))
		spans = append(spans, historyJobSpan{ID: historyChainJobID(run, slices.Index(historyChainJobNames[:], name)), Name: name,
			Created: created, Started: started, Ended: ended, Status: "completed", Conclusion: success()})
		return ended
	}

	// Pre-session window: lead, job chain and the agent queue and setup. Fit the
	// chain to the window; if that needs under half its fitted length, shrink
	// the agent queue and setup instead.
	pre := []string{"pre_activation", "activation"}
	if plan.prefilter {
		pre = append(pre, "prefilter")
	}
	chainRaw := 0.0
	for _, name := range pre {
		chainRaw += plan.queue[name] + plan.duration[name]
	}
	gapsBefore := 0.0
	for _, gap := range plan.gapPre[:len(pre)] {
		gapsBefore += gap
	}
	available := times.start.Sub(run.startedAt().UTC()).Seconds() - plan.lead - gapsBefore
	chainScale, agentScale := 1.0, 1.0
	if chainScale = (available - plan.agentQueue - plan.setup) / chainRaw; chainScale < historyChainMinScale {
		chainScale = historyChainMinScale
		if agentScale = (available - chainScale*chainRaw) / (plan.agentQueue + plan.setup); agentScale < historyChainMinScale/2 {
			agentScale = historyChainMinScale / 2
			chainScale = max((available-agentScale*(plan.agentQueue+plan.setup))/chainRaw, 0.05)
		}
	} else if chainScale > historyChainMaxScale {
		plan.lead += available - plan.agentQueue - plan.setup - historyChainMaxScale*chainRaw
		chainScale = historyChainMaxScale
	}
	cursor := run.startedAt().UTC().Add(d(plan.lead))
	for i, name := range pre {
		if i > 0 {
			cursor = cursor.Add(d(plan.gapPre[i-1]))
		}
		cursor = add(name, cursor, chainScale)
	}
	agentStart := times.start.Add(-d(plan.setup * agentScale))
	agentCreated := agentStart.Add(-d(plan.agentQueue * agentScale))
	// Absorb rounding so the last dependency finishes just before the agent job.
	spans[len(spans)-1].Ended = agentCreated.Add(-d(plan.gapPre[len(pre)-1]))
	agentEnd := times.end.Add(d(plan.teardown))
	spans = append(spans, historyJobSpan{ID: historyChainJobID(run, 0), Name: "agent", Created: agentCreated, Started: agentStart,
		Ended: agentEnd, Status: "completed", Conclusion: success()})

	// Post-session window: detection, then safe_outputs in parallel with the
	// optional evals pair, then conclusion. Scale the critical path to the window.
	critical := plan.queue["detection"] + plan.duration["detection"] + plan.gapDetection[0] + plan.gapEnd +
		plan.queue["conclusion"] + plan.duration["conclusion"]
	branch := plan.gapSafe + plan.queue["safe_outputs"] + plan.duration["safe_outputs"]
	if plan.evals {
		branch = max(branch, plan.gapEvals+plan.queue["evals"]+plan.duration["evals"]+plan.gapPush+
			plan.queue["push_evals_state"]+plan.duration["push_evals_state"])
	}
	critical += branch
	postScale := max((times.completion.Sub(agentEnd).Seconds()-plan.tail)/critical, 0.1)
	if postScale > historyChainMaxScale {
		plan.tail += times.completion.Sub(agentEnd).Seconds() - plan.tail - historyChainMaxScale*critical
		postScale = historyChainMaxScale
	}
	cursor = add("detection", agentEnd.Add(d(plan.gapDetection[0])), postScale)
	last := add("safe_outputs", cursor.Add(d(plan.gapSafe)), postScale)
	if plan.evals {
		evalsEnd := add("evals", cursor.Add(d(plan.gapEvals)), postScale)
		last = maxTime(last, add("push_evals_state", evalsEnd.Add(d(plan.gapPush)), postScale))
	}
	add("conclusion", last.Add(d(plan.gapEnd)), postScale)
	// Absorb rounding so the run finishes just after its last job.
	spans[len(spans)-1].Ended = times.completion.Add(-d(plan.tail))
	slices.SortStableFunc(spans, func(a, b historyJobSpan) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return int(a.ID - b.ID)
	})
	return spans
}

// historyChainJobLog is the fixed two-line stdout of a non-agent job.
func historyChainJobLog(span historyJobSpan) []byte {
	const layout = "2006-01-02T15:04:05.000Z"
	return fmt.Appendf(nil, "%s Job %s started.\n%s Job %s completed.\n",
		span.Started.UTC().Format(layout), span.Name, span.Ended.UTC().Format(layout), span.Name)
}
