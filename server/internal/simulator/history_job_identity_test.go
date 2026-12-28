package simulator

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

type historyIdentityJob struct {
	ID              int64    `json:"id"`
	RunID           int64    `json:"run_id"`
	WorkflowName    string   `json:"workflow_name"`
	HeadBranch      string   `json:"head_branch"`
	RunURL          string   `json:"run_url"`
	NodeID          string   `json:"node_id"`
	URL             string   `json:"url"`
	HTMLURL         string   `json:"html_url"`
	CheckRunURL     string   `json:"check_run_url"`
	Conclusion      *string  `json:"conclusion"`
	StartedAt       string   `json:"started_at"`
	Labels          []string `json:"labels"`
	RunnerID        *int64   `json:"runner_id"`
	RunnerName      *string  `json:"runner_name"`
	RunnerGroupID   *int64   `json:"runner_group_id"`
	RunnerGroupName *string  `json:"runner_group_name"`
}

func historyIdentityJobs(t *testing.T, api *API, repository string, id int64) []historyIdentityJob {
	t.Helper()
	path := fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", repository, id)
	response := requestHistoryJobs(t, api, http.MethodGet, "/api/v3"+path, "", http.StatusOK)
	var page struct {
		Jobs []historyIdentityJob `json:"jobs"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	return page.Jobs
}

func TestHistoryAttemptJobIdentityFields(t *testing.T) {
	scenario := Scenario{Name: "job-identity", Seed: 42, Repositories: 2,
		History: &History{Days: 1, RunsPerDay: 64, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var assigned, skipped int
	for id := int64(65); id <= 128; id++ {
		jobs := historyIdentityJobs(t, api, "simulator/repo-00002", id)
		if len(jobs) != 1 {
			t.Fatalf("run %d: got %d jobs", id, len(jobs))
		}
		job := jobs[0]
		repository := "simulator/repo-00002"
		wantID := fmt.Sprint(job.ID)
		if job.WorkflowName != historyWorkflowName || job.HeadBranch != historyDefaultBranch ||
			job.RunURL != fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", repository, id) ||
			job.URL != "https://api.github.com/repos/"+repository+"/actions/jobs/"+wantID ||
			job.HTMLURL != fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%s", repository, id, wantID) ||
			job.CheckRunURL != "https://api.github.com/repos/"+repository+"/check-runs/"+wantID {
			t.Fatalf("run %d: invalid identity fields: %+v", id, job)
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(job.NodeID, "CR_"))
		if err != nil || !strings.HasPrefix(job.NodeID, "CR_") || len(raw) != 16 || raw[0] != 0x93 || raw[2] != 0xce || raw[7] != 0xcf {
			t.Fatalf("run %d: invalid node_id %q", id, job.NodeID)
		}
		var nodeJob int64
		for _, b := range raw[8:] {
			nodeJob = nodeJob<<8 | int64(b)
		}
		if nodeJob != job.ID {
			t.Fatalf("node_id encodes job %d, want %d", nodeJob, job.ID)
		}
		if job.Conclusion != nil && *job.Conclusion == "skipped" {
			skipped++
			if job.RunnerID != nil || job.RunnerName != nil || job.RunnerGroupID != nil || job.RunnerGroupName != nil || job.Labels == nil || len(job.Labels) != 0 {
				t.Fatalf("run %d: skipped job must have null runner fields: %+v", id, job)
			}
			continue
		}
		assigned++
		if job.RunnerID == nil || job.RunnerName == nil || *job.RunnerName != fmt.Sprintf("GitHub Actions %d", *job.RunnerID) ||
			job.RunnerGroupID == nil || *job.RunnerGroupID != 0 || job.RunnerGroupName == nil || *job.RunnerGroupName != "GitHub Actions" ||
			len(job.Labels) != 1 || (job.Labels[0] != "ubuntu-24.04" && job.Labels[0] != "ubuntu-latest") {
			t.Fatalf("run %d: invalid runner fields: %+v", id, job)
		}
	}
	if assigned == 0 || skipped == 0 {
		t.Fatalf("expected assigned and skipped jobs, got %d/%d", assigned, skipped)
	}
}

func TestHistoryJobRunnerDeterministicAndSeeded(t *testing.T) {
	started := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	first := historyJobRunner(7, 12345, started)
	if again := historyJobRunner(7, 12345, started); again != first {
		t.Fatalf("runner changed for a fixed seed: %+v vs %+v", first, again)
	}
	if other := historyJobRunner(8, 12345, started); other.runnerID == first.runnerID {
		t.Fatal("runner ignored the scenario seed")
	}
	scenario := Scenario{Name: "job-identity-repeat", Seed: 5, Repositories: 1, History: &History{Days: 1, RunsPerDay: 8, AsOf: "2026-10-01T12:00:00Z"}}
	one := requestHistoryJobs(t, newHistoryJobsAPI(t, scenario), http.MethodGet, "/api/v3/repos/simulator/repo-00001/actions/runs/3/attempts/1/jobs", "", http.StatusOK)
	two := requestHistoryJobs(t, newHistoryJobsAPI(t, scenario), http.MethodGet, "/api/v3/repos/simulator/repo-00001/actions/runs/3/attempts/1/jobs", "", http.StatusOK)
	if !bytes.Equal(one.Body.Bytes(), two.Body.Bytes()) {
		t.Fatal("identity fields depended on the API instance")
	}
}

// The fit has an hourly runner-ID component (sd ~9.0k), a per-job component
// (sd ~0.8k) and an agent ubuntu-24.04 label share of 0.95.
func TestHistoryJobRunnerMatchesFit(t *testing.T) {
	const hours, perHour = 400, 40
	base := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	var residuals, within []float64
	var ubuntu24 int
	for h := range hours {
		var group []float64
		for j := range perHour {
			started := base.Add(time.Duration(h)*time.Hour + time.Duration(j*89)*time.Second)
			runner := historyJobRunner(42, int64(h*perHour+j+1), started)
			residual := float64(runner.runnerID) - (historyRunnerAnchorID + historyRunnerRate*float64(started.Unix()-historyRunnerAnchorUnix))
			residuals = append(residuals, residual)
			group = append(group, residual)
			if runner.label == "ubuntu-24.04" {
				ubuntu24++
			}
		}
		mean := 0.0
		for _, v := range group {
			mean += v / perHour
		}
		for _, v := range group {
			within = append(within, v-mean)
		}
	}
	sd := func(values []float64) float64 {
		mean, square := 0.0, 0.0
		for _, v := range values {
			mean += v / float64(len(values))
		}
		for _, v := range values {
			square += (v - mean) * (v - mean)
		}
		return math.Sqrt(square / float64(len(values)))
	}
	wantTotal := math.Hypot(historyRunnerHourSD, historyRunnerJobSD)
	gotTotal, gotWithin := sd(residuals), sd(within)
	share := float64(ubuntu24) / float64(len(residuals))
	t.Logf("n=%d residual sd %.0f (fit %.0f), within-hour sd %.0f (fit %.0f), ubuntu-24.04 share %.3f", len(residuals), gotTotal, wantTotal, gotWithin, historyRunnerJobSD, share)
	if math.Abs(gotTotal-wantTotal) > 0.15*wantTotal || math.Abs(gotWithin-historyRunnerJobSD) > 0.15*historyRunnerJobSD ||
		math.Abs(share-historyAgentLabelShare) > 0.02 {
		t.Fatal("runner identity does not match the fitted distribution")
	}
}
