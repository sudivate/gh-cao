package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyJobStepTemplate is one step of the agent job: its mean wall time in
// seconds and the log-normal sigma. Means and sigmas are aggregates over 33
// Copilot agent jobs of one repository, 2026-12-23T12:15Z..19:47Z. Steps with a
// mean below a second use the pooled sigma 0.8 of the sub-second steps.
var historyJobSteps = [...]struct {
	name        string
	mean, sigma float64
}{
	{"Set up job", 1.7, 0.34},
	{"Checkout actions folder", 8.94, 0.42},
	{"Setup Scripts", 7.82, 0.14},
	{"Set runtime paths", 0.03, 0.8},
	{"Mask OTLP telemetry headers", 0, 0.8},
	{"Checkout repository (gh-aw default)", 18.24, 0.28},
	{"Initialize agent execution evidence", 0.06, 0.8},
	{"Create gh-aw temp directory", 0.12, 0.8},
	{"Configure gh CLI for GitHub Enterprise", 0.03, 0.8},
	{"Download activation artifact", 1.67, 0.35},
	{"Configure Git credentials", 0.09, 0.8},
	{"Checkout PR branch", 1.12, 0.8},
	{"Install GitHub Copilot CLI", 7.58, 0.72},
	{"Install AWF binary", 1.64, 0.54},
	{"Determine automatic lockdown mode for GitHub MCP Server", 0.55, 0.8},
	{"Restore agent config folders from base branch", 0.24, 0.8},
	{"Restore inline sub-agents from activation artifact", 0.06, 0.8},
	{"Restore inline skills from activation artifact", 0.09, 0.8},
	{"Download container images", 17.15, 0.16},
	{"Prepare Safe Outputs Directories", 0.03, 0.8},
	{"Generate Safe Outputs Config", 0.15, 0.8},
	{"Generate Safe Outputs Tools", 0.06, 0.8},
	{"Start MCP Gateway", 11.64, 0.22},
	{"Mount MCP servers as CLIs", 0.12, 0.8},
	{"Record checkouts for threat detection", 0.19, 0.8},
	{"Clean credentials", 0.15, 0.8},
	{"Audit pre-agent workspace", 0.09, 0.8},
	{"Prepare model-routing conversation", 0, 0.8},
	{"Start CLI Proxy", 1.47, 0.8},
	{"Install trusted system prompt skills", 0.09, 0.8},
	{"Execute GitHub Copilot CLI", 283.45, 0.55},
	{"Verify and clean trusted system prompt skills", 0.03, 0.8},
	{"Stop CLI Proxy", 0.22, 0.8},
	{"Detect agent errors", 0.27, 0.8},
	{"Configure Git credentials after agent execution", 0.18, 0.8},
	{"Copy Copilot session state files to logs", 0.03, 0.8},
	{"Stop MCP Gateway", 1.03, 0.8},
	{"Redact secrets in logs", 1.06, 0.8},
	{"Validate recovery envelopes for staging uploads", 0.24, 0.8},
	{"Append agent step summary", 0.03, 0.8},
	{"Copy Safe Outputs", 0.21, 0.8},
	{"Ingest agent output", 0.21, 0.8},
	{"Parse agent logs for step summary", 0.85, 0.8},
	{"Parse MCP Gateway logs for step summary", 0.24, 0.8},
	{"Print firewall logs", 0.7, 0.8},
	{"Parse token usage for step summary", 0.3, 0.8},
	{"Print AWF reflect summary", 0.09, 0.8},
	{"Generate observability summary", 0.03, 0.8},
	{"Write agent output placeholder if missing", 0, 0.8},
	{"Emit OTLP job conclusion before artifacts", 1.09, 0.8},
	{"Validate recovery envelopes for final agent uploads", 0.12, 0.8},
	{"Upload agent output fallback artifact", 1.12, 0.8},
	{"Upload agent artifacts", 1.55, 0.18},
	{"Post Checkout repository (gh-aw default)", 0.39, 0.8},
	{"Post Setup Scripts", 0.18, 0.8},
	{"Post Checkout actions folder", 0.09, 0.8},
	{"Complete job", 0, 0.8},
}

const (
	// 1-based position of the engine step in historyJobSteps. The root session
	// runs inside it, after its container start-up lead.
	historyJobExecuteStep = 31
	// The last main step before the "Post" steps; the post steps count down
	// from 2*mainSteps-3 on GitHub, so the Complete job step is last.
	historyJobMainSteps = 53
	// A shared runner-speed latent loads every step and the queue draw. Fitted
	// on the same 33 jobs; see the quantile test for the resulting sums.
	historyJobRunnerLoading = 0.43
	historyJobQueueLoading  = 0.9
)

