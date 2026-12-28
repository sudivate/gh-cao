package simulator

import (
	"encoding/base64"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"time"
)

// Fitted from 583 Actions jobs of 65 successful and failed attempts, one
// workflow, 2026-12-27 18:35Z..2026-12-28 07:02Z, pooled with 577 jobs from
// 2026-12-26 12:46Z..2026-12-27 01:56Z for the agent runner label share
// (about 130 agent jobs). Hosted runner IDs grow almost linearly with time
// (about 11.6 IDs per second); the residual is explained by an hourly
// component (sd ~9.0k) and a small per-job component (sd ~0.8k).
const (
	historyRunnerAnchorUnix = 1798396501
	historyRunnerAnchorID   = 1489304441
	historyRunnerRate       = 11.6
	historyRunnerHourSD     = 9000.0
	historyRunnerJobSD      = 800.0
	// Share of agent jobs on the workflow's pinned ubuntu-24.04 label; the
	// remainder runs on ubuntu-latest.
	historyAgentLabelShare = 0.95
	historyRunnerGroupName = "GitHub Actions"
	historyRepositoryIDMin = 1_000_000_000
)

// historyJobIdentity are the identity and runner fields a real attempt job
// listing carries beside its timing and status. Skipped jobs never reach a
// runner, so every runner field is null and labels are empty.
type historyJobIdentity struct {
	runnerID int64
	label    string
	assigned bool
}

func historyRunnerHourOffset(seed int64, hour int64) float64 {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f62686f7572, uint64(hour))) // #nosec G115,G404 -- reproducible simulation, not security.
	return rng.NormFloat64() * historyRunnerHourSD
}

// historyJobRunner draws the runner for one job from the fitted hourly trend.
// Its PRNG streams are separate from every session, workload and revision
// stream, so no other generated data changes.
func historyJobRunner(seed int64, jobID int64, started time.Time) historyJobIdentity {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f627272, uint64(jobID))) // #nosec G115,G404 -- reproducible simulation, not security.
	jobOffset := rng.NormFloat64() * historyRunnerJobSD
	label := "ubuntu-latest"
	if rng.Float64() < historyAgentLabelShare {
		label = "ubuntu-24.04"
	}
	elapsed := float64(started.Unix() - historyRunnerAnchorUnix)
	id := math.Round(historyRunnerAnchorID + historyRunnerRate*elapsed + historyRunnerHourOffset(seed, started.Unix()/3600) + jobOffset)
	return historyJobIdentity{runnerID: int64(max(id, 1000)), label: label, assigned: true}
}

func historyRepositoryNodeID(index int) uint32 { return uint32(historyRepositoryIDMin + index) } // #nosec G115 -- bounded index.

// historyCheckRunNodeID follows GitHub's CR_ node IDs: base64url of a
// MessagePack array [0, repositoryID(uint32), jobID(uint64)].
func historyCheckRunNodeID(repositoryID uint32, jobID int64) string {
	payload := []byte{0x93, 0x00, 0xce, byte(repositoryID >> 24), byte(repositoryID >> 16), byte(repositoryID >> 8), byte(repositoryID), 0xcf}
	for shift := 56; shift >= 0; shift -= 8 {
		payload = append(payload, byte(uint64(jobID)>>shift)) // #nosec G115 -- positive synthetic ID.
	}
	return "CR_" + base64.RawURLEncoding.EncodeToString(payload)
}

// addHistoryJobIdentity adds workflow, URL, check-run and runner fields to an
// agent job object.
func (s Scenario) addHistoryJobIdentity(job map[string]any, index int, run HistoricalRun) {
	repository := s.historyRepositoryName(index)
	jobID := run.attemptResourceID()
	id := strconv.FormatInt(jobID, 10)
	job["workflow_name"] = historyWorkflowName
	job["head_branch"] = historyDefaultBranch
	job["run_url"] = fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d", repository, run.ID)
	job["node_id"] = historyCheckRunNodeID(historyRepositoryNodeID(index), jobID)
	job["url"] = "https://api.github.com/repos/" + repository + "/actions/jobs/" + id
	job["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%s", repository, run.ID, id)
	job["check_run_url"] = "https://api.github.com/repos/" + repository + "/check-runs/" + id
	if run.Conclusion != nil && *run.Conclusion == "skipped" {
		job["labels"] = []string{}
		job["runner_id"], job["runner_name"], job["runner_group_id"], job["runner_group_name"] = nil, nil, nil, nil
		return
	}
	runner := historyJobRunner(s.Seed, jobID, run.startedAt().UTC())
	job["labels"] = []string{runner.label}
	job["runner_id"] = runner.runnerID
	job["runner_name"] = historyRunnerGroupName + " " + strconv.FormatInt(runner.runnerID, 10)
	job["runner_group_id"] = 0
	job["runner_group_name"] = historyRunnerGroupName
}
