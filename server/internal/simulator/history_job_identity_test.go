package simulator

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHistoryJobIdentityFields(t *testing.T) {
	scenario := Scenario{Name: "job-identity", Seed: 42, Repositories: 1, RenameRepositories: true,
		History: &History{Days: 1, RunsPerDay: 64, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var sawSkipped, sawRunner bool
	for offset := range 64 {
		run := scenario.HistoricalRun(0, offset)
		if run.Conclusion == nil {
			continue
		}
		path := fmt.Sprintf("/repos/simulator/repo-00001-renamed/actions/runs/%d/attempts/1/jobs", run.ID)
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var listing struct {
			Jobs []map[string]any `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &listing); err != nil || len(listing.Jobs) != 1 {
			t.Fatalf("invalid listing: %v %s", err, response.Body)
		}
		job := listing.Jobs[0]
		id := fmt.Sprintf("%d", run.ID)
		repo := "simulator/repo-00001-renamed"
		wants := map[string]string{
			"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
			"run_url":       "https://api.github.com/repos/" + repo + "/actions/runs/" + id,
			"url":           "https://api.github.com/repos/" + repo + "/actions/jobs/" + id,
			"check_run_url": "https://api.github.com/repos/" + repo + "/check-runs/" + id,
			"html_url":      "https://github.com/" + repo + "/actions/runs/" + id + "/job/" + id,
		}
		for key, want := range wants {
			if job[key] != want {
				t.Fatalf("%s = %v, want %s", key, job[key], want)
			}
		}
		node, _ := job["node_id"].(string)
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(node, "CR_"))
		if err != nil || !strings.HasPrefix(node, "CR_") || len(raw) < 4 || raw[0] != 0x93 || raw[1] != 0 {
			t.Fatalf("node_id %q is not a check-run msgpack ID", node)
		}
		labels, _ := job["labels"].([]any)
		if len(labels) != 1 || (labels[0] != "ubuntu-24.04" && labels[0] != "ubuntu-latest") {
			t.Fatalf("unexpected labels %v", job["labels"])
		}
		if *run.Conclusion == "skipped" {
			sawSkipped = true
			for _, key := range []string{"runner_id", "runner_name", "runner_group_id", "runner_group_name"} {
				if value, ok := job[key]; !ok || value != nil {
					t.Fatalf("skipped job %s = %v, want null", key, value)
				}
			}
			continue
		}
		sawRunner = true
		runnerID, _ := job["runner_id"].(float64)
		if runnerID < 1 || job["runner_name"] != fmt.Sprintf("GitHub Actions %.0f", runnerID) ||
			job["runner_group_id"] != float64(0) || job["runner_group_name"] != "GitHub Actions" {
			t.Fatalf("invalid runner fields: %v", job)
		}
	}
	if !sawSkipped || !sawRunner {
		t.Fatalf("history did not cover skipped (%v) and executed (%v) jobs", sawSkipped, sawRunner)
	}
}

func TestHistoryJobNodeIDMatchesGitHubShape(t *testing.T) {
	// Real check-run node IDs encode [0, repository ID, job ID] as msgpack:
	// 0x93 0x00, a uint32 (0xce) repository, a uint64 (0xcf) job.
	node := historyJobNodeID(1_000_000_001, 160_903_817_320)
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(node, "CR_"))
	if err != nil || len(raw) != 16 || len(node) != 25 || !strings.HasPrefix(node, "CR_kwDO") ||
		raw[7] != 0xcf || raw[0] != 0x93 || raw[2] != 0xce {
		t.Fatalf("unexpected node ID %q (%d bytes, %v)", node, len(raw), err)
	}
	var job int64
	for _, b := range raw[8:] {
		job = job<<8 | int64(b)
	}
	if job != 160_903_817_320 {
		t.Fatalf("job ID %d not recovered from %q", job, node)
	}
}

func TestHistoryRunnerIdentityIsDeterministicAndFitted(t *testing.T) {
	start := time.Unix(historyRunnerAnchorUnix, 0).UTC()
	run := HistoricalRun{ID: 17, Attempt: 1}
	if a, b := historyRunnerID(7, run, 17, start), historyRunnerID(7, run, 17, start); a != b {
		t.Fatalf("runner ID is not reproducible: %d != %d", a, b)
	}
	if historyRunnerID(7, run, 17, start) == historyRunnerID(8, run, 17, start) {
		t.Fatal("runner ID ignored the scenario seed")
	}

	// Residuals from the linear trend: the total sd (hour + attempt + job) and
	// the sd within an hour (attempt + job) must match the fit within 15%.
	const hours, attempts = 400, 12
	var all, within []float64
	for h := range hours {
		hour := start.Truncate(time.Hour).Add(time.Duration(h-hours/2) * time.Hour)
		var group []float64
		for a := range attempts {
			at := hour.Add(time.Duration(a*297) * time.Second)
			run := HistoricalRun{ID: int64(h*attempts + a + 1), Attempt: 1}
			trend := float64(historyRunnerAnchorID) + historyRunnerRatePerSec*float64(at.Unix()-historyRunnerAnchorUnix)
			group = append(group, float64(historyRunnerID(42, run, run.ID, at))-trend)
		}
		all = append(all, group...)
		mean := 0.0
		for _, v := range group {
			mean += v / attempts
		}
		for _, v := range group {
			within = append(within, v-mean)
		}
	}
	wantTotal := math.Sqrt(historyRunnerHourSD*historyRunnerHourSD + historyRunnerAttemptSD*historyRunnerAttemptSD + historyRunnerJobSD*historyRunnerJobSD)
	wantWithin := math.Sqrt(historyRunnerAttemptSD*historyRunnerAttemptSD + historyRunnerJobSD*historyRunnerJobSD)
	if got := stdDev(all); math.Abs(got-wantTotal) > 0.15*wantTotal {
		t.Fatalf("residual sd %.0f, want %.0f ±15%%", got, wantTotal)
	}
	// Within-hour deviations lose one degree of freedom per group.
	if got := stdDev(within) * math.Sqrt(float64(attempts)/(attempts-1)); math.Abs(got-wantWithin) > 0.15*wantWithin {
		t.Fatalf("within-hour sd %.0f, want %.0f ±15%%", got, wantWithin)
	}

	var ubuntu24 int
	const labels = 20000
	for id := range labels {
		if historyJobLabel(42, HistoricalRun{ID: int64(id + 1)}) == "ubuntu-24.04" {
			ubuntu24++
		}
	}
	if share := float64(ubuntu24) / labels; math.Abs(share-historyJobLabelShare) > 0.02 {
		t.Fatalf("ubuntu-24.04 share %.3f, want %.3f", share, historyJobLabelShare)
	}
}

func stdDev(values []float64) float64 {
	var mean, sum float64
	for _, v := range values {
		mean += v / float64(len(values))
	}
	for _, v := range values {
		sum += (v - mean) * (v - mean)
	}
	return math.Sqrt(sum / float64(len(values)))
}
