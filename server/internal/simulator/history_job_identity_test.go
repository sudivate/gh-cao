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

type historyJobIdentityResponse struct {
	Jobs []map[string]any `json:"jobs"`
}

func historyIdentityJobs(t *testing.T, scenario Scenario, path string) []map[string]any {
	t.Helper()
	api := newHistoryJobsAPI(t, scenario)
	response := requestHistoryJobs(t, api, http.MethodGet, "/api/v3"+path, "", http.StatusOK)
	var body historyJobIdentityResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Jobs
}

func TestHistoryAttemptJobIdentity(t *testing.T) {
	scenario := Scenario{Name: "job-identity", Seed: 7, Repositories: 2,
		History: &History{Days: 1, RunsPerDay: 32, AsOf: "2026-10-01T12:00:00Z"}}
	const path = "/repos/simulator/repo-00001/actions/runs/17/attempts/1/jobs"
	jobs := historyIdentityJobs(t, scenario, path)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	job := jobs[0]
	const api = "https://api.github.com/repos/simulator/repo-00001"
	runner, _ := job["runner_id"].(float64)
	labels, _ := job["labels"].([]any)
	if job["run_url"] != api+"/actions/runs/17" || job["url"] != api+"/actions/jobs/17" ||
		job["html_url"] != "https://github.com/simulator/repo-00001/actions/runs/17/job/17" ||
		job["check_run_url"] != api+"/check-runs/17" || job["workflow_name"] != historyWorkflowName ||
		job["head_branch"] != historyDefaultBranch || job["runner_group_name"] != historyRunnerGroupName ||
		job["runner_name"] != fmt.Sprintf("GitHub Actions %.0f", runner) ||
		runner < 1_300_000_000 || runner > 1_500_000_000 || len(labels) != 1 {
		t.Fatalf("invalid job identity: %+v", job)
	}
	// The node ID is the GitHub CheckRun encoding: msgpack [0, repository ID, job ID].
	nodeID, _ := job["node_id"].(string)
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(nodeID, "CR_"))
	if err != nil || !strings.HasPrefix(nodeID, "CR_") || len(raw) != 8 || raw[0] != 0x93 || raw[1] != 0 || raw[2] != 0xce || raw[7] != 17 {
		t.Fatalf("node_id %q is not a CheckRun msgpack ID: %x %v", nodeID, raw, err)
	}
	again := historyIdentityJobs(t, scenario, path)[0]
	scenario.Seed = 8
	other := historyIdentityJobs(t, scenario, path)[0]
	if encode(t, again) != encode(t, job) || other["runner_id"] == job["runner_id"] {
		t.Fatalf("runner identity must be deterministic per seed: %v %v %v", again, other["runner_id"], job["runner_id"])
	}
	// A large job ID uses the 64-bit MessagePack form, as real job IDs do.
	large := historyJobNodeID("simulator/repo-00001", 164361273281)
	raw, err = base64.RawURLEncoding.DecodeString(strings.TrimPrefix(large, "CR_"))
	if err != nil || len(raw) != 16 || raw[7] != 0xcf || raw[15] != 0xc1 {
		t.Fatalf("large job node_id = %q %x %v", large, raw, err)
	}
}

func encode(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestHistorySkippedJobHasNoRunner(t *testing.T) {
	scenario := Scenario{Seed: 3, Repositories: 1}
	job := map[string]any{}
	scenario.historyJobIdentity(job, 1, HistoricalRun{ID: 5, Attempt: 1, CreatedAt: time.Unix(1798753922, 0), Conclusion: new("skipped")})
	if job["runner_id"] != nil || job["runner_name"] != nil || job["runner_group_name"] != nil || len(job["labels"].([]string)) != 0 {
		t.Fatalf("skipped job must not claim a runner: %+v", job)
	}
}

func sampleSD(values []float64) float64 {
	mean := 0.0
	for _, v := range values {
		mean += v
	}
	mean /= float64(len(values))
	sum := 0.0
	for _, v := range values {
		sum += (v - mean) * (v - mean)
	}
	return math.Sqrt(sum / float64(len(values)))
}

// The per-job spread around the smooth demand curve matches the fitted
// residual (sd 2049 over 62 agent jobs; model hour and job offsets combine
// to about 2126).
func TestHistoryRunnerIDResidualSpread(t *testing.T) {
	const seed = 42
	base := time.Unix(historyRunnerAnchorUnix, 0).UTC()
	var residuals []float64
	for i := range 20000 {
		run := HistoricalRun{ID: int64(1000 + i), Attempt: 1, CreatedAt: base.Add(time.Duration(i%43200) * time.Second)}
		smooth := historyRunnerAnchorID + historyRunnerCumulative(seed, float64(run.CreatedAt.Unix())) - historyRunnerCumulative(seed, historyRunnerAnchorUnix)
		residuals = append(residuals, float64(historyRunnerID(seed, run))-smooth)
	}
	got, want := sampleSD(residuals), math.Hypot(historyRunnerHourSD, historyRunnerJobSD)
	if math.Abs(got-want)/want > 0.15 || math.Abs(got-2049)/2049 > 0.15 {
		t.Fatalf("runner residual sd = %.0f, want %.0f (observed 2049)", got, want)
	}
}

// Demand follows the fitted diurnal cycle and per-day level, and the runner
// counter never runs backwards in expectation.
func TestHistoryRunnerDemandShape(t *testing.T) {
	const seed = 42
	rate := func(hour float64, day int64) float64 {
		start := float64(day*86400) + hour*3600
		return (historyRunnerCumulative(seed, start+60) - historyRunnerCumulative(seed, start)) / 60
	}
	level := historyRunnerDayLevel(seed, 20000)
	if peak, trough := rate(historyRunnerPeakHour, 20000), rate(historyRunnerPeakHour-12, 20000); math.Abs(peak/trough-1.35/0.65)/(1.35/0.65) > 0.02 ||
		math.Abs(peak-historyRunnerRate*level*1.35) > 0.05 {
		t.Fatalf("diurnal rate peak %.2f trough %.2f level %.2f", peak, trough, level)
	}
	var logs []float64
	sum := 0.0
	for day := int64(-1800); day < 1800; day++ {
		v := historyRunnerDayLevel(seed, day)
		logs = append(logs, math.Log(v))
		sum += v
	}
	if got := sampleSD(logs); math.Abs(got-historyRunnerDayLogSD)/historyRunnerDayLogSD > 0.15 || math.Abs(sum/3600-1) > 0.02 {
		t.Fatalf("day level log-sd %.3f mean %.3f", got, sum/3600)
	}
	if got := historyRunnerCumulative(seed, historyRunnerAnchorUnix) - historyRunnerCumulative(seed, historyRunnerAnchorUnix-3600); got <= 0 {
		t.Fatalf("counter must advance: %v", got)
	}
	if historyRunnerDayLevel(seed, 100000) != 1 || historyRunnerCumulative(seed, 1e12) <= historyRunnerCumulative(seed, 1e9) {
		t.Fatal("distant timestamps must resolve with the mean level")
	}
}

func TestHistoryRunnerLabelShare(t *testing.T) {
	count := 0
	const n = 20000
	for index := 1; index <= n; index++ {
		if historyRunnerLabel(42, index) == "ubuntu-24.04" {
			count++
		}
	}
	if share := float64(count) / n; math.Abs(share-historyRunnerUbuntu2404Share) > 0.01 {
		t.Fatalf("ubuntu-24.04 share = %.3f", share)
	}
}
