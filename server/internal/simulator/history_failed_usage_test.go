package simulator

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"testing"
)

type failedSession struct {
	requests                             int
	fresh, output, cacheRead, cacheWrite int
	aic                                  float64
}

func sampleFailedSessions(t *testing.T, seed int64, perRepository int) []failedSession {
	t.Helper()
	scenario := Scenario{Seed: seed, History: &History{Days: 10, RunsPerDay: perRepository / 10, AsOf: "2026-12-01T00:00:00Z"}}
	var sessions []failedSession
	for repo := range 4 {
		for offset := range perRepository {
			run := scenario.HistoricalRun(repo, offset)
			if !historyRunFailed(run) {
				continue
			}
			content, err := historySession(repositoryName(repo), run, scenario.Seed)
			if err != nil {
				t.Fatal(err)
			}
			var session failedSession
			var context int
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
				session.requests++
				if session.requests == 1 && (u.CacheReadInputTokens != 0 || u.InputTokens < 2500 || u.InputTokens > 4000) {
					t.Fatalf("run %d: opening request read %d cached and %d fresh tokens", run.ID, u.CacheReadInputTokens, u.InputTokens)
				}
				if session.requests > 1 && (u.InputTokens != 2 || u.CacheReadInputTokens != context) {
					t.Fatalf("run %d request %d: fresh %d cache read %d, want 2 and %d", run.ID, session.requests, u.InputTokens, u.CacheReadInputTokens, context)
				}
				context += u.CacheCreationInputTokens
				price := float64(u.InputTokens*10+u.OutputTokens*50+u.CacheReadInputTokens+u.CacheCreationInputTokens*12) / 1e6
				if math.Abs(price-event.Data.AIC) > 0.00006 {
					t.Fatalf("run %d: request AIC %.4f, token price %.4f", run.ID, event.Data.AIC, price)
				}
				session.fresh += u.InputTokens
				session.output += u.OutputTokens
				session.cacheRead += u.CacheReadInputTokens
				session.cacheWrite += u.CacheCreationInputTokens
				session.aic += event.Data.AIC
			}
			sessions = append(sessions, session)
		}
	}
	return sessions
}

func TestHistoryFailedSessionsAreTokenPricedAndDeterministic(t *testing.T) {
	first := sampleFailedSessions(t, 17, 400)
	second := sampleFailedSessions(t, 17, 400)
	if len(first) < 100 || !slices.Equal(first, second) {
		t.Fatalf("fixed seed did not replay %d failed sessions", len(first))
	}
	if other := sampleFailedSessions(t, 18, 400); slices.Equal(first, other) {
		t.Fatal("failed sessions did not vary by seed")
	}
}

// Real failed pi sessions (57 attempts, 2026-12-27 UTC): requests p50/p95 8/13,
// output tokens 4.9k/13.1k, cache writes 24.6k/38.8k, AI Credits 0.72/1.51.
// The simulator pools the request count with a second window (60 attempts,
// 2026-12-26 UTC; p50/p95 10/17), so the request count is compared with the
// pooled mixture (9/16) and the totals that scale with it with a wider band.
func TestHistoryFailedSessionDistributions(t *testing.T) {
	sessions := sampleFailedSessions(t, 17, 5000)
	if len(sessions) < 1800 {
		t.Fatalf("sampled %d failed sessions, want at least 1800", len(sessions))
	}
	check := func(label string, value func(failedSession) float64, p50, p95, tolerance float64) {
		t.Helper()
		values := make([]float64, len(sessions))
		for i, s := range sessions {
			values[i] = value(s)
		}
		slices.Sort(values)
		t.Logf("%s p5/25/50/75/95 = %.4g %.4g %.4g %.4g %.4g", label, values[len(values)*5/100], values[len(values)/4], values[len(values)/2], values[len(values)*3/4], values[len(values)*95/100])
		for _, q := range []struct {
			percentile int
			want       float64
		}{{50, p50}, {95, p95}} {
			got := values[(len(values)-1)*q.percentile/100]
			if math.Abs(got-q.want) > q.want*tolerance {
				t.Errorf("%s p%d = %.4g, want %.4g within %.0f%%", label, q.percentile, got, q.want, tolerance*100)
			}
		}
	}
	check("requests", func(s failedSession) float64 { return float64(s.requests) }, 9, 16, .15)
	check("output tokens", func(s failedSession) float64 { return float64(s.output) }, 4890, 13105, .25)
	check("cache write tokens", func(s failedSession) float64 { return float64(s.cacheWrite) }, 24551, 38795, .25)
	check("AI Credits", func(s failedSession) float64 { return s.aic }, .72, 1.51, .25)
}
