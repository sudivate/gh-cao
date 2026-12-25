package simulator

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func historyChainScenario() Scenario {
	s := Scenario{Name: "job-chain", Seed: 42, Repositories: 1,
		History: &History{Days: 30, RunsPerDay: 400, AsOf: "2026-12-10T00:00:00Z"}}
	s.defaults()
	return s
}

func historyChainQuantile(values []float64, rank float64) float64 {
	slices.Sort(values)
	return values[int(rank*float64(len(values)-1))]
}

func TestHistoryAttemptJobChainIsDeterministic(t *testing.T) {
	s := historyChainScenario()
	other := s
	other.Seed = 43
	differs := false
	checked := 0
	for i := range 400 {
		run := s.HistoricalRun(0, i)
		if !historyChainRun(run) {
			continue
		}
		checked++
		first, again := historyAttemptJobs(run, s.Seed), historyAttemptJobs(run, s.Seed)
		if !slices.EqualFunc(first, again, func(a, b historyJobSpan) bool {
			return a.ID == b.ID && a.Name == b.Name && a.Created.Equal(b.Created) && a.Started.Equal(b.Started) && a.Ended.Equal(b.Ended)
		}) {
			t.Fatalf("run %d: job chain changed for the same seed", run.ID)
		}
		if !differs {
			if moved := historyAttemptJobs(other.HistoricalRun(0, i), other.Seed); len(moved) != len(first) || !moved[0].Created.Equal(first[0].Created) {
				differs = true
			}
		}
	}
	if checked < 50 || !differs {
		t.Fatalf("checked=%d differs=%t", checked, differs)
	}
}

