package simulator

import (
	"bytes"
	"math"
	"slices"
	"testing"
	"time"
)

func failedTimingScenario() Scenario {
	return Scenario{Seed: 42, History: &History{Days: 25, RunsPerDay: 400, AsOf: "2026-12-16T00:00:00Z"}}
}

func TestHistoryFailedTimingDeterministic(t *testing.T) {
	scenario := failedTimingScenario()
	checked := 0
	for offset := range 400 {
		run := scenario.HistoricalRun(0, offset)
		if !historyIsFailed(run) {
			continue
		}
		_, first, err := buildHistorySession("", run, scenario.Seed, false)
		if err != nil {
			t.Fatal(err)
		}
		_, again, _ := buildHistorySession("", run, scenario.Seed, false)
		if first != again {
			t.Fatalf("run %d: timing changed between replays", run.ID)
		}
		_, other, _ := buildHistorySession("", run, scenario.Seed+1, false)
		if other == first {
			t.Fatalf("run %d: timing ignored the seed", run.ID)
		}
		lead, tail := historyFailedOverhead(run, scenario.Seed)
		if !first.start.Equal(run.startedAt().Add(lead)) || !first.completion.Equal(first.end.Add(tail)) {
			t.Fatalf("run %d: session %s..%s is not wrapped by lead %s and tail %s", run.ID, first.start, first.end, lead, tail)
		}
		checked++
	}
	if checked < 10 {
		t.Fatalf("only %d failed runs checked", checked)
	}
}

func TestHistoryFailedLatencyFitKeepsBudget(t *testing.T) {
	for _, tc := range []struct{ requests, budget int }{{1, 30_000}, {12, 36_000}, {40, 99_900}, {7, 3}} {
		var w historyWorkload
		for i := range tc.requests {
			w.requests[i].latency = 500 + 997*i%4000
		}
		w.fitLatency(tc.requests, tc.budget)
		var sum int
		for _, r := range w.requests[:tc.requests] {
			if r.latency < 1 {
				t.Fatalf("latency %d below one millisecond", r.latency)
			}
			sum += r.latency
		}
		want := max(tc.budget, tc.requests)
		if sum != want || w.proxyMillis != want {
			t.Fatalf("requests=%d budget=%d: sum %d, proxy %d, want %d", tc.requests, tc.budget, sum, w.proxyMillis, want)
		}
	}
}

func TestHistoryFailedTimingMatchesFit(t *testing.T) {
	scenario := failedTimingScenario()
	var wall, lead, tail, elapsed []float64
	for offset := range 12_000 {
		run := scenario.HistoricalRun(0, offset)
		if !historyIsFailed(run) {
			continue
		}
		_, times, err := buildHistorySession("", run, scenario.Seed, false)
		if err != nil {
			t.Fatal(err)
		}
		wall = append(wall, times.end.Sub(times.start).Seconds())
		lead = append(lead, times.start.Sub(run.startedAt()).Seconds())
		tail = append(tail, times.completion.Sub(times.end).Seconds())
		elapsed = append(elapsed, times.completion.Sub(run.startedAt()).Seconds())
	}
	if len(wall) < 1000 {
		t.Fatalf("only %d failed runs", len(wall))
	}
	// Pooled empirical quantiles of 147 (wall) and 207 (lead, tail) failed
	// pi attempts, 2026-12-26..29 UTC, in seconds; run elapsed is the sum of
	// the pooled lead, wall and tail fits.
	for _, band := range []struct {
		name         string
		sample       []float64
		p50, p95     float64
		minimum, max float64
	}{
		{"session wall", wall, 36, 80.4, 18, 100},
		{"lead", lead, 328.4, 585.9, 220, 708},
		{"tail", tail, 237, 307.2, 188, 399},
		{"run elapsed", elapsed, 620, 900, 440, 1200},
	} {
		slices.Sort(band.sample)
		n := len(band.sample)
		for _, q := range []struct{ p, want float64 }{{50, band.p50}, {95, band.p95}} {
			got := band.sample[int(float64(n)*q.p/100)]
			if math.Abs(got-q.want) > .15*q.want {
				t.Errorf("%s p%.0f = %.1fs; want %.1fs within 15%%", band.name, q.p, got, q.want)
			}
		}
		if band.sample[0] < band.minimum || band.sample[n-1] > band.max {
			t.Errorf("%s support %.1f..%.1fs outside %.0f..%.0fs", band.name, band.sample[0], band.sample[n-1], band.minimum, band.max)
		}
	}
}

// The wall shares rank with the request count (Spearman 0.79 observed).
func TestHistoryFailedWallFollowsRequests(t *testing.T) {
	scenario := failedTimingScenario()
	var walls, requests []float64
	for offset := range 12_000 {
		run := scenario.HistoricalRun(0, offset)
		if !historyIsFailed(run) {
			continue
		}
		content, times, err := buildHistorySession(repositoryName(0), run, scenario.Seed, true)
		if err != nil {
			t.Fatal(err)
		}
		walls = append(walls, times.end.Sub(times.start).Seconds())
		requests = append(requests, float64(bytes.Count(content, []byte(`"type":"firewall.token_usage"`))))
		if len(walls) == 400 {
			break
		}
	}
	rho := spearman(walls, requests)
	if rho < .65 || rho > .92 {
		t.Fatalf("wall/request Spearman %.2f; want about .79", rho)
	}
}

func TestHistoryFailedSessionSpansItsWall(t *testing.T) {
	scenario := failedTimingScenario()
	checked := 0
	for offset := range 3000 {
		run := scenario.HistoricalRun(0, offset)
		if !historyIsFailed(run) {
			continue
		}
		content, times, err := buildHistorySession(repositoryName(0), run, scenario.Seed, true)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(content, []byte(times.start.UTC().Format(time.RFC3339Nano))) {
			t.Fatalf("run %d: no event at the session start %s", run.ID, times.start)
		}
		if times.end.Sub(times.start) < 15*time.Second || !times.completion.After(times.end) {
			t.Fatalf("run %d: implausible session %s..%s completing %s", run.ID, times.start, times.end, times.completion)
		}
		if checked++; checked == 60 {
			return
		}
	}
	t.Fatalf("only %d failed runs checked", checked)
}

func spearman(a, b []float64) float64 {
	rank := func(v []float64) []float64 {
		idx := make([]int, len(v))
		for i := range idx {
			idx[i] = i
		}
		slices.SortFunc(idx, func(x, y int) int {
			switch {
			case v[x] < v[y]:
				return -1
			case v[x] > v[y]:
				return 1
			}
			return 0
		})
		out := make([]float64, len(v))
		for i := 0; i < len(idx); {
			j := i
			for j+1 < len(idx) && v[idx[j+1]] == v[idx[i]] {
				j++
			}
			for k := i; k <= j; k++ {
				out[idx[k]] = float64(i+j) / 2
			}
			i = j + 1
		}
		return out
	}
	ra, rb := rank(a), rank(b)
	var ma, mb float64
	for i := range ra {
		ma, mb = ma+ra[i], mb+rb[i]
	}
	ma, mb = ma/float64(len(ra)), mb/float64(len(rb))
	var c, va, vb float64
	for i := range ra {
		c += (ra[i] - ma) * (rb[i] - mb)
		va += (ra[i] - ma) * (ra[i] - ma)
		vb += (rb[i] - mb) * (rb[i] - mb)
	}
	return c / math.Sqrt(va*vb)
}
