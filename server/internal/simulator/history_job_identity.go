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

// Job identity and runner metadata of the Actions jobs API. Aggregate fit of
// 550 jobs in 62 attempts of one mined window (2026-12-26 12:46Z..22:29Z), with
// the ubuntu-24.04 label share pooled over two windows (~120 agent jobs).
//
// runner_id is a global counter that grows almost linearly with time
// (15.86/s) around a slowly varying hourly offset. Residual sd about the line:
// 21.3k overall, of which ~21.5k is shared by every job in the same UTC hour,
// ~4.1k is specific to an attempt, and ~1.0k separates jobs in an attempt.
const (
	historyRunnerAnchorUnix = 1_798_307_186
	historyRunnerAnchorID   = 1_488_194_024
	historyRunnerRate       = 15.86
	historyRunnerHourSD     = 21_500.0
	historyRunnerAttemptSD  = 4_100.0
	historyRunnerJobSD      = 1_000.0
	historyUbuntu2404Share  = 0.87
	historyRunnerGroupName  = "GitHub Actions"
	historyRepositoryIDBase = 1_000_000_000
)

type historyJobIdentity struct {
	runnerID     int64
	label        string
	skippedStart bool
}

// historyHourOffset is shared by every attempt in the same UTC hour, so
// runner IDs of concurrent runs interleave as on a shared runner fleet.
func historyHourOffset(seed int64, at time.Time) float64 {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x72756e6e6572, uint64(at.Unix()/3600))) // #nosec G115,G404 -- reproducible simulation, not security.
	return rng.NormFloat64() * historyRunnerHourSD
}

func historyJobIdentityFor(run HistoricalRun, seed int64, startedAt time.Time) historyJobIdentity {
	// A separate PRNG stream keeps every other history draw unchanged.
	rng := rand.New(rand.NewPCG(uint64(seed)^0x6a6f62696465, uint64(run.attemptResourceID()))) // #nosec G115,G404 -- reproducible simulation, not security.
	label := "ubuntu-latest"
	if rng.Float64() < historyUbuntu2404Share {
		label = "ubuntu-24.04"
	}
	attempt := rng.NormFloat64() * historyRunnerAttemptSD
	job := rng.NormFloat64() * historyRunnerJobSD
	elapsed := float64(startedAt.Unix() - historyRunnerAnchorUnix)
	id := historyRunnerAnchorID + historyRunnerRate*elapsed + historyHourOffset(seed, startedAt) + attempt + job
	return historyJobIdentity{
		runnerID: max(1, int64(math.Round(id))), label: label,
		skippedStart: run.Conclusion != nil && *run.Conclusion == "skipped",
	}
}

// historyJobNodeID is the msgpack-encoded [0, repository ID, job ID] triple
// GitHub uses for check-run node IDs ("CR_" + unpadded base64url).
func historyJobNodeID(index int, jobID int64) string {
	raw := []byte{0x93, 0x00, 0xce, 0, 0, 0, 0, 0xcf, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(raw[3:], uint32(historyRepositoryIDBase+index)) // #nosec G115 -- bounded repository index.
	binary.BigEndian.PutUint64(raw[8:], uint64(jobID))                         // #nosec G115 -- positive synthetic ID.
	return "CR_" + base64.RawURLEncoding.EncodeToString(raw)
}

// historyJobFields returns the identity and runner fields of a job listing
// entry. Runner fields are null when the job never started on a runner.
func (s Scenario) historyJobFields(index int, repository string, run HistoricalRun, jobID int64, startedAt time.Time) map[string]any {
	identity := historyJobIdentityFor(run, s.Seed, startedAt)
	api := "https://api.github.com/repos/" + repository
	id := strconv.FormatInt(jobID, 10)
	fields := map[string]any{
		"workflow_name": historyWorkflowName, "head_branch": historyDefaultBranch,
		"run_url": fmt.Sprintf("%s/actions/runs/%d", api, run.ID), "node_id": historyJobNodeID(index, jobID),
		"url": api + "/actions/jobs/" + id, "check_run_url": api + "/check-runs/" + id,
		"html_url":  fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%s", repository, run.ID, id),
		"labels":    []string{identity.label},
		"runner_id": nil, "runner_name": nil, "runner_group_id": nil, "runner_group_name": nil,
	}
	if !identity.skippedStart {
		fields["runner_id"] = identity.runnerID
		fields["runner_name"] = "GitHub Actions " + strconv.FormatInt(identity.runnerID, 10)
		fields["runner_group_id"] = 0
		fields["runner_group_name"] = historyRunnerGroupName
	}
	return fields
}
