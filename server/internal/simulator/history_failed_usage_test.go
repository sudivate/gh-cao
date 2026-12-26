package simulator

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"testing"
)

type failedSessionStats struct {
	requests, turns int
	aic             float64
	fresh, total    int
	costUSD         float64
	usage           []historyFailedRequestUsage
	requestAICs     []float64
}

func collectFailedSession(t *testing.T, repository string, run HistoricalRun, seed int64) failedSessionStats {
	t.Helper()
	content, err := historySession(repository, run, seed)
	if err != nil {
		t.Fatal(err)
	}
	var stats failedSessionStats
	for line := range bytes.Lines(content) {
		var event struct {
			Type string
			Data struct {
				AIC          float64
				NumTurns     int
				TotalCostUsd float64
				Usage        map[string]int
			}
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		switch event.Type {
		case "firewall.token_usage":
			u := historyFailedRequestUsage{
				input: event.Data.Usage["inputTokens"], output: event.Data.Usage["outputTokens"],
				cacheRead: event.Data.Usage["cacheReadInputTokens"], cacheWrite: event.Data.Usage["cacheCreationInputTokens"],
			}
			if event.Data.Usage["reasoningOutputTokens"] != 0 {
				t.Fatalf("run %d: failed session reports reasoning tokens", run.ID)
			}
			stats.usage = append(stats.usage, u)
			stats.requests++
			stats.aic += event.Data.AIC
			stats.requestAICs = append(stats.requestAICs, event.Data.AIC)
			stats.fresh += u.input + u.output
			stats.total += u.input + u.output + u.cacheRead + u.cacheWrite
		case "session.result":
			stats.turns = event.Data.NumTurns
			stats.costUSD = event.Data.TotalCostUsd
		}
	}
	return stats
}

func TestHistoryFailedSessionDeterministicAndConsistent(t *testing.T) {
	run := HistoricalRun{ID: 77, Attempt: 1, Status: "completed", Conclusion: new("failure")}
	first := collectFailedSession(t, "org/a", run, 5)
	again := collectFailedSession(t, "org/a", run, 5)
	if !slices.Equal(first.usage, again.usage) || first.aic != again.aic {
		t.Fatal("fixed seed and run did not replay the failed-session usage")
	}
	if other := collectFailedSession(t, "org/a", run, 6); slices.Equal(first.usage, other.usage) {
		t.Fatal("a different seed produced identical failed-session usage")
	}
	// The planner and the session emit the same request sequence.
	planned := historyFailedUsage(run, run.sessionSeed(5), first.requests)
	if !slices.Equal(planned, first.usage) {
		t.Fatalf("session usage %v differs from the plan %v", first.usage, planned)
	}
	// AI Credits are linear in the token classes, and request costs sum to the session.
	var weight int
	for i, u := range first.usage {
		weight += u.priceWeight()
		want := float64(u.priceWeight()) / historyFailedWeightPerAIC
		if math.Abs(first.requestAICs[i]-want) > 1.5e-4 {
			t.Errorf("request %d: %.4f AIC, want %.4f", i+1, first.requestAICs[i], want)
		}
	}
	if want := float64(weight) / historyFailedWeightPerAIC; math.Abs(first.aic-want) > 1e-4 {
		t.Errorf("session AIC %.4f, want %.4f", first.aic, want)
	}
}

func TestHistoryFailedSessionCacheStructure(t *testing.T) {
	scenario := Scenario{Seed: 17, History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-12-01T00:00:00Z"}}
	var checked int
	for offset := range 1000 {
		run := scenario.HistoricalRun(0, offset)
		if !historyFailedSession(run) {
			continue
		}
		stats := collectFailedSession(t, repositoryName(0), run, scenario.Seed)
		checked++
		if stats.requests < 8 || stats.turns < 1 || stats.turns >= stats.requests {
			t.Fatalf("run %d: %d requests with %d turns", run.ID, stats.requests, stats.turns)
		}
		usage := stats.usage
		if usage[0].cacheRead != 0 || usage[0].cacheWrite == 0 || usage[0].input < 100 {
			t.Fatalf("run %d: first request %+v must write the prompt cache", run.ID, usage[0])
		}
		var rebuilds int
		for i := 1; i < len(usage); i++ {
			if usage[i].cacheWrite > 30_000 {
				rebuilds++
				if i != stats.turns {
					t.Errorf("run %d: rebuild at request %d, want after %d turns", run.ID, i+1, stats.turns)
				}
				continue
			}
			if usage[i].input > 4 {
				t.Errorf("run %d: request %d reads %d fresh input tokens", run.ID, i+1, usage[i].input)
			}
			if want := usage[i-1].cacheRead + usage[i-1].cacheWrite; usage[i].cacheRead != want {
				t.Errorf("run %d: request %d reads %d cached tokens, want %d", run.ID, i+1, usage[i].cacheRead, want)
			}
		}
		if rebuilds != 1 {
			t.Errorf("run %d: %d context rebuilds, want 1", run.ID, rebuilds)
		}
	}
	if checked < 50 {
		t.Fatalf("checked %d failed sessions", checked)
	}
}

// Quantiles of 60 failed Pi-engine attempts of one workflow (2026-12-26 UTC);
// the simulated sample must match within 20% at the median and the 95th
// percentile, which allows for the sampling error of the 60 observed runs.
func TestHistoryFailedSessionDistributions(t *testing.T) {
	scenario := Scenario{Seed: 17, History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-12-01T00:00:00Z"}}
	var requests, turns, fresh, total []float64
	var aic []float64
	for repo := range 8 {
		for offset := range 1000 {
			run := scenario.HistoricalRun(repo, offset)
			if !historyFailedSession(run) {
				continue
			}
			stats := collectFailedSession(t, repositoryName(repo), run, scenario.Seed)
			requests = append(requests, float64(stats.requests))
			turns = append(turns, float64(stats.turns))
			fresh = append(fresh, float64(stats.fresh))
			total = append(total, float64(stats.total))
			aic = append(aic, stats.aic)
		}
	}
	if len(requests) < 600 {
		t.Fatalf("sampled %d failed sessions", len(requests))
	}
	for _, metric := range []struct {
		name        string
		sample      []float64
		p50, p95    float64
		tolerance50 float64
	}{
		{"requests", requests, 10, 17, 0.2},
		{"turns", turns, 8, 14, 0.2},
		{"fresh tokens", fresh, 7_080, 18_074, 0.2},
		{"all tokens", total, 291_880, 587_949, 0.2},
		{"AIC", aic, 1.22, 2.33, 0.2},
	} {
		slices.Sort(metric.sample)
		n := len(metric.sample)
		for percentile, want := range map[int]float64{50: metric.p50, 95: metric.p95} {
			got := metric.sample[(n-1)*percentile/100]
			if math.Abs(got-want) > want*metric.tolerance50 {
				t.Errorf("%s p%d = %.2f, want %.2f within 20%%", metric.name, percentile, got, want)
			}
		}
	}
	// Output is bimodal: the 75th percentile of fresh tokens is nearly twice
	// the median because long sessions carry long generations.
	if ratio := fresh[len(fresh)*75/100] / fresh[len(fresh)/2]; ratio < 1.4 {
		t.Errorf("fresh token p75/p50 = %.2f, want the bimodal ratio of about 1.8", ratio)
	}
}
