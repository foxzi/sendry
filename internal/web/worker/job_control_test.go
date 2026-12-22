package worker

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// controlWorker has a running job j1 with n pending items and a worker whose
// MTA counts the sends; onSend runs inside each MTA request.
func controlWorker(t *testing.T, n int, onSend func(*sql.DB)) (*Worker, *sql.DB, *int) {
	t.Helper()
	d, err := db.New(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })

	var mu sync.Mutex
	sent := 0
	mta := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent++
		mu.Unlock()
		if onSend != nil {
			onSend(d.DB)
		}
		var req sendry.SendRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		json.NewEncoder(rw).Encode(map[string]string{"id": "m", "status": "queued"})
	}))
	t.Cleanup(mta.Close)

	cfg := &config.Config{}
	cfg.Sendry.Servers = []config.SendryServer{{Name: "mx1", BaseURL: mta.URL}}
	w := New(cfg, d.DB, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{BatchSize: n, Concurrency: 1})

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	tpl := &models.Template{Name: "tpl", Subject: "s", HTML: "<p>hi</p>", Text: "hi"}
	if err := repository.NewTemplateRepository(d.DB).Create(tpl, "test"); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO campaigns (id, name, description, from_email, from_name, reply_to, variables, tags) VALUES ('c1', 'camp', '', 'a@example.com', '', '', '{}', '[]')`)
	exec(`INSERT INTO campaign_variants (id, campaign_id, name, template_id, subject_override, weight, created_at) VALUES ('vA', 'c1', 'A', ?, '', 100, '2026-01-01')`, tpl.ID)
	exec(`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, started_at, servers, strategy, stats)
		VALUES ('j1', 'c1', 'l1', 'running', CURRENT_TIMESTAMP, '["mx1"]', 'round-robin', '{}')`)
	for i := range n {
		rid := fmt.Sprintf("r%d", i)
		exec(`INSERT INTO recipients (id, list_id, email) VALUES (?, 'l1', ?)`, rid, rid+"@example.org")
		exec(`INSERT INTO send_job_items (id, job_id, recipient_id, variant_id, server_name, status) VALUES (?, 'j1', ?, 'vA', 'mx1', 'pending')`, "i"+rid, rid)
	}
	return w, d.DB, &sent
}

func count(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRunningJobSendsItsItems(t *testing.T) {
	w, d, sent := controlWorker(t, 3, nil)
	w.processJob(runningJob(t, w))
	if *sent != 3 || count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE status = 'pending'`) != 0 {
		t.Errorf("sent %d", *sent)
	}
}

func TestPausedOrCancelledJobIsNotSent(t *testing.T) {
	for _, st := range []string{"paused", "cancelled"} {
		t.Run(st, func(t *testing.T) {
			w, d, sent := controlWorker(t, 3, nil)
			job := runningJob(t, w) // the snapshot the worker holds
			if _, err := d.Exec(`UPDATE send_jobs SET status = ?`, st); err != nil {
				t.Fatal(err)
			}
			w.processJob(job)
			if *sent != 0 || count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE status = 'pending'`) != 3 {
				t.Errorf("sent %d", *sent)
			}
		})
	}
}

func TestPauseMidBatchStopsTheRest(t *testing.T) {
	for _, st := range []string{"paused", "cancelled"} {
		t.Run(st, func(t *testing.T) {
			first := true
			w, d, sent := controlWorker(t, 5, func(d *sql.DB) {
				if first {
					first = false
					d.Exec(`UPDATE send_jobs SET status = ?`, st)
				}
			})
			w.processJob(runningJob(t, w))
			if *sent != 1 {
				t.Errorf("sent %d, want only the item in flight", *sent)
			}
			if n := count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE status = 'pending'`); n != 4 {
				t.Errorf("pending %d, want 4", n)
			}
			var status string
			d.QueryRow(`SELECT status FROM send_jobs`).Scan(&status)
			if status != st {
				t.Errorf("status %s", status)
			}
		})
	}
}

func TestStaleSnapshotDoesNotCompleteAPausedOrCancelledJob(t *testing.T) {
	for _, st := range []string{"paused", "cancelled"} {
		t.Run(st, func(t *testing.T) {
			w, d, _ := controlWorker(t, 0, nil)
			job := runningJob(t, w)
			d.Exec(`UPDATE send_jobs SET status = ?`, st)
			w.processJob(job)
			var status string
			d.QueryRow(`SELECT status FROM send_jobs`).Scan(&status)
			if status != st {
				t.Errorf("status %s, want %s", status, st)
			}
		})
	}
	// the guard in the completion itself: the status changes after the check
	w, d, _ := controlWorker(t, 0, nil)
	if err := w.jobs.FinishJob("j1", "completed"); err != nil {
		t.Fatal(err)
	}
	var status string
	d.QueryRow(`SELECT status FROM send_jobs`).Scan(&status)
	if status != "completed" {
		t.Errorf("a running job with nothing left completes: %s", status)
	}
}
