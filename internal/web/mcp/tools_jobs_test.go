package mcp

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// insertJob stores a job straight in the database: dry says it is a pilot,
// owner the user whose MCP token launched it ("" = launched in the panel).
func insertJob(t *testing.T, d *sql.DB, id, campaignID, status, owner string, dry bool) {
	t.Helper()
	if _, err := d.Exec(`INSERT OR IGNORE INTO recipient_lists (id, name, description, source_type) VALUES ('jl', 'l', '', 'manual')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, mcp_user_id, dry_run, servers, strategy, stats) VALUES (?, ?, 'jl', ?, ?, ?, '[]', 'round-robin', '{}')`,
		id, campaignID, status, owner, dry); err != nil {
		t.Fatal(err)
	}
}

func jobStatus(t *testing.T, d *sql.DB, id string) string {
	t.Helper()
	j, err := repository.NewJobRepository(d).GetByID(id)
	if err != nil || j == nil {
		t.Fatalf("job %s: %v %v", id, j, err)
	}
	return j.Status
}

func TestToolNamesJobsGroup(t *testing.T) {
	s := &Server{}
	want := []string{"pause_job", "cancel_job"}
	got := s.ToolNames([]string{models.MCPPermJobs})
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("jobs: %v", got)
	}
	for _, n := range want {
		if slices.Contains(s.ToolNames([]string{models.MCPPermRead, models.MCPPermCampaigns, models.MCPPermSendTest, models.MCPPermPII}), n) {
			t.Errorf("%s exposed without jobs", n)
		}
	}
}

func TestJobToolsNeedPermission(t *testing.T) {
	_, cs, _ := sendTestSetup(t, nil, models.MCPPermSendTest, models.MCPPermCampaigns)
	names := listToolNames(t, cs)
	for _, n := range []string{"pause_job", "cancel_job"} {
		if slices.Contains(names, n) {
			t.Errorf("%s exposed without jobs", n)
		}
	}
}

func TestPauseAnyRunningJob(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermJobs)
	c, _ := testCampaign(t, d, "One")
	insertJob(t, d, "panel-job", c.ID, "running", "", false)
	insertJob(t, d, "other-pilot", c.ID, "running", "u2", true)

	for _, id := range []string{"panel-job", "other-pilot"} {
		var out jobControlOut
		decode(t, call(t, cs, "pause_job", map[string]any{"job_id": id}), &out)
		if out.JobID != id || out.Status != "paused" || out.PreviousStatus != "running" || out.Campaign != "Spring" || out.CampaignID != c.ID {
			t.Errorf("out: %+v", out)
		}
		if got := jobStatus(t, d, id); got != "paused" {
			t.Errorf("%s: %s", id, got)
		}
	}
	var audited bool
	for _, a := range auditRows(t, d) {
		if a.EntityType == "job" && a.Action == "pause" && a.EntityID == "panel-job" {
			audited = true
			if !strings.Contains(a.Details, `"source":"mcp"`) || !strings.Contains(a.Details, `"to":"paused"`) {
				t.Errorf("audit: %s", a.Details)
			}
		}
	}
	if !audited {
		t.Error("no audit entry")
	}
}

func TestPauseJobRefusals(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermJobs)
	c, _ := testCampaign(t, d, "One")
	for _, st := range []string{"scheduled", "paused", "completed", "cancelled", "failed"} {
		insertJob(t, d, "j-"+st, c.ID, st, "", false)
		if msg := callErr(t, cs, "pause_job", map[string]any{"job_id": "j-" + st}); !strings.Contains(msg, "the job is "+st) {
			t.Errorf("%s: %s", st, msg)
		}
		if got := jobStatus(t, d, "j-"+st); got != st {
			t.Errorf("%s changed to %s", st, got)
		}
	}
	if msg := callErr(t, cs, "pause_job", map[string]any{"job_id": "nope"}); !strings.Contains(msg, "not found") {
		t.Errorf("missing: %s", msg)
	}
	if msg := callErr(t, cs, "pause_job", map[string]any{"job_id": " "}); !strings.Contains(msg, "job_id is required") {
		t.Errorf("empty: %s", msg)
	}
}

