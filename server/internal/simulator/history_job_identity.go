package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// Job identity and runner fields. Fitted on 551 runner-assigned jobs from 62
// real agentic-workflow runs (one repository, 2026-12-25 02:46Z..14:54Z),
// pooled by variance with an earlier 998-job window for the noise terms.
// Hosted runner IDs grow almost linearly with wall-clock time; the hour-level
// offset captures the runner-pool wander and the per-job offset the spread
// of runners picked within one hour.
const (
	historyRunnerAnchorUnix  = 1798166796 // 2026-12-25T02:46:36Z, start of the fitted window
	historyRunnerAnchorID    = 1486460904 // trend value at the anchor
	historyRunnerRatePerS    = 12.37      // runner IDs minted per second
	historyRunnerHourSD      = 9500.0     // hour-level offset, normal
	historyRunnerJobSD       = 2850.0     // per-job offset, normal
	historyAgentLabelUbuntu2 = 0.72       // share of agent jobs on ubuntu-24.04, rest ubuntu-latest
	historyRunnerGroupName   = "GitHub Actions"
)

// historyRunnerID draws a runner ID from the fitted trend for a job that
// started at the given time. The hour offset is shared by every job started in
// the same UTC hour; the job offset is private to the job.
func historyRunnerID(seed, jobID int64, started time.Time) int64 {
	hour := started.Unix() / 3600
	hourRNG := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e65723a68, uint64(hour))) // #nosec G115,G404 -- reproducible simulation, not security.
	jobRNG := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e65723a6a, uint64(jobID))) // #nosec G115,G404 -- reproducible simulation, not security.
	trend := historyRunnerAnchorID + historyRunnerRatePerS*float64(started.Unix()-historyRunnerAnchorUnix)
	id := math.Round(trend + hourRNG.NormFloat64()*historyRunnerHourSD + jobRNG.NormFloat64()*historyRunnerJobSD)
	return max(int64(id), 1)
}

// historyAgentLabel draws the runner label requested by the agent job.
func historyAgentLabel(seed, jobID int64) string {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e65723a6c, uint64(jobID))) // #nosec G115,G404 -- reproducible simulation, not security.
	if rng.Float64() < historyAgentLabelUbuntu2 {
		return "ubuntu-24.04"
	}
	return "ubuntu-latest"
}

// historyCheckRunNodeID mirrors GitHub's msgpack-based CheckRun node IDs:
// array(3){0, repository ID, check-run ID}.
func historyCheckRunNodeID(repositoryID uint32, id int64) string {
	raw := make([]byte, 0, 16)
	raw = append(raw, 0x93, 0x00, 0xce)
	raw = binary.BigEndian.AppendUint32(raw, repositoryID)
	raw = append(raw, 0xcf)
	raw = binary.BigEndian.AppendUint64(raw, uint64(id)) // #nosec G115 -- positive synthetic ID.
	return "CR_" + base64.RawURLEncoding.EncodeToString(raw)
}

// historyJobIdentity returns the identity and runner fields of an attempt job
// listing entry. A skipped job never reaches a runner, so its runner fields are
// null as on GitHub.
func (s Scenario) historyJobIdentity(index int, repository string, run HistoricalRun, id int64, started time.Time) map[string]any {
	api := "https://api.github.com/repos/" + repository
	fields := map[string]any{
		"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
		"run_url":       fmt.Sprintf("%s/actions/runs/%d", api, run.ID),
		"node_id":       historyCheckRunNodeID(uint32(index), id), // #nosec G115 -- bounded repository count.
		"url":           fmt.Sprintf("%s/actions/jobs/%d", api, id),
		"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repository, run.ID, id),
		"check_run_url": fmt.Sprintf("%s/check-runs/%d", api, id),
		"labels":        []string{historyAgentLabel(s.Seed, id)},
		"runner_id":     nil, "runner_name": nil, "runner_group_id": nil, "runner_group_name": nil,
	}
	if run.Conclusion != nil && *run.Conclusion == "skipped" {
		return fields
	}
	runner := historyRunnerID(s.Seed, id, started)
	fields["runner_id"], fields["runner_name"] = runner, fmt.Sprintf("GitHub Actions %d", runner)
	fields["runner_group_id"], fields["runner_group_name"] = 0, historyRunnerGroupName
	return fields
}
