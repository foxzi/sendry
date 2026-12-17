package models

import "time"

// A/B test of a launch: the versions (campaign variants) are sent to a random
// test part of the audience, the best one by the chosen metric is then sent to
// everybody else. The number of versions is not limited here: the test part is
// split evenly between all active variants (their weights apply only to a
// launch without a test), the winner is picked among all of them.

// Metrics the winner of an A/B test is picked by
const (
	ABMetricOpens  = "opens"  // unique opens / sent
	ABMetricClicks = "clicks" // unique clicks / sent
)

// JobItemStatusHeld is an item of the final part of an A/B test: it waits for
// the winner, then gets its variant and becomes pending.
const JobItemStatusHeld = "held"

// Limits of the test part of the audience, percent. 100 (or 0) is no winner
// phase: everybody gets one of the versions right away.
const (
	ABTestPercentMin = 5
	ABTestPercentMax = 95
)

// ABTest is the A/B test of a send job (columns ab_* of send_jobs).
type ABTest struct {
	// TestPercent is the share of the audience the versions are tested on;
	// 0 means no test: no winner phase
	TestPercent int `json:"test_percent"`
	// Metric is ABMetricOpens or ABMetricClicks
	Metric string `json:"metric"`
	// Manual: the winner is picked by a person; otherwise automatically
	// WaitMinutes after the test part has been sent. An automatic test whose
	// results have nothing to pick by is switched to manual when the wait is
	// over (then DecideAt is set, which a manual test never has)
	Manual      bool `json:"manual"`
	WaitMinutes int  `json:"wait_minutes"`
	// DecideAt is when the winner is picked automatically, set when the test
	// part has been sent
	DecideAt *time.Time `json:"decide_at,omitempty"`
	// WinnerID is the variant sent to the final part, set when picked
	WinnerID  string     `json:"winner_id,omitempty"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
}

// Enabled reports whether the job has a winner phase
func (t ABTest) Enabled() bool { return t.TestPercent > 0 }

// Decided reports whether the winner has been picked
func (t ABTest) Decided() bool { return t.WinnerID != "" }

// ABVariantResult is the result of one version in the test part of a job
type ABVariantResult struct {
	VariantID   string
	VariantName string
	Stats       TrackingStats
}

// Rate is the share of the metric among the sent messages, percent
func (v ABVariantResult) Rate(metric string) float64 {
	return pct(v.hits(metric), v.Stats.Sent)
}

func (v ABVariantResult) hits(metric string) int {
	if metric == ABMetricClicks {
		return v.Stats.UniqueClicks
	}
	return v.Stats.UniqueOpens
}

// ABWinner returns the index of the best version by the metric: the highest
// share of opens (or clicks) among the sent messages. On a tie the first of
// them wins, so with results in variant order version A wins a draw. -1 for no
// results.
func ABWinner(results []ABVariantResult, metric string) int {
	best := -1
	for i, r := range results {
		if best == -1 {
			best = i
			continue
		}
		b := results[best]
		// r.hits/r.sent > b.hits/b.sent without floats; a version that sent
		// nothing has a rate of 0
		if r.Stats.Sent == 0 {
			continue
		}
		if b.Stats.Sent == 0 {
			if r.hits(metric) > 0 {
				best = i
			}
			continue
		}
		if r.hits(metric)*b.Stats.Sent > b.hits(metric)*r.Stats.Sent {
			best = i
		}
	}
	return best
}

// ABHasSignal reports whether the results can pick a winner automatically:
// some version has sent messages and got the metric (opens or clicks). With
// nothing sent, or no opens/clicks at all (tracking turned off, the test part
// failed), every version has 0 and the "winner" would be version A by chance.
func ABHasSignal(results []ABVariantResult, metric string) bool {
	for _, r := range results {
		if r.Stats.Sent > 0 && r.hits(metric) > 0 {
			return true
		}
	}
	return false
}
