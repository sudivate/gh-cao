package simulator

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"testing"
)

type failedSessionTotals struct {
	requests                                  int
	input, output, cacheRead, cacheWrite, aic int
}

func sampleFailedSessions(t *testing.T, scenario Scenario) []failedSessionTotals {
	t.Helper()
	var sessions []failedSessionTotals
	for repo := range 4 {
		for offset := range 1500 {
			run := scenario.HistoricalRun(repo, offset)
			if run.Conclusion == nil || *run.Conclusion != "failure" {
				continue
			}
			content, err := historySession(repositoryName(repo), run, scenario.Seed)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := historySession(repositoryName(repo), run, scenario.Seed)
			if err != nil || !bytes.Equal(content, replay) {
				t.Fatalf("run %d: fixed seed did not replay: %v", run.ID, err)
			}
			var total failedSessionTotals
			var previousRead, previousWrite, creditUnits int
			for line := range bytes.Lines(content) {
				var event struct {
					Type string
					Data struct {
						AIC   float64
						Usage struct{ InputTokens, OutputTokens, CacheReadInputTokens, CacheCreationInputTokens int }
					}
				}
				if err := json.Unmarshal(line, &event); err != nil {
					t.Fatal(err)
				}
				if event.Type != "firewall.token_usage" {
					continue
				}
				u := event.Data.Usage
				first := total.requests == 0
				if first && u.CacheReadInputTokens != 0 || !first && u.CacheReadInputTokens != previousRead+previousWrite {
					t.Fatalf("run %d request %d: cache read %d does not extend the previous request", run.ID, total.requests+1, u.CacheReadInputTokens)
				}
				if !first && u.InputTokens != 2 {
					t.Fatalf("run %d request %d: %d fresh input tokens, want 2", run.ID, total.requests+1, u.InputTokens)
				}
				price := 10*u.InputTokens + 50*u.OutputTokens + u.CacheReadInputTokens + 12*u.CacheCreationInputTokens
				if want := float64((price+50)/100) / historyAICUnits; math.Abs(event.Data.AIC-want) > 1e-9 {
					t.Fatalf("run %d request %d: AIC %.4f, want token-priced %.4f", run.ID, total.requests+1, event.Data.AIC, want)
				}
				previousRead, previousWrite = u.CacheReadInputTokens, u.CacheCreationInputTokens
				total.requests++
				total.input += u.InputTokens
				total.output += u.OutputTokens
				total.cacheRead += u.CacheReadInputTokens
				total.cacheWrite += u.CacheCreationInputTokens
				creditUnits += (price + 50) / 100
			}
			total.aic = creditUnits
			sessions = append(sessions, total)
		}
	}
	return sessions
}

// Pooled 2026-12-27 (57) and 2026-12-30 (56) failed Pi attempts: equal-weight
// averages of the two windows' main-agent quantiles. Totals per session.
func TestHistoryFailedSessionUsageDistribution(t *testing.T) {
	scenario := Scenario{Seed: 17, History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-12-01T00:00:00Z"}}
	sessions := sampleFailedSessions(t, scenario)
	if len(sessions) < 300 {
		t.Fatalf("sampled %d failed sessions, want at least 300", len(sessions))
	}
	quantile := func(pick func(failedSessionTotals) int, percentile int) float64 {
		values := make([]int, len(sessions))
		for i, s := range sessions {
			values[i] = pick(s)
		}
		slices.Sort(values)
		return float64(values[(len(values)-1)*percentile/100])
	}
	for _, c := range []struct {
		name       string
		pick       func(failedSessionTotals) int
		p50, p95   float64
		tolerances float64
	}{
		{"requests", func(s failedSessionTotals) int { return s.requests }, 7.75, 12, .15},
		{"output tokens", func(s failedSessionTotals) int { return s.output }, 4331, 10100, .15},
		{"cache write tokens", func(s failedSessionTotals) int { return s.cacheWrite }, 24000, 38000, .15},
		{"AI Credits x1e4", func(s failedSessionTotals) int { return s.aic }, 6700, 12700, .15},
	} {
		for percentile, want := range map[int]float64{50: c.p50, 95: c.p95} {
			if got := quantile(c.pick, percentile); math.Abs(got-want) > want*c.tolerances {
				t.Errorf("%s p%d: %.0f, want %.0f within %.0f%%", c.name, percentile, got, want, c.tolerances*100)
			}
		}
	}
	// A failed driver exit reads far less than a long successful loop.
	if got := quantile(func(s failedSessionTotals) int { return s.input }, 95); got > 5000 {
		t.Errorf("fresh input p95 %.0f, want a small fixed prompt below 5000", got)
	}
}

func TestHistoryFailedUsageOnlyForFailures(t *testing.T) {
	success, failure, cancelled := "success", "failure", "cancelled"
	for _, run := range []HistoricalRun{{ID: 1, Conclusion: &success}, {ID: 2, Conclusion: &cancelled}, {ID: 3}} {
		if historyFailedUsage(run, 5, 8) != nil {
			t.Fatalf("run %d: failed usage drawn for a non-failure", run.ID)
		}
	}
	run := HistoricalRun{ID: 7, Conclusion: &failure}
	first, again := historyFailedUsage(run, 5, 9), historyFailedUsage(run, 5, 9)
	if *first != *again {
		t.Fatal("fixed seed and run did not replay")
	}
	if other := historyFailedUsage(run, 6, 9); *other == *first {
		t.Fatal("different seeds produced the same usage")
	}
}
