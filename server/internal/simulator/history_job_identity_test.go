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
	const path = "/api/v3/repos/simulator/repo-00001-renamed/actions/runs/17/attempts/1/jobs"
	body := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK).Body.Bytes()
	var listing struct {
		Jobs []struct {
			ID           int64    `json:"id"`
			WorkflowName string   `json:"workflow_name"`
			HeadBranch   string   `json:"head_branch"`
			RunURL       string   `json:"run_url"`
			NodeID       string   `json:"node_id"`
			URL          string   `json:"url"`
			HTMLURL      string   `json:"html_url"`
			CheckRunURL  string   `json:"check_run_url"`
			Labels       []string `json:"labels"`
			RunnerID     int64    `json:"runner_id"`
			RunnerName   string   `json:"runner_name"`
			GroupID      *int     `json:"runner_group_id"`
			GroupName    string   `json:"runner_group_name"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(body, &listing); err != nil || len(listing.Jobs) != 1 {
		t.Fatalf("invalid job listing: %v %s", err, body)
	}
	job := listing.Jobs[0]
	id := strconv.FormatInt(job.ID, 10)
	const api3 = "https://api.github.com/repos/simulator/repo-00001-renamed"
	if job.WorkflowName != historyWorkflowName || job.HeadBranch != historyDefaultBranch ||
		job.RunURL != api3+"/actions/runs/17" || job.URL != api3+"/actions/jobs/"+id ||
		job.CheckRunURL != api3+"/check-runs/"+id ||
		job.HTMLURL != "https://github.com/simulator/repo-00001-renamed/actions/runs/17/job/"+id ||
		len(job.Labels) != 1 || !strings.HasPrefix(job.Labels[0], "ubuntu-") || job.RunnerID <= 0 ||
		job.RunnerName != "GitHub Actions "+strconv.FormatInt(job.RunnerID, 10) ||
		job.GroupID == nil || *job.GroupID != 0 || job.GroupName != "GitHub Actions" {
		t.Fatalf("job identity fields do not match the real listing shape: %+v", job)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(job.NodeID, "CR_"))
	if err != nil || !strings.HasPrefix(job.NodeID, "CR_") || len(raw) != 16 || raw[0] != 0x93 || raw[1] != 0 ||
		raw[2] != 0xce || raw[7] != 0xcf || binary.BigEndian.Uint64(raw[8:]) != uint64(job.ID) {
		t.Fatalf("node_id is not the msgpack check-run encoding: %q %v", job.NodeID, err)
	}

	again := requestHistoryJobs(t, newHistoryJobsAPI(t, scenario), http.MethodGet, path, "", http.StatusOK).Body.Bytes()
	if !slices.Equal(body, again) {
		t.Fatal("job identity is not reproducible for a fixed seed")
	}
	other := scenario
	other.Seed = 43
	changed := requestHistoryJobs(t, newHistoryJobsAPI(t, other), http.MethodGet, path, "", http.StatusOK).Body.Bytes()
	if slices.Equal(body, changed) {
		t.Fatal("job identity ignores the scenario seed")
	}
}

// TestHistoryJobRunnerDistribution checks the runner ID spread and label mix
// against the fitted aggregate: hour, attempt and job offsets are independent
// normals (sd 7000, 3500, 800), so the residual from the trend has sd 7872 and
// the spread within one attempt is the job sd.
func TestHistoryJobRunnerDistribution(t *testing.T) {
	const hours, attemptsPerHour, jobsPerAttempt = 300, 40, 4
	base := time.Unix(historyRunnerAnchorUnix, 0).UTC()
	var residuals, within []float64
	var pinned, attempts int
	hourMeans := make([]float64, 0, hours)
	for h := range hours {
		var sum float64
		var n int
		for a := range attemptsPerHour {
			started := base.Add(time.Duration(h)*time.Hour + time.Duration(a*60)*time.Second)
			attempt := int64(h*attemptsPerHour + a + 1)
			var ids []float64
			for j := range jobsPerAttempt {
				identity := historyJobRunner(7, started, attempt, attempt*10+int64(j))
				trend := float64(historyRunnerAnchorID) + historyRunnerRate*float64(started.Unix()-historyRunnerAnchorUnix)
				ids = append(ids, float64(identity.RunnerID))
				residuals = append(residuals, float64(identity.RunnerID)-trend)
				sum += residuals[len(residuals)-1]
				n++
				if j == 0 {
					attempts++
					if identity.Labels[0] == "ubuntu-24.04" {
						pinned++
					}
				}
			}
			mean := 0.0
			for _, id := range ids {
				mean += id
			}
			mean /= float64(len(ids))
			for _, id := range ids {
				within = append(within, id-mean)
			}
		}
		hourMeans = append(hourMeans, sum/float64(n))
	}
	total := math.Sqrt(historyRunnerHourSD*historyRunnerHourSD + historyRunnerAttemptSD*historyRunnerAttemptSD + historyRunnerJobSD*historyRunnerJobSD)
	if sd := stdDev(residuals); math.Abs(sd/total-1) > 0.15 {
		t.Fatalf("residual sd %.0f, want %.0f within 15%%", sd, total)
	}
	// Within-attempt deviations from the sample mean are shrunk by (n-1)/n.
	wantWithin := historyRunnerJobSD * math.Sqrt(float64(jobsPerAttempt-1)/jobsPerAttempt)
	if sd := stdDev(within); math.Abs(sd/wantWithin-1) > 0.15 {
		t.Fatalf("within-attempt sd %.0f, want %.0f within 15%%", sd, wantWithin)
	}
	// An hour mean averages attemptsPerHour attempt offsets and all job offsets.
	wantHour := math.Sqrt(historyRunnerHourSD*historyRunnerHourSD + historyRunnerAttemptSD*historyRunnerAttemptSD/attemptsPerHour +
		historyRunnerJobSD*historyRunnerJobSD/(attemptsPerHour*jobsPerAttempt))
	if sd := stdDev(hourMeans); math.Abs(sd/wantHour-1) > 0.15 {
		t.Fatalf("hour sd %.0f, want %.0f within 15%%", sd, wantHour)
	}
	if share := float64(pinned) / float64(attempts); math.Abs(share-historyRunnerPinnedShare) > 0.03 {
		t.Fatalf("ubuntu-24.04 share %.3f, want %.2f", share, historyRunnerPinnedShare)
	}
}

func stdDev(values []float64) float64 {
	var mean float64
	for _, v := range values {
		mean += v
	}
	mean /= float64(len(values))
	var sum float64
	for _, v := range values {
		sum += (v - mean) * (v - mean)
	}
	return math.Sqrt(sum / float64(len(values)))
}
