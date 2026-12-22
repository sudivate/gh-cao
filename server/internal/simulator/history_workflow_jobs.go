package simulator

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"time"
)

// A real gh-aw run is a chain of Actions jobs around the agent job:
// pre_activation, activation, an optional prefilter, agent, detection, then
// safe_outputs (and an optional evals branch followed by push_evals_state) in
// parallel, then conclusion. The simulator fits the time before and after the
// agent session elsewhere, so this plan only divides those two windows among
// the jobs and never changes run duration or session timing.
//
// Bounded empirical quantile knots (ms at ranks 0, .05, .25, .5, .75, .95, 1)
// of per-job queue (created to started) and duration (started to completed)
// from 53 successful attempts of three gh-aw workflows, 2026-12-22
// 00:48–04:12 UTC. Per-job Spearman correlations are weak (|rho| < 0.3 apart
// from a job with its own queue), so the draws are independent and a single
// shared scale makes the segments fill each window exactly, like the real
// windows they were measured from.
type historyJobFit struct{ queue, duration [7]int }

var (
	historyJobPreActivation = historyJobFit{[7]int{2000, 2000, 2000, 3000, 5000, 9000, 11000}, [7]int{13000, 17200, 22000, 25000, 31000, 40600, 49000}}
	historyJobActivation    = historyJobFit{[7]int{2000, 2000, 3000, 4000, 6000, 8000, 19000}, [7]int{49000, 54600, 62000, 79000, 97000, 122400, 165000}}
	historyJobPrefilter     = historyJobFit{[7]int{5000, 5000, 6000, 6000, 7000, 16800, 21000}, [7]int{41000, 42400, 46500, 53000, 57000, 59900, 62000}}
	historyJobAgentQueue    = [7]int{1000, 2000, 3000, 6000, 7000, 14800, 21000}
	historyJobDetection     = historyJobFit{[7]int{5000, 5000, 6000, 6000, 7000, 18000, 22000}, [7]int{83000, 86600, 93000, 99000, 107000, 113000, 116000}}
	historyJobEvals         = historyJobFit{[7]int{5000, 5000, 6000, 6000, 7000, 18250, 22000}, [7]int{16000, 17000, 19750, 24500, 28500, 31250, 32000}}
	historyJobSafeOutputs   = historyJobFit{[7]int{2000, 2000, 2000, 3000, 4000, 7000, 9000}, [7]int{17000, 20200, 24000, 30000, 37000, 54400, 61000}}
	historyJobPushEvals     = historyJobFit{[7]int{2000, 2000, 3000, 3000, 5000, 8500, 20000}, [7]int{30000, 32000, 38000, 44500, 54500, 76000, 103000}}
	historyJobConclusion    = historyJobFit{[7]int{2000, 2000, 3000, 3000, 4000, 29400, 75000}, [7]int{26000, 27000, 33000, 40000, 47000, 63800, 72000}}
)

// Workflow structures seen in the same window (53 attempts): agent only
// around the core jobs (17), with evals and push_evals_state (21), and with
// evals plus a prefilter (15). Each internal hand-off between jobs takes one
// second in 103 of 352 observations; the first job starts one second after the
// run in 44 of 53 (0 s in 3, 2 s in 6) and the run ends one second after the
// last job in 37 of 52 (0 s in 15).
const (
	historyJobCoreWeight, historyJobEvalsWeight, historyJobPrefilterWeight = 17, 21, 15
	historyJobGapShare                                                     = 0.29
	historyWorkflowJobIDBase                                               = 1 << 36 // Disjoint from run, receipt and second-attempt IDs.
)

type historyJobSpan struct {
	name                        string
	ordinal                     int64
	created, started, completed time.Time
}

// historyJobPos is a position inside a window: fitted queue and run time
// ("work") stretches to fill the window; one-second hand-offs do not.
type historyJobPos struct{ work, fixed float64 }

func (p historyJobPos) plus(work, fixed float64) historyJobPos {
	return historyJobPos{p.work + work, p.fixed + fixed}
}

func (p historyJobPos) total() float64 { return p.work + p.fixed }

type historyJobClock struct {
	origin time.Time
	scale  float64
}

func newHistoryJobClock(origin time.Time, window time.Duration, end historyJobPos) historyJobClock {
	return historyJobClock{origin, max(0, float64(window.Milliseconds())-end.fixed) / end.work}
}

// at rounds each absolute offset, so the final position lands on the window end.
func (c historyJobClock) at(p historyJobPos) time.Time {
	return c.origin.Add(time.Duration(math.Round(p.work*c.scale+p.fixed)) * time.Millisecond)
}

type historyRawJob struct {
	name                        string
	ordinal                     int64
	created, started, completed historyJobPos
}

func (j historyRawJob) span(c historyJobClock) historyJobSpan {
	return historyJobSpan{j.name, j.ordinal, c.at(j.created), c.at(j.started), c.at(j.completed)}
}

