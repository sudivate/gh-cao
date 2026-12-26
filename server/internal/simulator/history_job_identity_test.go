package simulator

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func identityScenario(seed int64) Scenario {
	return Scenario{Name: "job-identity", Seed: seed, Repositories: 1,
		History: &History{Days: 30, RunsPerDay: 48, AsOf: "2026-10-01T12:00:00Z"}}
}

func TestHistoryAttemptJobsIdentityFields(t *testing.T) {
	scenario := identityScenario(42)
	api := newHistoryJobsAPI(t, scenario)
	seenRunner, seenSkipped := false, false
	for offset := range 60 {
		run := scenario.HistoricalRun(0, offset)
		if run.cancelledBeforeAgent() {
			continue
		}
		path := "/api/v3/repos/simulator/repo-00001/actions/runs/" + itoa(run.ID) + "/attempts/1/jobs"
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var body struct {
			Jobs []map[string]any `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Jobs) != 1 {
			t.Fatalf("invalid jobs: %v %s", err, response.Body)
		}
		job := body.Jobs[0]
		id := itoa(run.attemptResourceID())
		base := "https://api.github.com/repos/simulator/repo-00001"
		for key, want := range map[string]string{
			"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
			"run_url": base + "/actions/runs/" + itoa(run.ID), "url": base + "/actions/jobs/" + id,
			"html_url":      "https://github.com/simulator/repo-00001/actions/runs/" + itoa(run.ID) + "/job/" + id,
			"check_run_url": base + "/check-runs/" + id,
		} {
			if job[key] != want {
				t.Fatalf("%s = %v, want %s", key, job[key], want)
			}
		}
		labels, _ := job["labels"].([]any)
		if len(labels) != 1 || (labels[0] != "ubuntu-24.04" && labels[0] != "ubuntu-latest") {
			t.Fatalf("labels = %v", job["labels"])
		}
		node, _ := job["node_id"].(string)
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(node, "CR_"))
		if err != nil || !strings.HasPrefix(node, "CR_") || len(raw) != 16 || raw[0] != 0x93 || raw[2] != 0xce || raw[7] != 0xcf ||
			binary.BigEndian.Uint64(raw[8:]) != uint64(run.attemptResourceID()) {
			t.Fatalf("node_id %q does not encode the job: %v", node, err)
		}
		if run.Conclusion != nil && *run.Conclusion == "skipped" {
			seenSkipped = true
			for _, key := range []string{"runner_id", "runner_name", "runner_group_id", "runner_group_name"} {
				if value, exists := job[key]; !exists || value != nil {
					t.Fatalf("skipped job %s = %v, want null", key, value)
				}
			}
			continue
		}
		seenRunner = true
		runnerID, _ := job["runner_id"].(float64)
		if runnerID <= 0 || job["runner_name"] != "GitHub Actions "+itoa(int64(runnerID)) ||
			job["runner_group_id"] != float64(0) || job["runner_group_name"] != "GitHub Actions" {
			t.Fatalf("runner fields = %v", job)
		}
	}
	if !seenRunner || !seenSkipped {
		t.Fatalf("sample missed a case: runner=%v skipped=%v", seenRunner, seenSkipped)
	}
	again := requestHistoryJobs(t, newHistoryJobsAPI(t, scenario), http.MethodGet, "/api/v3/repos/simulator/repo-00001/actions/runs/17/attempts/1/jobs", "", http.StatusOK)
	first := requestHistoryJobs(t, api, http.MethodGet, "/api/v3/repos/simulator/repo-00001/actions/runs/17/attempts/1/jobs", "", http.StatusOK)
	if !bytes.Equal(first.Body.Bytes(), again.Body.Bytes()) {
		t.Fatal("job identity depended on the API instance")
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// The fitted runner ID model: residual from the trend is the sum of an hour
// offset (sd 8270) and a job offset (sd 2520), i.e. sd ~8645 with p5/p95 at
// +-1.645 sd; ubuntu-24.04 for ~76% of agent jobs.
func TestHistoryJobIdentityMatchesFittedDistribution(t *testing.T) {
	scenario := identityScenario(7)
	var residuals []float64
	var ubuntu2404, total int
	for offset := range 1440 {
		run := scenario.HistoricalRun(0, offset)
		if run.Conclusion != nil && *run.Conclusion == "skipped" {
			continue
		}
		identity := scenario.historyJobIdentityFor(run)
		total++
		if identity.Labels[0] == "ubuntu-24.04" {
			ubuntu2404++
		}
		trend := float64(historyRunnerAnchorID) + historyRunnerRate*float64(run.startedAt().Unix()-historyRunnerAnchorUnix)
		residuals = append(residuals, float64(identity.RunnerID)-trend)
	}
	slices.Sort(residuals)
	quantile := func(q float64) float64 { return residuals[int(q*float64(len(residuals)-1))] }
	sd := math.Hypot(historyRunnerHourSD, historyRunnerJobSD)
	if len(residuals) < 600 {
		t.Fatalf("sample too small: %d", len(residuals))
	}
	t.Logf("runner residual n=%d p5/p25/p50/p75/p95=%.0f/%.0f/%.0f/%.0f/%.0f sd=%.0f ubuntu-24.04=%d/%d", len(residuals),
		quantile(.05), quantile(.25), quantile(.5), quantile(.75), quantile(.95), sd, ubuntu2404, total)
	for _, check := range []struct {
		name      string
		got, want float64
	}{{"p5", quantile(.05), -1.645 * sd}, {"p95", quantile(.95), 1.645 * sd}} {
		if math.Abs(check.got-check.want) > 0.2*math.Abs(check.want) {
			t.Errorf("runner residual %s = %.0f, want %.0f +-20%%", check.name, check.got, check.want)
		}
	}
	if math.Abs(quantile(.5)) > 0.25*sd {
		t.Errorf("runner residual median = %.0f", quantile(.5))
	}
	if share := float64(ubuntu2404) / float64(total); math.Abs(share-historyUbuntu2404Share) > 0.04 {
		t.Errorf("ubuntu-24.04 share = %.3f, want %.2f", share, historyUbuntu2404Share)
	}
	run := scenario.HistoricalRun(0, 3)
	if identityScenario(8).historyJobIdentityFor(run).RunnerID == scenario.historyJobIdentityFor(run).RunnerID {
		t.Error("seed did not change the draw")
	}
}
