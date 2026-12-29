package simulator

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"testing"
	"time"
)

func TestHistoryFailedSessionTimingDeterministic(t *testing.T) {
	run := HistoricalRun{ID: 77, Attempt: 1, Conclusion: new("failure")}
	first := historyFailedSessionTiming(run, 42, 12)
	if again := historyFailedSessionTiming(run, 42, 12); again != first {
		t.Fatalf("fixed seed, run and requests changed the draw: %+v vs %+v", first, again)
	}
	if other := historyFailedSessionTiming(run, 43, 12); other == first {
		t.Fatal("a different seed reproduced the draw")
	}
	// Non-failures keep their clock: the failed lead and tail are ignored.
	success := HistoricalRun{ID: 77, Attempt: 1, CreatedAt: time.Unix(1_800_000_000, 0).UTC(), Conclusion: new("success")}
	wall := 90 * time.Second
	if a, b := historyPlanSessionTiming(success, 42, wall, historyFailedTiming{}), historyPlanSessionTiming(success, 42, wall, first); a != b {
		t.Fatalf("failed timing leaked into a successful run: %+v vs %+v", a, b)
	}
}

func TestHistoryFailedTimingMatchesFit(t *testing.T) {
	scenario := Scenario{Seed: 42, History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-12-01T00:00:00Z"}}
	var walls, leads, tails, elapsed, requests []float64
	for repo := range 40 {
		for offset := range 1000 {
			run := scenario.HistoricalRun(repo, offset)
			if !historyIsFailure(run) {
				continue
			}
			trace, times, err := buildHistorySession(repositoryName(repo), run, scenario.Seed, true)
			if err != nil {
				t.Fatal(err)
			}
			var count int
			var result time.Duration
			for line := range bytes.Lines(trace) {
				var event struct {
					Type string
					Data struct{ DurationMs int64 }
				}
				if err := json.Unmarshal(line, &event); err != nil {
					t.Fatal(err)
				}
				switch event.Type {
				case "firewall.token_usage":
					count++
				case "execution.result":
					result = time.Duration(event.Data.DurationMs) * time.Millisecond
				}
			}
			wall := times.end.Sub(times.start)
			// The emitted agent-job clock, up to per-event millisecond rounding.
			if diff := (result - wall).Abs(); diff > 50*time.Millisecond {
				t.Fatalf("run %d: execution.result lasts %s, session wall is %s", run.ID, result, wall)
			}
			if !times.start.After(run.startedAt()) || !times.completion.After(times.end) {
				t.Fatalf("run %d: failed attempt lacks lead or tail", run.ID)
			}
			if got := historyRunUpdatedAt(run, scenario.Seed); !got.Equal(times.completion) {
				t.Fatalf("run %d: updated_at %s, want completion %s", run.ID, got, times.completion)
			}
			walls = append(walls, wall.Seconds())
			leads = append(leads, times.start.Sub(run.startedAt()).Seconds())
			tails = append(tails, times.completion.Sub(times.end).Seconds())
			elapsed = append(elapsed, times.completion.Sub(run.startedAt()).Seconds())
			requests = append(requests, float64(count))
		}
	}
	if len(walls) < 3000 {
		t.Fatalf("sampled %d failed sessions, want at least 3000", len(walls))
	}
	quantile := func(sample []float64, p float64) float64 {
		sorted := slices.Sorted(slices.Values(sample))
		return sorted[int(math.Round(p*float64(len(sorted)-1)))]
	}
	// Pooled targets in seconds (p5, p50, p95), from the quantile tables'
	// mixture of windows; see history_failed_timing.go.
	for _, tc := range []struct {
		name   string
		sample []float64
		want   [3]float64
		tol    float64
	}{
		{"session wall", walls, [3]float64{25.5, 35.4, 76.4}, 0.15},
		{"lead", leads, [3]float64{241, 325, 564}, 0.15},
		{"tail", tails, [3]float64{204, 238, 313}, 0.15},
		// Real failed runs last 529/649/954 s on the newest window and
		// 537/633/846 s on the previous one.
		{"run elapsed", elapsed, [3]float64{520, 630, 900}, 0.15},
	} {
		t.Logf("%s n=%d p5/p25/p50/p75/p95 = %.1f/%.1f/%.1f/%.1f/%.1f s", tc.name, len(tc.sample),
			quantile(tc.sample, 0.05), quantile(tc.sample, 0.25), quantile(tc.sample, 0.5), quantile(tc.sample, 0.75), quantile(tc.sample, 0.95))
		for i, p := range []float64{0.05, 0.5, 0.95} {
			if got := quantile(tc.sample, p); math.Abs(got/tc.want[i]-1) > tc.tol {
				t.Errorf("%s p%.0f = %.1f s, want %.1f s ±%.0f%%", tc.name, p*100, got, tc.want[i], tc.tol*100)
			}
		}
	}
	// Wall keeps rising with request count: Spearman rho by average ranks.
	rho := spearman(requests, walls)
	t.Logf("wall/request Spearman rho = %.2f", rho)
	if rho < 0.6 || rho > 0.95 {
		t.Errorf("wall/request Spearman rho = %.2f, want about 0.8", rho)
	}
}

func spearman(x, y []float64) float64 {
	rank := func(v []float64) []float64 {
		order := make([]int, len(v))
		for i := range order {
			order[i] = i
		}
		slices.SortFunc(order, func(a, b int) int {
			switch {
			case v[a] < v[b]:
				return -1
			case v[a] > v[b]:
				return 1
			}
			return 0
		})
		ranks := make([]float64, len(v))
		for i := 0; i < len(order); {
			j := i
			for j < len(order) && v[order[j]] == v[order[i]] {
				j++
			}
			for k := i; k < j; k++ {
				ranks[order[k]] = float64(i+j-1) / 2
			}
			i = j
		}
		return ranks
	}
	rx, ry := rank(x), rank(y)
	var mx, my float64
	for i := range rx {
		mx += rx[i]
		my += ry[i]
	}
	mx /= float64(len(rx))
	my /= float64(len(ry))
	var sxy, sxx, syy float64
	for i := range rx {
		sxy += (rx[i] - mx) * (ry[i] - my)
		sxx += (rx[i] - mx) * (rx[i] - mx)
		syy += (ry[i] - my) * (ry[i] - my)
	}
	return sxy / math.Sqrt(sxx*syy)
}
