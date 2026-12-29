package views

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestTimesInViewerZone(t *testing.T) {
	e, err := New()
	if err != nil {
		t.Fatal(err)
	}
	msk := time.FixedZone("Europe/Moscow", 3*3600)
	at := time.Date(2026, 12, 28, 22, 30, 15, 0, time.UTC)
	data := map[string]any{"DLQMessages": []map[string]any{{
		"ID": "0123456789", "Server": "mx1", "From": "a@example.com", "To": []string{"b@example.org"},
		"Subject": "s", "Status": "failed", "CreatedAt": at,
	}}, "TotalQueue": 0, "TotalDLQ": 1}

	// the same page for different zones, in both orders
	for _, c := range []struct {
		loc  *time.Location
		want string
	}{
		{msk, `title="2026-12-29 01:30:15">2026-12-29 01:30</td>`},
		{nil, `title="2026-12-28 22:30:15 UTC"><time class="local-time" datetime="2026-12-28T22:30:15Z" data-format="2006-01-02 15:04">2026-12-28 22:30 UTC</time></td>`},
		{msk, `>2026-12-29 01:30</td>`},
	} {
		var buf bytes.Buffer
		if err := e.RenderIn(&buf, "queue_overview", data, c.loc); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), c.want) {
			t.Errorf("zone %v: no %s", c.loc, c.want)
		}
	}
}
