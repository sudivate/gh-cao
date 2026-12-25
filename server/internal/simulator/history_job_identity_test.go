package simulator

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHistoryJobIdentityFields(t *testing.T) {
	scenario := Scenario{Name: "job-identity", Seed: 42, Repositories: 2, RenameRepositories: true,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	const repository = "simulator/repo-00001-renamed"
	id := int64(0)
	skippedID := int64(0)
	for offset := range 32 {
		run := scenario.HistoricalRun(0, offset)
		skipped := run.Conclusion != nil && *run.Conclusion == "skipped"
		if skipped && skippedID == 0 {
			skippedID = run.ID
		}
		if !skipped && id == 0 {
			id = run.ID
		}
	}
	if id == 0 || skippedID == 0 {
		t.Fatalf("scenario needs a skipped and a non-skipped run: %d %d", id, skippedID)
	}
	path := fmt.Sprintf("/api/v3/repos/%s/actions/runs/%d/attempts/1/jobs", repository, id)
	body := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK).Body.Bytes()
	var listing struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(body, &listing); err != nil || len(listing.Jobs) != 1 {
		t.Fatalf("invalid listing %s: %v", body, err)
	}
	job := listing.Jobs[0]
	want := map[string]any{
		"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
		"run_url":         fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", repository, id),
		"url":             fmt.Sprintf("https://api.github.com/repos/%s/actions/jobs/%d", repository, id),
		"html_url":        fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repository, id, id),
		"check_run_url":   fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", repository, id),
		"runner_group_id": float64(0), "runner_group_name": "GitHub Actions",
	}
	for key, value := range want {
		if job[key] != value {
			t.Errorf("%s: got %v, want %v", key, job[key], value)
		}
	}
	runner, _ := job["runner_id"].(float64)
	if runner <= 0 || job["runner_name"] != fmt.Sprintf("GitHub Actions %d", int64(runner)) {
		t.Errorf("invalid runner fields: %v %v", job["runner_id"], job["runner_name"])
	}
	labels, _ := job["labels"].([]any)
	if len(labels) != 1 || (labels[0] != "ubuntu-24.04" && labels[0] != "ubuntu-latest") {
		t.Errorf("invalid labels: %v", job["labels"])
	}
	nodeID, _ := job["node_id"].(string)
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(nodeID, "CR_"))
	if err != nil || len(raw) != 16 || raw[0] != 0x93 || raw[2] != 0xce || raw[7] != 0xcf || raw[15] != byte(id) {
		t.Errorf("invalid check-run node id %q: %v", nodeID, err)
	}

	skippedPath := fmt.Sprintf("/api/v3/repos/%s/actions/runs/%d/attempts/1/jobs", repository, skippedID)
	var skipped struct {
		Jobs []map[string]any `json:"jobs"`
	}
	skippedBody := requestHistoryJobs(t, api, http.MethodGet, skippedPath, "", http.StatusOK).Body.Bytes()
	if err := json.Unmarshal(skippedBody, &skipped); err != nil || len(skipped.Jobs) != 1 {
		t.Fatalf("invalid skipped listing %s: %v", skippedBody, err)
	}
	for _, key := range []string{"runner_id", "runner_name", "runner_group_id", "runner_group_name"} {
		if value, present := skipped.Jobs[0][key]; !present || value != nil {
			t.Errorf("skipped job %s: got %v (present=%v), want null", key, value, present)
		}
	}

	again := requestHistoryJobs(t, newHistoryJobsAPI(t, scenario), http.MethodGet, path, "", http.StatusOK).Body.Bytes()
	if string(again) != string(body) {
		t.Fatal("job identity is not deterministic for a fixed seed")
	}
	other := scenario
	other.Seed = 43
	if got := requestHistoryJobs(t, newHistoryJobsAPI(t, other), http.MethodGet, path, "", http.StatusOK).Body.Bytes(); string(got) == string(body) {
		t.Fatal("job identity ignores the scenario seed")
	}
}

func TestHistoryRunnerIDMatchesFittedDistribution(t *testing.T) {
	start := time.Unix(historyRunnerAnchorUnix, 0).UTC()
	const jobs = 60000
	residuals := make([]float64, 0, jobs)
	ubuntu := 0
	for i := range jobs {
		// 600 hours with 100 jobs per hour exercises both noise terms.
		started := start.Add(time.Duration(i/100)*time.Hour + time.Duration(i%100)*30*time.Second)
		id := int64(i + 1)
		trend := historyRunnerAnchorID + historyRunnerRatePerS*float64(started.Unix()-historyRunnerAnchorUnix)
		residuals = append(residuals, float64(historyRunnerID(7, id, started))-trend)
		if historyAgentLabel(7, id) == "ubuntu-24.04" {
			ubuntu++
		}
	}
	slices.Sort(residuals)
	sd := math.Hypot(historyRunnerHourSD, historyRunnerJobSD)
	for _, tc := range []struct{ p, z float64 }{{0.05, -1.645}, {0.95, 1.645}} {
		got := residuals[int(tc.p*jobs)]
		if want := tc.z * sd; math.Abs(got-want) > 0.15*math.Abs(want) {
			t.Errorf("runner residual p%.0f: got %.0f, want %.0f ±15%%", tc.p*100, got, want)
		}
	}
	if median := residuals[jobs/2]; math.Abs(median) > 0.15*sd {
		t.Errorf("runner residual median %.0f is not near zero", median)
	}
	if share := float64(ubuntu) / jobs; math.Abs(share-historyAgentLabelUbuntu2) > 0.02 {
		t.Errorf("ubuntu-24.04 share %.3f, want %.2f", share, historyAgentLabelUbuntu2)
	}
	// Jobs in one hour share the hour offset, so within-hour spread is the
	// per-job term only.
	within := make([]float64, 0, 100)
	for i := range 100 {
		within = append(within, float64(historyRunnerID(7, int64(i+1), start.Add(time.Duration(i)*time.Second))))
	}
	mean := 0.0
	for _, v := range within {
		mean += v
	}
	mean /= 100
	variance := 0.0
	for i, v := range within {
		d := v - mean - historyRunnerRatePerS*float64(i)
		variance += d * d
	}
	if got := math.Sqrt(variance / 100); got > 1.5*historyRunnerJobSD || got < 0.6*historyRunnerJobSD {
		t.Errorf("within-hour runner spread %.0f, want about %.0f", got, historyRunnerJobSD)
	}
}
