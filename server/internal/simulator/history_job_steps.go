package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyJobStep is one gh-aw compiler step of the agent job. Names come from
// the closed gh-aw job template, not from any workflow-specific content.
// Duration is log-normal with the given mean (seconds) and log-scale sigma.
type historyJobStep struct {
	name        string
	meanSeconds float64
	sigma       float64
}

const historyExecuteStepName = "Execute GitHub Copilot CLI"

// Fitted from the steps[] of 12 successful Copilot agent jobs from 2
// workflow cohorts in one repository, 2026-12-22 UTC (08:00-12:00). The mean is
// the mean of whole-second step clocks, which is unbiased for the continuous
// duration; sigma is the log-scale spread net of one-second clock rounding
// (0.8 for sub-second steps whose shape is not identifiable). Steps
// are contiguous, so the pre-session step sum has p5/p50/p95 of 69/77/97 s and
// the post-session sum 8/11/14 s on the same sample.
var historyPreSessionSteps = []historyJobStep{
	{"Set up job", 1.83, 0.2},
	{"Checkout actions folder", 7.0, 0.48},
	{"Setup Scripts", 7.58, 0.15},
	{"Set runtime paths", 0.05, 0.8},
	{"Mask OTLP telemetry headers", 0.05, 0.8},
	{"Checkout repository (gh-aw default)", 17.0, 0.21},
	{"Initialize agent execution evidence", 0.05, 0.8},
	{"Create gh-aw temp directory", 0.05, 0.8},
	{"Configure gh CLI for GitHub Enterprise", 0.05, 0.8},
	{"Download activation artifact", 2.67, 0.54},
	{"Configure Git credentials", 0.17, 0.8},
	{"Checkout PR branch", 1.25, 0.15},
	{"Install GitHub Copilot CLI", 7.67, 0.83},
	{"Install AWF binary", 2.17, 0.52},
	{"Determine automatic lockdown mode for GitHub MCP Server", 0.75, 0.8},
	{"Restore agent config folders from base branch", 0.17, 0.8},
	{"Restore inline sub-agents from activation artifact", 0.05, 0.8},
	{"Restore inline skills from activation artifact", 0.05, 0.8},
	{"Download container images", 16.08, 0.21},
	{"Prepare Safe Outputs Directories", 0.08, 0.8},
	{"Generate Safe Outputs Config", 0.17, 0.8},
	{"Generate Safe Outputs Tools", 0.08, 0.8},
	{"Start MCP Gateway", 11.17, 0.22},
	{"Mount MCP servers as CLIs", 0.08, 0.8},
	{"Record checkouts for threat detection", 0.17, 0.8},
	{"Clean credentials", 0.05, 0.8},
	{"Audit pre-agent workspace", 0.25, 0.8},
	{"Prepare model-routing conversation", 0.05, 0.8},
	{"Start CLI Proxy", 1.42, 0.19},
	{"Install trusted system prompt skills", 0.08, 0.8},
}

var historyPostSessionSteps = []historyJobStep{
	{"Verify and clean trusted system prompt skills", 0.05, 0.8},
	{"Stop CLI Proxy", 0.05, 0.8},
	{"Detect agent errors", 0.08, 0.8},
	{"Configure Git credentials after agent execution", 0.05, 0.8},
	{"Copy Copilot session state files to logs", 0.05, 0.8},
	{"Stop MCP Gateway", 1.08, 0.15},
	{"Redact secrets in logs", 1.42, 0.19},
	{"Validate recovery envelopes for staging uploads", 0.25, 0.8},
	{"Append agent step summary", 0.05, 0.8},
	{"Copy Safe Outputs", 0.08, 0.8},
	{"Ingest agent output", 0.17, 0.8},
	{"Parse agent logs for step summary", 1.08, 0.43},
	{"Parse MCP Gateway logs for step summary", 0.5, 0.8},
	{"Print firewall logs", 0.58, 0.8},
	{"Parse token usage for step summary", 0.25, 0.8},
	{"Print AWF reflect summary", 0.05, 0.8},
	{"Generate observability summary", 0.08, 0.8},
	{"Write agent output placeholder if missing", 0.05, 0.8},
	{"Emit OTLP job conclusion before artifacts", 1.0, 0.15},
	{"Validate recovery envelopes for final agent uploads", 0.42, 0.8},
	{"Upload agent output fallback artifact", 1.08, 0.43},
	{"Upload agent artifacts", 2.0, 0.28},
	{"Post Checkout repository (gh-aw default)", 0.08, 0.8},
	{"Post Setup Scripts", 0.05, 0.8},
	{"Post Checkout actions folder", 0.17, 0.8},
	{"Complete job", 0.08, 0.8},
}

// historyStepTime formats the whole-second runner clock GitHub reports.
func historyStepTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(time.RFC3339) }

