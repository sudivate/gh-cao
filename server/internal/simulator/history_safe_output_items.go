package simulator

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"time"
)

// historySafeOutputItem is one entry of a run's safe-output queue. The queue
// holds every request the agent made; only the primary create_issue or
// create_pull_request item is served as a repository object (see
// historySafeOutputKind), the rest are recorded in the unified session only.
type historySafeOutputItem struct {
	kind    string
	id      string
	target  int64
	entry   int64
	primary bool
	gap     time.Duration // since the previous delivered item
}

// Aggregate fit of the safe-output queue of the 21 successful agent runs of
// one public repository's mined 44-run window (2026-12-22/23; failed runs
// queued no request and are not modeled). Two compositions occur:
//   - issue triage: one create_issue plus companions. The companion count n is
//     a bounded empirical sample of 10 runs (1..7), split into
//     ceil(n/2) add_comment and floor(n/2) assign_to_agent;
//   - no issue (11 runs): noop 4/11, add_comment+review 3/11, review only
//     1/11, review plus two inline comments 2/11, update_release 1/11.
//
// Results follow the agent session by a bounded empirical delay (seconds at
// ranks 0, .05, .25, .5, .75, .95, 1; 6 runs). Inter-result gaps are a
// two-component mixture: 50% a same-instant burst (<25ms) and 50% exponential
// with a 3.5s mean (5 gaps).
var (
	historyTriageCompanions = [...]int{1, 2, 2, 3, 4, 5, 6, 6, 7, 7}
	historyReviewCohorts    = [...][]string{
		{"noop"}, {"noop"}, {"noop"}, {"noop"},
		{"add_comment", "submit_pull_request_review"},
		{"add_comment", "submit_pull_request_review"},
		{"add_comment", "submit_pull_request_review"},
		{"submit_pull_request_review"},
		{"create_pull_request_review_comment", "create_pull_request_review_comment", "submit_pull_request_review"},
		{"create_pull_request_review_comment", "create_pull_request_review_comment", "submit_pull_request_review"},
		{"update_release"},
	}
	historySafeOutputDelayMillis = [7]int{50_000, 50_000, 143_000, 148_000, 158_000, 167_000, 174_000}
)

