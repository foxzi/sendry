package server

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/repository"
)

func TestPurgeOldSends(t *testing.T) {
	d, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Date(2025, 12, 29, 12, 0, 0, 0, time.UTC)
	add := func(id string, at any) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO sends (id, from_address, to_addresses, sender_domain, server_name, status, created_at)
			VALUES (?, 'a@example.com', '[]', 'example.com', 'mx1', 'sent', ?)`, id, at); err != nil {
			t.Fatal(err)
		}
		for _, src := range []string{"send", "job_item"} {
			if _, err := d.Exec(`INSERT INTO email_events (type, source_type, source_id, email, created_at)
				VALUES ('open', ?, ?, 'b@example.org', ?)`, src, id, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 0; i < 5; i++ { // more than two batches
		add(fmt.Sprintf("old%d", i), cutoff.AddDate(0, 0, -i-1))
	}
	add("old-text", "2025-12-29 11:59:59")
	// 14:59 in UTC+3 is 11:59 UTC, before the cutoff
	add("old-zone", time.Date(2025, 12, 29, 14, 59, 0, 0, time.FixedZone("", 3*3600)))
	add("new", cutoff.Add(time.Second))
	add("new-text", "2025-12-29 12:00:01")

	n, err := purgeOldSends(context.Background(), repository.NewSendRepository(d.DB), cutoff, 2)
	if err != nil || n != 7 {
		t.Fatalf("purgeOldSends() = %d, %v, want 7", n, err)
	}
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM sends`:                                       2,
		`SELECT COUNT(*) FROM sends WHERE id LIKE 'new%'`:                  2,
		`SELECT COUNT(*) FROM email_events WHERE source_type = 'send'`:     2,
		`SELECT COUNT(*) FROM email_events WHERE source_type = 'job_item'`: 9, // campaigns are left alone
	} {
		var got int
		if err := d.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %d, %v, want %d", q, got, err, want)
		}
	}
}
