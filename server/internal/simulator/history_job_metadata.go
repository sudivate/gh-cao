package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// Hosted-runner identity fitted from 464 job listings of 60 runs across a
// 4.1-hour window of real agentic-workflow activity (2026-12-24): runner IDs
// grow roughly linearly with start time (11.8 per second) around an hourly
// shared offset (sd 3.3k) plus a per-job offset (sd 1.6k). The agent job
// requested the ubuntu-24.04 label in 21 of 60 runs and ubuntu-latest in the
// other 39. Every job ran on the GitHub-hosted group (ID 0).
const (
	historyRunnerAnchorID   = 1_485_274_836
	historyRunnerAnchorTime = 1_798_079_793 // 2026-12-24T02:36:33Z
	historyRunnerRate       = 11.8
	historyRunnerHourSD     = 3300.0
	historyRunnerJobSD      = 1600.0
	historyAgentPinnedShare = 0.35 // ubuntu-24.04 vs ubuntu-latest
	historyRunnerGroupName  = "GitHub Actions"
)

// historyJobMetadata returns the identity fields of a GitHub job object that
// the plain job listing lacks. Draws use their own PCG streams keyed by the
// scenario seed and the job identity, so no other draw changes.
func (s Scenario) historyJobMetadata(index int, run HistoricalRun, started time.Time) map[string]any {
	repository := s.historyRepositoryName(index)
	id := run.attemptResourceID()
	api := "https://api.github.com/repos/" + repository
	rng := rand.New(rand.NewPCG(uint64(s.Seed)^0x6a0b1d, uint64(id))) // #nosec G115,G404 -- reproducible simulation, not security.
	label := "ubuntu-latest"
	if rng.Float64() < historyAgentPinnedShare {
		label = "ubuntu-24.04"
	}
	hour := started.Unix() / 3600
	hourRNG := rand.New(rand.NewPCG(uint64(s.Seed)^0x6a0b1e, uint64(hour)<<20|uint64(index))) // #nosec G115,G404 -- reproducible simulation, not security.
	runnerID := historyRunnerAnchorID + int64(math.Round(historyRunnerRate*float64(started.Unix()-historyRunnerAnchorTime)+
		hourRNG.NormFloat64()*historyRunnerHourSD+rng.NormFloat64()*historyRunnerJobSD))
	runnerID = max(runnerID, 1)
	return map[string]any{
		"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
		"run_url": fmt.Sprintf("%s/actions/runs/%d", api, run.ID), "node_id": historyJobNodeID(index, id),
		"url":           fmt.Sprintf("%s/actions/jobs/%d", api, id),
		"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repository, run.ID, id),
		"check_run_url": fmt.Sprintf("%s/check-runs/%d", api, id),
		"labels":        []string{label}, "runner_id": runnerID, "runner_name": fmt.Sprintf("GitHub Actions %d", runnerID),
		"runner_group_id": 0, "runner_group_name": historyRunnerGroupName,
	}
}

// historyJobNodeID encodes the CheckRun node ID as GitHub does: "CR_" and the
// unpadded URL-safe base64 of the msgpack array [0, repository ID, job ID].
func historyJobNodeID(index int, id int64) string {
	raw := []byte{0x93, 0x00, 0xce, 0, 0, 0, 0, 0xcf, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(raw[3:7], uint32(index)) // #nosec G115 -- repository index is bounded by the scenario.
	binary.BigEndian.PutUint64(raw[8:16], uint64(id))   // #nosec G115 -- positive synthetic ID.
	return "CR_" + base64.RawURLEncoding.EncodeToString(raw)
}
