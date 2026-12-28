package simulator

import (
	"slices"
	"testing"
	"time"
)

func TestHistoryRunRemainderDistribution(t *testing.T) {
	const samples = 128_000
	remainders := make([]int, 0, samples)
	var heavy int
	for i := range samples {
		run := HistoricalRun{ID: int64(i + 1)}
		draw := historyRunRemainder(run, 42)
		if draw < 367*time.Second || draw > 940*time.Second {
			t.Fatalf("remainder %s is outside fitted support", draw)
		}
		if draw > 600*time.Second {
			heavy++
		}
		remainders = append(remainders, int(draw.Milliseconds()))
	}
	if got := historyRunRemainder(HistoricalRun{ID: samples / 2}, 42); got.Milliseconds() != int64(remainders[samples/2-1]) {
		t.Fatal("replaying a run with the same seed did not reproduce its remainder")
	}
	slices.Sort(remainders)
	var quantiles [5]int
	// Inverse CDF of the sample-weighted mixture, not an average of percentiles.
	for i, target := range [...]struct{ p, millis int }{{5, 404_000}, {25, 434_000}, {50, 466_000}, {75, 500_000}, {95, 678_000}} {
		got := remainders[samples*target.p/100-1]
		quantiles[i] = got
		if got*100 < target.millis*98 || got*100 > target.millis*102 {
			t.Errorf("remainder p%d = %d ms; want %d ms within 2%%", target.p, got, target.millis)
		}
	}
	if share := float64(heavy) / samples; share < .075 || share > .087 {
		t.Errorf("remainder above 600 s: %.2f%%; want 8.1%% ±0.6 pp", 100*share)
	}
	t.Logf("n=%d; remainder ms p5/p25/p50/p75/p95=%v; above 600 s=%.2f%%", samples, quantiles, 100*float64(heavy)/samples)
}

// A history observed at AsOf cannot contain a run, session or safe output that
// finishes later; the dashboard would show completed runs ending in the future.
func TestHistoryRunsCompleteBeforeAsOf(t *testing.T) {
	const asOf = "2026-12-09T22:00:00Z"
	limit, err := time.Parse(time.RFC3339, asOf)
	if err != nil {
		t.Fatal(err)
	}
	for _, perDay := range []int{1, 4, 24, 96} {
		scenario := Scenario{Seed: 7, Repositories: 6, History: &History{Days: 3, RunsPerDay: perDay, AsOf: asOf}}
		for repo := range scenario.Repositories {
			for offset := range 3 * perDay {
				run := scenario.HistoricalRun(repo, offset)
				if updated := historyRunUpdatedAt(run, scenario.Seed); updated.After(limit) {
					t.Fatalf("runs_per_day=%d repo=%d offset=%d: updated_at %s is after as_of", perDay, repo, offset, updated)
				}
				if _, end, err := renderHistorySession(repositoryName(repo), run, scenario.Seed, false); err != nil || end.After(limit) {
					t.Fatalf("runs_per_day=%d repo=%d offset=%d: session end %s is after as_of (%v)", perDay, repo, offset, end, err)
				}
			}
		}
	}
}

// Failed runs keep the job chain around the agent session. The fitted lead and
// tail come from 60 failed driver-exit attempts; the lead is the run start to
// the session, the tail the session end to the run's update.
func TestHistoryFailedRunOverheadDistribution(t *testing.T) {
	const samples = 60_000
	failure := "failure"
	before := make([]int, 0, samples)
	after := make([]int, 0, samples)
	total := make([]int, 0, samples)
	for i := range samples {
		run := HistoricalRun{ID: int64(i + 1), Attempt: 1, CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Status: "completed", Conclusion: &failure}
		lead, tail := historyFailedRunOverhead(run, 42)
		if replayLead, replayTail := historyFailedRunOverhead(run, 42); replayLead != lead || replayTail != tail {
			t.Fatal("replaying a failed run with the same seed changed its overhead")
		}
		if lead < 221*time.Second || lead > 522*time.Second || tail < 196*time.Second || tail > 315*time.Second {
			t.Fatalf("overhead %s/%s is outside fitted support", lead, tail)
		}
		before = append(before, int(lead.Milliseconds()))
		after = append(after, int(tail.Milliseconds()))
		if i < 2000 {
			_, times, err := buildHistorySession("", run, 42, false)
			if err != nil {
				t.Fatal(err)
			}
			if !times.start.Equal(run.startedAt().Add(lead)) || !times.completion.Equal(times.end.Add(tail)) || !historyRunUpdatedAt(run, 42).Equal(times.completion) {
				t.Fatalf("run %d does not wrap its session in the drawn lead and tail", run.ID)
			}
			total = append(total, int(times.completion.Sub(run.startedAt()).Milliseconds()))
		}
	}
	other := HistoricalRun{ID: 7, Attempt: 1, CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Status: "completed", Conclusion: &failure}
	baseLead, _ := historyFailedRunOverhead(other, 42)
	if otherLead, _ := historyFailedRunOverhead(other, 43); otherLead == baseLead {
		t.Error("the seed did not change the failed-run overhead")
	}
	slices.Sort(before)
	slices.Sort(after)
	slices.Sort(total)
	for _, c := range []struct {
		name   string
		draws  []int
		p50    int
		p95    int
		sample int
	}{{"lead", before, 276_000, 429_000, samples}, {"tail", after, 226_000, 295_000, samples}} {
		got50, got95 := c.draws[c.sample*50/100-1], c.draws[c.sample*95/100-1]
		if got50*100 < c.p50*95 || got50*100 > c.p50*105 || got95*100 < c.p95*95 || got95*100 > c.p95*105 {
			t.Errorf("%s p50/p95 = %d/%d ms; want %d/%d ms within 5%%", c.name, got50, got95, c.p50, c.p95)
		}
	}
	// Real runs finish in 585 s at p50, not with the session alone (about 2 min).
	if p50 := total[len(total)/2]; p50 < 480_000 {
		t.Errorf("failed run elapsed p50 = %d ms; the job chain is missing", p50)
	}
	t.Logf("lead ms p5/p50/p95=%d/%d/%d tail=%d/%d/%d elapsed p5/p50/p95=%d/%d/%d", before[samples/20], before[samples/2], before[samples*95/100],
		after[samples/20], after[samples/2], after[samples*95/100], total[len(total)/20], total[len(total)/2], total[len(total)*95/100])
}
