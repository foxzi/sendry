package worker

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// recordedMail is what the MTA got for one email.
type recordedMail struct {
	From, Subject, ReplyTo, Body, HTML string
}

// freezeWorker is controlWorker whose MTA records the sent mail. The campaign
// has variables {"Who": "one"}, a variant subject override "OV1 {{Who}}" and
// a sender; batches are two items long.
func freezeWorker(t *testing.T, n int) (*Worker, *sql.DB, func() []recordedMail) {
	w, d, mails, _ := freezeWorkerFailing(t, n)
	return w, d, mails
}

// freezeWorkerFailing is freezeWorker whose MTA refuses every email while the
// returned flag is set.
func freezeWorkerFailing(t *testing.T, n int) (*Worker, *sql.DB, func() []recordedMail, *atomic.Bool) {
	t.Helper()
	w, d, _ := controlWorker(t, n, nil)
	var fail atomic.Bool
	var mu sync.Mutex
	var got []recordedMail
	mta := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var req sendry.SendRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if fail.Load() {
			http.Error(rw, "refused", http.StatusBadRequest)
			return
		}
		mu.Lock()
		got = append(got, recordedMail{From: req.From, Subject: req.Subject, ReplyTo: req.Headers["Reply-To"], Body: req.Body, HTML: req.HTML})
		mu.Unlock()
		json.NewEncoder(rw).Encode(map[string]string{"id": "m", "status": "queued"})
	}))
	t.Cleanup(mta.Close)
	w.sendry = sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: mta.URL}})
	w.batchSize = 2

	// the panel has a public origin, so the pixel and click links are on
	w.cfg.Server.PublicURL = "https://panel.example.com"
	exec(t, d, `UPDATE campaigns SET from_email = 'old@example.com', from_name = 'Old', reply_to = 'old-reply@example.com', variables = '{"Who":"one"}',
		track_opens = 1, track_clicks = 0, add_utm = 1 WHERE id = 'c1'`)
	exec(t, d, `UPDATE campaign_variants SET subject_override = 'OV1 {{Who}}' WHERE id = 'vA'`)
	exec(t, d, `UPDATE templates SET html = '<p>{{Who}} {{Brand}}</p><a href="https://shop.example.com/">shop</a>', text = '{{Who}} {{Brand}}'`)
	exec(t, d, `INSERT INTO global_variables (key, value) VALUES ('Brand', 'OldBrand')`)
	return w, d, func() []recordedMail {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedMail(nil), got...)
	}, &fail
}

func exec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func editCampaign(t *testing.T, d *sql.DB) {
	t.Helper()
	exec(t, d, `UPDATE campaigns SET name = 'camp2', from_email = 'new@example.com', from_name = 'New', reply_to = 'new-reply@example.com', variables = '{"Who":"two"}',
		track_opens = 0, track_clicks = 1, add_utm = 0 WHERE id = 'c1'`)
	exec(t, d, `UPDATE campaign_variants SET subject_override = 'OV2 {{Who}}' WHERE id = 'vA'`)
	exec(t, d, `UPDATE global_variables SET value = 'NewBrand' WHERE key = 'Brand'`)
}

// checkFrozen asserts a mail carries the settings of the campaign as it was
// before editCampaign.
func checkFrozen(t *testing.T, i int, m recordedMail) {
	t.Helper()
	if m.From != "Old <old@example.com>" || m.Subject != "OV1 one" || m.ReplyTo != "old-reply@example.com" {
		t.Errorf("mail %d: %+v", i, m)
	}
	if m.Body != "one OldBrand" {
		t.Errorf("mail %d: text %q, want the frozen campaign and global variables", i, m.Body)
	}
	if !strings.Contains(m.HTML, "one OldBrand") {
		t.Errorf("mail %d: html without the frozen variables: %s", i, m.HTML)
	}
	if !strings.Contains(m.HTML, "/t/o/") {
		t.Errorf("mail %d: the open pixel is gone: %s", i, m.HTML)
	}
	if strings.Contains(m.HTML, "/t/c/") || !strings.Contains(m.HTML, "https://shop.example.com/?") {
		t.Errorf("mail %d: the link must be plain with UTM (clicks were off): %s", i, m.HTML)
	}
	if !strings.Contains(m.HTML, "utm_campaign=camp&") || strings.Contains(m.HTML, "camp2") {
		t.Errorf("mail %d: utm_campaign must stay camp: %s", i, m.HTML)
	}
}

