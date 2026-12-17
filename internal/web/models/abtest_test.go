package models

import "testing"

func abResult(name string, sent, opens, clicks int) ABVariantResult {
	return ABVariantResult{VariantID: "id-" + name, VariantName: name,
		Stats: TrackingStats{Sent: sent, UniqueOpens: opens, UniqueClicks: clicks}}
}

func TestABWinner(t *testing.T) {
	cases := []struct {
		name    string
		results []ABVariantResult
		metric  string
		want    int
	}{
		{"no results", nil, ABMetricOpens, -1},
		{"higher open rate wins", []ABVariantResult{abResult("A", 100, 20, 0), abResult("B", 100, 30, 0)}, ABMetricOpens, 1},
		// shares, not counts: B has more opens but a lower rate
		{"rate not count", []ABVariantResult{abResult("A", 50, 20, 0), abResult("B", 100, 30, 0)}, ABMetricOpens, 0},
		{"by clicks", []ABVariantResult{abResult("A", 100, 50, 1), abResult("B", 100, 10, 5)}, ABMetricClicks, 1},
		{"draw goes to the first", []ABVariantResult{abResult("A", 100, 25, 0), abResult("B", 200, 50, 0)}, ABMetricOpens, 0},
		{"all zero goes to the first", []ABVariantResult{abResult("A", 100, 0, 0), abResult("B", 100, 0, 0)}, ABMetricOpens, 0},
		{"nothing sent loses", []ABVariantResult{abResult("A", 0, 0, 0), abResult("B", 10, 1, 0)}, ABMetricOpens, 1},
		{"more than two versions", []ABVariantResult{abResult("A", 100, 10, 0), abResult("B", 100, 30, 0), abResult("C", 100, 20, 0)}, ABMetricOpens, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ABWinner(tc.results, tc.metric); got != tc.want {
				t.Errorf("ABWinner() = %d, want %d", got, tc.want)
			}
		})
	}
}
