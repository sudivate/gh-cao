package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"time"
)

// Job identity and runner fields. GitHub-hosted runner IDs are allocated from a
// global counter, so they grow almost linearly with wall-clock time, wobble by
// hour (fleet-wide allocation bursts) and by job (pool shard), and the label
// choice is Bernoulli. Fitted on 534 jobs (62 runs) across 2026-12-24T15:38Z to
// 2026-12-25T00:12Z, pooled with 464 jobs from 2026-12-24 (4.1h): 12.4 IDs per
// second, hour offset sd 4400, job offset sd 1700 (single-window fit 13.0/s,
// 5360, 1790; within-hour sd 1790), 24.04 agent label share 0.60 (0.81 in this window, 0.35 in the earlier
// one; the share varies by workflow, so it is pooled).
const (
	historyRunnerRatePerSecond = 12.4
	historyRunnerHourSD        = 4400.0
	historyRunnerJobSD         = 1700.0
	historyRunnerUbuntu2404    = 0.6
	// Anchor: first job start of the fitted window and its runner ID.
	historyRunnerAnchorUnix = 1798126692 // 2026-12-24T15:38:12Z
	historyRunnerAnchorID   = 1485960177
	historyRunnerGroupName  = "GitHub Actions"
	historyRepositoryIDBase = 1_000_000_000 // Fits the uint32 repository field of node IDs.
)

func historyJobStream(seed int64, salt, key uint64) *rand.Rand {
	return rand.New(rand.NewPCG(uint64(seed)^salt, key)) // #nosec G115,G404 -- reproducible simulation, not security.
}

// historyRunnerID is the numeric ID of the runner that served a job that
// started at the given time. The hourly offset is shared by every job in that
// hour; the job offset is drawn from the job ID.
func historyRunnerID(seed, jobID int64, started time.Time) int64 {
	hour := started.Unix() / 3600
	hourly := historyJobStream(seed, 0x72756e6e65726831, uint64(hour)).NormFloat64() * historyRunnerHourSD // #nosec G115 -- hour is positive.
	jobly := historyJobStream(seed, 0x72756e6e65726a32, uint64(jobID)).NormFloat64() * historyRunnerJobSD  // #nosec G115 -- job IDs are positive.
	id := float64(historyRunnerAnchorID) + historyRunnerRatePerSecond*float64(started.Unix()-historyRunnerAnchorUnix) + hourly + jobly
	return max(1, int64(math.Round(id)))
}

// historyJobLabel chooses the agent job runner label.
func historyJobLabel(seed, jobID int64) string {
	if historyJobStream(seed, 0x6c6162656c733033, uint64(jobID)).Float64() < historyRunnerUbuntu2404 { // #nosec G115 -- job IDs are positive.
		return "ubuntu-24.04"
	}
	return "ubuntu-latest"
}

// historyJobNodeID encodes the GraphQL check-run ID as GitHub does: "CR_" and
// the unpadded base64url of a msgpack [0, repository ID, job ID] array.
func historyJobNodeID(repositoryID uint32, jobID int64) string {
	raw := []byte{0x93, 0x00, 0xce, 0, 0, 0, 0, 0xcf, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(raw[3:7], repositoryID)
	binary.BigEndian.PutUint64(raw[8:], uint64(jobID)) // #nosec G115 -- job IDs are positive.
	return "CR_" + base64.RawURLEncoding.EncodeToString(raw)
}

// historyJobIdentity returns the listing fields beyond the core job state.
func (s Scenario) historyJobIdentity(index int, run HistoricalRun, jobID int64, started time.Time) map[string]any {
	repository := s.historyRepositoryName(index)
	api := "https://api.github.com/repos/" + repository
	id := strconv.FormatInt(jobID, 10)
	runner := historyRunnerID(s.Seed, jobID, started)
	return map[string]any{
		"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
		"run_url":       fmt.Sprintf("%s/actions/runs/%d", api, run.ID),
		"node_id":       historyJobNodeID(uint32(historyRepositoryIDBase+index), jobID), // #nosec G115 -- bounded by scenario size.
		"url":           api + "/actions/jobs/" + id,
		"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%s", repository, run.ID, id),
		"check_run_url": api + "/check-runs/" + id,
		"labels":        []string{historyJobLabel(s.Seed, jobID)},
		"runner_id":     runner, "runner_name": fmt.Sprintf("%s %d", historyRunnerGroupName, runner),
		"runner_group_id": 0, "runner_group_name": historyRunnerGroupName,
	}
}