// historyWorkflowJobs plans every job of a successful first attempt. The
// agent job spans the root session exactly; the other jobs divide the time
// before and after it. Other conclusions keep only the agent job because the
// fitted evidence covers successful attempts only.
func historyWorkflowJobs(run HistoricalRun, seed int64, runStart, sessionStart, sessionEnd, completion time.Time) []historyJobSpan {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f6273, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	draw := func(knots [7]int) float64 { return float64(historyClockQuantile(rng.Float64(), knots)) }
	gap := func() float64 {
		if rng.Float64() < historyJobGapShare {
			return 1000
		}
		return 0
	}
	// Draw everything up front in a fixed order so a structure never shifts
	// the draws of another job.
	cohort := weightedIndex(rng.IntN(historyJobCoreWeight+historyJobEvalsWeight+historyJobPrefilterWeight),
		historyJobCoreWeight, historyJobEvalsWeight)
	evals, prefilter := cohort >= 1, cohort == 2
	lead := float64(1000 * weightedIndex(rng.IntN(53), 3, 44))
	tail := float64(1000 * weightedIndex(rng.IntN(52), 15))

	type timed struct{ queue, duration float64 }
	drawJob := func(f historyJobFit) timed { return timed{draw(f.queue), draw(f.duration)} }
	preActivation, activation, prefilterJob := drawJob(historyJobPreActivation), drawJob(historyJobActivation), drawJob(historyJobPrefilter)
	preGaps := [...]float64{gap(), gap(), gap()}
	agentQueue := draw(historyJobAgentQueue)
	detection, evalsJob, safeOutputs, pushEvals, conclusion :=
		drawJob(historyJobDetection), drawJob(historyJobEvals), drawJob(historyJobSafeOutputs), drawJob(historyJobPushEvals), drawJob(historyJobConclusion)
	postGaps := [...]float64{gap(), gap(), gap(), gap(), gap()}

	var preJobs, postJobs []historyRawJob
	lay := func(jobs *[]historyRawJob, name string, ordinal int64, from historyJobPos, job timed) historyJobPos {
		started := from.plus(job.queue, 0)
		end := started.plus(job.duration, 0)
		*jobs = append(*jobs, historyRawJob{name, ordinal, from, started, end})
		return end
	}

	pos := lay(&preJobs, "pre_activation", 1, historyJobPos{fixed: lead}, preActivation).plus(0, preGaps[0])
	pos = lay(&preJobs, "activation", 2, pos, activation).plus(0, preGaps[1])
	if prefilter {
		pos = lay(&preJobs, "prefilter", 3, pos, prefilterJob).plus(0, preGaps[2])
	}
	agentCreated, agentStarted := pos, pos.plus(agentQueue, 0)
	preClock := newHistoryJobClock(runStart, sessionStart.Sub(runStart), agentStarted)
	jobs := make([]historyJobSpan, 0, 9)
	for _, job := range preJobs {
		jobs = append(jobs, job.span(preClock))
	}
	jobs = append(jobs, historyJobSpan{"agent", 0, preClock.at(agentCreated), sessionStart, sessionEnd})

	// The evals branch and safe_outputs run in parallel after detection; the
	// conclusion job waits for the slower branch.
	detectionEnd := lay(&postJobs, "detection", 4, historyJobPos{fixed: postGaps[0]}, detection)
	branchEnd := lay(&postJobs, "safe_outputs", 6, detectionEnd.plus(0, postGaps[1]), safeOutputs)
	if evals {
		evalsEnd := lay(&postJobs, "evals", 5, detectionEnd.plus(0, postGaps[2]), evalsJob)
		pushEnd := lay(&postJobs, "push_evals_state", 7, evalsEnd.plus(0, postGaps[3]), pushEvals)
		if pushEnd.total() > branchEnd.total() {
			branchEnd = pushEnd
		}
	}
	end := lay(&postJobs, "conclusion", 8, branchEnd.plus(0, postGaps[4]), conclusion).plus(0, tail)
	postClock := newHistoryJobClock(sessionEnd, completion.Sub(sessionEnd), end)
	for _, job := range postJobs {
		jobs = append(jobs, job.span(postClock))
	}
	// List jobs as GitHub does: by creation second, then workflow order.
	order := [...]string{"pre_activation", "activation", "prefilter", "agent", "detection", "evals", "safe_outputs", "push_evals_state", "conclusion"}
	slices.SortStableFunc(jobs, func(a, b historyJobSpan) int {
		if c := a.created.Truncate(time.Second).Compare(b.created.Truncate(time.Second)); c != 0 {
			return c
		}
		return slices.Index(order[:], a.name) - slices.Index(order[:], b.name)
	})
	return jobs
}

// weightedIndex maps a draw over the total weight to the index of the weight
// bucket that holds it; the last bucket has the remaining weight.
func weightedIndex(draw int, weights ...int) int {
	for i, weight := range weights {
		if draw < weight {
			return i
		}
		draw -= weight
	}
	return len(weights)
}

func historyWorkflowJobID(run HistoricalRun, ordinal int64) int64 {
	if ordinal == 0 {
		return run.attemptResourceID()
	}
	return historyWorkflowJobIDBase + run.ID*16 + ordinal
}

// historyWorkflowJobLog is a closed-vocabulary runner log for a job other than
// the agent. It carries only the clocks the job listing already reports.
func historyWorkflowJobLog(span historyJobSpan) []byte {
	const layout = "2006-01-02T15:04:05.000Z"
	return fmt.Appendf(nil, "%s Job started.\n%s Job completed.\n",
		span.started.Truncate(time.Second).UTC().Format(layout), span.completed.Truncate(time.Second).UTC().Format(layout))
}
