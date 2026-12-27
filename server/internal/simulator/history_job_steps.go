package simulator

import (
	"math"
	"math/rand/v2"
	"strings"
	"time"
)

// historyJobStepSpec is one step of the modeled agent job: its mean duration
// and the log-normal sigma that moment-matches the observed spread.
type historyJobStepSpec struct {
	name        string
	meanSeconds float64
	sigma       float64
}

// Step template and per-step log-normal parameters (mean seconds, sigma) fitted
// to 33 completed Copilot agent jobs of one workflow, 2026-12-23 12:15-19:47 UTC.
// A 65-job pi cohort on 2026-12-27 agrees on the shared infrastructure steps
// (checkout of actions, container download, MCP gateway start, artifact upload).
// Zero means are sub-second steps. Steps before the Execute step are setup, the
// "Post" steps and the final "Complete job" are runner cleanup.
var historyAgentJobSteps = [...]historyJobStepSpec{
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
	{"Complete job", 0, 0.8}}

const (
	historyExecuteStepName = "Execute GitHub Copilot CLI"
	// Rank correlation between the runner's queue time, setup and teardown
	// (shared load latent; queue/teardown correlation 0.51 in the same window).
	historyJobRunnerLoading = 0.43
)

// Bounded empirical quantile tables (ms at ranks 0, .05, .25, .5, .75, .95, 1).
// Queue: created_at to started_at of 91 agent jobs, 2026-12-22..24 (p50 6.3 s,
// p95 19 s). Execute lead: the Execute step starts this long before the first
// session event, 33 jobs (p50 31.5 s). Tail: last step end to completed_at.
var (
	historyJobQueueMillis = [7]int{1900, 2000, 2800, 6300, 7300, 19000, 23000}
	historyJobLeadMillis  = [7]int{23000, 24700, 28700, 31500, 32400, 34200, 35000}
	historyJobTailMillis  = [7]int{500, 1000, 2000, 3000, 4000, 5000, 6000}
)

type historyJobStep struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	Number      int    `json:"number"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
}

type historyAgentJobWindow struct {
	created, started, completed time.Time
	// executeStart/executeEnd bracket the Execute step around the root session.
	executeStart, executeEnd time.Time
	steps                    []historyJobStep
}

// historyModelsJobSteps reports whether the run has a modeled step inventory.
// Runs without a recorded conclusion are queued or in progress and skipped
// runs never reached the runner, so GitHub lists no steps for them.
func historyModelsJobSteps(run HistoricalRun) bool {
	return run.Conclusion != nil && (*run.Conclusion == "success" || *run.Conclusion == "failure")
}

func historyNormalRank(z float64) float64 { return 0.5 * (1 + math.Erf(z/math.Sqrt2)) }

// historyAgentJob lays queue, setup steps, the Execute step and teardown around
// the root session. The window cannot extend before the run starts or past the
// run's completion (or the safe-output delivery that follows the job), so runs
// with no such room, such as failed sessions, compress to zero-length steps.
func historyAgentJob(run HistoricalRun, seed int64, times historySessionTiming) historyAgentJobWindow {
	// Separate stream per attempt so every other draw stays unchanged.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f6273, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	load := rng.NormFloat64()
	correlated := func() float64 {
		return historyJobRunnerLoading*load + math.Sqrt(1-historyJobRunnerLoading*historyJobRunnerLoading)*rng.NormFloat64()
	}
	queue := historyClockQuantile(historyNormalRank(correlated()), historyJobQueueMillis)
	lead := historyClockQuantile(rng.Float64(), historyJobLeadMillis)
	durations := make([]int, len(historyAgentJobSteps))
	execute := -1
	for i, spec := range historyAgentJobSteps {
		e := correlated()
		if spec.name == historyExecuteStepName {
			execute = i
		}
		if spec.meanSeconds > 0 {
			durations[i] = int(spec.meanSeconds * 1000 * math.Exp(spec.sigma*e-spec.sigma*spec.sigma/2))
		}
	}
	tail := historyClockQuantile(rng.Float64(), historyJobTailMillis)

	runStart := run.startedAt().UTC()
	leadBound := int(times.start.Sub(runStart).Milliseconds())
	lead = min(lead, max(leadBound, 0))
	executeStart := times.start.Add(-time.Duration(lead) * time.Millisecond)
	room := int(executeStart.Sub(runStart).Milliseconds())
	setup := 0
	for _, d := range durations[:execute] {
		setup += d
	}
	if need := queue + setup; need > room {
		scale := float64(room) / float64(need)
		queue = int(float64(queue) * scale)
		for i := range durations[:execute] {
			durations[i] = int(float64(durations[i]) * scale)
		}
	}
	setup = 0
	for _, d := range durations[:execute] {
		setup += d
	}
	teardown := 0
	for _, d := range durations[execute+1:] {
		teardown += d
	}
	limit := times.completion
	if !times.issue.IsZero() && times.issue.Before(limit) {
		limit = times.issue
	}
	if after := int(limit.Sub(times.end).Milliseconds()); teardown+tail > after {
		scale := float64(max(after, 0)) / float64(teardown+tail)
		tail = int(float64(tail) * scale)
		for i := range durations[execute+1:] {
			durations[execute+1+i] = int(float64(durations[execute+1+i]) * scale)
		}
	}

	window := historyAgentJobWindow{executeStart: executeStart, executeEnd: times.end}
	window.started = executeStart.Add(-time.Duration(setup) * time.Millisecond)
	window.created = window.started.Add(-time.Duration(queue) * time.Millisecond)
	cursor := window.started
	// GitHub reserves a post slot for every main step: the post step of main
	// step k is numbered 2N+2-k and "Complete job" follows at 2N+1.
	numbers := make([]int, len(historyAgentJobSteps))
	mainNumber := map[string]int{}
	for i, spec := range historyAgentJobSteps {
		if !strings.HasPrefix(spec.name, "Post ") && spec.name != "Complete job" {
			mainNumber[spec.name] = len(mainNumber) + 1
			numbers[i] = len(mainNumber)
		}
	}
	main := len(mainNumber)
	for i, spec := range historyAgentJobSteps {
		switch {
		case spec.name == "Complete job":
			numbers[i] = 2*main + 1
		case strings.HasPrefix(spec.name, "Post "):
			numbers[i] = 2*main + 2 - mainNumber[strings.TrimPrefix(spec.name, "Post ")]
		}
	}
	steps := make([]historyJobStep, 0, len(historyAgentJobSteps))
	for i, spec := range historyAgentJobSteps {
		start := cursor
		end := start.Add(time.Duration(durations[i]) * time.Millisecond)
		conclusion := "success"
		if i == execute {
			start, end = executeStart, times.end
			if *run.Conclusion != "success" {
				conclusion = "failure"
			}
		}
		steps = append(steps, historyJobStep{
			Name: spec.name, Status: "completed", Conclusion: conclusion, Number: numbers[i],
			StartedAt:   start.Truncate(time.Second).Format(time.RFC3339),
			CompletedAt: end.Truncate(time.Second).Format(time.RFC3339),
		})
		cursor = end
	}
	window.steps = steps
	window.completed = cursor.Add(time.Duration(tail) * time.Millisecond)
	return window
}
