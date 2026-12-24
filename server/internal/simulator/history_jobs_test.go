package simulator

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"
)

type historyJobResponse struct {
	Total int `json:"total_count"`
	Jobs  []struct {
		ID         int64   `json:"id"`
		RunID      int64   `json:"run_id"`
		Attempt    int     `json:"run_attempt"`
		SHA        string  `json:"head_sha"`
		Name       string  `json:"name"`
		Status     string  `json:"status"`
		Conclusion *string `json:"conclusion"`
	} `json:"jobs"`
}

func requestHistoryJobs(t *testing.T, api *API, method, path, etag string, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	req.Header.Set("If-None-Match", etag)
	response := httptest.NewRecorder()
	api.ServeHTTP(response, req)
	if response.Code != want {
		t.Fatalf("%s %s: got %d, want %d; body=%s", method, path, response.Code, want, response.Body)
	}
	if want < 500 && response.Header().Get("X-RateLimit-Resource") != "core" {
		t.Fatalf("%s %s: missing core rate headers", method, path)
	}
	return response
}

func newHistoryJobsAPI(t *testing.T, scenario Scenario) *API {
	t.Helper()
	api, err := NewAPIHandler(scenario, 1)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func TestHistoryAttemptJobs(t *testing.T) {
	scenario := Scenario{Name: "attempt-jobs", Seed: 42, Repositories: 2, RenameRepositories: true,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	const attempt = "/repos/simulator/repo-00001-renamed/actions/runs/17/attempts/1"
	const jobs = attempt + "/jobs"
	response := requestHistoryJobs(t, api, http.MethodGet, "/api/v3"+jobs+"?per_page=1", "", http.StatusOK)
	etag := response.Header().Get("ETag")
	var first historyJobResponse
	if err := json.Unmarshal(response.Body.Bytes(), &first); err != nil || first.Total != 1 || len(first.Jobs) != 1 || etag == "" ||
		response.Header().Get("Link") != "" || response.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("invalid first jobs page: %+v, %v, %v", first, response.Header(), err)
	}
	var run struct {
		HistoricalRun
		SHA string `json:"head_sha"`
	}
	responseRun := requestHistoryJobs(t, api, http.MethodGet, attempt, "", http.StatusOK)
	job := first.Jobs[0]
	if err := json.Unmarshal(responseRun.Body.Bytes(), &run); err != nil || job.ID != 17 || job.RunID != run.ID || job.Attempt != run.Attempt ||
		len(job.SHA) != 40 || job.SHA != run.SHA || job.Name != "agent" || job.Status != run.Status ||
		(job.Conclusion == nil) != (run.Conclusion == nil) || (job.Conclusion != nil && *job.Conclusion != *run.Conclusion) {
		t.Fatalf("job does not match its attempt: job=%+v run=%+v err=%v", job, run, err)
	}

	reset := newHistoryJobsAPI(t, scenario)
	second := requestHistoryJobs(t, reset, http.MethodGet, jobs+"?per_page=1&page=2", etag, http.StatusOK)
	var empty historyJobResponse
	if err := json.Unmarshal(second.Body.Bytes(), &empty); err != nil || empty.Total != 1 || empty.Jobs == nil || len(empty.Jobs) != 0 ||
		second.Header().Get("Link") != "" || second.Header().Get("ETag") == "" || second.Header().Get("ETag") == etag {
		t.Fatalf("invalid empty jobs page: %+v, %v, %v", empty, second.Header(), err)
	}
	repeated := requestHistoryJobs(t, reset, http.MethodGet, jobs+"?per_page=100&page=1", "", http.StatusOK)
	if !bytes.Equal(response.Body.Bytes(), repeated.Body.Bytes()) || repeated.Header().Get("ETag") != etag {
		t.Fatal("page content depended on request order or API instance")
	}
	if cached := requestHistoryJobs(t, reset, http.MethodGet, jobs, "W/"+etag, http.StatusNotModified); cached.Header().Get("ETag") != etag || cached.Body.Len() != 0 {
		t.Fatal("304 must retain the ETag without a body")
	}
	for _, query := range []string{"?page=0", "?page=invalid", "?per_page=101"} {
		if invalid := requestHistoryJobs(t, api, http.MethodGet, jobs+query, "*", http.StatusBadRequest); invalid.Header().Get("ETag") != "" {
			t.Fatal("invalid pagination must not return an ETag")
		}
	}
	for _, path := range []string{
		"/repos/simulator/repo-00001-renamed/actions/runs/017/attempts/1/jobs",
		"/repos/simulator/repo-00001-renamed/actions/runs/17/attempts/2/jobs",
		"/repos/simulator/repo-00001/actions/runs/17/attempts/1/jobs",
		"/repos/simulator/repo-00002/actions/runs/17/attempts/1/jobs",
		"/repos/unknown/repo-00001-renamed/actions/runs/17/attempts/1/jobs",
	} {
		if missing := requestHistoryJobs(t, api, http.MethodGet, path, "*", http.StatusNotFound); missing.Header().Get("ETag") != "" {
			t.Fatal("missing resources must not return an ETag")
		}
	}
	if denied := requestHistoryJobs(t, api, http.MethodPost, jobs, "*", http.StatusMethodNotAllowed); denied.Header().Get("Allow") != http.MethodGet {
		t.Fatal("attempt jobs must be GET-only")
	}
	deleted := scenario
	deleted.DeleteRepositories = true
	requestHistoryJobs(t, newHistoryJobsAPI(t, deleted), http.MethodGet, jobs, "", http.StatusNotFound)
	noHistory := scenario
	noHistory.History = nil
	requestHistoryJobs(t, newHistoryJobsAPI(t, noHistory), http.MethodGet, jobs, "", http.StatusNotFound)
}

func TestHistoryAttemptJobsUsesScenarioMiddleware(t *testing.T) {
	scenario := Scenario{Name: "attempt-jobs-faults", Repositories: 1,
		History:   &History{Days: 1, RunsPerDay: 1, AsOf: "2026-10-01T12:00:00Z"},
		API:       []APIWindow{{From: "0s", To: "1h", Mode: "intermittent", FailEvery: 2, FailureRate: 0.00001}},
		RateLimit: &APIRateLimit{Limit: 3, Window: "1h"}}
	api := newHistoryJobsAPI(t, scenario)
	const path = "/repos/simulator/repo-00001/actions/runs/1/attempts/1/jobs"
	first := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
	etag := first.Header().Get("ETag")
	for _, want := range []int{http.StatusServiceUnavailable, http.StatusNotModified, http.StatusForbidden} {
		requestHistoryJobs(t, api, http.MethodGet, path, etag, want)
	}
	if stats := api.Stats(); stats.Metered != 4 || stats.RateLimited != 1 {
		t.Fatalf("unexpected quota counters: %+v", stats)
	}
}

func TestHistoryAttemptJobsPreservesRevisionFit(t *testing.T) {
	const repositories, runsPerRepository = 16, 512
	scenario := Scenario{Name: "attempt-jobs-revisions", Seed: 42, Repositories: repositories,
		History: &History{Days: 1, RunsPerDay: runsPerRepository, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	groups := map[string]int{}
	for repo := range repositories {
		for offset := range runsPerRepository {
			id := int64(repo*runsPerRepository + offset + 1)
			path := fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", repositoryName(repo), id)
			response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
			var page historyJobResponse
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || page.Total != 1 || len(page.Jobs) != 1 ||
				page.Jobs[0].RunID != id || len(page.Jobs[0].SHA) != 40 {
				t.Fatalf("invalid exact-attempt job page: %+v (%v)", page, err)
			}
			groups[page.Jobs[0].SHA]++
		}
	}
	sizes := make([]int, 0, len(groups))
	var frequencies [5]int
	for _, n := range groups {
		if n > 4 {
			t.Fatalf("unexpected revision group size %d", n)
		}
		sizes = append(sizes, n)
		frequencies[n]++
	}
	slices.Sort(sizes)
	var quantiles [5]int
	for i, rank := range []int{5, 25, 50, 75, 95} {
		quantiles[i] = sizes[(rank*len(sizes)+99)/100-1]
	}
	var maxError float64
	for i, count := range []int{5, 19, 2, 2} {
		delta := math.Abs(float64(frequencies[i+1])/float64(len(sizes)) - float64(count)/28)
		maxError = max(maxError, delta)
	}
	t.Logf("revision groups n=%d counts=%v p5/p25/p50/p75/p95=%v max fitted category error=%.4f", len(sizes), frequencies[1:], quantiles, maxError)
	if quantiles != [5]int{1, 2, 2, 2, 4} || maxError > 0.015 {
		t.Fatal("jobs did not preserve the existing empirical revision fit")
	}
}

func historyJobMetadataFor(t *testing.T, scenario Scenario, path string) map[string]any {
	t.Helper()
	response := requestHistoryJobs(t, newHistoryJobsAPI(t, scenario), http.MethodGet, path, "", http.StatusOK)
	var body struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Jobs) != 1 {
		t.Fatalf("invalid jobs: %v %s", err, response.Body)
	}
	return body.Jobs[0]
}

func TestHistoryAttemptJobMetadata(t *testing.T) {
	scenario := Scenario{Name: "job-metadata", Seed: 7, Repositories: 2,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	const path = "/repos/simulator/repo-00002/actions/runs/49/attempts/1/jobs"
	job := historyJobMetadataFor(t, scenario, path)
	repository := scenario.historyRepositoryName(2)
	id := int64(job["id"].(float64))
	runID := int64(job["run_id"].(float64))
	runnerID := int64(job["runner_id"].(float64))
	want := map[string]any{
		"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
		"run_url":       fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", repository, runID),
		"url":           fmt.Sprintf("https://api.github.com/repos/%s/actions/jobs/%d", repository, id),
		"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repository, runID, id),
		"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", repository, id),
		"runner_name":   fmt.Sprintf("GitHub Actions %d", runnerID), "runner_group_name": "GitHub Actions", "runner_group_id": float64(0),
		"node_id": historyJobNodeID(2, id),
	}
	for key, value := range want {
		if job[key] != value {
			t.Fatalf("%s = %v, want %v", key, job[key], value)
		}
	}
	if labels, ok := job["labels"].([]any); !ok || len(labels) != 1 || (labels[0] != "ubuntu-latest" && labels[0] != "ubuntu-24.04") || runnerID < 1 {
		t.Fatalf("invalid runner identity: %v", job)
	}
	if !reflect.DeepEqual(job, historyJobMetadataFor(t, scenario, path)) {
		t.Fatal("job metadata is not deterministic for a fixed seed")
	}
	other := scenario
	other.Seed = 8
	if reflect.DeepEqual(job["runner_id"], historyJobMetadataFor(t, other, path)["runner_id"]) {
		t.Fatal("runner identity must depend on the scenario seed")
	}
	// Real job node IDs decode to the msgpack array [0, repository, job].
	raw, err := base64.RawURLEncoding.DecodeString(historyJobNodeID(2, 159133007483)[3:])
	if err != nil || len(raw) != 16 || raw[0] != 0x93 || binary.BigEndian.Uint64(raw[8:]) != 159133007483 {
		t.Fatalf("invalid node ID encoding: %v %x", err, raw)
	}
	if got := historyJobNodeID(2, 159133007483); got != "CR_kwDOAAAAAs8AAAAlDRD-ew" {
		t.Fatalf("node ID = %s", got)
	}
}

// Fitted evidence: 464 job listings, 60 runs, 2026-12-24 (4.1 hours).
func TestHistoryJobRunnerIdentityDistribution(t *testing.T) {
	const samples = 6000
	pinned := 0
	var offsets []float64
	var scenario Scenario
	scenario.Seed = 3
	start := time.Unix(historyRunnerAnchorTime, 0).UTC()
	for i := range samples {
		// One hour bucket per sample so hourly and per-job offsets are both drawn.
		started := start.Add(time.Duration(i) * time.Hour)
		run := HistoricalRun{ID: int64(1000 + i), Attempt: 1}
		meta := scenario.historyJobMetadata(1, run, started)
		if meta["labels"].([]string)[0] == "ubuntu-24.04" {
			pinned++
		}
		expected := float64(historyRunnerAnchorID) + historyRunnerRate*started.Sub(start).Seconds()
		offsets = append(offsets, float64(meta["runner_id"].(int64))-expected)
	}
	if share := float64(pinned) / samples; math.Abs(share-historyAgentPinnedShare) > 0.03 {
		t.Fatalf("pinned label share %.3f, want %.2f", share, historyAgentPinnedShare)
	}
	slices.Sort(offsets)
	// Normal with sd sqrt(3300^2 + 1600^2) ~= 3667: p5/p95 = +-1.645 sd.
	sd := math.Hypot(historyRunnerHourSD, historyRunnerJobSD)
	for _, quantile := range []struct{ p, z float64 }{{0.05, -1.645}, {0.5, 0}, {0.95, 1.645}} {
		got := offsets[int(quantile.p*float64(samples-1))]
		if want := quantile.z * sd; math.Abs(got-want) > 0.15*sd {
			t.Fatalf("runner offset p%.0f = %.0f, want %.0f", quantile.p*100, got, want)
		}
	}
	// Runner IDs within one hour share an offset: neighbours differ by far less
	// than independent draws would.
	a := scenario.historyJobMetadata(1, HistoricalRun{ID: 5000, Attempt: 1}, start)["runner_id"].(int64)
	b := scenario.historyJobMetadata(1, HistoricalRun{ID: 5001, Attempt: 1}, start)["runner_id"].(int64)
	if math.Abs(float64(a-b)) > 6*math.Sqrt2*historyRunnerJobSD {
		t.Fatalf("same-hour runner IDs %d and %d are not correlated", a, b)
	}
}
