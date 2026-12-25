package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestHistoryJobIdentityFields(t *testing.T) {
	scenario := Scenario{Name: "job-identity", Seed: 42, Repositories: 2, RenameRepositories: true,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	const path = "/repos/simulator/repo-00001-renamed/actions/runs/17/attempts/1/jobs"
	body := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK).Body.Bytes()
	var page struct {
		Jobs []struct {
			ID              int64    `json:"id"`
			WorkflowName    string   `json:"workflow_name"`
			HeadBranch      string   `json:"head_branch"`
			RunURL          string   `json:"run_url"`
			NodeID          string   `json:"node_id"`
			URL             string   `json:"url"`
			HTMLURL         string   `json:"html_url"`
			CheckRunURL     string   `json:"check_run_url"`
			Labels          []string `json:"labels"`
			RunnerID        int64    `json:"runner_id"`
			RunnerName      string   `json:"runner_name"`
			RunnerGroupID   *int     `json:"runner_group_id"`
			RunnerGroupName string   `json:"runner_group_name"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(body, &page); err != nil || len(page.Jobs) != 1 {
		t.Fatalf("invalid job page: %v %s", err, body)
	}
	job := page.Jobs[0]
	const repo = "simulator/repo-00001-renamed"
	if job.WorkflowName != historyWorkflowName || job.HeadBranch != historyDefaultBranch ||
		job.RunURL != "https://api.github.com/repos/"+repo+"/actions/runs/17" ||
		job.URL != "https://api.github.com/repos/"+repo+"/actions/jobs/17" ||
		job.HTMLURL != "https://github.com/"+repo+"/actions/runs/17/job/17" ||
		job.CheckRunURL != "https://api.github.com/repos/"+repo+"/check-runs/17" ||
		len(job.Labels) != 1 || (job.Labels[0] != "ubuntu-24.04" && job.Labels[0] != "ubuntu-latest") ||
		job.RunnerID <= 0 || job.RunnerName != fmt.Sprintf("GitHub Actions %d", job.RunnerID) ||
		job.RunnerGroupID == nil || *job.RunnerGroupID != 0 || job.RunnerGroupName != "GitHub Actions" {
		t.Fatalf("unexpected job identity: %+v", job)
	}
	raw, err := base64.RawURLEncoding.DecodeString(job.NodeID[3:])
	if err != nil || job.NodeID[:3] != "CR_" || len(raw) != 16 || raw[0] != 0x93 || raw[2] != 0xce || raw[7] != 0xcf ||
		binary.BigEndian.Uint32(raw[3:7]) != historyRepositoryIDBase+1 || binary.BigEndian.Uint64(raw[8:]) != 17 {
		t.Fatalf("node ID %q does not encode the repository and job: %x %v", job.NodeID, raw, err)
	}
	if again := requestHistoryJobs(t, newHistoryJobsAPI(t, scenario), http.MethodGet, path, "", http.StatusOK).Body.Bytes(); string(again) != string(body) {
		t.Fatal("job identity is not deterministic for a fixed seed")
	}
	other := scenario
	other.Seed = 43
	if different := requestHistoryJobs(t, newHistoryJobsAPI(t, other), http.MethodGet, path, "", http.StatusOK).Body.Bytes(); string(different) == string(body) {
		t.Fatal("job identity must depend on the scenario seed")
	}
}

// Fitted real residuals after removing the linear trend have p5/p50/p95 of about
// -10.3k/1.3k/8.6k (one window, skewed by a few hours); the simulation matches
// the pooled spread: sd sqrt(4400^2+1700^2) = 4717, so p5/p95 = -/+7760.
func TestHistoryRunnerIDMatchesFittedSpread(t *testing.T) {
	const n = 6000
	start := time.Unix(historyRunnerAnchorUnix, 0).UTC()
	residuals := make([]float64, 0, n)
	var labelled int
	for i := range n {
		// One job per distinct hour keeps hour offsets independent.
		started := start.Add(time.Duration(i)*time.Hour + 7*time.Minute)
		id := int64(i + 1)
		trend := historyRunnerAnchorID + historyRunnerRatePerSecond*float64(started.Unix()-historyRunnerAnchorUnix)
		residuals = append(residuals, float64(historyRunnerID(42, id, started))-trend)
		if historyJobLabel(42, id) == "ubuntu-24.04" {
			labelled++
		}
	}
	slices.Sort(residuals)
	sd := math.Sqrt(historyRunnerHourSD*historyRunnerHourSD + historyRunnerJobSD*historyRunnerJobSD)
	p5, p50, p95 := residuals[n*5/100], residuals[n/2], residuals[n*95/100]
	t.Logf("runner residual p5/p50/p95 = %.0f/%.0f/%.0f (expected %.0f/0/%.0f); 24.04 share %.3f", p5, p50, p95, -1.645*sd, 1.645*sd, float64(labelled)/n)
	if math.Abs(p5+1.645*sd) > 0.15*1.645*sd || math.Abs(p95-1.645*sd) > 0.15*1.645*sd || math.Abs(p50) > 0.1*sd {
		t.Fatalf("runner ID spread does not match the fit: %.0f %.0f %.0f", p5, p50, p95)
	}
	if share := float64(labelled) / n; math.Abs(share-historyRunnerUbuntu2404) > 0.02 {
		t.Fatalf("24.04 label share %.3f, want %.2f", share, historyRunnerUbuntu2404)
	}
	// Jobs in the same hour share the allocation burst but not the pool shard.
	a, b := historyRunnerID(42, 1, start), historyRunnerID(42, 2, start)
	if a == b {
		t.Fatal("distinct jobs must draw distinct job offsets")
	}
	if later := historyRunnerID(42, 1, start.Add(24*time.Hour)); later-a < 900_000 {
		t.Fatalf("runner IDs must grow with time: %d -> %d", a, later)
	}
}