func TestCancelOwnPilot(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermJobs)
	c, _ := testCampaign(t, d, "One")
	for i, st := range []string{"running", "paused", "scheduled"} {
		id := "own-" + st
		insertJob(t, d, id, c.ID, st, "u1", true)
		var out jobControlOut
		decode(t, call(t, cs, "cancel_job", map[string]any{"job_id": id}), &out)
		if out.JobID != id || out.Status != "cancelled" || out.PreviousStatus != st || out.Campaign != "Spring" {
			t.Errorf("%d out: %+v", i, out)
		}
		if got := jobStatus(t, d, id); got != "cancelled" {
			t.Errorf("%s: %s", id, got)
		}
	}
	// a second cancel says what the job is
	if msg := callErr(t, cs, "cancel_job", map[string]any{"job_id": "own-running"}); !strings.Contains(msg, "the job is cancelled") {
		t.Errorf("again: %s", msg)
	}
	var audited bool
	for _, a := range auditRows(t, d) {
		if a.EntityType == "job" && a.Action == "cancel" {
			audited = true
			for _, want := range []string{`"source":"mcp"`, `"from":"` + strings.TrimPrefix(a.EntityID, "own-") + `"`, `"to":"cancelled"`, `"token_id"`} {
				if !strings.Contains(a.Details, want) {
					t.Errorf("audit lacks %s: %s", want, a.Details)
				}
			}
		}
	}
	if !audited {
		t.Error("no audit entry")
	}
}

func TestCancelRefusesForeignJobs(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermJobs)
	c, _ := testCampaign(t, d, "One")
	insertJob(t, d, "panel-pilot", c.ID, "running", "", true)
	insertJob(t, d, "u2-pilot", c.ID, "running", "u2", true)
	insertJob(t, d, "panel-full", c.ID, "scheduled", "", false)
	for _, id := range []string{"panel-pilot", "u2-pilot", "panel-full"} {
		msg := callErr(t, cs, "cancel_job", map[string]any{"job_id": id})
		if !strings.Contains(msg, "pause_job") || !strings.Contains(msg, "panel") {
			t.Errorf("%s: %s", id, msg)
		}
		if got := jobStatus(t, d, id); got == "cancelled" {
			t.Errorf("%s was cancelled", id)
		}
	}
	if msg := callErr(t, cs, "cancel_job", map[string]any{"job_id": "nope"}); !strings.Contains(msg, "not found") {
		t.Errorf("missing: %s", msg)
	}
	// pause still works on the foreign job
	call(t, cs, "pause_job", map[string]any{"job_id": "u2-pilot"})
}

func TestCancelRefusesOwnNonPilotAndWritesNoAudit(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermJobs)
	c, _ := testCampaign(t, d, "One")
	insertJob(t, d, "own-full", c.ID, "running", "u1", false)
	insertJob(t, d, "foreign", c.ID, "running", "u2", true)
	for _, id := range []string{"own-full", "foreign"} {
		if msg := callErr(t, cs, "cancel_job", map[string]any{"job_id": id}); !strings.Contains(msg, "pause_job") {
			t.Errorf("%s: %s", id, msg)
		}
	}
	callErr(t, cs, "pause_job", map[string]any{"job_id": "nope"})
	for _, a := range auditRows(t, d) {
		if a.EntityType == "job" {
			t.Errorf("a refused call was audited: %+v", a)
		}
	}
	if got := jobStatus(t, d, "own-full"); got != "running" {
		t.Errorf("own-full: %s", got)
	}
}

func TestCancelPilotLaunchedThroughMCP(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermSendTest, models.MCPPermJobs)
	c, _ := testCampaign(t, d, "One")
	list := pilotList(t, d, "active", "active")
	var launched launchPilotOut
	decode(t, call(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list}), &launched)
	var out jobControlOut
	decode(t, call(t, cs, "cancel_job", map[string]any{"job_id": launched.JobID}), &out)
	if out.Status != "cancelled" || out.PreviousStatus != "running" {
		t.Errorf("out: %+v", out)
	}
}
