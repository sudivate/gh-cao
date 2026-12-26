package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
)

// Actions job identity and runner fields. Evidence: 546 jobs (62 agent) from
// 62 runs of three agentic workflows, 2026-12-25T14:50Z..2026-12-26T00:39Z,
// pooled with 1549 jobs from the three previous windows.
const (
	// Runner IDs are allocated from one global counter. Across windows the
	// pooled trend is ~11.7 IDs/s; the newest window anchors the line. Hour
	// offsets (sd 8270) and per-job offsets (sd 2520) are variance-weighted
	// pools of the windows (hour sd 9500/2438, job sd 2850/1133).
	historyRunnerAnchorUnix = 1798227950
	historyRunnerAnchorID   = 1487164130
	historyRunnerRate       = 11.7
	historyRunnerHourSD     = 8270.0
	historyRunnerJobSD      = 2520.0
	// Agent jobs ran on ubuntu-24.04 (56/62 this window, pooled ~0.76) and
	// otherwise on ubuntu-latest. Labels follow the workflow's runs-on.
	historyUbuntu2404Share = 0.76
	historyRunnerGroupName = "GitHub Actions"
	historyRepositoryIDMin = 1_000_000_000
)

type historyJobIdentity struct {
	Labels      []string
	RunnerID    int64
	HasRunner   bool
	RunnerGroup string
}

// historyJobIdentityFor draws a job's runner labels and runner ID from a
// stream separate from every other draw. The hour offset is shared by all
// jobs that start within the same hour, as one runner pool serves them.
func (s Scenario) historyJobIdentityFor(run HistoricalRun) historyJobIdentity {
	started := run.startedAt().Unix()
	rng := rand.New(rand.NewPCG(uint64(s.Seed)^0x6a6f6269646e74, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	label := "ubuntu-latest"
	if rng.Float64() < historyUbuntu2404Share {
		label = "ubuntu-24.04"
	}
	identity := historyJobIdentity{Labels: []string{label}}
	// Skipped jobs never reach a runner.
	if run.Conclusion != nil && *run.Conclusion == "skipped" {
		return identity
	}
	hour := started / 3600
	hourRNG := rand.New(rand.NewPCG(uint64(s.Seed)^0x72756e6e65726872, uint64(hour))) // #nosec G115,G404 -- reproducible simulation, not security.
	offset := historyRunnerHourSD*hourRNG.NormFloat64() + historyRunnerJobSD*rng.NormFloat64()
	id := float64(historyRunnerAnchorID) + historyRunnerRate*float64(started-historyRunnerAnchorUnix) + offset
	identity.RunnerID = int64(math.Max(1, math.Round(id)))
	identity.HasRunner = true
	identity.RunnerGroup = historyRunnerGroupName
	return identity
}

// historyJobNodeID mirrors the msgpack-in-base64 shape of GitHub check-run
// node IDs: [0, repository ID (uint32), job ID (uint64)].
func historyJobNodeID(index int, jobID int64) string {
	raw := []byte{0x93, 0x00, 0xce, 0, 0, 0, 0, 0xcf, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(raw[3:7], uint32(historyRepositoryIDMin+index)) // #nosec G115 -- bounded synthetic ID.
	binary.BigEndian.PutUint64(raw[8:16], uint64(jobID))                       // #nosec G115 -- positive synthetic ID.
	return "CR_" + base64.RawURLEncoding.EncodeToString(raw)
}

// historyJobFields adds the GitHub job identity and runner fields to a job.
func (s Scenario) historyJobFields(job map[string]any, index int, repository string, run HistoricalRun, jobID int64) {
	api := "https://api.github.com/repos/" + repository
	id := strconv.FormatInt(jobID, 10)
	job["workflow_name"] = historyWorkflowName
	job["head_branch"] = historyDefaultBranch
	job["run_url"] = fmt.Sprintf("%s/actions/runs/%d", api, run.ID)
	job["node_id"] = historyJobNodeID(index, jobID)
	job["url"] = api + "/actions/jobs/" + id
	job["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%s", repository, run.ID, id)
	job["check_run_url"] = api + "/check-runs/" + id
	identity := s.historyJobIdentityFor(run)
	job["labels"] = identity.Labels
	if !identity.HasRunner {
		job["runner_id"], job["runner_name"], job["runner_group_id"], job["runner_group_name"] = nil, nil, nil, nil
		return
	}
	job["runner_id"] = identity.RunnerID
	job["runner_name"] = "GitHub Actions " + strconv.FormatInt(identity.RunnerID, 10)
	job["runner_group_id"] = 0
	job["runner_group_name"] = identity.RunnerGroup
}
