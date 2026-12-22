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
	// Successful attempts list the whole workflow job chain, fitted by
	// historyWorkflowJobs. Other conclusions have no job-level evidence and
	// keep only the agent job, which the per-job log route serves. Jobs other
	// than the agent have no log: that route answers 404.
	sha := s.historyRunSHA(index, offset)
	if sha == "" {
		writeNotFound(writer)
		return
	}
	jobs := []any{}
	job := func(id int64, name string, created, started, completed time.Time) map[string]any {
		return map[string]any{
			"id": id, "run_id": run.ID, "run_attempt": run.Attempt, "head_sha": sha, "name": name,
			"status": run.Status, "conclusion": run.Conclusion,
			"created_at": created.UTC().Format(time.RFC3339), "started_at": started.UTC().Format(time.RFC3339),
			"completed_at": completed.UTC().Format(time.RFC3339Nano),
		}
	}
	switch {
	case run.cancelledBeforeAgent():
	case run.Conclusion != nil && *run.Conclusion == "success":
		for _, span := range s.historyJobPlan(run) {
			jobs = append(jobs, job(historyWorkflowJobID(run, span.ordinal), span.name,
				span.created.Truncate(time.Second), span.started.Truncate(time.Second), span.completed.Truncate(time.Second)))
		}
	default:
		at := run.startedAt().UTC()
		completed := at.Truncate(time.Second)
		if run.Attempt == 2 {
			completed = historyRunUpdatedAt(run, s.Seed).UTC()
		}
		jobs = append(jobs, job(run.attemptResourceID(), "agent", at.Truncate(time.Second), at.Truncate(time.Second), completed))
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

// historyJobPlan is the full job chain of a successful attempt. Other
// attempts have no plan.
func (s Scenario) historyJobPlan(run HistoricalRun) []historyJobSpan {
	if run.Conclusion == nil || *run.Conclusion != "success" || run.cancelledBeforeAgent() {
		return nil
	}
	_, times, _ := buildHistorySession("", run, s.Seed, false)
	return historyWorkflowJobs(run, s.Seed, run.startedAt().UTC(), times.start, times.end, times.completion)
}
