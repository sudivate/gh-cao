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

// Job identity fitted from 1,127 real Actions jobs (577 + 550 pooled across the
// 2026-12-26 12:46Z-22:29Z and 2026-12-26 15:08Z..2026-12-27 01:56Z windows,
// 127 agent attempts). Hosted runner IDs grow almost linearly with wall time;
// the residual is a three-level normal: hour (sd ~20k, jobs in the same hour
// share a runner-pool state), attempt (sd ~4.3k) and job (sd ~0.9k). Agent
// labels are fixed per workflow; the pooled share running on ubuntu-24.04 is
// 115/127, the rest use ubuntu-latest.
const (
	historyRunnerAnchorUnix = 1798336558
	historyRunnerAnchorID   = 1488568517
	historyRunnerRatePerSec = 12.5
	historyRunnerHourSD     = 20100.0
	historyRunnerAttemptSD  = 4300.0
	historyRunnerJobSD      = 900.0
	historyJobLabelShare    = 0.906 // ubuntu-24.04; otherwise ubuntu-latest
	historyRepositoryIDBase = 1_000_000_000
)

// historyRunnerID derives a hosted-runner ID for one job from the scenario
// seed and stable identities. Each level has its own PRNG stream, so no other
// simulated draw changes.
func historyRunnerID(seed int64, run HistoricalRun, jobID int64, startedAt time.Time) int64 {
	hour := startedAt.Unix() / 3600
	level := func(salt, a, b uint64) float64 {
		rng := rand.New(rand.NewPCG(uint64(seed)^salt, a<<20^b)) // #nosec G115,G404 -- reproducible simulation, not security.
		return rng.NormFloat64()
	}
	trend := float64(historyRunnerAnchorID) + historyRunnerRatePerSec*float64(startedAt.Unix()-historyRunnerAnchorUnix)
	offset := historyRunnerHourSD*level(0x7a11e41, uint64(hour), 0) +
		historyRunnerAttemptSD*level(0x7a11e42, uint64(run.ID), uint64(run.Attempt)) +
		historyRunnerJobSD*level(0x7a11e43, uint64(jobID), 0) // #nosec G115 -- identities are positive.
	return int64(math.Max(1, math.Round(trend+offset)))
}

func historyJobLabel(seed int64, run HistoricalRun) string {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x7a11e44, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	if rng.Float64() < historyJobLabelShare {
		return "ubuntu-24.04"
	}
	return "ubuntu-latest"
}

func appendMsgpackUint(dst []byte, value uint64) []byte {
	switch {
	case value < 1<<7:
		return append(dst, byte(value))
	case value <= math.MaxUint8:
		return append(dst, 0xcc, byte(value))
	case value <= math.MaxUint16:
		return binary.BigEndian.AppendUint16(append(dst, 0xcd), uint16(value))
	case value <= math.MaxUint32:
		return binary.BigEndian.AppendUint32(append(dst, 0xce), uint32(value))
	}
	return binary.BigEndian.AppendUint64(append(dst, 0xcf), value)
}

// historyJobNodeID follows GitHub's check-run node IDs: "CR_" plus the
// unpadded base64url of the msgpack array [0, repository ID, job ID].
func historyJobNodeID(repositoryID, jobID int64) string {
	raw := appendMsgpackUint(appendMsgpackUint([]byte{0x93, 0x00}, uint64(repositoryID)), uint64(jobID)) // #nosec G115 -- IDs are positive.
	return "CR_" + base64.RawURLEncoding.EncodeToString(raw)
}

// historyJobIdentity returns the identity, link and runner fields GitHub adds
// to every Actions job. A skipped job never reaches a runner, so its runner
// fields are null while its labels remain those of the workflow.
func (s Scenario) historyJobIdentity(index int, run HistoricalRun, jobID int64, startedAt time.Time) map[string]any {
	repository := s.historyRepositoryName(index)
	id := strconv.FormatInt(jobID, 10)
	api := "https://api.github.com/repos/" + repository
	fields := map[string]any{
		"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
		"run_url":       api + "/actions/runs/" + strconv.FormatInt(run.ID, 10),
		"node_id":       historyJobNodeID(int64(historyRepositoryIDBase+index), jobID),
		"url":           api + "/actions/jobs/" + id,
		"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%s", repository, run.ID, id),
		"check_run_url": api + "/check-runs/" + id,
		"labels":        []string{historyJobLabel(s.Seed, run)},
		"runner_id":     nil, "runner_name": nil, "runner_group_id": nil, "runner_group_name": nil,
	}
	if run.Conclusion != nil && *run.Conclusion == "skipped" {
		return fields
	}
	runnerID := historyRunnerID(s.Seed, run, jobID, startedAt)
	fields["runner_id"], fields["runner_name"] = runnerID, "GitHub Actions "+strconv.FormatInt(runnerID, 10)
	fields["runner_group_id"], fields["runner_group_name"] = 0, "GitHub Actions"
	return fields
}
