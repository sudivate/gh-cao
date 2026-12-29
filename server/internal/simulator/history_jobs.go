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
	// The existing scenario represents only the agent job. Do not infer other
	// runner jobs or a step inventory from partial agent-session evidence.
	// The per-job log route uses the same attempt-specific job ID.
	sha := s.historyRunSHA(index, offset)
	if sha == "" {
		writeNotFound(writer)
		return
	}
	jobs := []any{}
	if !run.cancelledBeforeAgent() {
		at := run.startedAt().UTC().Format(time.RFC3339)
		completed := at
		if run.Attempt == 2 {
			completed = historyRunUpdatedAt(run, s.Seed).UTC().Format(time.RFC3339Nano)
		}
		job := s.historyJobIdentityFields(index, run, run.attemptResourceID(), run.startedAt(), true)
		job["id"], job["run_id"], job["run_attempt"], job["head_sha"], job["name"] = run.attemptResourceID(), run.ID, run.Attempt, sha, "agent"
		job["status"], job["conclusion"] = run.Status, run.Conclusion
		job["created_at"], job["started_at"], job["completed_at"] = at, at, completed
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
