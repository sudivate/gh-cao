package simulator

import (
	"slices"
	"testing"
)

// Legacy workload slots in the session's own proportions: one long session in
// sixteen, the rest short.
func testRequestSlots(id int64) int {
	if id%historyLongSessionEvery == 0 {
		return historyLongTurnsMin + int(id/historyLongSessionEvery)%historyLongTurnsSpan
	}
	return historyShortTurnsMin + int(id)%historyShortTurnsSpan
}

func failedRequestQuantiles(conclusion *string, seed int64, samples int) []int {
	counts := make([]int, 0, samples)
	for id := int64(1); id <= int64(samples); id++ {
		counts = append(counts, historyRequestCount(HistoricalRun{ID: id, Conclusion: conclusion}, seed, testRequestSlots(id)))
	}
	slices.Sort(counts)
	return []int{counts[samples/20], counts[samples/4], counts[samples/2], counts[samples*3/4], counts[samples*19/20]}
}

func TestHistoryFailedRequestCountIsDeterministic(t *testing.T) {
	var changed int
	for id := int64(1); id <= 200; id++ {
		run := HistoricalRun{ID: id, Conclusion: new("failure")}
		got := historyRequestCount(run, 42, 3)
		if replay := historyRequestCount(run, 42, 3); got != replay {
			t.Fatalf("run %d: %d requests, replay %d", id, got, replay)
		}
		if got < 1 || got > historyMaxRequests {
			t.Fatalf("run %d: %d requests out of range", id, got)
		}
		// Failed sessions ignore the legacy workload slot count.
		if slots := historyRequestCount(run, 42, 40); slots != got {
			t.Fatalf("run %d: request count depends on slots (%d vs %d)", id, got, slots)
		}
		if historyRequestCount(run, 43, 3) != got {
			changed++
		}
	}
	if changed == 0 {
		t.Fatal("failed request count did not vary with the scenario seed")
	}
}

// The pooled quantiles of 231 failed attempts: a mixture of the recent cohort
// (118 attempts, p5..p95 = 9.5/10/11/13/15.5) and the earlier one (113
// attempts, 6/6.5/7.75/9.5/11.5). The pre-change success-shaped draw was
// 5/8/12/18/31.
func TestHistoryFailedRequestCountMatchesFittedQuantiles(t *testing.T) {
	got := failedRequestQuantiles(new("failure"), 42, 20_000)
	want := []int{6, 8, 10, 12, 15}
	for i, label := range []string{"p5", "p25", "p50", "p75", "p95"} {
		if float64(got[i]) < float64(want[i])*0.85 || float64(got[i]) > float64(want[i])*1.15 {
			t.Errorf("%s failed requests = %d, want %d within 15%% (all %v)", label, got[i], want[i], got)
		}
	}
	if got[4] > 16 {
		t.Errorf("p95 failed requests = %d, the success-shaped tail is back", got[4])
	}
}

func TestHistoryFailedRequestCountLeavesOtherConclusions(t *testing.T) {
	success := failedRequestQuantiles(new("success"), 42, 20_000)
	unknown := failedRequestQuantiles(nil, 42, 20_000)
	if !slices.Equal(success, unknown) {
		t.Fatalf("success %v and unknown %v share the completed-session fit", success, unknown)
	}
	// Completed sessions keep their wide log-normal: p95 stays far above the failed tail.
	if success[4] < 25 {
		t.Fatalf("success p95 requests = %d, want the unchanged wide tail", success[4])
	}
}
