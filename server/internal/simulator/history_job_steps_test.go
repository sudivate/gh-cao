package simulator

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"
)

type historyStepJSON struct {
	Name        string  `json:"name"`
	Status      string  `json:"status"`
	Conclusion  *string `json:"conclusion"`
	Number      int     `json:"number"`
	StartedAt   string  `json:"started_at"`
	CompletedAt string  `json:"completed_at"`
}

func historyStepsOf(t *testing.T, steps []any) []historyStepJSON {
	t.Helper()
	raw, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	var out []historyStepJSON
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func historySampleRun(id int64, conclusion string) HistoricalRun {
	created := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC).Add(time.Duration(id) * time.Minute)
	return HistoricalRun{ID: id, Attempt: 1, CreatedAt: created, Status: "completed", Conclusion: &conclusion}
}

func TestHistoryAgentJobStepsDeterministicAndShaped(t *testing.T) {
	run := historySampleRun(7, "success")
	start, end, steps, ok := historyAgentJobSteps(run, 42)
	start2, end2, again, _ := historyAgentJobSteps(run, 42)
	first, _ := json.Marshal(steps)
	second, _ := json.Marshal(again)
	if !ok || !start.Equal(start2) || !end.Equal(end2) || string(first) != string(second) {
		t.Fatal("steps are not reproducible for a fixed seed and run")
	}
	_, _, other, _ := historyAgentJobSteps(run, 43)
	if third, _ := json.Marshal(other); string(first) == string(third) {
		t.Fatal("steps did not depend on the scenario seed")
	}
	got := historyStepsOf(t, steps)
	if len(got) != 57 || got[0].Name != "Set up job" || got[len(got)-1].Name != "Complete job" {
		t.Fatalf("unexpected step template: %d steps", len(got))
	}
	_, times, _ := buildHistorySession("", run, 42, false)
	var executeIndex int
	previous := start.UTC().Truncate(time.Second)
	for i, step := range got {
		if step.Name == historyExecuteStepName {
			executeIndex = i
			if step.StartedAt != historyStepTime(times.start) || step.CompletedAt != historyStepTime(times.end) {
				t.Fatalf("execute step %+v does not match session %v-%v", step, times.start, times.end)
			}
		}
		from, _ := time.Parse(time.RFC3339, step.StartedAt)
		to, _ := time.Parse(time.RFC3339, step.CompletedAt)
		if step.Status != "completed" || step.Conclusion == nil || *step.Conclusion != "success" || to.Before(from) ||
			from.Sub(previous) != 0 && i > 0 && from.Sub(previous) != time.Second {
			t.Fatalf("invalid step %d: %+v after %v", i, step, previous)
		}
		previous = to
	}
	// Whole-second clocks keep steps contiguous; numbering matches GitHub's
	// post-step convention of jumping to 2N-3 after the N main steps.
	if executeIndex != 30 || got[53].Number != 103 || got[56].Number != 106 || got[52].Number != 53 {
		t.Fatalf("unexpected numbering: execute=%d post=%+v last=%+v", executeIndex, got[53], got[56])
	}
	if end.Before(times.end) || end.After(times.completion) || start.Before(run.startedAt()) || !start.Before(times.start) {
		t.Fatalf("job window %v-%v escapes the run %v / session %v-%v", start, end, run.startedAt(), times.start, times.end)
	}
}

func TestHistoryAgentJobStepsNonSuccess(t *testing.T) {
	for _, conclusion := range []string{"failure", "cancelled"} {
		run := historySampleRun(3, conclusion)
		start, end, steps, ok := historyAgentJobSteps(run, 42)
		_, times, _ := buildHistorySession("", run, 42, false)
		if !ok || start.Before(run.startedAt()) || end.After(times.completion) {
			t.Fatalf("%s: job escapes the run: %v-%v", conclusion, start, end)
		}
		got := historyStepsOf(t, steps)
		for _, step := range got[31:] {
			want := "skipped"
			if historyIsPostStep(step.Name) {
				want = "success"
			}
			if *step.Conclusion != want {
				t.Fatalf("%s: %q is %s, want %s", conclusion, step.Name, *step.Conclusion, want)
			}
		}
		if *got[30].Conclusion != conclusion {
			t.Fatalf("execute step must carry the %s conclusion", conclusion)
		}
	}
	for _, conclusion := range []string{"skipped"} {
		if _, _, _, ok := historyAgentJobSteps(historySampleRun(3, conclusion), 42); ok {
			t.Fatalf("%s runs never started a step", conclusion)
		}
	}
	running := historySampleRun(3, "success")
	running.Conclusion = nil
	if _, _, _, ok := historyAgentJobSteps(running, 42); ok {
		t.Fatal("a run without a conclusion has no steps")
	}
}

