package simulator

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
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
	Labels          []string `json:"labels"`
	RunnerID        *int64   `json:"runner_id"`
	RunnerName      *string  `json:"runner_name"`
	RunnerGroupID   *int64   `json:"runner_group_id"`
	RunnerGroupName *string  `json:"runner_group_name"`
	Conclusion      *string  `json:"conclusion"`
}

func TestHistoryAttemptJobsServeIdentityAndRunnerFields(t *testing.T) {
	scenario := Scenario{Name: "job-identity", Seed: 7, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 64, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var seenSkipped, seenStarted bool
	var first []byte
	for id := 1; id <= 64; id++ {
		path := "/repos/simulator/repo-00001/actions/runs/" + strconv.Itoa(id) + "/attempts/1/jobs"
		body := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK).Body.Bytes()
		if id == 1 {
			first = bytes.Clone(body)
		}
		var page struct {
			Jobs []historyIdentityJob `json:"jobs"`
		}
		if err := json.Unmarshal(body, &page); err != nil || len(page.Jobs) != 1 {
			t.Fatalf("run %d: %v %s", id, err, body)
		}
		job := page.Jobs[0]
		jobID := strconv.FormatInt(job.ID, 10)
		if job.WorkflowName != historyWorkflowName || job.HeadBranch != historyDefaultBranch ||
			job.URL != "https://api.github.com/repos/simulator/repo-00001/actions/jobs/"+jobID ||
			job.CheckRunURL != "https://api.github.com/repos/simulator/repo-00001/check-runs/"+jobID ||
			job.RunURL != "https://api.github.com/repos/simulator/repo-00001/actions/runs/"+strconv.FormatInt(job.RunID, 10) ||
			job.HTMLURL != "https://github.com/simulator/repo-00001/actions/runs/"+strconv.FormatInt(job.RunID, 10)+"/job/"+jobID ||
			len(job.Labels) != 1 || (job.Labels[0] != "ubuntu-24.04" && job.Labels[0] != "ubuntu-latest") {
			t.Fatalf("run %d: invalid job identity: %+v", id, job)
		}
		raw, err := base64.RawURLEncoding.DecodeString(job.NodeID[len("CR_"):])
		if err != nil || job.NodeID[:3] != "CR_" || len(raw) != 16 || raw[0] != 0x93 || raw[2] != 0xce || raw[7] != 0xcf ||
			binary.BigEndian.Uint32(raw[3:7]) != historyRepositoryIDBase+1 || int64(binary.BigEndian.Uint64(raw[8:])) != job.ID {
			t.Fatalf("run %d: node_id is not a check-run msgpack ID: %q", id, job.NodeID)
		}
		if job.Conclusion != nil && *job.Conclusion == "skipped" {
			seenSkipped = true
			if job.RunnerID != nil || job.RunnerName != nil || job.RunnerGroupID != nil || job.RunnerGroupName != nil {
				t.Fatalf("run %d: skipped job must not report a runner: %+v", id, job)
			}
			continue
		}
		seenStarted = true
		if job.RunnerID == nil || job.RunnerName == nil || *job.RunnerName != "GitHub Actions "+strconv.FormatInt(*job.RunnerID, 10) ||
			job.RunnerGroupID == nil || *job.RunnerGroupID != 0 || job.RunnerGroupName == nil || *job.RunnerGroupName != "GitHub Actions" {
			t.Fatalf("run %d: invalid runner fields: %+v", id, job)
		}
	}
	if !seenSkipped || !seenStarted {
		t.Fatal("expected both skipped and started jobs in the sample")
	}
	again := requestHistoryJobs(t, newHistoryJobsAPI(t, scenario), http.MethodGet, "/repos/simulator/repo-00001/actions/runs/1/attempts/1/jobs", "", http.StatusOK)
	if !bytes.Equal(first, again.Body.Bytes()) {
		t.Fatal("job identity depended on API instance")
	}
}

func historyIdentityMoments(values []float64) (mean, sd float64) {
	for _, v := range values {
		mean += v
	}
	mean /= float64(len(values))
	for _, v := range values {
		sd += (v - mean) * (v - mean)
	}
	return mean, math.Sqrt(sd / float64(len(values)))
}

func TestHistoryJobIdentityMatchesFittedRunnerCounter(t *testing.T) {
	const hours, perHour = 400, 60
	anchor := time.Unix(historyRunnerAnchorUnix, 0).UTC().Truncate(time.Hour) // group by UTC hour
	success := new("success")
	var residuals, within []float64
	var ubuntu2404 int
	var run HistoricalRun
	for hour := range hours {
		var group []float64
		for n := range perHour {
			run = HistoricalRun{ID: int64(hour*perHour + n + 1), Attempt: 1, Conclusion: success}
			started := anchor.Add(time.Duration(hour)*time.Hour + time.Duration(n*53)*time.Second)
			identity := historyJobIdentityFor(run, 42, started)
			if identity.label == "ubuntu-24.04" {
				ubuntu2404++
			}
			line := historyRunnerAnchorID + historyRunnerRate*float64(started.Unix()-historyRunnerAnchorUnix)
			residual := float64(identity.runnerID) - line
			residuals = append(residuals, residual)
			group = append(group, residual)
			if again := historyJobIdentityFor(run, 42, started); again != identity {
				t.Fatal("identity is not deterministic for a fixed seed")
			}
		}
		_, sd := historyIdentityMoments(group)
		within = append(within, sd)
	}
	_, sd := historyIdentityMoments(residuals)
	withinSD, _ := historyIdentityMoments(within)
	share := float64(ubuntu2404) / float64(hours*perHour)
	t.Logf("n=%d residual sd=%.0f (real 21338) mean within-hour sd=%.0f (real ~4100) ubuntu-24.04 share=%.3f (fit 0.87)",
		len(residuals), sd, withinSD, share)
	if math.Abs(sd/21_338-1) > 0.15 {
		t.Fatalf("residual sd %.0f is not within 15%% of the fitted 21338", sd)
	}
	if math.Abs(withinSD/4_200-1) > 0.15 {
		t.Fatalf("within-hour sd %.0f is not within 15%% of the fitted 4200", withinSD)
	}
	if math.Abs(share-historyUbuntu2404Share) > 0.02 {
		t.Fatalf("ubuntu-24.04 share %.3f deviates from the fit", share)
	}
	other := historyJobIdentityFor(HistoricalRun{ID: 1, Attempt: 1, Conclusion: success}, 43, anchor)
	if base := historyJobIdentityFor(HistoricalRun{ID: 1, Attempt: 1, Conclusion: success}, 42, anchor); other.runnerID == base.runnerID {
		t.Fatal("a different seed must draw different runners")
	}
}
