package simulator

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestHistorySafeOutputItemsDeterministic(t *testing.T) {
	scenario := Scenario{Seed: 41, History: &History{Days: 20, RunsPerDay: 20, AsOf: "2026-12-01T00:00:00Z"}}
	for offset := range 200 {
		run := scenario.HistoricalRun(0, offset)
		first := historySafeOutputItems(run, scenario.Seed)
		if !reflect.DeepEqual(first, historySafeOutputItems(run, scenario.Seed)) {
			t.Fatalf("run %d queue is not reproducible", run.ID)
		}
		if run.Conclusion == nil || *run.Conclusion != "success" {
			if len(first) != 0 {
				t.Fatalf("run %d with conclusion %v queued %d outputs", run.ID, run.Conclusion, len(first))
			}
			continue
		}
		primary := historySafeOutputKind(run, scenario.Seed)
		if primary != "" && (len(first) == 0 || first[len(first)-1].kind != primary || !first[len(first)-1].primary) {
			t.Fatalf("run %d must end its queue with the %s the object routes serve", run.ID, primary)
		}
		if primary == "" && len(first) == 0 {
			t.Fatalf("successful run %d without an issue queued nothing", run.ID)
		}
	}
}

// The queue mix must match the fitted cohorts: 10 of 21 successful runs
// published an issue with 1-7 companions, noop 4/21 and review cohorts the rest.
func TestHistorySafeOutputItemsMatchFittedMix(t *testing.T) {
	scenario := Scenario{Seed: 7, History: &History{Days: 100, RunsPerDay: 200, AsOf: "2026-12-01T00:00:00Z"}}
	var successes, noops, reviews, comments, assigns int
	var companions []int
	for offset := range 20000 {
		run := scenario.HistoricalRun(0, offset)
		if run.Conclusion == nil || *run.Conclusion != "success" {
			continue
		}
		successes++
		items := historySafeOutputItems(run, scenario.Seed)
		var add, assign int
		var issue bool
		for _, item := range items {
			switch item.kind {
			case "noop":
				noops++
			case "submit_pull_request_review":
				reviews++
			case "add_comment":
				add++
			case "assign_to_agent":
				assign++
			case "create_issue":
				issue = true
			}
		}
		if issue {
			if add != (add+assign+1)/2 || assign != (add+assign)/2 {
				t.Fatalf("companions must split ceil/floor: %d add_comment, %d assign_to_agent", add, assign)
			}
			companions = append(companions, add+assign)
		}
		comments += add
		assigns += assign
	}
	if successes < 5000 {
		t.Fatalf("only %d successful runs", successes)
	}
	// Issue runs are the existing 1/3 draw, 3/4 of them issues; companion
	// quantiles must match the empirical table (p50 3-4, p95 7).
	sortedInts(companions)
	n := len(companions)
	p50, p95 := companions[n/2], companions[n*95/100]
	if p50 < 3 || p50 > 4 || p95 != 7 {
		t.Fatalf("companion count p50=%d p95=%d, want 3-4 and 7 (n=%d)", p50, p95, n)
	}
	// Without a published object (2 of 3 successful runs in the existing
	// draw), noop is 4/11.
	nonIssue := float64(successes) * 2.0 / 3
	if share := float64(noops) / nonIssue; math.Abs(share-4.0/11) > 0.03 {
		t.Fatalf("noop share %.3f of non-issue runs, want %.3f±0.03", share, 4.0/11)
	}
	if reviews == 0 || comments == 0 || assigns == 0 {
		t.Fatalf("missing kinds: reviews=%d comments=%d assigns=%d", reviews, comments, assigns)
	}
}

func sortedInts(values []int) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func TestHistorySessionRecordsSafeOutputQueue(t *testing.T) {
	scenario := Scenario{Seed: 29, History: &History{Days: 10, RunsPerDay: 20, AsOf: "2026-12-01T00:00:00Z"}}
	kinds := map[string]bool{}
	for offset := range 200 {
		run := scenario.HistoricalRun(0, offset)
		items := historySafeOutputItems(run, scenario.Seed)
		session, err := historySession("simulator/repo-00001", run, scenario.Seed)
		if err != nil {
			t.Fatal(err)
		}
		var requests, results int
		var last, sessionEnd time.Time
		for line := range bytes.Lines(session) {
			var event struct {
				Type      string
				Timestamp time.Time
				Data      struct{ Type, Repo, URL string }
			}
			if err := json.Unmarshal(line, &event); err != nil {
				t.Fatal(err)
			}
			switch event.Type {
			case "session.result":
				sessionEnd = event.Timestamp
			case "safe_output.request":
				requests++
				kinds[event.Data.Type] = true
			case "safe_output.result":
				results++
				if event.Timestamp.Before(sessionEnd) && event.Data.Type != "create_pull_request" {
					t.Fatalf("run %d delivered %s before the session ended", run.ID, event.Data.Type)
				}
				if !event.Timestamp.Before(historyRunUpdatedAt(run, scenario.Seed)) {
					t.Fatalf("run %d delivered %s after completion", run.ID, event.Data.Type)
				}
				if event.Data.URL != "" && !strings.HasPrefix(event.Data.URL, "https://github.com/simulator/repo-00001/") {
					t.Fatalf("unexpected URL %s", event.Data.URL)
				}
				if event.Timestamp.Before(last) {
					t.Fatalf("run %d results are out of order", run.ID)
				}
				last = event.Timestamp
			}
		}
		var delivered int
		for _, item := range items {
			if _, ok := item.result("simulator/repo-00001"); ok || item.primary {
				delivered++
			}
		}
		if requests != len(items) || results != delivered {
			t.Fatalf("run %d: %d requests and %d results, want %d and %d", run.ID, requests, results, len(items), delivered)
		}
	}
	for _, kind := range []string{"add_comment", "assign_to_agent", "submit_pull_request_review", "noop", "create_issue"} {
		if !kinds[kind] {
			t.Errorf("no %s request in 200 runs", kind)
		}
	}
}