func TestEditingCampaignMidRunDoesNotChangeRunningJob(t *testing.T) {
	for _, atLaunch := range []bool{true, false} {
		name := map[bool]string{true: "frozen at launch", false: "frozen at the first batch"}[atLaunch]
		t.Run(name, func(t *testing.T) {
			w, d, mails := freezeWorker(t, 6)
			if atLaunch {
				if _, err := w.jobs.FreezeJobSettings("j1"); err != nil {
					t.Fatal(err)
				}
				editCampaign(t, d) // before any email
			} else {
				w.processJob(runningJob(t, w))
				if len(mails()) != 2 {
					t.Fatalf("first batch sent %d", len(mails()))
				}
				editCampaign(t, d)
			}
			for range 3 {
				w.processJob(runningJob(t, w))
			}
			got := mails()
			if len(got) != 6 {
				t.Fatalf("sent %d, want 6", len(got))
			}
			for i, m := range got {
				checkFrozen(t, i, m)
			}
			// the job's own open tracking agrees with the frozen campaign
			if n := count(t, d, `SELECT COUNT(*) FROM send_jobs WHERE id = 'j1' AND COALESCE(track_opens, 1) = 1`); n != 1 {
				t.Errorf("job track_opens not consistent with the frozen value")
			}
		})
	}
}

