package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHistoryAttemptJobIdentity(t *testing.T) {
	scenario := Scenario{Name: "job-identity", Seed: 42, Repositories: 2, RenameRepositories: true,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	repository := scenario.historyRepositoryName(1)
	list := func(id int) map[string]any {
		var body struct {
			Jobs []map[string]any `json:"jobs"`
		}
		response := requestHistoryJobs(t, api, http.MethodGet,
			"/repos/simulator/repo-00001-renamed/actions/runs/"+strconv.Itoa(id)+"/attempts/1/jobs", "", http.StatusOK)
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Jobs) != 1 {
			t.Fatalf("invalid job listing: %v %s", err, response.Body)
		}
		return body.Jobs[0]
	}
	var started, skipped int
	for id := 1; id <= 32; id++ {
		job, again := list(id), list(id)
		if mustJSON(t, job) != mustJSON(t, again) {
			t.Fatalf("run %d job is not reproducible", id)
		}
		sid := strconv.Itoa(id)
		want := map[string]string{
			"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
			"run_url":       "https://api.github.com/repos/" + repository + "/actions/runs/" + sid,
			"url":           "https://api.github.com/repos/" + repository + "/actions/jobs/" + sid,
			"html_url":      "https://github.com/" + repository + "/actions/runs/" + sid + "/job/" + sid,
			"check_run_url": "https://api.github.com/repos/" + repository + "/check-runs/" + sid,
		}
		for key, value := range want {
			if job[key] != value {
				t.Fatalf("%s = %v, want %s", key, job[key], value)
			}
		}
		labels, _ := job["labels"].([]any)
		if len(labels) != 1 || (labels[0] != "ubuntu-24.04" && labels[0] != "ubuntu-latest") {
			t.Fatalf("invalid labels: %v", job["labels"])
		}
		node, ok := strings.CutPrefix(job["node_id"].(string), "CR_")
		raw, err := base64.RawURLEncoding.DecodeString(node)
		if !ok || err != nil || len(raw) != 16 || raw[0] != 0x93 || raw[2] != 0xce || raw[7] != 0xcf ||
			binary.BigEndian.Uint64(raw[8:]) != uint64(id) || binary.BigEndian.Uint32(raw[3:7]) != 1_000_000_001 {
			t.Fatalf("invalid node ID %v (%x, %v)", job["node_id"], raw, err)
		}
		if job["conclusion"] == "skipped" {
			skipped++
			if job["runner_id"] != nil || job["runner_name"] != nil || job["runner_group_id"] != nil || job["runner_group_name"] != nil {
				t.Fatalf("skipped job has runner fields: %v", job)
			}
			continue
		}
		started++
		runner := int64(job["runner_id"].(float64))
		if runner <= 1_000_000_000 || job["runner_name"] != "GitHub Actions "+strconv.FormatInt(runner, 10) ||
			job["runner_group_id"] != float64(0) || job["runner_group_name"] != "GitHub Actions" {
			t.Fatalf("invalid runner fields: %v", job)
		}
	}
	if started == 0 || skipped == 0 {
		t.Fatalf("scenario must cover started (%d) and skipped (%d) jobs", started, skipped)
	}
	at := time.Date(2026, 10, 1, 6, 0, 0, 0, time.UTC)
	if historyRunnerID(42, at, 17) == historyRunnerID(43, at, 17) {
		t.Fatal("runner ID ignores the scenario seed")
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Real runner-ID residuals against the linear trend: 537 jobs, 60 attempts,
// one 12-hour window: sd 18.1k, p5/p50/p95 -32.8k/+4.4k/+27.3k (span 60.1k).
func TestHistoryRunnerIDMatchesFittedResiduals(t *testing.T) {
	const samples = 20_000
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	residuals := make([]float64, 0, samples)
	for i := range samples {
		at := start.Add(time.Duration(i) * 129 * time.Second)
		unix := float64(at.Unix())
		trend := float64(historyRunnerAnchorID) + historyRunnerRate*(unix-historyRunnerAnchorUnix)
		residuals = append(residuals, float64(historyRunnerID(7, at, int64(i)+1))-trend)
	}
	var mean, square float64
	for _, v := range residuals {
		mean += v / samples
	}
	for _, v := range residuals {
		square += (v - mean) * (v - mean) / samples
	}
	slices.Sort(residuals)
	span := residuals[samples*95/100] - residuals[samples*5/100]
	if sd := math.Sqrt(square); math.Abs(sd/18_137-1) > 0.15 || math.Abs(span/60_100-1) > 0.15 {
		t.Fatalf("runner residual sd %.0f span %.0f, want about 18137 and 60100", sd, span)
	}
	// IDs are globally increasing apart from hourly load noise.
	if first, last := historyRunnerID(7, start, 1), historyRunnerID(7, start.Add(48*time.Hour), 2); last <= first {
		t.Fatalf("runner IDs do not grow: %d -> %d", first, last)
	}
}

func TestHistoryRunnerLabelShare(t *testing.T) {
	const samples = 20_000
	pinned := 0
	for id := range int64(samples) {
		if historyRunnerLabel(3, HistoricalRun{ID: id + 1}) == "ubuntu-24.04" {
			pinned++
		}
	}
	if share := float64(pinned) / samples; math.Abs(share-historyRunnerPinnedShare) > 0.02 {
		t.Fatalf("ubuntu-24.04 share %.3f, want %.2f", share, historyRunnerPinnedShare)
	}
}