// historySafeOutputItems lists the queue of a run in submission order. Failed
// runs queue nothing here. It uses its own PRNG stream so no other draw of the
// session changes, and the primary item and its rate stay as drawn by
// historySafeOutputKind.
func historySafeOutputItems(run HistoricalRun, seed int64) []historySafeOutputItem {
	if run.Conclusion == nil || *run.Conclusion != "success" {
		return nil
	}
	primary := historySafeOutputKind(run, seed)
	rng := rand.New(rand.NewPCG(uint64(seed)^0x5afe1b0, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	var kinds []string
	switch primary {
	case "create_issue":
		n := historyTriageCompanions[rng.IntN(len(historyTriageCompanions))]
		for i := range n {
			if i%2 == 0 {
				kinds = append(kinds, "add_comment")
			} else {
				kinds = append(kinds, "assign_to_agent")
			}
		}
	case "":
		kinds = historyReviewCohorts[rng.IntN(len(historyReviewCohorts))]
	}
	items := make([]historySafeOutputItem, 0, len(kinds)+1)
	for _, kind := range kinds {
		items = append(items, historyNewSafeOutputItem(rng, kind, false))
	}
	if primary != "" {
		items = append(items, historyNewSafeOutputItem(rng, primary, true))
	}
	return items
}

func historyNewSafeOutputItem(rng *rand.Rand, kind string, primary bool) historySafeOutputItem {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	var id strings.Builder
	id.WriteString("so_")
	for range 12 {
		id.WriteByte(alphabet[rng.IntN(len(alphabet))])
	}
	item := historySafeOutputItem{kind: kind, id: id.String(), primary: primary,
		target: 1 + rng.Int64N(5000), entry: 4_000_000_000 + rng.Int64N(2_000_000_000)}
	if rng.Float64() < 0.5 {
		item.gap = time.Duration(rng.IntN(25)) * time.Millisecond
	} else {
		item.gap = min(time.Duration(rng.ExpFloat64()*3500), 19_000) * time.Millisecond
	}
	return item
}

// historySafeOutputDelay is the time from the end of the agent session to the
// first delivered result of a queue without an issue.
func historySafeOutputDelay(run HistoricalRun, seed int64) time.Duration {
	rng := rand.New(rand.NewPCG(uint64(seed)^0x5afe2d1, uint64(run.ID))) // #nosec G115,G404 -- reproducible simulation, not security.
	return time.Duration(historyClockQuantile(rng.Float64(), historySafeOutputDelayMillis)) * time.Millisecond
}

func (item historySafeOutputItem) request() string {
	return fmt.Sprintf(`{"output_id":%q,"type":%q}`, item.id, item.kind)
}

// result returns the session record of a delivered item. A noop makes no
// delivery and returns ok=false. Real assign_to_agent and update_release
// results carry no repository object, number or URL.
func (item historySafeOutputItem) result(repository string) (string, bool) {
	switch item.kind {
	case "add_comment":
		return fmt.Sprintf(`{"type":"add_comment","repo":%q,"provider":"github","status":"success","number":%d,"url":"https://github.com/%s/issues/%d#issuecomment-%d"}`,
			repository, item.target, repository, item.target, item.entry), true
	case "submit_pull_request_review":
		return fmt.Sprintf(`{"type":"submit_pull_request_review","repo":%q,"provider":"github","status":"success","number":%d,"url":"https://github.com/%s/pull/%d#pullrequestreview-%d"}`,
			repository, item.target, repository, item.target, item.entry), true
	case "create_pull_request_review_comment":
		return fmt.Sprintf(`{"type":"create_pull_request_review_comment","repo":%q,"provider":"github","status":"success","number":%d}`,
			repository, item.target), true
	case "assign_to_agent":
		return `{"type":"assign_to_agent","provider":"github","status":"success"}`, true
	case "update_release":
		return `{"type":"update_release","provider":"github"}`, true
	}
	return "", false
}

type historySafeOutputDelivery struct {
	at   time.Time
	data string
}

// historySafeOutputDeliveries places the results of the non-primary items in
// the safe_outputs job. They precede a published issue, ending a gap before
// it, or follow the session by the fitted delay. Every result stays between the
// end of the agent session and the completion of the run.
func historySafeOutputDeliveries(items []historySafeOutputItem, repository string, timing historySessionTiming, run HistoricalRun, seed int64) []historySafeOutputDelivery {
	var rest []historySafeOutputItem
	var data []string
	var issueGap time.Duration
	for _, item := range items {
		if item.primary {
			issueGap = item.gap
			continue
		}
		if result, ok := item.result(repository); ok {
			rest = append(rest, item)
			data = append(data, result)
		}
	}
	if len(rest) == 0 {
		return nil
	}
	ceiling := timing.completion.Add(-time.Millisecond)
	clamp := func(at time.Time) time.Time {
		return historyLaterOf(timing.end, historyEarlierOf(at, historyLaterOf(ceiling, timing.end)))
	}
	deliveries := make([]historySafeOutputDelivery, len(rest))
	if historySafeOutputKind(run, seed) == "create_issue" {
		next := timing.issue
		gap := issueGap
		for i := len(rest) - 1; i >= 0; i-- {
			next = next.Add(-gap)
			deliveries[i] = historySafeOutputDelivery{clamp(next), data[i]}
			gap = rest[i].gap
		}
		return deliveries
	}
	var span time.Duration
	for _, item := range rest[1:] {
		span += item.gap
	}
	at := clamp(timing.end.Add(historySafeOutputDelay(run, seed)))
	at = clamp(historyEarlierOf(at, ceiling.Add(-span)))
	for i := range rest {
		if i > 0 {
			at = clamp(at.Add(rest[i].gap))
		}
		deliveries[i] = historySafeOutputDelivery{at, data[i]}
	}
	return deliveries
}

func historyEarlierOf(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func historyLaterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
