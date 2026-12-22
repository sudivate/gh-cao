package simulator

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"
)

func historyJobTestWindows() (runStart, sessionStart, sessionEnd, completion time.Time) {
	runStart = time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	return runStart, runStart.Add(200 * time.Second), runStart.Add(500 * time.Second), runStart.Add(735 * time.Second)
}

func TestHistoryWorkflowJobsDeterministicChain(t *testing.T) {
	runStart, sessionStart, sessionEnd, completion := historyJobTestWindows()
	counts := map[int]int{}
	for id := int64(1); id <= 400; id++ {
		run := HistoricalRun{ID: id, Attempt: 1, CreatedAt: runStart, Conclusion: new("success")}
		jobs := historyWorkflowJobs(run, 42, runStart, sessionStart, sessionEnd, completion)
		if again := historyWorkflowJobs(run, 42, runStart, sessionStart, sessionEnd, completion); !slices.Equal(jobs, again) {
			t.Fatal("jobs changed for a fixed seed and run")
		}
		if other := historyWorkflowJobs(run, 43, runStart, sessionStart, sessionEnd, completion); id == 1 && slices.Equal(jobs, other) {
			t.Fatal("jobs ignored the scenario seed")
		}
		counts[len(jobs)]++
		by := map[string]historyJobSpan{}
		for _, job := range jobs {
			by[job.name] = job
			if job.created.Before(runStart) || job.created.After(job.started) || job.started.After(job.completed) || job.completed.After(completion) {
				t.Fatalf("job %s lies outside its attempt or is not ordered: %+v", job.name, job)
			}
		}
		if agent := by["agent"]; !agent.started.Equal(sessionStart) || !agent.completed.Equal(sessionEnd) || agent.ordinal != 0 {
			t.Fatalf("agent job must span the session: %+v", agent)
		}
		// Each job is created when its predecessor completes.
		chain := [][2]string{{"pre_activation", "activation"}, {"detection", "safe_outputs"}}
		if _, ok := by["prefilter"]; ok {
			chain = append(chain, [2]string{"activation", "prefilter"}, [2]string{"prefilter", "agent"})
		} else {
			chain = append(chain, [2]string{"activation", "agent"})
		}
		chain = append(chain, [2]string{"agent", "detection"})
		if _, ok := by["evals"]; ok {
			chain = append(chain, [2]string{"detection", "evals"}, [2]string{"evals", "push_evals_state"})
		}
		for _, link := range chain {
			if gap := by[link[1]].created.Sub(by[link[0]].completed); gap < -time.Millisecond || gap > 1500*time.Millisecond {
				t.Fatalf("%s should follow %s within the fitted hand-off, got %v", link[1], link[0], gap)
			}
		}
		last := by["safe_outputs"].completed
		if job, ok := by["push_evals_state"]; ok && job.completed.After(last) {
			last = job.completed
		}
		if gap := by["conclusion"].created.Sub(last); gap < -time.Millisecond || gap > 1500*time.Millisecond {
			t.Fatalf("conclusion should wait for the slower branch, got %v", gap)
		}
	}
	// 6, 8 and 9 jobs for the three structures fitted from 53 attempts.
	for count, observed := range counts {
		if count != 6 && count != 8 && count != 9 {
			t.Fatalf("unexpected job count %d", count)
		}
		if share := float64(observed) / 400; count == 8 && (share < .3 || share > .5) {
			t.Fatalf("share with evals = %.2f, want near 0.40", share)
		}
	}
	if len(counts) != 3 {
		t.Fatalf("expected three structures, got %v", counts)
	}
}

// Real shares of the time before and after the agent job taken by each job
// (created to completed), 53 attempts: p50 and p95.
var historyJobShareFit = map[string][2]float64{
	"pre_activation": {.2269, .349}, "activation": {.6194, .7876}, "prefilter": {.3273, .4503},
	"detection": {.4805, .5789}, "evals": {.1269, .1929}, "safe_outputs": {.1566, .2413},
	"push_evals_state": {.2143, .3264}, "conclusion": {.1928, .3253},
}

