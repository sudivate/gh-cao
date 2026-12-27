package simulator

import (
	"encoding/json"
	"net/http"
	"time"
)

func (s Scenario) serveHistoryAttemptJobs(writer http.ResponseWriter, request *http.Request, repository, rawID, rawAttempt string) {
	writer.Header().Set("Content-Type", "application/json")
	index, offset, run, ok := s.historyRunByID(repository, rawID)
	if ok {
		run, ok = run.exactAttempt(rawAttempt)
	}
	if !ok {
		writeNotFound(writer)
		return
	}
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		writeHistoryRunsError(writer, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	// The scenario represents only the agent job. Its steps wrap the root
	// session; do not infer other runner jobs from agent-session evidence.
	// The per-job log route uses the same attempt-specific job ID.
	sha := s.historyRunSHA(index, offset)
	if sha == "" {
		writeNotFound(writer)
		return
	}
	jobs := []any{}
	if !run.cancelledBeforeAgent() {
		job := map[string]any{
			"id": run.attemptResourceID(), "run_id": run.ID, "run_attempt": run.Attempt, "head_sha": sha, "name": "agent",
			"status": run.Status, "conclusion": run.Conclusion,
		}
		if historyModelsJobSteps(run) {
			_, times, err := buildHistorySession("", run, s.Seed, false)
			if err != nil {
				writeHistoryRunsError(writer, http.StatusInternalServerError, "Invalid synthetic job listing")
				return
			}
			window := historyAgentJob(run, s.Seed, times)
			job["created_at"] = window.created.Truncate(time.Second).Format(time.RFC3339)
			job["started_at"] = window.started.Truncate(time.Second).Format(time.RFC3339)
			job["completed_at"] = window.completed.Truncate(time.Second).Format(time.RFC3339)
			job["steps"] = window.steps
		} else {
			// Queued, in-progress and skipped attempts have no step inventory.
			at := run.startedAt().UTC().Format(time.RFC3339)
			completed := at
			if run.Attempt == 2 {
				completed = historyRunUpdatedAt(run, s.Seed).UTC().Format(time.RFC3339Nano)
			}
			job["created_at"], job["started_at"], job["completed_at"], job["steps"] = at, at, completed, []historyJobStep{}
		}
		jobs = append(jobs, job)
	}
	start, end, page, valid := historyPage(request, len(jobs))
	if !valid {
		writeHistoryRunsError(writer, http.StatusBadRequest, "invalid attempt jobs pagination")
		return
	}
	body, err := json.Marshal(map[string]any{"total_count": len(jobs), "jobs": jobs[start:end]})
	if err != nil {
		writeHistoryRunsError(writer, http.StatusInternalServerError, "Invalid synthetic job listing")
		return
	}
	if end < len(jobs) {
		historyLink(writer, request, page)
	}
	writeConditionalJSON(writer, request, body)
}