// Bounded empirical quantile tables in milliseconds at ranks 0, .05, .25,
// .5, .75, .95, 1: queue from 91 agent jobs (2026-12-22..24), the container
// start-up lead before the first session event from 33 Copilot jobs, and the
// gap between the Complete job step and the job completion from the same jobs.
var (
	historyJobQueueTable = [7]int{1900, 2000, 2800, 6300, 7300, 19000, 23000}
	historyJobLeadTable  = [7]int{23000, 24700, 28700, 31500, 32400, 34200, 36000}
	historyJobTailTable  = [7]int{500, 1000, 2000, 3000, 4000, 5000, 6000}
)

type historyJobStep struct {
	Name        string
	Number      int
	Conclusion  string
	StartedAt   time.Time
	CompletedAt time.Time
}

type historyJobTimeline struct {
	CreatedAt, StartedAt, CompletedAt time.Time
	Steps                             []historyJobStep
}

// historyJobWindowModeled reports whether the run has a root session around
// which the agent job runs. Skipped and unfinished runs keep a zero window.
func historyJobWindowModeled(run HistoricalRun) bool {
	if run.Conclusion == nil || run.cancelledBeforeAgent() {
		return false
	}
	switch *run.Conclusion {
	case "success", "failure", "cancelled":
		return true
	}
	return false
}

// historyAgentJobTimeline lays the job out around the root session: queue and
// setup steps precede the engine step, which starts one fitted lead before the
// session and ends with it; the post steps follow. When the run leaves less
// time than the drawn durations need (failed runs end with their session),
// the draws are scaled to fit rather than leaving the run window.
func historyAgentJobTimeline(run HistoricalRun, seed int64, timing historySessionTiming) historyJobTimeline {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f6273, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	load := rng.NormFloat64()
	const own = 0.9027 // sqrt(1-historyJobRunnerLoading^2)
	n := len(historyJobSteps)
	durations := make([]float64, n)
	for i, step := range historyJobSteps {
		z := historyJobRunnerLoading*load + own*rng.NormFloat64()
		// Moment-matched log-normal: the table value is the mean.
		durations[i] = step.mean * math.Exp(step.sigma*z-step.sigma*step.sigma/2)
	}
	zq := historyJobQueueLoading*load + math.Sqrt(1-historyJobQueueLoading*historyJobQueueLoading)*rng.NormFloat64()
	queue := float64(historyClockQuantile(0.5*(1+math.Erf(zq/math.Sqrt2)), historyJobQueueTable)) / 1000
	lead := float64(historyClockQuantile(rng.Float64(), historyJobLeadTable)) / 1000
	tail := float64(historyClockQuantile(rng.Float64(), historyJobTailTable)) / 1000

	var setup, teardown float64
	for i, d := range durations {
		switch {
		case i < historyJobExecuteStep-1:
			setup += d
		case i >= historyJobExecuteStep:
			teardown += d
		}
	}
	teardown += tail
	before := queue + setup + lead
	if room := timing.start.Sub(run.startedAt()).Seconds(); before > room {
		scale := max(room, 0) / before
		queue, lead = queue*scale, lead*scale
		for i := 0; i < historyJobExecuteStep-1; i++ {
			durations[i] *= scale
		}
		setup *= scale
	}
	after := timing.completion.Sub(timing.end).Seconds()
	if !timing.issue.IsZero() {
		after = min(after, timing.issue.Sub(timing.end).Seconds())
	}
	if teardown > after {
		scale := max(after, 0) / teardown
		for i := historyJobExecuteStep; i < n; i++ {
			durations[i] *= scale
		}
		teardown *= scale
		tail *= scale
	}
	at := func(seconds float64) time.Time {
		return timing.start.Add(time.Duration(math.Round(seconds*1000)) * time.Millisecond)
	}
	// Seconds are relative to the session start.
	executeStart := -lead
	cursor := executeStart - setup
	timeline := historyJobTimeline{CreatedAt: at(cursor - queue).Truncate(time.Second), StartedAt: at(cursor).Truncate(time.Second)}
	conclusion := "success"
	if run.Conclusion != nil && *run.Conclusion != "skipped" {
		conclusion = *run.Conclusion
	}
	timeline.Steps = make([]historyJobStep, 0, n)
	for i, step := range historyJobSteps {
		number := i + 1
		if number > historyJobMainSteps {
			number = 2*historyJobMainSteps - 3 + (number - historyJobMainSteps)
		}
		start := cursor
		switch {
		case number == historyJobExecuteStep:
			// The engine step ends with the session, not after a drawn time.
			cursor = timing.end.Sub(timing.start).Seconds()
		default:
			cursor += durations[i]
		}
		status := "success"
		if number == historyJobExecuteStep {
			status = conclusion
		}
		timeline.Steps = append(timeline.Steps, historyJobStep{Name: step.name, Number: number, Conclusion: status,
			StartedAt: at(start).Truncate(time.Second), CompletedAt: at(cursor).Truncate(time.Second)})
	}
	timeline.CompletedAt = at(cursor + tail).Truncate(time.Second)
	return timeline
}
