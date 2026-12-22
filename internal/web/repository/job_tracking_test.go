package repository

import (
	"sync"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

func TestFreezeJobSettingsReadsCampaignVariantsAndGlobals(t *testing.T) {
	jobs := controlFixture(t)
	mustExec(t, jobs.db, `UPDATE campaigns SET name = 'camp', from_name = 'N', reply_to = 'r@example.com', variables = '{"A":"1"}', track_opens = 1, track_clicks = 1, add_utm = 1`)
	mustExec(t, jobs.db, `UPDATE campaign_variants SET subject_override = 'Sub'`)
	mustExec(t, jobs.db, `INSERT INTO global_variables (key, value) VALUES ('Brand', 'B')`)
	s, err := jobs.FreezeJobSettings("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if s.CampaignID != "c1" || s.Name != "camp" || s.FromEmail != "a@example.com" || s.FromName != "N" || s.ReplyTo != "r@example.com" ||
		s.Variables != `{"A":"1"}` || !s.TrackOpens || !s.TrackClicks || !s.AddUTM || s.SubjectOverrides["v1"] != "Sub" ||
		s.GlobalVariables["Brand"] != "B" || s.GlobalVariables["current_year"] == "" {
		t.Errorf("settings: %+v", s)
	}
	mustExec(t, jobs.db, `UPDATE campaigns SET from_email = 'later@example.com'`)
	if s, err := jobs.FreezeJobSettings("job-1"); err != nil || s.FromEmail != "a@example.com" {
		t.Errorf("second freeze: %+v %v", s, err)
	}
}

func TestFreezeCampaignSettingsNeverReturnsNilWithoutError(t *testing.T) {
	jobs := controlFixture(t)
	// a job that does not exist: the insert fails on the foreign key, the call must say so
	if s, err := jobs.FreezeCampaignSettings("no-such-job", &models.JobCampaignSettings{}); err == nil || s != nil {
		t.Errorf("got %+v %v", s, err)
	}
}

// The settings are frozen in the transaction that sets the job running, and
// the job's open tracking follows the frozen value.
func TestLaunchStartAndRestartFreezeSettings(t *testing.T) {
	jobs := controlFixture(t)
	mustExec(t, jobs.db, `UPDATE campaigns SET track_opens = 1, from_name = 'Old'`)
	frozenName := func(id string) string {
		s, err := jobs.GetCampaignSettings(id)
		if err != nil || s == nil {
			return ""
		}
		return s.FromName
	}
	items := func() []models.SendJobItem {
		return []models.SendJobItem{{RecipientID: "r0", VariantID: "v1", ServerName: "mx1"}}
	}
	mustExec(t, jobs.db, `INSERT INTO recipients (id, list_id, email) VALUES ('r0', 'l1', 'u@example.org')`)

	// immediate launch
	now := &models.SendJob{CampaignID: "c1", RecipientListID: "l1", Servers: "[]", Strategy: "round-robin", Stats: "{}", TrackOpens: true}
	if err := jobs.LaunchJob(now, items(), 0, nil); err != nil {
		t.Fatal(err)
	}
	if frozenName(now.ID) != "Old" {
		t.Errorf("immediate launch did not freeze: %q", frozenName(now.ID))
	}

	// scheduled launch: nothing until it starts, then the campaign as it is then
	at := time.Now().Add(-time.Minute)
	sched := &models.SendJob{CampaignID: "c1", RecipientListID: "l1", Servers: "[]", Strategy: "round-robin", Stats: "{}", ScheduledAt: &at, TrackOpens: true}
	if err := jobs.LaunchJob(sched, items(), 0, nil); err != nil {
		t.Fatal(err)
	}
	if frozenName(sched.ID) != "" {
		t.Errorf("a scheduled job froze before it started")
	}
	mustExec(t, jobs.db, `UPDATE campaigns SET from_name = 'Edited', track_opens = 0`)
	mustExec(t, jobs.db, `UPDATE send_jobs SET scheduled_at = datetime('now', '-1 minute') WHERE id = ?`, sched.ID)
	if ok, err := jobs.StartDueJob(sched.ID); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	if frozenName(sched.ID) != "Edited" {
		t.Errorf("start did not freeze the edited campaign: %q", frozenName(sched.ID))
	}
	var opens bool
	if err := jobs.db.QueryRow(`SELECT track_opens FROM send_jobs WHERE id = ?`, sched.ID).Scan(&opens); err != nil || opens {
		t.Errorf("job track_opens %v %v, want false like the frozen campaign", opens, err)
	}

	// a resume keeps the frozen settings
	mustExec(t, jobs.db, `UPDATE campaigns SET from_name = 'Later'`)
	if _, err := jobs.PauseJob(now.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.ResumeJob(now.ID); err != nil {
		t.Fatal(err)
	}
	if frozenName(now.ID) != "Old" {
		t.Errorf("resume changed the frozen settings: %q", frozenName(now.ID))
	}
}

func TestFreezeCampaignSettingsIsWriteOnce(t *testing.T) {
	jobs := controlFixture(t)
	if s, err := jobs.GetCampaignSettings("job-1"); err != nil || s != nil {
		t.Fatalf("before the freeze: %v %v", s, err)
	}

	// concurrent first freezes: one wins, everybody sees the winner
	var wg sync.WaitGroup
	results := make([]*models.JobCampaignSettings, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := &models.JobCampaignSettings{CampaignID: "c1", FromEmail: string(rune('a'+i)) + "@example.com",
				SubjectOverrides: map[string]string{"v1": "s"}}
			got, err := jobs.FreezeCampaignSettings("job-1", s)
			if err != nil {
				t.Error(err)
			}
			results[i] = got
		}()
	}
	wg.Wait()
	for i, r := range results {
		if r == nil || r.FromEmail != results[0].FromEmail {
			t.Errorf("freeze %d returned %+v, first %+v", i, r, results[0])
		}
	}

	again, err := jobs.FreezeCampaignSettings("job-1", &models.JobCampaignSettings{FromEmail: "late@example.com"})
	if err != nil || again.FromEmail != results[0].FromEmail || again.SubjectOverrides["v1"] != "s" {
		t.Errorf("later freeze: %+v %v", again, err)
	}
}