// The freeze is write-once: a pause and resume, a repeated run or a direct
// second freeze keeps the first settings.
func TestCampaignFreezeIsWriteOnce(t *testing.T) {
	w, d, mails := freezeWorker(t, 6)
	w.processJob(runningJob(t, w))
	first, err := w.jobs.GetCampaignSettings("j1")
	if err != nil || first == nil {
		t.Fatalf("no snapshot after the first batch: %v %v", first, err)
	}
	if first.FromEmail != "old@example.com" || first.SubjectOverrides["vA"] != "OV1 {{Who}}" || first.Variables != `{"Who":"one"}` {
		t.Fatalf("snapshot: %+v", first)
	}

	editCampaign(t, d)
	exec(t, d, `UPDATE send_jobs SET status = 'paused'`)
	exec(t, d, `UPDATE send_jobs SET status = 'running'`)
	w.processJob(runningJob(t, w))

	live, _ := w.campaigns.GetByID("c1")
	variants, _ := w.campaigns.GetVariants("c1")
	kept, err := w.jobs.FreezeCampaignSettings("j1", modelsSettings(live, variants))
	if err != nil {
		t.Fatal(err)
	}
	if kept.FromEmail != "old@example.com" || kept.SubjectOverrides["vA"] != "OV1 {{Who}}" {
		t.Errorf("second freeze overwrote the snapshot: %+v", kept)
	}
	again, _ := w.jobs.GetCampaignSettings("j1")
	if *again.Campaign() != *first.Campaign() {
		t.Errorf("snapshot changed: %+v -> %+v", first, again)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM job_campaign_settings`); n != 1 {
		t.Errorf("%d snapshot rows", n)
	}

	// retry of a failed item: it is sent with the frozen settings as well
	exec(t, d, `UPDATE send_job_items SET status = 'failed' WHERE id = 'ir0'`)
	exec(t, d, `UPDATE send_job_items SET status = 'pending' WHERE id = 'ir0'`)
	w.processJob(runningJob(t, w))
	for i, m := range mails() {
		checkFrozen(t, i, m)
	}
}

// A job that was running when the feature came has no snapshot: it freezes at
// its next batch and keeps working.
func TestRunningJobWithoutSnapshotFreezesOnNextBatch(t *testing.T) {
	w, d, mails := freezeWorker(t, 4)
	w.processJob(runningJob(t, w))
	exec(t, d, `DELETE FROM job_campaign_settings`) // as if it started before the upgrade
	editCampaign(t, d)
	w.processJob(runningJob(t, w))
	editCampaign(t, d)
	exec(t, d, `UPDATE campaigns SET from_email = 'third@example.com' WHERE id = 'c1'`)

	got := mails()
	if len(got) != 4 {
		t.Fatalf("sent %d", len(got))
	}
	if got[0].From != "Old <old@example.com>" || got[2].From != "New <new@example.com>" || got[3].Subject != "OV2 two" || got[3].Body != "two NewBrand" {
		t.Errorf("mails: %+v", got)
	}
	s, _ := w.jobs.GetCampaignSettings("j1")
	if s == nil || s.FromEmail != "new@example.com" {
		t.Errorf("snapshot: %+v", s)
	}
}

// A scheduled job has sent nothing, so it takes the edits made before it starts.
func TestScheduledJobPicksUpEditsBeforeStart(t *testing.T) {
	w, d, mails := freezeWorker(t, 2)
	exec(t, d, `UPDATE send_jobs SET status = 'scheduled', started_at = NULL, scheduled_at = datetime('now', '-1 minute')`)
	editCampaign(t, d)
	if n := count(t, d, `SELECT COUNT(*) FROM job_campaign_settings`); n != 0 {
		t.Fatalf("a scheduled job froze its settings: %d", n)
	}
	w.startScheduledJobs()
	if n := count(t, d, `SELECT COUNT(*) FROM job_campaign_settings`); n != 1 {
		t.Fatalf("the job did not freeze its settings when it started: %d", n)
	}
	w.processJob(runningJob(t, w))

	got := mails()
	if len(got) != 2 || got[0].From != "New <new@example.com>" || got[0].Subject != "OV2 two" || got[0].ReplyTo != "new-reply@example.com" || got[0].Body != "two NewBrand" {
		t.Errorf("mails: %+v", got)
	}
	if !strings.Contains(got[0].HTML, "/t/c/") || strings.Contains(got[0].HTML, "/t/o/") {
		t.Errorf("tracking flags of the edited campaign expected: %s", got[0].HTML)
	}
	// frozen when it started, not later
	s, _ := w.jobs.GetCampaignSettings("j1")
	if s == nil || s.FromEmail != "new@example.com" {
		t.Errorf("snapshot: %+v", s)
	}
}

func finish(t *testing.T, w *Worker, status string) {
	t.Helper()
	if err := w.jobs.FinishJob("j1", status); err != nil {
		t.Fatal(err)
	}
}

// A retry of a job none of whose mail reached the MTA takes the fixed campaign
// settings; one that delivered something keeps the frozen ones.
func TestRetryRefreezesOnlyWhenNothingWasDelivered(t *testing.T) {
	t.Run("nothing delivered", func(t *testing.T) {
		w, d, mails, fail := freezeWorkerFailing(t, 2)
		fail.Store(true)
		w.processJob(runningJob(t, w))
		finish(t, w, "failed")
		if n := count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE status = 'failed'`); n != 2 {
			t.Fatalf("failed items: %d", n)
		}
		editCampaign(t, d) // the fix

		if n, err := w.jobs.RetryFailedItems("j1"); err != nil || n != 2 {
			t.Fatalf("retry: %d %v", n, err)
		}
		if s, _ := w.jobs.GetCampaignSettings("j1"); s != nil {
			t.Errorf("the settings of a job that delivered nothing were kept: %+v", s)
		}
		fail.Store(false)
		if _, err := w.jobs.RestartJob("j1"); err != nil {
			t.Fatal(err)
		}
		if s, _ := w.jobs.GetCampaignSettings("j1"); s == nil || s.FromEmail != "new@example.com" {
			t.Errorf("a restart must freeze the fixed settings: %+v", s)
		}
		w.processJob(runningJob(t, w))
		got := mails()
		if len(got) != 2 || got[0].From != "New <new@example.com>" || got[0].Subject != "OV2 two" {
			t.Errorf("mails: %+v", got)
		}
	})

	t.Run("something delivered", func(t *testing.T) {
		w, d, mails, fail := freezeWorkerFailing(t, 4)
		w.processJob(runningJob(t, w)) // 2 sent
		fail.Store(true)
		w.processJob(runningJob(t, w)) // 2 failed
		finish(t, w, "completed")
		editCampaign(t, d)

		if n, err := w.jobs.RetryFailedItems("j1"); err != nil || n != 2 {
			t.Fatalf("retry: %d %v", n, err)
		}
		fail.Store(false)
		if _, err := w.jobs.RestartJob("j1"); err != nil {
			t.Fatal(err)
		}
		w.processJob(runningJob(t, w))
		got := mails()
		if len(got) != 4 {
			t.Fatalf("sent %d", len(got))
		}
		for i, m := range got {
			checkFrozen(t, i, m)
		}
	})
}

func modelsSettings(c *models.Campaign, v []models.CampaignVariant) *models.JobCampaignSettings {
	return models.NewJobCampaignSettings(c, v)
}
