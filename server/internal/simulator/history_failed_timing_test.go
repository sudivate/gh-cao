package simulator

import (
	"bytes"
	"encoding/json"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"time"
)

func failedTimingRun(id int64) HistoricalRun {
	return HistoricalRun{ID: id, Attempt: 1, CreatedAt: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), Status: "completed", Conclusion: new("failure")}
}

func quantileOf(values []float64, p float64) float64 {
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return sorted[int(p*float64(len(sorted)-1))]
}

func TestHistoryFailedTimingDeterministic(t *testing.T) {
	run := failedTimingRun(17)
	_, first, err := buildHistorySession("simulator/repo-00001", run, 7, false)
	if err != nil {
		t.Fatal(err)
	}
	_, second, _ := buildHistorySession("simulator/repo-00001", run, 7, false)
	if first != second {
		t.Fatalf("failed timing changed between replays: %+v vs %+v", first, second)
	}
	_, other, _ := buildHistorySession("simulator/repo-00001", run, 8, false)
	if other == first {
		t.Fatal("failed timing ignored the scenario seed")
	}
	if !first.start.After(run.startedAt()) || !first.end.After(first.start) || !first.completion.After(first.end) {
		t.Fatalf("failed run must have lead, session and tail in order: %+v", first)
	}
}

// The fitted pooled quantiles are the evidence: root session wall, run start to
// session start, and session end to run completion of failed attempts.
func TestHistoryFailedTimingMatchesFittedQuantiles(t *testing.T) {
	const n = 4000
	var wall, lead, tail, elapsed, requests []float64
	for id := int64(1); id <= n; id++ {
		run := failedTimingRun(id)
		_, times, err := buildHistorySession("simulator/repo-00001", run, 7, false)
		if err != nil {
			t.Fatal(err)
		}
		wall = append(wall, times.end.Sub(times.start).Seconds())
		lead = append(lead, times.start.Sub(run.startedAt()).Seconds())
		tail = append(tail, times.completion.Sub(times.end).Seconds())
		elapsed = append(elapsed, times.completion.Sub(run.startedAt()).Seconds())
		requests = append(requests, float64(historyFailedRequests(run, 7)))
	}
	for _, tc := range []struct {
		name    string
		got     []float64
		p50     float64
		p95     float64
		p5, p25 float64
	}{
		{"wall", wall, 36.1, 78.1, 26.5, 31.0},
		{"lead", lead, 322, 574, 243, 284},
		{"tail", tail, 236, 305, 204, 220},
	} {
		for _, check := range []struct{ p, want float64 }{{.05, tc.p5}, {.25, tc.p25}, {.5, tc.p50}, {.95, tc.p95}} {
			if got := quantileOf(tc.got, check.p); math.Abs(got-check.want)/check.want > 0.15 {
				t.Errorf("%s p%.0f = %.1fs, fitted %.1fs", tc.name, check.p*100, got, check.want)
			}
		}
	}
	// Fitted run elapsed (pooled windows) is p5 ~524, p50 ~600, p95 ~870.
	if p50 := quantileOf(elapsed, .5); p50 < 530 || p50 > 690 {
		t.Errorf("failed run elapsed p50 = %.0fs", p50)
	}
	if p95 := quantileOf(elapsed, .95); p95 < 740 || p95 > 1000 {
		t.Errorf("failed run elapsed p95 = %.0fs", p95)
	}
	if rho := spearman(wall, requests); rho < 0.6 || rho > 0.9 {
		t.Errorf("wall/request Spearman = %.2f, fitted 0.69-0.79", rho)
	}
	if rho := math.Abs(spearman(lead, tail)); rho > 0.1 {
		t.Errorf("lead/tail must be independent, got %.2f", rho)
	}
}

// Replay the session's slot draw to read the request count it used.
func historyFailedRequests(run HistoricalRun, seed int64) int {
	seed = run.sessionSeed(seed)
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	slots := historyShortTurnsMin + rng.IntN(historyShortTurnsSpan)
	if rng.IntN(historyLongSessionEvery) == 0 {
		slots = historyLongTurnsMin + rng.IntN(historyLongTurnsSpan)
	}
	return historyRequestCount(run, seed, slots)
}

func spearman(x, y []float64) float64 {
	rank := func(v []float64) []float64 {
		index := make([]int, len(v))
		for i := range index {
			index[i] = i
		}
		sort.Slice(index, func(a, b int) bool { return v[index[a]] < v[index[b]] })
		out := make([]float64, len(v))
		for r := 0; r < len(index); {
			end := r
			for end+1 < len(index) && v[index[end+1]] == v[index[r]] {
				end++
			}
			for k := r; k <= end; k++ {
				out[index[k]] = float64(r+end) / 2
			}
			r = end + 1
		}
		return out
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

// The serialized session must agree with the planned clock: the closing event
// lands at the planned session end and the stretch never reorders events.
func TestHistoryFailedSessionFitsPlannedWall(t *testing.T) {
	for id := int64(1); id <= 40; id++ {
		run := failedTimingRun(id)
		out, times, err := buildHistorySession("simulator/repo-00001", run, 7, true)
		if err != nil {
			t.Fatal(err)
		}
		_, replay, _ := buildHistorySession("simulator/repo-00001", run, 7, false)
		if times != replay {
			t.Fatalf("run %d: serialized and clock-only timing differ", id)
		}
		wall := times.end.Sub(times.start)
		var duration float64
		for _, line := range strings.Split(string(bytes.TrimSpace(out)), "\n") {
			if strings.Contains(line, `"type":"session.result"`) {
				var event struct {
					Data struct {
						DurationMs float64 `json:"durationMs"`
					} `json:"data"`
				}
				if err := json.Unmarshal([]byte(line), &event); err != nil {
					t.Fatal(err)
				}
				duration = event.Data.DurationMs
			}
		}
		if math.Abs(duration-float64(wall.Milliseconds())) > 1 {
			t.Fatalf("run %d: session result %.0fms, planned wall %s", id, duration, wall)
		}
		if wall < 20*time.Second || wall > 110*time.Second {
			t.Fatalf("run %d: failed session wall %s outside fitted support", id, wall)
		}
	}
}
