package repository

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

func jobWithStatus(t *testing.T, jobs *JobRepository, id, status, mcpUser string, dry bool) {
	t.Helper()
	mustExec(t, jobs.db, `INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, mcp_user_id, dry_run, servers, strategy, stats) VALUES (?, 'c1', 'l1', ?, ?, ?, '[]', 'round-robin', '{}')`,
		id, status, mcpUser, dry)
}

// controlFixture has a running job-1 on campaign c1 and list l1.
func controlFixture(t *testing.T) *JobRepository {
	t.Helper()
	db := setupTestDB(t)
	setupJobWithItems(t, db, nil)
	mustExec(t, db, `UPDATE send_jobs SET servers = '[]', strategy = 'round-robin', stats = '{}'`)
	return NewJobRepository(db)
}

func TestPauseJobOnlyRunning(t *testing.T) {
	jobs := controlFixture(t)
	for _, st := range []string{"draft", "scheduled", "paused", "completed", "failed", "cancelled"} {
		jobWithStatus(t, jobs, "j-"+st, st, "", false)
		_, err := jobs.PauseJob("j-" + st)
		var se *JobStatusError
		if !errors.As(err, &se) || se.Status != st {
			t.Errorf("%s: %v", st, err)
		}
		if got, _ := jobs.GetByID("j-" + st); got.Status != st {
			t.Errorf("%s changed to %s", st, got.Status)
		}
	}
	tr, err := jobs.PauseJob("job-1") // running
	if err != nil || tr.From != "running" || tr.To != "paused" {
		t.Fatalf("pause: %+v %v", tr, err)
	}
	got, _ := jobs.GetByID("job-1")
	if got.Status != "paused" || got.CompletedAt != nil {
		t.Errorf("stored: %+v", got)
	}
	if _, err := jobs.PauseJob("job-1"); err == nil {
		t.Error("second pause succeeded")
	}
	if _, err := jobs.PauseJob("nope"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("missing: %v", err)
	}
}

func TestCancelJobStatuses(t *testing.T) {
	jobs := controlFixture(t)
	for _, st := range []string{"running", "paused", "scheduled"} {
		jobWithStatus(t, jobs, "j-"+st, st, "", false)
		tr, err := jobs.CancelJob("j-" + st)
		if err != nil || tr.From != st || tr.To != "cancelled" {
			t.Errorf("%s: %+v %v", st, tr, err)
		}
		got, _ := jobs.GetByID("j-" + st)
		if got.Status != "cancelled" || got.CompletedAt == nil {
			t.Errorf("%s stored: %+v", st, got)
		}
	}
	for _, st := range []string{"draft", "completed", "failed", "cancelled"} {
		jobWithStatus(t, jobs, "x-"+st, st, "", false)
		_, err := jobs.CancelJob("x-" + st)
		var se *JobStatusError
		if !errors.As(err, &se) || se.Status != st {
			t.Errorf("%s: %v", st, err)
		}
	}
	if _, err := jobs.CancelJob("nope"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("missing: %v", err)
	}
}

