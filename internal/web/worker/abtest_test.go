package worker

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// abTestJob makes job j1 of campaign c1 with an A/B test by opens, a test
// part sent with the given opens per version (A then B, 10 emails each) and
// 5 held items of the final part. It returns the worker and the database.
func abTestJob(t *testing.T, opensA, opensB int, manual bool) (*Worker, *sql.DB) {
	t.Helper()
	d, err := db.New(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	w := New(&config.Config{}, d.DB, slog.New(slog.NewTextHandler(io.Discard, nil)), DefaultConfig())

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	exec(`INSERT INTO templates (id, name, subject) VALUES ('t1', 'tpl', 's')`)
	exec(`INSERT INTO campaigns (id, name, from_email, track_opens) VALUES ('c1', 'camp', 'a@example.com', 1)`)
	exec(`INSERT INTO campaign_variants (id, campaign_id, name, template_id, weight, created_at) VALUES ('vA', 'c1', 'A', 't1', 50, '2026-01-01')`)
	exec(`INSERT INTO campaign_variants (id, campaign_id, name, template_id, weight, created_at) VALUES ('vB', 'c1', 'B', 't1', 50, '2026-01-02')`)
	exec(`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, started_at, servers, strategy, track_opens,
			ab_test_percent, ab_metric, ab_manual, ab_wait_minutes)
		VALUES ('j1', 'c1', 'l1', 'running', CURRENT_TIMESTAMP, '["mx1"]', 'round-robin', 1, 80, 'opens', ?, 60)`, manual)

	n := 0
	item := func(variant, status string, opened, final bool) {
		n++
		rid := fmt.Sprintf("r%d", n)
		exec(`INSERT INTO recipients (id, list_id, email) VALUES (?, 'l1', ?)`, rid, rid+"@example.org")
		var v, openedAt any
		if variant != "" {
			v = variant
		}
		if opened {
			openedAt = time.Now()
		}
		exec(`INSERT INTO send_job_items (id, job_id, recipient_id, variant_id, server_name, status, ab_final, opened_at, open_count)
			VALUES (?, 'j1', ?, ?, 'mx1', ?, ?, ?, ?)`, "i"+rid, rid, v, status, final, openedAt, map[bool]int{true: 1}[opened])
	}
	for i := range 10 {
		item("vA", "sent", i < opensA, false)
	}
	for i := range 10 {
		item("vB", "sent", i < opensB, false)
	}
	for range 5 {
		item("", models.JobItemStatusHeld, false, true)
	}
	return w, d.DB
}

func runningJob(t *testing.T, w *Worker) *models.SendJob {
	t.Helper()
	jobs, err := w.jobs.GetRunningJobs()
	if err != nil || len(jobs) != 1 {
		t.Fatalf("running jobs: %v %v", jobs, err)
	}
	return &jobs[0]
}

func TestABStep_AutoWinner(t *testing.T) {
	cases := []struct {
		name           string
		opensA, opensB int
		want           string
	}{
		{"B opened more", 2, 5, "vB"},
		{"A opened more", 6, 5, "vA"},
		{"draw goes to A", 3, 3, "vA"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, d := abTestJob(t, tc.opensA, tc.opensB, false)

			// the test part is sent: the wait starts, nothing is released yet
			w.processJob(runningJob(t, w))
			job := runningJob(t, w)
			if job.AB.DecideAt == nil || job.AB.Decided() {
				t.Fatalf("after the test part: decide_at=%v winner=%q", job.AB.DecideAt, job.AB.WinnerID)
			}
			if d := time.Until(*job.AB.DecideAt); d < 55*time.Minute || d > 61*time.Minute {
				t.Errorf("decide_at in %v, want about an hour", d)
			}
			w.processJob(job)
			if job := runningJob(t, w); job.AB.Decided() {
				t.Fatal("winner picked before the wait is over")
			}

			// the wait is over: the winner goes to the held items
			if _, err := d.Exec(`UPDATE send_jobs SET ab_decide_at = ?`, time.Now().Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			w.processJob(runningJob(t, w))
			job = runningJob(t, w)
			if job.AB.WinnerID != tc.want || job.AB.DecidedAt == nil {
				t.Errorf("winner %q (decided %v), want %q", job.AB.WinnerID, job.AB.DecidedAt, tc.want)
			}
			var pending, held int
			d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'pending' AND variant_id = ? AND ab_final = 1`, tc.want).Scan(&pending)
			d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'held'`).Scan(&held)
			if pending != 5 || held != 0 {
				t.Errorf("released %d, still held %d; want 5, 0", pending, held)
			}

			// picked once: a late manual choice is refused
			if _, err := w.jobs.ReleaseABHeld("j1", "vA"); !errors.Is(err, repository.ErrABDecided) {
				t.Errorf("second pick: %v, want ErrABDecided", err)
			}
		})
	}
}

