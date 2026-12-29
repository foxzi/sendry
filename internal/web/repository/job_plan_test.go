package repository

import (
	"errors"
	"strings"
	"testing"
)

func TestSmoothWeightedPicker(t *testing.T) {
	seq := func(weights ...int) string {
		next := SmoothWeightedPicker(weights)
		var b strings.Builder
		for i := 0; i < 8; i++ {
			b.WriteByte(byte('0' + next()))
		}
		return b.String()
	}
	cases := []struct {
		weights []int
		want    string
	}{
		{[]int{100}, "00000000"},
		{[]int{100, 100}, "01010101"},
		{[]int{50, 50, 50}, "01201201"},
		{[]int{3, 1}, "00100010"},
		{[]int{0, 1}, "11111111"},
		{[]int{0, 0}, "01010101"},    // no positive weight: plain rotation
		{[]int{0, 0, 0}, "01201201"}, // how versions are split
	}
	for _, c := range cases {
		if got := seq(c.weights...); got != c.want {
			t.Errorf("weights %v: got %s, want %s", c.weights, got, c.want)
		}
	}

	// shares follow the weights over a long run
	next := SmoothWeightedPicker([]int{70, 20, 10})
	counts := make([]int, 3)
	for i := 0; i < 1000; i++ {
		counts[next()]++
	}
	if counts[0] != 700 || counts[1] != 200 || counts[2] != 100 {
		t.Errorf("counts %v, want 700/200/100", counts)
	}
}

func TestServerPicker(t *testing.T) {
	weights := map[string]int{"a": 3, "b": 1}
	servers := []string{"a", "b"}
	seq := func(strategy string) string {
		next := ServerPicker(strategy, servers, weights)
		var b strings.Builder
		for i := 0; i < 8; i++ {
			b.WriteString(servers[next()])
		}
		return b.String()
	}
	if got := seq(StrategyRoundRobin); got != "abababab" {
		t.Errorf("round-robin: %s", got)
	}
	if got := seq(StrategyWeighted); got != "aabaaaba" {
		t.Errorf("weighted: %s", got)
	}
	for _, c := range seq(StrategyRandom) {
		if c != 'a' && c != 'b' {
			t.Fatalf("random picked %q", c)
		}
	}
}

func TestABTestPart(t *testing.T) {
	cases := []struct{ n, versions, percent, want int }{
		{100, 2, 50, 50},
		{100, 2, 5, 5},
		{3, 2, 5, 2},   // at least one per version
		{3, 2, 95, 2},  // at least one left for the winner
		{10, 3, 20, 3}, // three versions
	}
	for _, tc := range cases {
		inTest, err := ABTestPart(tc.n, tc.versions, tc.percent)
		if err != nil {
			t.Fatalf("ABTestPart(%d, %d, %d): %v", tc.n, tc.versions, tc.percent, err)
		}
		got := 0
		for _, in := range inTest {
			if in {
				got++
			}
		}
		if len(inTest) != tc.n || got != tc.want {
			t.Errorf("ABTestPart(%d, %d, %d): %d of %d in the test, want %d", tc.n, tc.versions, tc.percent, got, len(inTest), tc.want)
		}
	}
	var abErr *ABTestError
	if _, err := ABTestPart(2, 2, 50); !errors.As(err, &abErr) {
		t.Errorf("two recipients for two versions: %v, want an ABTestError", err)
	}
}
