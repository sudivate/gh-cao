package simulator

import (
	"net/http"
	"strconv"
	"strings"
)

const historyJobLogStoragePrefix = "/synthetic-job-logs/"

func (s Scenario) allowHistoryLogDownload(w http.ResponseWriter, r *http.Request, run HistoricalRun, expiredMessage string) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeHistoryRunsError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return false
	}
	if run.Conclusion == nil || (*run.Conclusion != "success" && *run.Conclusion != "failure") {
		writeNotFound(w)
		return false
	}
	if _, expired := s.History.historyArchiveExpiry(run); expired {
		writeHistoryRunsError(w, http.StatusGone, expiredMessage)
		return false
	}
	return true
}

func (s Scenario) serveHistoryJobLog(w http.ResponseWriter, r *http.Request, repository, rawID, storageOrigin string) {
	w.Header().Set("Content-Type", "application/json")
	// Resolve the agent job without walking run or job pages.
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || rawID != strconv.FormatInt(id, 10) {
		writeNotFound(w)
		return
	}
	if id >= historyWorkflowJobIDBase {
		s.serveHistoryWorkflowJobLog(w, r, repository, id, rawID, storageOrigin)
		return
	}
	runID := id
	if id > historySecondAttemptIDBase {
		runID -= historySecondAttemptIDBase
	}
	_, _, run, ok := s.historyRunByID(repository, strconv.FormatInt(runID, 10))
	if !ok {
		writeNotFound(w)
		return
	}
	if id == runID {
		run = run.firstAttempt()
	}
	if id != run.attemptResourceID() || run.cancelledBeforeAgent() {
		writeNotFound(w)
		return
	}
	if !s.allowHistoryLogDownload(w, r, run, "Synthetic job logs have expired") {
		return
	}
	if storageOrigin != "" {
		w.Header().Set("Location", storageOrigin+historyJobLogStoragePrefix+repository+"/"+rawID+".txt")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusFound)
		return
	}
	log, err := historyAgentStepLog(run, s.Seed)
	if err != nil {
		writeHistoryRunsError(w, http.StatusInternalServerError, "Invalid synthetic job log")
		return
	}
	writeConditionalBody(w, r, "text/plain; charset=utf-8", log)
}

// serveHistoryWorkflowJobLog serves the runner log of a listed job other than
// the agent. Only successful first attempts list such jobs.
func (s Scenario) serveHistoryWorkflowJobLog(w http.ResponseWriter, r *http.Request, repository string, id int64, rawID, storageOrigin string) {
	offset := id - historyWorkflowJobIDBase
	_, _, run, ok := s.historyRunByID(repository, strconv.FormatInt(offset/16, 10))
	if !ok {
		writeNotFound(w)
		return
	}
	// The first attempt of a rerun parent failed and lists no such job.
	run = run.firstAttempt()
	var log []byte
	for _, span := range s.historyJobPlan(run) {
		if historyWorkflowJobID(run, span.ordinal) == id && span.ordinal != 0 {
			log = historyWorkflowJobLog(span)
		}
	}
	if log == nil {
		writeNotFound(w)
		return
	}
	if !s.allowHistoryLogDownload(w, r, run, "Synthetic job logs have expired") {
		return
	}
	if storageOrigin != "" {
		w.Header().Set("Location", storageOrigin+historyJobLogStoragePrefix+repository+"/"+rawID+".txt")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusFound)
		return
	}
	writeConditionalBody(w, r, "text/plain; charset=utf-8", log)
}

func (s Scenario) serveHistoryJobLogStorage(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, historyJobLogStoragePrefix), "/")
	if len(parts) != 3 {
		writeNotFound(w)
		return
	}
	id, ok := strings.CutSuffix(parts[2], ".txt")
	if !ok {
		writeNotFound(w)
		return
	}
	s.serveHistoryJobLog(w, r, parts[0]+"/"+parts[1], id, "")
}
