package repository

import (
	"errors"
	"sync"
	"testing"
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

func TestCancelJobOwnerLimit(t *testing.T) {
	jobs := controlFixture(t)
	jobWithStatus(t, jobs, "mine", "running", "u1", true)
	jobWithStatus(t, jobs, "theirs", "running", "u2", true)
	jobWithStatus(t, jobs, "panel", "running", "", true)
	jobWithStatus(t, jobs, "full", "running", "u1", false) // not a pilot
	for _, id := range []string{"theirs", "panel", "full", "job-1"} {
		if _, err := jobs.CancelMCPPilot(id, "u1"); !errors.Is(err, ErrJobNotOwned) {
			t.Errorf("%s: %v", id, err)
		}
		if got, _ := jobs.GetByID(id); got.Status != "running" {
			t.Errorf("%s changed: %s", id, got.Status)
		}
	}
	if _, err := jobs.CancelMCPPilot("nope", "u1"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("missing: %v", err)
	}
	if tr, err := jobs.CancelMCPPilot("mine", "u1"); err != nil || tr.From != "running" {
		t.Errorf("mine: %+v %v", tr, err)
	}
	// an own pilot in a final status reports the status
	var se *JobStatusError
	if _, err := jobs.CancelMCPPilot("mine", "u1"); !errors.As(err, &se) || se.Status != "cancelled" {
		t.Errorf("again: %v", err)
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

func TestCancelMCPPilotEmptyUserIsRefused(t *testing.T) {
	jobs := controlFixture(t)
	// a pilot with no owner must not match an empty user id
	jobWithStatus(t, jobs, "orphan", "running", "", true)
	for _, id := range []string{"orphan", "job-1", "nope"} {
		if _, err := jobs.CancelMCPPilot(id, ""); !errors.Is(err, ErrJobNotOwned) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if got, _ := jobs.GetByID("orphan"); got.Status != "running" {
		t.Errorf("orphan: %s", got.Status)
	}
}

func TestResumeRestartFinishAreGuarded(t *testing.T) {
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

	// restart: completed or failed only, completed_at cleared
	if tr, err := jobs.RestartJob("f-run"); err != nil || tr.From != "failed" {
		t.Fatalf("restart: %+v %v", tr, err)
	}
	if got, _ := jobs.GetByID("f-run"); got.Status != "running" || got.CompletedAt != nil || got.StartedAt == nil {
		t.Errorf("restarted: %+v", got)
	}
	if _, err := jobs.RestartJob("f-paused"); !errors.As(err, &se) {
		t.Errorf("restart paused: %v", err)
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
