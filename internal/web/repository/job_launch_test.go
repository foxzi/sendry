package repository

import (
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

func launchFixture(t *testing.T) (*JobRepository, *models.Campaign, string) {
	t.Helper()
	db := setupTestDB(t)
	c := &models.Campaign{Name: "c", FromEmail: "a@example.com"}
	if err := NewCampaignRepository(db).Create(c); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO recipient_lists (id, name, description, source_type) VALUES ('l1', 'l', '', 'manual')`,
		`INSERT INTO recipients (id, list_id, email) VALUES ('r1', 'l1', 'a@example.org')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return NewJobRepository(db), c, "l1"
}

func TestLaunchJobFailureLeavesNothing(t *testing.T) {
	jobs, c, list := launchFixture(t)
	job := &models.SendJob{CampaignID: c.ID, RecipientListID: list, DryRun: true, DryRunLimit: 5, MCPUserID: "u1", Servers: "[]"}
	// an item of a recipient that does not exist breaks the insert
	err := jobs.LaunchJob(job, []models.SendJobItem{{RecipientID: "nobody", ServerName: "mx1"}}, 0, &LaunchGuard{MCPPilotsPerUser: 1, MCPPilotWindow: time.Hour})
	if err == nil {
		t.Fatal("expected an error")
	}
	var n int
	if err := jobs.db.QueryRow(`SELECT COUNT(*) FROM send_jobs`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("jobs left: %d %v", n, err)
	}
	// the failed launch spent no quota (the limit is 1)
	job = &models.SendJob{CampaignID: c.ID, RecipientListID: list, DryRun: true, DryRunLimit: 5, MCPUserID: "u1", Servers: "[]"}
	if err := jobs.LaunchJob(job, []models.SendJobItem{{RecipientID: "r1", ServerName: "mx1"}}, 0, &LaunchGuard{MCPPilotsPerUser: 1, MCPPilotWindow: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if job.Status != "running" {
		t.Errorf("status: %s", job.Status)
	}
	got, _ := jobs.GetByID(job.ID)
	if got == nil || got.Status != "running" || got.StartedAt == nil {
		t.Errorf("stored: %+v", got)
	}
}

func TestLaunchJobGuardReasons(t *testing.T) {
	jobs, c, list := launchFixture(t)
	mk := func() *models.SendJob {
		return &models.SendJob{CampaignID: c.ID, RecipientListID: list, DryRun: true, DryRunLimit: 5, MCPUserID: "u1", Servers: "[]"}
	}
	items := []models.SendJobItem{{RecipientID: "r1", ServerName: "mx1"}}
	if err := jobs.LaunchJob(mk(), items, 0, nil); err != nil {
		t.Fatal(err)
	}
	reason := func(g *LaunchGuard) LaunchReason {
		err := jobs.LaunchJob(mk(), []models.SendJobItem{{RecipientID: "r1", ServerName: "mx1"}}, 0, g)
		if err == nil {
			return 0
		}
		ref, ok := err.(*LaunchRefused)
		if !ok {
			t.Fatalf("error: %v", err)
		}
		return ref.Reason
	}
	if r := reason(&LaunchGuard{OneAtATime: true}); r != LaunchUnfinished {
		t.Errorf("unfinished: %d", r)
	}
	if r := reason(&LaunchGuard{PilotListCooldown: time.Hour}); r != LaunchListRecentPilot {
		t.Errorf("cooldown: %d", r)
	}
	if r := reason(&LaunchGuard{MCPPilotsPerUser: 1, MCPPilotWindow: time.Hour}); r != LaunchPilotQuota {
		t.Errorf("quota: %d", r)
	}
	if r := reason(&LaunchGuard{MCPPilotsPerUser: 2, MCPPilotWindow: time.Hour}); r != 0 {
		t.Errorf("under the quota: %d", r)
	}
	if _, err := jobs.db.Exec(`INSERT INTO audit_log (user_id, user_email, action, entity_type, entity_id, details) VALUES ('u1', 'x', 'recipients_add', 'recipient_list', 'l1', '{"source":"mcp"}')`); err != nil {
		t.Fatal(err)
	}
	if r := reason(&LaunchGuard{ListNotFromMCP: true}); r != LaunchListFromMCP {
		t.Errorf("from MCP: %d", r)
	}
}
