package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// Runner and label fits come from 537 Actions jobs (60 attempts, 3 workflows)
// started 2026-12-26 00:01Z..12:04Z in one canonical repository, pooled with
// the earlier 2026-12-24..26 windows for the label share.
const (
	// Runner IDs are allocated globally, so they grow nearly linearly with
	// the job start time (12.7 per second) around an hourly drifting load.
	historyRunnerAnchorUnix = 1_798_269_800
	historyRunnerAnchorID   = 1_487_616_893
	historyRunnerRate       = 12.72
	// Between-attempt residual sd of the detrended ID is 18.1k; independent
	// hourly offsets blended linearly keep 2/3 of their variance, so draw
	// them at 22.2k. Jobs of one attempt stay within a 960 sd.
	historyRunnerHourSD = 22_200.0
	historyRunnerJobSD  = 960.0
	// Share of agent jobs on the pinned ubuntu-24.04 image; the rest use
	// ubuntu-latest (pooled 0.80 over four windows).
	historyRunnerPinnedShare = 0.80
	historyRunnerGroupName   = "GitHub Actions"
)

func historyRunnerHourOffset(seed int64, hour int64) float64 {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e6572, uint64(hour))) // #nosec G115,G404 -- reproducible simulation, not security.
	return rng.NormFloat64() * historyRunnerHourSD
}

// historyRunnerID draws a globally increasing runner ID for a job starting at
// at. The hourly load offset is shared by every job in the scenario, so
// neighbouring attempts get neighbouring IDs.
func historyRunnerID(seed int64, at time.Time, jobID int64) int64 {
	unix := float64(at.UnixNano()) / 1e9
	hour := math.Floor(unix / 3600)
	weight := unix/3600 - hour
	offset := (1-weight)*historyRunnerHourOffset(seed, int64(hour)) + weight*historyRunnerHourOffset(seed, int64(hour)+1)
	rng := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e657232, uint64(jobID))) // #nosec G115,G404 -- reproducible simulation, not security.
	id := float64(historyRunnerAnchorID) + historyRunnerRate*(unix-historyRunnerAnchorUnix) + offset + rng.NormFloat64()*historyRunnerJobSD
	return max(1, int64(math.Round(id)))
}

func historyRunnerLabel(seed int64, run HistoricalRun) string {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6c6162656c73, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	if rng.Float64() < historyRunnerPinnedShare {
		return "ubuntu-24.04"
	}
	return "ubuntu-latest"
}

// historyJobNodeID encodes the GraphQL global ID of a check run: a base64url
// msgpack array of [type 0, repository ID, job ID] behind the "CR_" prefix.
func historyJobNodeID(repositoryID uint32, jobID int64) string {
	raw := make([]byte, 0, 16)
	raw = append(raw, 0x93, 0x00, 0xce)
	raw = binary.BigEndian.AppendUint32(raw, repositoryID)
	raw = append(raw, 0xcf)
	raw = binary.BigEndian.AppendUint64(raw, uint64(jobID)) // #nosec G115 -- job IDs are positive.
	return "CR_" + base64.RawURLEncoding.EncodeToString(raw)
}

// historyJobIdentity returns the identity, link and runner fields GitHub adds
// to every listed job. The runner fields describe the hosted runner that
// executed the job.
func (s Scenario) historyJobIdentity(index int, run HistoricalRun, jobID int64, startedAt time.Time) map[string]any {
	repository := s.historyRepositoryName(index)
	api := "https://api.github.com/repos/" + repository
	identity := map[string]any{
		"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
		"run_url":       fmt.Sprintf("%s/actions/runs/%d", api, run.ID),
		"node_id":       historyJobNodeID(uint32(1_000_000_000+index), jobID), // #nosec G115 -- index is bounded by Scenario.Repositories.
		"url":           fmt.Sprintf("%s/actions/jobs/%d", api, jobID),
		"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repository, run.ID, jobID),
		"check_run_url": fmt.Sprintf("%s/check-runs/%d", api, jobID),
		"labels":        []string{historyRunnerLabel(s.Seed, run)},
		"runner_id":     nil, "runner_name": nil, "runner_group_id": nil, "runner_group_name": nil,
	}
	// A skipped job never reaches a runner, so GitHub reports null runner fields.
	if run.Conclusion != nil && *run.Conclusion == "skipped" {
		return identity
	}
	runner := historyRunnerID(s.Seed, startedAt, jobID)
	identity["runner_id"], identity["runner_name"] = runner, fmt.Sprintf("GitHub Actions %d", runner)
	identity["runner_group_id"], identity["runner_group_name"] = 0, historyRunnerGroupName
	return identity
}
