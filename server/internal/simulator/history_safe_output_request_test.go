package simulator

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"testing"
)

type historyRequestEvent struct {
	Type       string `json:"type"`
	Provenance struct {
		Phase string `json:"phase"`
	} `json:"provenance"`
	Data struct {
		OutputID string `json:"output_id"`
		Type     string `json:"type"`
	} `json:"data"`
}

func historyRequestEvents(t *testing.T, session []byte) (requests, results []historyRequestEvent) {
	t.Helper()
	for line := range bytes.Lines(session) {
		var event historyRequestEvent
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		switch event.Type {
		case "safe_output.request":
			requests = append(requests, event)
		case "safe_output.result":
			results = append(results, event)
		}
	}
	return requests, results
}

// A real failed attempt queues exactly one report_incomplete request and a
// successful one queues the request for the output it later publishes.
func TestHistorySafeOutputRequests(t *testing.T) {
	scenario := Scenario{Seed: 29, History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-12-26T00:00:00Z"}}
	idPattern := regexp.MustCompile(`^so_[0-9A-Za-z]{12}$`)
	var failed, incomplete, published int
	for repo := range 6 {
		for offset := range 1000 {
			run := scenario.HistoricalRun(repo, offset)
			if run.Conclusion == nil {
				continue
			}
			name := repositoryName(repo)
			session, err := historySession(name, run, scenario.Seed)
			if err != nil {
				t.Fatal(err)
			}
			requests, results := historyRequestEvents(t, session)
			kind := historySafeOutputKind(run, scenario.Seed)
			switch {
			case *run.Conclusion == "failure":
				failed++
				if len(results) != 0 || len(requests) > 1 {
					t.Fatalf("run %d: failed run queued %d requests and %d results", run.ID, len(requests), len(results))
				}
				if len(requests) == 1 {
					incomplete++
					if requests[0].Data.Type != "report_incomplete" || requests[0].Provenance.Phase != "agent" {
						t.Fatalf("run %d: unexpected failed-run request %+v", run.ID, requests[0])
					}
				}
			case kind != "":
				published++
				if len(requests) != 1 || len(results) != 1 || requests[0].Data.Type != kind || results[0].Data.Type != kind {
					t.Fatalf("run %d: output %q has requests %+v results %+v", run.ID, kind, requests, results)
				}
			default:
				if len(requests) != 0 || len(results) != 0 {
					t.Fatalf("run %d: run without output queued %d requests", run.ID, len(requests))
				}
			}
			if len(requests) == 1 {
				if id := requests[0].Data.OutputID; !idPattern.MatchString(id) || id != historySafeOutputRequestID(run, scenario.Seed) {
					t.Fatalf("run %d: output ID %q", run.ID, id)
				}
				replay, err := historySession(name, run, scenario.Seed)
				if err != nil || !bytes.Equal(session, replay) {
					t.Fatalf("run %d did not replay: %v", run.ID, err)
				}
			}
		}
	}
	if failed < 400 || published < 1000 {
		t.Fatalf("sample too small: %d failed, %d published", failed, published)
	}
	// The fitted Bernoulli rate is 0.9875; allow three standard errors.
	rate := float64(incomplete) / float64(failed)
	tolerance := 3 * math.Sqrt(historyReportIncompleteRate*(1-historyReportIncompleteRate)/float64(failed))
	if math.Abs(rate-historyReportIncompleteRate) > tolerance {
		t.Fatalf("report_incomplete rate %.4f over %d failed runs, want %.4f ± %.4f", rate, failed, historyReportIncompleteRate, tolerance)
	}
	t.Logf("report_incomplete requested by %d of %d failed runs (%.4f); %d published outputs", incomplete, failed, rate, published)
}

func TestHistorySafeOutputRequestIDsAreDistinct(t *testing.T) {
	scenario := Scenario{Seed: 31, History: &History{Days: 10, RunsPerDay: 100, AsOf: "2026-12-26T00:00:00Z"}}
	seen := map[string]int64{}
	for offset := range 1000 {
		run := scenario.HistoricalRun(0, offset)
		id := historySafeOutputRequestID(run, scenario.Seed)
		if other, ok := seen[id]; ok {
			t.Fatalf("runs %d and %d share output ID %q", other, run.ID, id)
		}
		seen[id] = run.ID
		if other := historySafeOutputRequestID(run, scenario.Seed+1); other == id {
			t.Fatalf("run %d: ID ignored the seed", run.ID)
		}
	}
}