func historyQuantiles(values []float64) [5]float64 {
	slices.Sort(values)
	var out [5]float64
	for i, rank := range []float64{0.05, 0.25, 0.5, 0.75, 0.95} {
		out[i] = values[int(rank*float64(len(values)-1))]
	}
	return out
}

// The sample is 12 successful Copilot agent jobs; its setup-step sum has
// p5/p25/p50/p75/p95 of 69/71/77/86/97 s, teardown 8/9/11/13/14 s and tail
// 1-5 s. A large simulated sample must keep the fitted p50 and p95.
func TestHistoryAgentJobStepsMatchFittedClocks(t *testing.T) {
	const runs = 3000
	var pre, post, tail []float64
	for id := int64(1); id <= runs; id++ {
		run := historySampleRun(id, "success")
		start, end, steps, ok := historyAgentJobSteps(run, 42)
		if !ok {
			t.Fatal("successful run without steps")
		}
		got := historyStepsOf(t, steps)
		parse := func(raw string) time.Time { v, _ := time.Parse(time.RFC3339, raw); return v }
		execute, last := got[30], got[len(got)-1]
		// Whole-second clocks: compare the job and step boundaries a runner reports.
		pre = append(pre, parse(execute.StartedAt).Sub(start.Truncate(time.Second)).Seconds())
		post = append(post, parse(last.CompletedAt).Sub(parse(execute.CompletedAt)).Seconds())
		tail = append(tail, end.Truncate(time.Second).Sub(parse(last.CompletedAt)).Seconds())
	}
	check := func(name string, values []float64, want [5]float64) {
		t.Helper()
		got := historyQuantiles(values)
		t.Logf("%s p5/p25/p50/p75/p95 = %v (fitted %v)", name, got, want)
		for _, i := range []int{2, 4} {
			if got[i] < want[i]*0.85 || got[i] > want[i]*1.15 {
				t.Fatalf("%s quantile %d = %v, want %v within 15%%", name, i, got[i], want[i])
			}
		}
	}
	// Setup includes the 1 s runner lead, teardown excludes the job tail.
	check("setup", pre, [5]float64{70, 72, 78, 87, 98})
	check("teardown", post, [5]float64{8, 9, 11, 13, 14})
	if q := historyQuantiles(tail); q[2] < 1 || q[2] > 4 || q[4] > 5 || q[0] < 0 {
		t.Fatalf("job tail quantiles %v outside the 1-5 s fit", q)
	}
}

func TestHistoryAttemptJobsServeSteps(t *testing.T) {
	scenario := Scenario{Name: "attempt-job-steps", Seed: 42, Repositories: 1,
		History: &History{Days: 1, RunsPerDay: 64, AsOf: "2026-10-01T12:00:00Z"}}
	api := newHistoryJobsAPI(t, scenario)
	var withSteps, without int
	for id := 1; id <= 64; id++ {
		path := "/repos/simulator/repo-00001/actions/runs/" + strconv.Itoa(id) + "/attempts/1/jobs"
		response := requestHistoryJobs(t, api, http.MethodGet, path, "", http.StatusOK)
		var page struct {
			Jobs []struct {
				Conclusion  *string           `json:"conclusion"`
				StartedAt   string            `json:"started_at"`
				CompletedAt string            `json:"completed_at"`
				Steps       []historyStepJSON `json:"steps"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Jobs) != 1 || page.Jobs[0].Steps == nil {
			t.Fatalf("run %d: invalid job page %s (%v)", id, response.Body, err)
		}
		job := page.Jobs[0]
		if job.Conclusion == nil || *job.Conclusion == "skipped" {
			if len(job.Steps) != 0 {
				t.Fatalf("run %d: sessionless job has steps", id)
			}
			without++
			continue
		}
		withSteps++
		if len(job.Steps) != 57 || job.Steps[0].StartedAt < job.StartedAt || job.Steps[56].CompletedAt > job.CompletedAt {
			t.Fatalf("run %d: steps escape the job window %s-%s", id, job.StartedAt, job.CompletedAt)
		}
	}
	if withSteps == 0 || without == 0 {
		t.Fatalf("expected both modeled and sessionless runs, got %d/%d", withSteps, without)
	}
}