func TestABStep_ManualWaits(t *testing.T) {
	w, d := abTestJob(t, 1, 9, true)
	for range 3 {
		w.processJob(runningJob(t, w))
	}
	job := runningJob(t, w)
	if job.AB.DecideAt != nil || job.AB.Decided() {
		t.Fatalf("manual test moved by itself: decide_at=%v winner=%q", job.AB.DecideAt, job.AB.WinnerID)
	}
	var status string
	d.QueryRow(`SELECT status FROM send_jobs WHERE id = 'j1'`).Scan(&status)
	if status != "running" {
		t.Errorf("job %s while the final part waits, want running", status)
	}

	// a person picks A although B leads
	n, err := w.jobs.ReleaseABHeld("j1", "vA")
	if err != nil || n != 5 {
		t.Fatalf("ReleaseABHeld: %d, %v", n, err)
	}
	if job := runningJob(t, w); job.AB.WinnerID != "vA" {
		t.Errorf("winner %q, want vA", job.AB.WinnerID)
	}
}

func TestABResults_TestPartOnly(t *testing.T) {
	w, d := abTestJob(t, 2, 5, false)
	// released items of the final part do not change the comparison
	if _, err := w.jobs.ReleaseABHeld("j1", "vB"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'sent', opened_at = CURRENT_TIMESTAMP WHERE ab_final = 1`); err != nil {
		t.Fatal(err)
	}
	results, err := w.tracking.ABResults("j1")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].VariantName != "A" || results[1].VariantName != "B" {
		t.Fatalf("results %+v", results)
	}
	if results[0].Stats.Sent != 10 || results[0].Stats.UniqueOpens != 2 || results[1].Stats.Sent != 10 || results[1].Stats.UniqueOpens != 5 {
		t.Errorf("A %+v, B %+v", results[0].Stats, results[1].Stats)
	}
}

func TestJobStats_Held(t *testing.T) {
	w, _ := abTestJob(t, 0, 0, false)
	st, err := w.jobs.GetStats("j1")
	if err != nil {
		t.Fatal(err)
	}
	if st.Held != 5 || st.Sent != 20 || st.Pending != 0 || st.Total != 25 {
		t.Errorf("stats %+v", st)
	}
	batch, err := w.jobs.GetStatsBatch([]string{"j1"})
	if err != nil || batch["j1"].Held != 5 {
		t.Errorf("batch %+v %v", batch, err)
	}
}

func TestABStep_NoSignalGoesManual(t *testing.T) {
	// no opens at all (tracking turned off after the launch): the timer does
	// not send version A by chance, the test waits for a person
	w, d := abTestJob(t, 0, 0, false)
	w.processJob(runningJob(t, w))
	if _, err := d.Exec(`UPDATE send_jobs SET ab_decide_at = ?`, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	w.processJob(runningJob(t, w))
	job := runningJob(t, w)
	if job.AB.Decided() || !job.AB.Manual || job.AB.DecideAt == nil {
		t.Fatalf("winner %q manual %v decide_at %v; want no winner, manual, decide_at kept",
			job.AB.WinnerID, job.AB.Manual, job.AB.DecideAt)
	}
	var held int
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'held'`).Scan(&held)
	if held != 5 {
		t.Errorf("held %d, want 5", held)
	}
	w.processJob(job)
	if job := runningJob(t, w); job.AB.Decided() {
		t.Fatal("winner picked by itself after switching to manual")
	}
	if n, err := w.jobs.ReleaseABHeld("j1", "vB"); err != nil || n != 5 {
		t.Fatalf("manual pick: %d, %v", n, err)
	}
}
