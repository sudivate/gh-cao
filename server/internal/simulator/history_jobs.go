package simulator

import (
	"encoding/json"
	"net/http"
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
	// The scenario represents only the agent job. Its window and step
	// inventory wrap the root session; do not infer other runner jobs. The
	// per-job log route uses the same attempt-specific job ID.
	sha := s.historyRunSHA(index, offset)
	if sha == "" {
		writeNotFound(writer)
		return
	}
	jobs := []any{}
	if !run.cancelledBeforeAgent() {
		entry := map[string]any{
			"id": run.attemptResourceID(), "run_id": run.ID, "run_attempt": run.Attempt, "head_sha": sha, "name": "agent",
			"status": run.Status, "conclusion": run.Conclusion,
		}
		if planned, ok := historyAgentJobFor(run, s.Seed); ok {
			entry["created_at"] = historyJobTimestamp(planned.created)
			entry["started_at"] = historyJobTimestamp(planned.started)
			entry["completed_at"] = historyJobTimestamp(planned.completed)
			entry["steps"] = planned.stepsPayload()
		} else {
			// Without a session there is no window or step inventory to report.
			at := historyJobTimestamp(run.startedAt())
			entry["created_at"], entry["started_at"], entry["completed_at"], entry["steps"] = at, at, at, []any{}
		}
		jobs = append(jobs, entry)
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
