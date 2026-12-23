package simulator

import (
	"math"
	"math/rand/v2"
	"time"
)

// historyAgentStep is one step of the fixed gh-aw agent job template. Durations
// are log-normal with the given mean seconds and log-scale sigma; the Execute
// step is derived from the root session instead of drawn.
type historyAgentStep struct {
	name        string
	mean, sigma float64
}

const (
	historyExecuteStep = 30 // index of the engine step in historyAgentSteps
	historyPostSteps   = 4  // trailing post-job steps, numbered after the main steps
)

// Fitted from the 33 successful GitHub Copilot agent jobs (57 steps present in
// every job; workflow-specific extras are omitted) of one canonical repository,
// 2026-12-23 12:15-19:47Z. Means are the observed step means in seconds; sigma
// is moment-matched to the observed variance less whole-second timestamp noise
// for steps averaging at least 1.5s, and 0.8 for shorter steps.
var historyAgentSteps = [...]historyAgentStep{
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
	{"Execute GitHub Copilot CLI", 0, 0}, // session-owned; duration derives from the root session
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

// Bounded empirical quantile tables in milliseconds at ranks 0, .05, .25, .5,
// .75, .95, 1. Queue is the agent job created_at to started_at delay (133 agent
// jobs pooled over 2026-12-22/23); the others are from the 33 Copilot jobs above:
// first step after the job start, last step to job completion, runner start of
// the engine step before the first session event, and the engine step end after
// the last session event.
var (
	historyJobQueueMillis    = [7]int{1700, 2000, 2800, 6300, 7300, 18700, 22300}
	historyJobFirstMillis    = [7]int{0, 500, 1000, 1000, 1000, 1500, 2000}
	historyJobLastMillis     = [7]int{1000, 1200, 2000, 2000, 3500, 5000, 6000}
	historyExecuteLeadMillis = [7]int{24000, 25000, 28700, 31500, 32400, 34200, 36000}
	historyExecuteTailMillis = [7]int{1000, 2700, 3100, 5900, 32500, 98400, 120000}
)

const (
	// Shared runner-load latent: queue, setup and teardown rise together
	// (observed rank correlation of queue with teardown 0.51, n=33).
	historyJobQueueLoading = 0.7
	historyJobStepLoading  = 0.15
)

type historyAgentJob struct {
	created, started, completed time.Time
	steps                       []historyJobStepTiming
}

type historyJobStepTiming struct {
	name       string
	number     int
	conclusion string
	start, end time.Time
}

// historyAgentJobFor plans the agent job around the root session. It reports
// false for runs without a session (no recorded outcome, or skipped), which
// keep the zero-length job without steps.
func historyAgentJobFor(run HistoricalRun, seed int64) (historyAgentJob, bool) {
	if run.Conclusion == nil || (*run.Conclusion != "success" && *run.Conclusion != "failure") {
		return historyAgentJob{}, false
	}
	_, times, err := buildHistorySession("", run, seed, false)
	if err != nil {
		return historyAgentJob{}, false
	}
	// A separate stream keeps every other draw unchanged.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x57e95b0b, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	latent := rng.NormFloat64()
	rank := func(loading float64) float64 {
		return historyNormalCDF(loading*latent + math.Sqrt(1-loading*loading)*rng.NormFloat64())
	}
	millis := func(table [7]int, rank float64) time.Duration {
		return time.Duration(historyClockQuantile(rank, table)) * time.Millisecond
	}
	queue := millis(historyJobQueueMillis, rank(historyJobQueueLoading))
	first := millis(historyJobFirstMillis, rng.Float64())
	last := millis(historyJobLastMillis, rng.Float64())
	lead := millis(historyExecuteLeadMillis, rng.Float64())
	tail := millis(historyExecuteTailMillis, rng.Float64())
	loading := historyJobStepLoading
	durations := make([]time.Duration, len(historyAgentSteps))
	var setup, teardown time.Duration
	for i, step := range historyAgentSteps {
		noise := rng.NormFloat64()
		if i == historyExecuteStep {
			continue
		}
		z := loading*latent + math.Sqrt(1-loading*loading)*noise
		seconds := step.mean * math.Exp(step.sigma*z-step.sigma*step.sigma/2)
		durations[i] = time.Duration(seconds * float64(time.Second))
		if i < historyExecuteStep {
			setup += durations[i]
		} else {
			teardown += durations[i]
		}
	}
	// Fit the work before the session into the time since the run started and
	// the work after it into the time before the run ends. Runs without the
	// fitted lead (non-success) compress to the run boundaries rather than
	// starting before the run.
	shrink := func(room, need time.Duration) float64 {
		if need <= 0 || room >= need {
			return 1
		}
		return math.Max(0, float64(room)/float64(need))
	}
	before := shrink(times.start.Sub(run.startedAt().UTC()), queue+first+setup+lead)
	after := shrink(times.completion.Sub(times.end), tail+teardown+last)
	scale := func(d time.Duration, factor float64) time.Duration { return time.Duration(float64(d) * factor) }
	var setupSum time.Duration
	for i := range durations {
		if i < historyExecuteStep {
			durations[i] = scale(durations[i], before)
			setupSum += durations[i]
		} else {
			durations[i] = scale(durations[i], after)
		}
	}
	execStart := times.start.Add(-scale(lead, before))
	cursor := execStart.Add(-setupSum)
	job := historyAgentJob{started: cursor.Add(-scale(first, before))}
	job.created = job.started.Add(-scale(queue, before))
	main := len(historyAgentSteps) - historyPostSteps
	for i, step := range historyAgentSteps {
		timing := historyJobStepTiming{name: step.name, number: i + 1, conclusion: "success", start: cursor}
		switch {
		case i == historyExecuteStep:
			if *run.Conclusion != "success" {
				timing.conclusion = *run.Conclusion
			}
			cursor = times.end.Add(scale(tail, after))
		case i >= main:
			// Post steps are numbered from 2N-3 for N main steps.
			timing.number = 2*main - 3 + (i - main)
			cursor = cursor.Add(durations[i])
		default:
			cursor = cursor.Add(durations[i])
		}
		timing.end = cursor
		job.steps = append(job.steps, timing)
	}
	job.completed = cursor.Add(scale(last, after))
	return job, true
}

func historyNormalCDF(x float64) float64 { return 0.5 * math.Erfc(-x/math.Sqrt2) }

func historyJobTimestamp(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func (job historyAgentJob) stepsPayload() []any {
	out := make([]any, 0, len(job.steps))
	for _, step := range job.steps {
		out = append(out, map[string]any{
			"name": step.name, "status": "completed", "conclusion": step.conclusion, "number": step.number,
			"started_at": historyJobTimestamp(step.start), "completed_at": historyJobTimestamp(step.end),
		})
	}
	return out
}
