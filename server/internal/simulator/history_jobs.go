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
	// The scenario models the agent job and its steps around the root session.
	// Other runner jobs are not inferred from partial agent-session evidence.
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
			"status": run.Status, "conclusion": run.Conclusion, "steps": []any{},
		}
		at := run.startedAt().UTC().Format(time.RFC3339)
		job["created_at"], job["started_at"], job["completed_at"] = at, at, at
		if historyJobWindowModeled(run) {
			_, timing, _ := buildHistorySession("", run, s.Seed, false)
			timeline := historyAgentJobTimeline(run, s.Seed, timing)
			job["created_at"] = timeline.CreatedAt.UTC().Format(time.RFC3339)
			job["started_at"] = timeline.StartedAt.UTC().Format(time.RFC3339)
			job["completed_at"] = timeline.CompletedAt.UTC().Format(time.RFC3339)
			steps := make([]any, 0, len(timeline.Steps))
			for _, step := range timeline.Steps {
				steps = append(steps, map[string]any{
					"name": step.Name, "status": "completed", "conclusion": step.Conclusion, "number": step.Number,
					"started_at": step.StartedAt.UTC().Format(time.RFC3339), "completed_at": step.CompletedAt.UTC().Format(time.RFC3339),
				})
			}
			job["steps"] = steps
		} else if run.Attempt == 2 {
			job["completed_at"] = historyRunUpdatedAt(run, s.Seed).UTC().Format(time.RFC3339)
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
