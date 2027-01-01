package simulator

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"strconv"
)

// Real Actions job listings identify the hosted runner that executed each job
// and link the job back to its run and check run. The mined listings carry
// runner_id, runner_name, runner_group_name, labels, workflow_name,
// head_branch, url, html_url, run_url, check_run_url and a node_id.
//
// Fitted on 62 agent jobs (one per run) of one canonical repository, job
// started_at 2026-12-31T21:52Z..2027-01-01T09:54Z, pooled for the label share
// with 64 agent jobs of 2026-12-28..29. Runner IDs are a global counter that
// advances with hosted-runner demand: a diurnal rate (peak 18.5 UTC, relative
// amplitude 0.35, least-squares residual sd 2.0k ids, 2.0k within a run), a per-UTC-day demand level (log-sd 0.17 over the
// three observed day levels 11.2/14.1/16.8 ids/s) and independent hour and job
// offsets.
const (
	historyRunnerAnchorUnix = 1798753922
	historyRunnerAnchorID   = 1494393581
	historyRunnerRate       = 14.05 // mean ids per second over the observed days
	historyRunnerAmplitude  = 0.35
	historyRunnerPeakHour   = 18.5
	historyRunnerDayLogSD   = 0.17
	historyRunnerHourSD     = 1400.0
	historyRunnerJobSD      = 1600.0
	// Share of repositories whose agent job runs on ubuntu-24.04 (the rest
	// run on ubuntu-latest); the runs-on label is fixed per workflow.
	historyRunnerUbuntu2404Share = 0.93
	// Explicit days of per-day demand draws either side of the anchor; beyond
	// them the mean level applies so distant timestamps stay cheap to resolve.
	historyRunnerDayHorizon = 3660
	historyRunnerGroupName  = "GitHub Actions"
)

func historyJobRNG(seed int64, stream, key uint64) *rand.Rand {
	return rand.New(rand.NewPCG(uint64(seed)^stream, key)) // #nosec G115,G404 -- reproducible simulation, not security.
}

// historyRunnerDayLevel is the mean-one demand level of one UTC day.
func historyRunnerDayLevel(seed int64, day int64) float64 {
	if day < -historyRunnerDayHorizon || day > historyRunnerDayHorizon {
		return 1
	}
	z := historyJobRNG(seed, 0x72756e6e6572, uint64(day+historyRunnerDayHorizon)).NormFloat64()
	return math.Exp(historyRunnerDayLogSD*z - historyRunnerDayLogSD*historyRunnerDayLogSD/2)
}

// historyRunnerCumulative integrates the runner-ID demand rate from the
// anchor's UTC day start to the instant, in ids.
func historyRunnerCumulative(seed int64, unix float64) float64 {
	const day = 86400.0
	w := 2 * math.Pi / day
	peak := historyRunnerPeakHour * 3600
	index := math.Floor(unix / day)
	x := unix - index*day
	anchorDay := int64(math.Floor(float64(historyRunnerAnchorUnix) / day))
	partial := func(level float64) float64 {
		return historyRunnerRate * level * (x + historyRunnerAmplitude/w*(math.Sin(w*(x-peak))+math.Sin(w*peak)))
	}
	total := 0.0
	target := int64(index)
	for d := anchorDay; d < target; d++ {
		total += historyRunnerRate * historyRunnerDayLevel(seed, d) * day
	}
	for d := anchorDay; d > target; d-- {
		total -= historyRunnerRate * historyRunnerDayLevel(seed, d-1) * day
	}
	return total + partial(historyRunnerDayLevel(seed, target))
}

// historyRunnerID is the hosted runner counter value when the job starts.
func historyRunnerID(seed int64, run HistoricalRun) int64 {
	start := run.startedAt().UTC()
	unix := float64(start.Unix())
	base := historyRunnerCumulative(seed, unix) - historyRunnerCumulative(seed, historyRunnerAnchorUnix)
	hourOffset := historyJobRNG(seed, 0x72686f7572, uint64(start.Unix()/3600)).NormFloat64() * historyRunnerHourSD   // #nosec G115 -- timestamps are positive
	jobOffset := historyJobRNG(seed, 0x726a6f62, uint64(run.attemptResourceID())).NormFloat64() * historyRunnerJobSD // #nosec G115 -- IDs are positive
	return max(1, historyRunnerAnchorID+int64(math.Round(base+hourOffset+jobOffset)))
}

// historyRunnerLabel is the workflow's runs-on label, stable per repository.
func historyRunnerLabel(seed int64, index int) string {
	if historyJobRNG(seed, 0x6c6162656c, uint64(index)).Float64() < historyRunnerUbuntu2404Share { // #nosec G115 -- index is positive
		return "ubuntu-24.04"
	}
	return "ubuntu-latest"
}

// historyMsgpackUint appends the shortest MessagePack unsigned integer.
func historyMsgpackUint(out []byte, value uint64) []byte {
	switch {
	case value < 1<<7:
		return append(out, byte(value)) // #nosec G115 -- range checked
	case value < 1<<8:
		return append(out, 0xcc, byte(value)) // #nosec G115 -- range checked
	case value < 1<<16:
		return binary.BigEndian.AppendUint16(append(out, 0xcd), uint16(value)) // #nosec G115 -- range checked
	case value < 1<<32:
		return binary.BigEndian.AppendUint32(append(out, 0xce), uint32(value)) // #nosec G115 -- range checked
	}
	return binary.BigEndian.AppendUint64(append(out, 0xcf), value)
}

// historyJobNodeID encodes [0, repository ID, job ID] as GitHub's
// CheckRun node ID does.
func historyJobNodeID(repository string, jobID int64) string {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(repository))
	repositoryID := uint64(1_000_000_000) + uint64(sum.Sum32())%900_000_000
	raw := historyMsgpackUint(historyMsgpackUint([]byte{0x93, 0x00}, repositoryID), uint64(jobID)) // #nosec G115 -- job IDs are positive
	return "CR_" + base64.RawURLEncoding.EncodeToString(raw)
}

// historyJobIdentity adds the run, runner and workflow identity of the agent
// job. A skipped job never reached a runner, so its runner fields are null.
func (s Scenario) historyJobIdentity(job map[string]any, index int, run HistoricalRun) {
	repository := s.historyRepositoryName(index)
	id := run.attemptResourceID()
	api := fmt.Sprintf("https://api.github.com/repos/%s", repository)
	job["node_id"] = historyJobNodeID(repository, id)
	job["run_url"] = fmt.Sprintf("%s/actions/runs/%d", api, run.ID)
	job["url"] = fmt.Sprintf("%s/actions/jobs/%d", api, id)
	job["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repository, run.ID, id)
	job["check_run_url"] = fmt.Sprintf("%s/check-runs/%d", api, id)
	job["workflow_name"] = historyWorkflowName
	job["head_branch"] = historyDefaultBranch
	if run.Conclusion != nil && *run.Conclusion == "skipped" {
		job["labels"] = []string{}
		job["runner_id"], job["runner_name"], job["runner_group_name"] = nil, nil, nil
		return
	}
	runner := historyRunnerID(s.Seed, run)
	job["labels"] = []string{historyRunnerLabel(s.Seed, index)}
	job["runner_id"] = runner
	job["runner_name"] = "GitHub Actions " + strconv.FormatInt(runner, 10)
	job["runner_group_name"] = historyRunnerGroupName
}
