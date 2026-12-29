package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"strconv"
	"time"
)

// Hosted-runner identity of an Actions job. Real job listings carry the
// workflow and branch the job ran for, API/HTML/check-run links, a msgpack
// node ID, the runner labels, and the runner that executed the job.
//
// Aggregate fit of 547 completed gh-aw jobs (64 agent attempts), 2026-12-28
// 16:17Z to 2026-12-29 01:46Z, pooled with the stored fit of 583 jobs (65 agent
// attempts), 2026-12-27/28. Runner IDs are allocated in time order from one
// global pool, so the ID is a linear trend in start time (the slope between
// the two windows' anchors) plus normal offsets at three levels: the clock
// hour (the pool fills in bursts), the attempt, and the job within an
// attempt. Variance components pool each window's estimate by its degrees of
// freedom: hour sd 3.4k and 9.0k, attempt 2.4k and 4.3k, job 0.8k and 0.8k.
const (
	historyRunnerAnchorUnix = 1_798_474_481
	historyRunnerAnchorID   = 1_490_377_387
	historyRunnerRate       = 13.8 // runner IDs per second
	historyRunnerHourSD     = 7000.0
	historyRunnerAttemptSD  = 3500.0
	historyRunnerJobSD      = 800.0
	// Share of agent jobs that ran on the pinned ubuntu-24.04 label rather
	// than ubuntu-latest, pooled over both windows (50 of 64 now, about 0.95 before).
	historyRunnerPinnedShare = 0.87
	historyRepositoryIDBase  = 1_036_000_000
)

type historyJobIdentity struct {
	RunnerID int64
	Labels   []string
}

// historyJobRunner derives the runner that executed an attempt's job. Every
// draw comes from its own streams keyed by the scenario seed and stable
// identities, so no other simulated value changes.
func historyJobRunner(seed int64, started time.Time, attemptID, jobID int64) historyJobIdentity {
	hour := started.Unix() / 3600
	hourRNG := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e65726831, uint64(hour)))         // #nosec G115,G404 -- reproducible simulation, not security.
	attemptRNG := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e65726132, uint64(attemptID))) // #nosec G115,G404 -- reproducible simulation, not security.
	jobRNG := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e65726a33, uint64(jobID)))         // #nosec G115,G404 -- reproducible simulation, not security.
	labelRNG := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e6572ab34, uint64(attemptID)))   // #nosec G115,G404 -- reproducible simulation, not security.
	trend := float64(historyRunnerAnchorID) + historyRunnerRate*float64(started.Unix()-historyRunnerAnchorUnix)
	id := int64(math.Round(trend +
		historyRunnerHourSD*hourRNG.NormFloat64() +
		historyRunnerAttemptSD*attemptRNG.NormFloat64() +
		historyRunnerJobSD*jobRNG.NormFloat64()))
	id = max(id, 1)
	label := "ubuntu-latest"
	if labelRNG.Float64() < historyRunnerPinnedShare {
		label = "ubuntu-24.04"
	}
	return historyJobIdentity{RunnerID: id, Labels: []string{label}}
}

// historyJobNodeID encodes a job's GraphQL node ID the way GitHub does for
// check runs: "CR_" plus URL-safe base64 of the msgpack array
// [0, repository ID, job ID] with the fixed-width integer encodings.
func historyJobNodeID(repositoryIndex int, jobID int64) string {
	packed := make([]byte, 0, 16)
	packed = append(packed, 0x93, 0x00, 0xce)
	packed = binary.BigEndian.AppendUint32(packed, uint32(historyRepositoryIDBase+repositoryIndex)) // #nosec G115 -- bounded by the repository count.
	packed = append(packed, 0xcf)
	packed = binary.BigEndian.AppendUint64(packed, uint64(jobID)) // #nosec G115 -- job IDs are positive.
	return "CR_" + base64.RawURLEncoding.EncodeToString(packed)
}

// historyJobIdentityFields returns the job-listing fields that identify the
// job, its links and its runner. Runner fields are present for a job that was
// assigned a runner; skipped jobs never get one and report nulls.
func (s Scenario) historyJobIdentityFields(index int, run HistoricalRun, jobID int64, started time.Time, runner bool) map[string]any {
	repository := s.historyRepositoryName(index)
	job := strconv.FormatInt(jobID, 10)
	runID := strconv.FormatInt(run.ID, 10)
	api := "https://api.github.com/repos/" + repository
	fields := map[string]any{
		"workflow_name":     historyWorkflowName,
		"head_branch":       historyDefaultBranch,
		"run_url":           api + "/actions/runs/" + runID,
		"node_id":           historyJobNodeID(index, jobID),
		"url":               api + "/actions/jobs/" + job,
		"html_url":          "https://github.com/" + repository + "/actions/runs/" + runID + "/job/" + job,
		"check_run_url":     api + "/check-runs/" + job,
		"labels":            []string{},
		"runner_id":         nil,
		"runner_name":       nil,
		"runner_group_id":   nil,
		"runner_group_name": nil,
	}
	if runner {
		identity := historyJobRunner(s.Seed, started, run.attemptResourceID(), jobID)
		fields["labels"] = identity.Labels
		fields["runner_id"] = identity.RunnerID
		fields["runner_name"] = "GitHub Actions " + strconv.FormatInt(identity.RunnerID, 10)
		fields["runner_group_id"] = 0
		fields["runner_group_name"] = "GitHub Actions"
	}
	return fields
}