func TestHistoryWorkflowJobSharesMatchFit(t *testing.T) {
	runStart, sessionStart, sessionEnd, completion := historyJobTestWindows()
	pre, post := sessionStart.Sub(runStart).Seconds(), completion.Sub(sessionEnd).Seconds()
	shares := map[string][]float64{}
	for id := int64(1); id <= 30_000; id++ {
		run := HistoricalRun{ID: id, Attempt: 1, CreatedAt: runStart, Conclusion: new("success")}
		for _, job := range historyWorkflowJobs(run, 7, runStart, sessionStart, sessionEnd, completion) {
			window := post
			switch job.name {
			case "agent":
				continue
			case "pre_activation", "activation", "prefilter":
				window = pre
			}
			shares[job.name] = append(shares[job.name], job.completed.Sub(job.created).Seconds()/window)
		}
	}
	for name, want := range historyJobShareFit {
		sample := shares[name]
		slices.Sort(sample)
		for i, rank := range []int{50, 95} {
			got := sample[len(sample)*rank/100]
			t.Logf("%s p%d share: simulated %.4f real %.4f (n=%d)", name, rank, got, want[i], len(sample))
			if got < want[i]*0.85 || got > want[i]*1.15 {
				t.Errorf("%s p%d share = %.4f, want %.4f ±15%%", name, rank, got, want[i])
			}
		}
	}
}

func TestHistoryAttemptJobsListWorkflowChain(t *testing.T) {
	s := Scenario{Name: "job-chain", Seed: 42, Repositories: 2, RenameRepositories: true,
		History: &History{Days: 2, RunsPerDay: 32, AsOf: "2026-12-10T00:00:00Z", ArtifactRetentionDays: 1}}
	api := newHistoryJobsAPI(t, s)
	const repository = "simulator/repo-00001-renamed"
	success := historyAttemptLogRun(t, s, "success", 0, 30)
	list := func(run HistoricalRun, query string) (historyJobResponse, []byte) {
		t.Helper()
		path := fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs%s", repository, run.ID, query)
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var page historyJobResponse
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page, response.Body.Bytes()
	}
	page, _ := list(success, "")
	if page.Total != len(page.Jobs) || page.Total < 6 || page.Jobs[0].Name != "pre_activation" || page.Jobs[len(page.Jobs)-1].Name != "conclusion" {
		t.Fatalf("successful attempts should list the workflow chain: %+v", page)
	}
	ids := map[int64]bool{}
	for _, job := range page.Jobs {
		if ids[job.ID] || job.RunID != success.ID || job.Conclusion == nil || *job.Conclusion != "success" || job.Status != "completed" {
			t.Fatalf("invalid chain job %+v", job)
		}
		ids[job.ID] = true
	}
	if !ids[success.ID] {
		t.Fatal("the agent job keeps the attempt resource ID")
	}
	// Pagination covers the whole chain without repeating a job.
	var paged []int64
	for p := 1; p <= page.Total; p++ {
		next, _ := list(success, fmt.Sprintf("?per_page=1&page=%d", p))
		if next.Total != page.Total || len(next.Jobs) != 1 {
			t.Fatalf("page %d: %+v", p, next)
		}
		paged = append(paged, next.Jobs[0].ID)
	}
	if len(paged) != len(page.Jobs) || paged[0] != page.Jobs[0].ID {
		t.Fatal("pagination changed the listing")
	}
	// Failed attempts have no job-level evidence: only the agent job.
	failure := historyAttemptLogRun(t, s, "failure", 0, 30)
	if only, _ := list(failure, ""); only.Total != 1 || only.Jobs[0].Name != "agent" {
		t.Fatalf("failed attempts keep only the agent job: %+v", only)
	}
	// A job ID of a failed attempt or another run's chain has no log.
	forged := historyWorkflowJobID(failure, 4)
	requestHistoryJobs(t, api, http.MethodGet, historyJobLogPath(repository, forged), "*", http.StatusNotFound)
	requestHistoryJobs(t, api, http.MethodGet, historyJobLogPath(repository, historyWorkflowJobID(success, 9)), "*", http.StatusNotFound)
}
