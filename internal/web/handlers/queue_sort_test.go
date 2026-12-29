package handlers

import (
	"testing"
	"time"
)

func TestSortNewestFirst(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	rows := []map[string]any{{"CreatedAt": day(2)}, {"CreatedAt": day(5)}, {"CreatedAt": day(1)}, {"CreatedAt": day(4)}}
	sortNewestFirst(rows)
	for i, want := range []int{5, 4, 2, 1} {
		if got := rows[i]["CreatedAt"].(time.Time).Day(); got != want {
			t.Errorf("row %d: day %d, want %d", i, got, want)
		}
	}
}