// historyJobStepsRNG is a separate PRNG stream, so adding steps never shifts
// another simulator draw.
func historyJobStepsRNG(run HistoricalRun, seed int64) *rand.Rand {
	return rand.New(rand.NewPCG(uint64(seed)^0x57e95a9e, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
}

func historyStepDurations(rng *rand.Rand, steps []historyJobStep) []time.Duration {
	out := make([]time.Duration, len(steps))
	for i, step := range steps {
		// Independent per step: the pre-session sum spread of the sample is
		// no wider than independent log-normal steps predict.
		z := rng.NormFloat64()
		seconds := math.Exp(math.Log(step.meanSeconds) - step.sigma*step.sigma/2 + step.sigma*z)
		out[i] = time.Duration(seconds * float64(time.Second))
	}
	return out
}

func historyScaleDurations(durations []time.Duration, total, budget time.Duration) {
	if total <= budget {
		return
	}
	for i := range durations {
		durations[i] = time.Duration(float64(durations[i]) * float64(budget) / float64(total))
	}
}

// historyAgentJobSteps returns the agent job window and its steps[]. The
// Execute step is exactly the modeled session window; setup steps end where it
// starts and teardown steps follow it, bounded by the run's own clocks.
// ok is false when the run has no agent session (no conclusion or skipped).
func historyAgentJobSteps(run HistoricalRun, seed int64) (start, end time.Time, steps []any, ok bool) {
	if run.Conclusion == nil || *run.Conclusion == "skipped" {
		return time.Time{}, time.Time{}, nil, false
	}
	_, times, err := buildHistorySession("", run, seed, false)
	if err != nil {
		return time.Time{}, time.Time{}, nil, false
	}
	rng := historyJobStepsRNG(run, seed)
	pre := historyStepDurations(rng, historyPreSessionSteps)
	post := historyStepDurations(rng, historyPostSessionSteps)
	// Runner start-up before the first step was 1 s in all 12 jobs; the job
	// end follows the last step by 1-5 s (empirical p0/p5/p25/p50/p75/p95/p100).
	const lead = time.Second
	tail := time.Duration(historyClockQuantile(rng.Float64(), [7]int{1000, 1000, 2000, 3000, 4000, 5000, 5000})) * time.Millisecond

	preTotal := lead
	for _, d := range pre {
		preTotal += d
	}
	available := max(times.start.Sub(run.startedAt()), 0)
	if preTotal > available {
		// A non-success run has no modeled lead before its session; keep every
		// clock inside the run rather than start the job before the run.
		f := float64(available) / float64(preTotal)
		for i := range pre {
			pre[i] = time.Duration(float64(pre[i]) * f)
		}
		preTotal = available
	}
	start = times.start.Add(-preTotal)
	success := *run.Conclusion == "success"
	var postBudget time.Duration
	if success {
		postBudget = max(times.completion.Sub(times.end), 0)
	}
	postTotal := tail
	for _, d := range post {
		postTotal += d
	}
	if postTotal > postBudget {
		f := float64(postBudget) / float64(postTotal)
		for i := range post {
			post[i] = time.Duration(float64(post[i]) * f)
		}
		tail = time.Duration(float64(tail) * f)
	}

	total := len(historyPreSessionSteps) + 1 + len(historyPostSessionSteps)
	steps = make([]any, 0, total)
	mainSteps := 0
	for _, step := range historyPostSessionSteps {
		if !historyIsPostStep(step.name) {
			mainSteps++
		}
	}
	mainSteps += len(historyPreSessionSteps) + 1
	number, postNumber := 0, 2*mainSteps-4
	cursor := start.Add(lead)
	add := func(name, conclusion string, from time.Time, d time.Duration) time.Time {
		if historyIsPostStep(name) {
			postNumber++
			number = postNumber
		} else {
			number++
		}
		steps = append(steps, map[string]any{
			"name": name, "status": "completed", "conclusion": conclusion, "number": number,
			"started_at": historyStepTime(from), "completed_at": historyStepTime(from.Add(d)),
		})
		return from.Add(d)
	}
	for i, step := range historyPreSessionSteps {
		cursor = add(step.name, "success", cursor, pre[i])
	}
	cursor = add(historyExecuteStepName, *run.Conclusion, times.start, times.end.Sub(times.start))
	for i, step := range historyPostSessionSteps {
		conclusion := "success"
		if !success && !historyIsPostStep(step.name) {
			conclusion = "skipped"
		}
		cursor = add(step.name, conclusion, cursor, post[i])
	}
	return start, cursor.Add(tail), steps, true
}

func historyIsPostStep(name string) bool {
	return name == "Complete job" || (len(name) > 5 && name[:5] == "Post ")
}