func TestHistoryAttemptJobChainInvariants(t *testing.T) {
	s := historyChainScenario()
	shape := map[int]int{}
	fitted, successes := 0, 0
	for i := range 4000 {
		run := s.HistoricalRun(0, i)
		spans := historyAttemptJobs(run, s.Seed)
		_, session, _ := buildHistorySession("", run, s.Seed, false)
		if !historyChainRun(run) || session.start.Sub(run.startedAt()) < historyChainMinWindow {
			if len(spans) != 1 || spans[0].Name != "agent" || spans[0].ID != run.ID {
				t.Fatalf("run %d: non-success attempts list only the agent job: %+v", run.ID, spans)
			}
			if run.Conclusion != nil && !spans[0].Ended.After(spans[0].Started) {
				t.Fatalf("run %d: agent job must span its session", run.ID)
			}
			continue
		}
		shape[len(spans)]++
		fitted++
		byName := map[string]historyJobSpan{}
		ids := map[int64]bool{}
		for _, span := range spans {
			if _, dup := byName[span.Name]; dup || ids[span.ID] || span.Conclusion == nil || *span.Conclusion != "success" || span.Status != "completed" ||
				span.Created.After(span.Started) || span.Started.After(span.Ended) {
				t.Fatalf("run %d: invalid job %+v", run.ID, span)
			}
			byName[span.Name], ids[span.ID] = span, true
			if attempt, index, ok := historyChainJobRun(span.ID); span.Name != "agent" && (!ok || attempt != run.ID || historyChainJobNames[index] != span.Name) {
				t.Fatalf("run %d: job id %d does not round-trip", run.ID, span.ID)
			}
		}
		for _, name := range []string{"pre_activation", "activation", "agent", "detection", "safe_outputs", "conclusion"} {
			if _, ok := byName[name]; !ok {
				t.Fatalf("run %d: missing %s", run.ID, name)
			}
		}
		_, evals := byName["evals"]
		_, push := byName["push_evals_state"]
		_, prefilter := byName["prefilter"]
		if evals != push || (prefilter && !evals) || len(spans) != 6+2*btoi(evals)+btoi(prefilter) {
			t.Fatalf("run %d: invalid job set %v", run.ID, len(spans))
		}
		_, times, _ := buildHistorySession("", run, s.Seed, false)
		agent := byName["agent"]
		before := byName["activation"]
		if prefilter {
			before = byName["prefilter"]
		}
		tolerance := 2 * time.Second
		switch {
		case spans[0].Name != "pre_activation" || spans[0].Created.Before(run.startedAt()):
			t.Fatalf("run %d: chain must start with pre_activation after run creation", run.ID)
		case agent.Created.Before(before.Ended) || agent.Created.Sub(before.Ended) > tolerance:
			t.Fatalf("run %d: agent job not chained to its dependency: %v", run.ID, agent.Created.Sub(before.Ended))
		case byName["activation"].Created.Before(byName["pre_activation"].Ended):
			t.Fatalf("run %d: activation precedes pre_activation", run.ID)
		case agent.Started.After(times.start) || agent.Ended.Before(times.end) || agent.Ended.Sub(times.end) > time.Minute:
			t.Fatalf("run %d: agent job must wrap the root session", run.ID)
		case byName["detection"].Created.Before(agent.Ended) || byName["safe_outputs"].Created.Before(byName["detection"].Ended) ||
			byName["conclusion"].Created.Before(byName["safe_outputs"].Ended) || (evals && byName["conclusion"].Created.Before(byName["push_evals_state"].Ended)) ||
			(evals && byName["push_evals_state"].Created.Before(byName["evals"].Ended)):
			t.Fatalf("run %d: post-session dependencies violated", run.ID)
		case byName["conclusion"].Ended.After(times.completion) || times.completion.Sub(byName["conclusion"].Ended) > 10*time.Minute:
			t.Fatalf("run %d: conclusion must end with the run", run.ID)
		}
		if !times.completion.Equal(historyRunUpdatedAt(run, s.Seed)) {
			t.Fatalf("run %d: run completion moved", run.ID)
		}
	}
	// Few successes lack room for the chain, and those keep only the agent job.
	if float64(fitted)/float64(successes) < 0.95 {
		t.Fatalf("only %d of %d successful attempts have a job chain", fitted, successes)
	}
	// 17 core, 22 evals, 67 evals+prefilter structures.
	total := shape[6] + shape[8] + shape[9]
	for jobs, want := range map[int]float64{6: 17.0 / 106, 8: 22.0 / 106, 9: 67.0 / 106} {
		if got := float64(shape[jobs]) / float64(total); math.Abs(got-want) > 0.03 {
			t.Fatalf("%d-job share %.3f, want %.3f", jobs, got, want)
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// The sampled run and queue times, after fitting each chain into its run window,
// must match the pooled empirical tables the sampler draws from.
func TestHistoryAttemptJobChainMatchesFittedQuantiles(t *testing.T) {
	s := historyChainScenario()
	queues, durations := map[string][]float64{}, map[string][]float64{}
	for i := range 12000 {
		run := s.HistoricalRun(0, i)
		if !historyChainRun(run) {
			continue
		}
		for _, span := range historyAttemptJobs(run, s.Seed) {
			queues[span.Name] = append(queues[span.Name], span.Started.Sub(span.Created).Seconds())
			durations[span.Name] = append(durations[span.Name], span.Ended.Sub(span.Started).Seconds())
		}
	}
	check := func(label string, got []float64, table [7]int, p50Tolerance, p95Tolerance float64) {
		t.Helper()
		for _, c := range []struct {
			rank, want, tolerance float64
		}{{.5, float64(table[3]) / 1000, p50Tolerance}, {.95, float64(table[5]) / 1000, p95Tolerance}} {
			if v := historyChainQuantile(got, c.rank); math.Abs(v-c.want)/c.want > c.tolerance {
				t.Errorf("%s p%.0f = %.1fs, fitted %.1fs (tolerance %.0f%%)", label, c.rank*100, v, c.want, c.tolerance*100)
			}
		}
	}
	for name, segment := range historyChainSegments {
		if len(durations[name]) < 3000 {
			t.Fatalf("%s: only %d samples", name, len(durations[name]))
		}
		// Window fitting stretches or compresses jobs by at most 0.6x-1.15x,
		// which widens p95 more than the median.
		check(name+" run time", durations[name], segment.duration, 0.15, 0.25)
		check(name+" queue", queues[name], segment.queue, 0.30, 0.25)
	}
	check("agent queue", queues["agent"], historyAgentQueueMillis, 0.15, 0.15)
}

func TestHistoryAttemptJobChainAPI(t *testing.T) {
	s := Scenario{Name: "job-chain-api", Seed: 42, Repositories: 2, RenameRepositories: true,
		History: &History{Days: 2, RunsPerDay: 32, AsOf: "2026-12-10T00:00:00Z", ArtifactRetentionDays: 1}}
	const repository = "simulator/repo-00001-renamed"
	api := newHistoryJobsAPI(t, s)
	var run HistoricalRun
	for i := range 30 {
		if run = s.HistoricalRun(0, i); historyChainRun(run) {
			break
		}
	}
	attempt := fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", repository, run.ID)
	page := requestHistoryJobs(t, api, http.MethodGet, attempt+"?per_page=4&page=1", "", http.StatusOK)
	var first historyJobResponse
	if err := json.Unmarshal(page.Body.Bytes(), &first); err != nil || first.Total < 6 || len(first.Jobs) != 4 || page.Header().Get("Link") == "" {
		t.Fatalf("first page: %+v %v %v", first, page.Header(), err)
	}
	rest := requestHistoryJobs(t, api, http.MethodGet, attempt+"?per_page=4&page=2", "", http.StatusOK)
	var second historyJobResponse
	if err := json.Unmarshal(rest.Body.Bytes(), &second); err != nil || len(first.Jobs)+len(second.Jobs) < first.Total && page.Header().Get("Link") == "" {
		t.Fatalf("second page: %+v %v", second, err)
	}
	full := requestHistoryJobs(t, api, http.MethodGet, attempt+"?per_page=100", "", http.StatusOK)
	var raw struct {
		Jobs []map[string]any `json:"jobs"`
	}
	if err := json.Unmarshal(full.Body.Bytes(), &raw); err != nil || len(raw.Jobs) != first.Total {
		t.Fatalf("full listing: %v", err)
	}
	for _, job := range raw.Jobs {
		id := int64(job["id"].(float64))
		for _, field := range []string{"created_at", "started_at", "completed_at"} {
			if _, err := time.Parse(time.RFC3339, fmt.Sprint(job[field])); err != nil {
				t.Fatalf("%v %s: %v", job["name"], field, err)
			}
		}
		log := requestHistoryJobs(t, api, http.MethodGet, historyJobLogPath(repository, id), "", http.StatusOK)
		name := fmt.Sprint(job["name"])
		if name != "agent" && (strings.Count(log.Body.String(), "\n") != 2 || !strings.Contains(log.Body.String(), "Job "+name+" started.")) {
			t.Fatalf("%s: unexpected synthetic job log %q", name, log.Body.String())
		}
	}
	// Job IDs that map to no listed job are not found.
	for _, id := range []int64{historyChainJobIDBase + run.ID*16 + 15, historyChainJobIDBase + run.ID*16, historyChainJobIDBase + 16} {
		requestHistoryJobs(t, api, http.MethodGet, historyJobLogPath(repository, id), "", http.StatusNotFound)
	}
}