func TestPauseAndCancelRace(t *testing.T) {
	jobs := controlFixture(t)
	// pausing a job a cancel has already taken is refused, not applied
	var wg sync.WaitGroup
	var okPause, okCancel int
	var mu sync.Mutex
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := jobs.PauseJob("job-1"); err == nil {
				mu.Lock()
				okPause++
				mu.Unlock()
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := jobs.CancelJob("job-1"); err == nil {
				mu.Lock()
				okCancel++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	got, _ := jobs.GetByID("job-1")
	if okCancel != 1 || okPause > 1 || got.Status != "cancelled" {
		t.Errorf("pause %d cancel %d status %s", okPause, okCancel, got.Status)
	}
}

func TestResumeRetryFinishAreGuarded(t *testing.T) {
	jobs := controlFixture(t)
	var se *JobStatusError

	// resume: paused only; a cancelled job is not brought back
	if _, err := jobs.ResumeJob("job-1"); !errors.As(err, &se) || se.Status != "running" {
		t.Errorf("resume running: %v", err)
	}
	if _, err := jobs.PauseJob("job-1"); err != nil {
		t.Fatal(err)
	}
	if tr, err := jobs.ResumeJob("job-1"); err != nil || tr.From != "paused" || tr.To != "running" {
		t.Fatalf("resume: %+v %v", tr, err)
	}
	if _, err := jobs.CancelJob("job-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.ResumeJob("job-1"); !errors.As(err, &se) || se.Status != "cancelled" {
		t.Errorf("resume cancelled: %v", err)
	}
	if _, err := jobs.ResumeJob("nope"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("resume missing: %v", err)
	}
	if got, _ := jobs.GetByID("job-1"); got.Status != "cancelled" {
		t.Errorf("status: %s", got.Status)
	}

	// finish: from running only
	for _, st := range []string{"paused", "cancelled"} {
		jobWithStatus(t, jobs, "f-"+st, st, "", false)
		if err := jobs.FinishJob("f-"+st, "completed"); !errors.As(err, &se) || se.Status != st {
			t.Errorf("finish %s: %v", st, err)
		}
		if got, _ := jobs.GetByID("f-" + st); got.Status != st {
			t.Errorf("finish overwrote %s with %s", st, got.Status)
		}
	}
	jobWithStatus(t, jobs, "f-run", "running", "", false)
	if err := jobs.FinishJob("f-run", "failed"); err != nil {
		t.Fatal(err)
	}
	if got, _ := jobs.GetByID("f-run"); got.Status != "failed" || got.CompletedAt == nil {
		t.Errorf("finish: %+v", got)
	}

	// retry: completed or failed only, completed_at cleared
	mustExec(t, jobs.db, `INSERT INTO recipients (id, list_id, email) VALUES ('r-retry', 'l1', 'retry@example.org')`)
	mustExec(t, jobs.db, `INSERT INTO send_job_items (id, job_id, recipient_id, variant_id, status) VALUES ('i-retry', 'f-run', 'r-retry', 'v1', 'failed')`)
	if n, err := jobs.RetryJob("f-run", false); err != nil || n != 1 {
		t.Fatalf("retry: %d %v", n, err)
	}
	if got, _ := jobs.GetByID("f-run"); got.Status != "running" || got.CompletedAt != nil || got.StartedAt == nil {
		t.Errorf("retried: %+v", got)
	}
	if _, err := jobs.RetryJob("f-paused", false); !errors.As(err, &se) {
		t.Errorf("retry paused: %v", err)
	}
}

func TestCancelledScheduledJobIsNotStarted(t *testing.T) {
	jobs := controlFixture(t)
	mustExec(t, jobs.db, `INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, scheduled_at, servers, strategy, stats)
		VALUES ('sch', 'c1', 'l1', 'scheduled', datetime('now', '-1 minute'), '[]', 'round-robin', '{}')`)
	if _, err := jobs.CancelJob("sch"); err != nil {
		t.Fatal(err)
	}
	if started, err := jobs.StartDueJob("sch"); err != nil || started {
		t.Errorf("started %v %v", started, err)
	}
	if got, _ := jobs.GetByID("sch"); got.Status != "cancelled" {
		t.Errorf("status: %s", got.Status)
	}
}

func itemStatuses(t *testing.T, jobs *JobRepository, jobID string) map[string]int {
	t.Helper()
	rows, err := jobs.db.Query(`SELECT status, COUNT(*) FROM send_job_items WHERE job_id = ? GROUP BY status`, jobID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			t.Fatal(err)
		}
		out[s] = n
	}
	return out
}

func TestRetryJobRestarts(t *testing.T) {
	db := setupTestDB(t)
	setupJobWithItems(t, db, [][2]string{{"failed", "boom"}, {"failed", "boom"}, {"sent", ""}})
	jobs := NewJobRepository(db)
	var se *JobStatusError
	if _, err := jobs.RetryJob("job-1", false); !errors.As(err, &se) || se.Status != "running" {
		t.Fatalf("running: %v", err)
	}
	mustExec(t, db, `UPDATE send_jobs SET status = 'completed' WHERE id = 'job-1'`)
	n, err := jobs.RetryJob("job-1", false)
	if err != nil || n != 2 {
		t.Fatalf("retry: %d %v", n, err)
	}
	if got := itemStatuses(t, jobs, "job-1"); got["pending"] != 2 || got["failed"] != 0 {
		t.Errorf("items: %v", got)
	}
	if st, _ := jobs.JobStatus("job-1"); st != "running" {
		t.Errorf("status: %s", st)
	}
	// nothing failed : left as it is
	mustExec(t, db, `UPDATE send_jobs SET status = 'completed' WHERE id = 'job-1'`)
	mustExec(t, db, `UPDATE send_job_items SET status = 'sent'`)
	if n, err := jobs.RetryJob("job-1", false); err != nil || n != 0 {
		t.Errorf("nothing to retry: %d %v", n, err)
	}
	if st, _ := jobs.JobStatus("job-1"); st != "completed" {
		t.Errorf("status without failures: %s", st)
	}
}

func TestPickABWinner(t *testing.T) {
	db := setupTestDB(t)
	setupJobWithItems(t, db, [][2]string{{"pending", ""}, {"pending", ""}, {"pending", ""}})
	mustExec(t, db, `UPDATE send_jobs SET servers = '[]', strategy = 'round-robin', stats = '{}'`)
	mustExec(t, db, `UPDATE send_jobs SET ab_test_percent = 40, ab_metric = 'opens', ab_manual = 1 WHERE id = 'job-1'`)
	mustExec(t, db, `UPDATE send_job_items SET status = 'held', ab_final = 1, variant_id = NULL WHERE recipient_id IN ('r1', 'r2')`)
	jobs, tr := NewJobRepository(db), NewTrackingRepository(db)

	if _, err := PickABWinner(jobs, tr, "job-1", "other"); !errors.Is(err, ErrNotInABTest) {
		t.Errorf("foreign version: %v", err)
	}
	if got := itemStatuses(t, jobs, "job-1"); got["held"] != 2 {
		t.Errorf("refusal released items: %v", got)
	}
	if j, _ := jobs.GetByID("job-1"); j.AB.Decided() {
		t.Error("refusal stored the winner")
	}
	res, err := PickABWinner(jobs, tr, "job-1", "v1")
	if err != nil || res.Released != 2 || res.VariantName != "A" {
		t.Fatalf("pick: %+v %v", res, err)
	}
	if _, err := PickABWinner(jobs, tr, "job-1", "v1"); !errors.Is(err, ErrABDecided) {
		t.Errorf("twice: %v", err)
	}
	mustExec(t, db, `UPDATE send_jobs SET status = 'completed', ab_winner_id = NULL WHERE id = 'job-1'`)
	var se *JobStatusError
	if _, err := PickABWinner(jobs, tr, "job-1", "v1"); !errors.As(err, &se) {
		t.Errorf("status: %v", err)
	}
	if _, err := PickABWinner(jobs, tr, "nope", "v1"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("missing: %v", err)
	}
}

func TestCheckABTestAndPlan(t *testing.T) {
	c := &models.Campaign{TrackOpens: true}
	ok := ABInput{Percent: 50, Metric: models.ABMetricOpens, Days: 0, Hours: 5}
	if err := CheckABTest(c, 2, ok, true); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		versions int
		ab       ABInput
		origin   bool
	}{
		"one version": {1, ok, true},
		"percent":     {2, ABInput{Percent: 96, Metric: "opens", Hours: 1}, true},
		"no origin":   {2, ok, false},
		"clicks off":  {2, ABInput{Percent: 50, Metric: "clicks", Hours: 1}, true},
		"no metric":   {2, ABInput{Percent: 50, Hours: 1}, true},
		"no wait":     {2, ABInput{Percent: 50, Metric: "opens"}, true},
		"long wait":   {2, ABInput{Percent: 50, Metric: "opens", Days: 31}, true},
	} {
		if err := CheckABTest(c, tc.versions, tc.ab, tc.origin); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := CheckABTest(c, 2, ABInput{Percent: 50, Metric: "opens", Manual: true}, true); err != nil {
		t.Errorf("manual needs no wait: %v", err)
	}
	if ab := NewABTest(ABInput{Percent: 30, Metric: "opens", Days: 1, Hours: 2}); ab.WaitMinutes != 26*60 || ab.TestPercent != 30 {
		t.Errorf("NewABTest: %+v", ab)
	}
	if ab := NewABTest(ABInput{Percent: 30, Metric: "opens", Manual: true, Hours: 2}); ab.WaitMinutes != 0 || !ab.Manual {
		t.Errorf("manual NewABTest: %+v", ab)
	}

	db := setupTestDB(t)
	setupJobWithItems(t, db, nil)
	for i := 0; i < 10; i++ {
		st := "active"
		if i == 9 {
			st = "unsubscribed"
		}
		mustExec(t, db, `INSERT INTO recipients (id, list_id, email, status) VALUES (?, 'l1', ?, ?)`, fmt.Sprintf("p%d", i), fmt.Sprintf("p%d@example.org", i), st)
	}
	variants := []models.CampaignVariant{{ID: "v1", Name: "A"}, {ID: "v2", Name: "B"}}
	plan, err := NewRecipientRepository(db).PlanLaunch(LaunchPlanSpec{
		ListID: "l1", Variants: variants, Servers: []string{"a", "b"}, Strategy: StrategyRoundRobin,
		AB: models.ABTest{TestPercent: 50, Metric: "opens"},
	})
	if err != nil || plan.Recipients != 9 || plan.Unsubscribed != 1 || len(plan.Items) != 10 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	held := 0
	for _, it := range plan.Items {
		if it.Status == models.JobItemStatusHeld {
			held++
		}
	}
	if held != 4 { // round(9 * 50%) = 5 in the test part
		t.Errorf("held: %d", held)
	}
	var abErr *ABTestError
	if _, err := NewRecipientRepository(db).PlanLaunch(LaunchPlanSpec{ListID: "l1", Limit: 2, Variants: variants, Servers: []string{"a"}, AB: models.ABTest{TestPercent: 50}}); !errors.As(err, &abErr) {
		t.Errorf("too few: %v", err)
	}
	if _, err := NewRecipientRepository(db).PlanLaunch(LaunchPlanSpec{ListID: "nolist", Variants: variants, Servers: []string{"a"}}); !errors.Is(err, ErrNoActiveRecipients) {
		t.Errorf("empty: %v", err)
	}
}

func TestReleaseABHeldChecksStatusInTransaction(t *testing.T) {
	db := setupTestDB(t)
	setupJobWithItems(t, db, [][2]string{{"pending", ""}, {"pending", ""}})
	mustExec(t, db, `UPDATE send_jobs SET servers = '[]', strategy = 'round-robin', stats = '{}'`)
	mustExec(t, db, `UPDATE send_jobs SET ab_test_percent = 40, ab_metric = 'opens', ab_manual = 1 WHERE id = 'job-1'`)
	mustExec(t, db, `UPDATE send_job_items SET status = 'held', ab_final = 1, variant_id = NULL`)
	jobs := NewJobRepository(db)
	var se *JobStatusError
	for _, st := range []string{"completed", "cancelled", "failed", "scheduled"} {
		mustExec(t, db, `UPDATE send_jobs SET status = ? WHERE id = 'job-1'`, st)
		if _, err := jobs.ReleaseABHeld("job-1", "v1"); !errors.As(err, &se) || se.Status != st {
			t.Errorf("%s: %v", st, err)
		}
	}
	if got := itemStatuses(t, jobs, "job-1"); got["held"] != 2 {
		t.Errorf("released from an inactive job: %v", got)
	}
	if j, _ := jobs.GetByID("job-1"); j.AB.Decided() {
		t.Error("winner stored for an inactive job")
	}
	mustExec(t, db, `UPDATE send_jobs SET status = 'paused' WHERE id = 'job-1'`)
	if n, err := jobs.ReleaseABHeld("job-1", "v1"); err != nil || n != 2 {
		t.Fatalf("paused: %d %v", n, err)
	}
	if _, err := jobs.ReleaseABHeld("job-1", "v1"); !errors.Is(err, ErrABDecided) {
		t.Errorf("twice: %v", err)
	}
	if _, err := jobs.ReleaseABHeld("nope", "v1"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("missing: %v", err)
	}
}

func TestRescheduleDropsFrozenLaunch(t *testing.T) {
	jobs, c, list := launchFixture(t)
	job := &models.SendJob{CampaignID: c.ID, RecipientListID: list, Servers: "[]", Strategy: "round-robin"}
	at := time.Now().Add(time.Hour)
	job.ScheduledAt = &at
	snap := &models.JobVariantSnapshot{VariantID: "v1", VariantName: "A", HTML: "x"}
	src := &models.JobVariantTemplate{VariantID: "v1", TemplateID: "t1", HTML: "x"}
	mustExec(t, jobs.db, `INSERT INTO templates (id, name, subject) VALUES ('t1', 'tpl', 's')`)
	mustExec(t, jobs.db, `INSERT INTO campaign_variants (id, campaign_id, name, template_id) VALUES ('v1', ?, 'A', 't1')`, c.ID)
	err := jobs.LaunchJobFrozen(job, []models.SendJobItem{{RecipientID: "r1", VariantID: "v1", ServerName: "mx1"}}, 0, nil,
		&LaunchFreeze{Templates: []FrozenTemplate{{Snapshot: snap, Source: src}}})
	if err != nil || job.Status != "scheduled" {
		t.Fatalf("launch: %v %s", err, job.Status)
	}
	if s, _ := jobs.GetCampaignSettings(job.ID); s == nil {
		t.Fatal("settings not frozen at launch")
	}
	if f, _ := jobs.GetVariantTemplates(job.ID); len(f) != 1 {
		t.Fatalf("templates not frozen: %v", f)
	}
	items := []models.SendJobItem{{JobID: job.ID, RecipientID: "r1", VariantID: "v1", ServerName: "mx1"}}
	if err := jobs.RescheduleJob(job.ID, list, "", "[]", "round-robin", &at, true, models.ABTest{}, items, 0); err != nil {
		t.Fatal(err)
	}
	if s, _ := jobs.GetCampaignSettings(job.ID); s != nil {
		t.Error("settings kept after a reschedule")
	}
	if f, _ := jobs.GetVariantTemplates(job.ID); len(f) != 0 {
		t.Errorf("templates kept after a reschedule: %v", f)
	}
}
