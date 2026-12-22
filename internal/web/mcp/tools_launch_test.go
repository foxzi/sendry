package mcp

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

var launchToolNames = []string{"preview_launch", "launch_campaign", "resume_job", "retry_failed", "send_ab_winner"}

// launchSetup has two MTA servers, a public URL (tracking can be on) and a
// token with the launch group.
func launchSetup(t *testing.T, perms ...string) (*sql.DB, *sdk.ClientSession) {
	t.Helper()
	d, cs, _ := sendTestSetup(t, func(s *Server) { s.WithPublicURL(testOrigin) }, append([]string{models.MCPPermLaunch}, perms...)...)
	return d, cs
}

// trackedCampaign is a campaign with two versions and tracking on.
func trackedCampaign(t *testing.T, d *sql.DB, subjects ...string) *models.Campaign {
	t.Helper()
	c, _ := testCampaign(t, d, subjects...)
	if _, err := d.Exec(`UPDATE campaigns SET track_opens = 1, track_clicks = 1 WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	return c
}

func count(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func jobCount(t *testing.T, d *sql.DB) int { return count(t, d, `SELECT COUNT(*) FROM send_jobs`) }

func TestToolNamesLaunchGroup(t *testing.T) {
	s := &Server{}
	got := s.ToolNames([]string{models.MCPPermLaunch})
	want := slices.Clone(launchToolNames)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("launch: %v", got)
	}
	if def, _ := models.MCPPermissionDefByKey(models.MCPPermLaunch); def.Always || def.MinRole != models.RoleUser {
		t.Errorf("definition: %+v", def)
	}
	for _, n := range launchToolNames {
		if slices.Contains(s.ToolNames([]string{models.MCPPermRead, models.MCPPermSendTest, models.MCPPermJobs, models.MCPPermCampaigns, models.MCPPermPII}), n) {
			t.Errorf("%s exposed without launch", n)
		}
	}
}

func TestLaunchToolsNeedPermission(t *testing.T) {
	_, cs, _ := sendTestSetup(t, nil, models.MCPPermSendTest, models.MCPPermJobs)
	names := listToolNames(t, cs)
	for _, n := range launchToolNames {
		if slices.Contains(names, n) {
			t.Errorf("%s exposed without launch", n)
		}
	}
	_, cs = launchSetup(t)
	names = listToolNames(t, cs)
	for _, n := range launchToolNames {
		if !slices.Contains(names, n) {
			t.Errorf("%s missing with launch", n)
		}
	}
}

func TestLaunchToolAnnotations(t *testing.T) {
	_, cs := launchSetup(t)
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range res.Tools {
		switch tl.Name {
		case "preview_launch":
			if !tl.Annotations.ReadOnlyHint {
				t.Error("preview is not read-only")
			}
		case "launch_campaign", "resume_job", "retry_failed", "send_ab_winner":
			if tl.Annotations.DestructiveHint == nil || !*tl.Annotations.DestructiveHint {
				t.Errorf("%s is not annotated destructive", tl.Name)
			}
		}
	}
}

func TestPreviewLaunchCountsAndNoSideEffects(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "Hello {{Promo}}", "Other subject")
	list := pilotList(t, d, "active", "active", "unsubscribed", "active", "bounced", "active", "active")

	var out previewLaunchOut
	decode(t, call(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": list}), &out)
	if out.ExpectedRecipients != 5 || out.SkippedUnsubscribed != 1 || !out.CanLaunch || len(out.Blockers) != 0 || !out.ListAccepted {
		t.Fatalf("out: %+v", out)
	}
	if out.Campaign != "Spring" || out.FromEmail != "news@example.com" || out.FromName != "News" || out.ReplyTo != "reply@example.com" ||
		!out.TrackOpens || !out.TrackClicks || out.Start != "now" || out.Strategy != "round-robin" || !slices.Equal(out.Servers, []string{"mx1", "mx2"}) {
		t.Errorf("out: %+v", out)
	}
	if len(out.Versions) != 2 || out.Versions[0].Subject != "Hello {{Promo}}" || out.Versions[1].Subject != "Other subject" || out.Versions[0].Recipients+out.Versions[1].Recipients != 5 {
		t.Errorf("versions: %+v", out.Versions)
	}
	if out.LastPilot != nil || len(out.Warnings) == 0 || !strings.Contains(strings.Join(out.Warnings, " "), "no pilot") {
		t.Errorf("pilot warning: %+v", out)
	}
	for _, want := range []string{"5 active recipients", "1 unsubscribed", "mx1, mx2", "Start: now", "Hello {{Promo}}"} {
		if !strings.Contains(out.Summary, want) {
			t.Errorf("summary lacks %q:\n%s", want, out.Summary)
		}
	}
	if strings.Contains(out.Summary, "@example.org") {
		t.Errorf("summary shows addresses:\n%s", out.Summary)
	}
	if jobCount(t, d) != 0 || count(t, d, `SELECT COUNT(*) FROM send_job_items`) != 0 {
		t.Error("the preview stored a job")
	}
}

func TestPreviewLaunchABSplit(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	list := pilotList(t, d, "active", "active", "active", "active", "active", "active", "active", "active", "active", "active")
	var out previewLaunchOut
	decode(t, call(t, cs, "preview_launch", map[string]any{
		"campaign_id": c.ID, "list_id": list, "ab_test": map[string]any{"percent": 40, "metric": "opens", "wait_hours": 26},
	}), &out)
	if out.AB == nil || out.AB.TestPercent != 40 || out.AB.TestRecipient != 4 || out.AB.HeldRecipient != 6 || out.AB.Manual || out.AB.WaitHours != 26 || out.AB.Metric != "opens" {
		t.Fatalf("ab: %+v", out.AB)
	}
	if out.Versions[0].Recipients != 2 || out.Versions[1].Recipients != 2 || out.ExpectedRecipients != 10 {
		t.Errorf("versions: %+v", out)
	}
	if !strings.Contains(out.Summary, "A/B test by opens") {
		t.Errorf("summary: %s", out.Summary)
	}
	for _, bad := range []map[string]any{
		{"percent": 1, "metric": "opens"}, {"percent": 99, "metric": "opens"}, {"metric": "nope"}, {"metric": ""},
		{"metric": "opens", "wait_hours": 721}, {"metric": "opens", "wait_hours": -1},
	} {
		if msg := callErr(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": list, "ab_test": bad}); !strings.Contains(msg, "ab_test") {
			t.Errorf("%v: %s", bad, msg)
		}
	}
	// untracked metric, one version
	if _, err := d.Exec(`UPDATE campaigns SET track_clicks = 0 WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	if msg := callErr(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": list, "ab_test": map[string]any{"metric": "clicks"}}); !strings.Contains(msg, "Clicks are not tracked") {
		t.Errorf("clicks: %s", msg)
	}
	single := trackedCampaign(t, d, "Only")
	if msg := callErr(t, cs, "preview_launch", map[string]any{"campaign_id": single.ID, "list_id": list, "ab_test": map[string]any{"metric": "opens"}}); !strings.Contains(msg, "at least two versions") {
		t.Errorf("one version: %s", msg)
	}
	// too few recipients for a test is a blocker, not an error
	tiny := pilotListID(t, d, "tiny", "active", "active")
	decode(t, call(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": tiny, "ab_test": map[string]any{"metric": "opens"}}), &out)
	if out.CanLaunch || len(out.Blockers) != 1 || !strings.Contains(out.Blockers[0], "Too few recipients") {
		t.Errorf("tiny: %+v", out)
	}
}

func TestPreviewLaunchBlockersAndPilot(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "Hi")
	list := pilotList(t, d, "active", "active")
	if _, err := d.Exec(`UPDATE recipient_lists SET mcp_changed_at = ? WHERE id = ?`, time.Now(), list); err != nil {
		t.Fatal(err)
	}
	insertJob(t, d, "run1", c.ID, "running", "", false)
	var out previewLaunchOut
	decode(t, call(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": list}), &out)
	if out.CanLaunch || out.ListAccepted || len(out.Blockers) != 2 || out.UnfinishedJob != "run1" {
		t.Fatalf("out: %+v", out)
	}
	if !strings.Contains(out.Summary, "BLOCKED") || !strings.Contains(out.Summary, "NOT accepted") {
		t.Errorf("summary: %s", out.Summary)
	}
	// a pilot shows, and no warning about missing one
	if _, err := d.Exec(`UPDATE send_jobs SET status = 'completed' WHERE id = 'run1'`); err != nil {
		t.Fatal(err)
	}
	insertJob(t, d, "pil1", c.ID, "completed", "u1", true)
	for _, q := range []string{
		`INSERT INTO recipients (id, list_id, email) VALUES ('pr1', 'jl', 'p1@example.org')`,
		`INSERT INTO recipients (id, list_id, email) VALUES ('pr2', 'jl', 'p2@example.org')`,
		`INSERT INTO send_job_items (id, job_id, recipient_id, status) VALUES ('pi1', 'pil1', 'pr1', 'sent')`,
		`INSERT INTO send_job_items (id, job_id, recipient_id, status) VALUES ('pi2', 'pil1', 'pr2', 'failed')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	out = previewLaunchOut{}
	decode(t, call(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": list}), &out)
	if out.LastPilot == nil || out.LastPilot.JobID != "pil1" || out.LastPilot.Sent != 1 || out.LastPilot.Failed != 1 || out.UnfinishedJob != "" {
		t.Fatalf("pilot: %+v", out.LastPilot)
	}
	if w := strings.Join(out.Warnings, " "); strings.Contains(w, "no pilot") || !strings.Contains(w, "1 failed") {
		t.Errorf("warnings: %v", out.Warnings)
	}
	// no recipients at all
	empty := pilotListID(t, d, "empty", "unsubscribed")
	decode(t, call(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": empty}), &out)
	if out.CanLaunch || out.ExpectedRecipients != 0 {
		t.Errorf("empty: %+v", out)
	}
}

func TestPreviewLaunchInputChecks(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "Hi")
	list := pilotList(t, d, "active")
	soon := time.Now().Add(-time.Hour).Format(time.RFC3339)
	for name, args := range map[string]map[string]any{
		"server":   {"servers": []string{"nope"}},
		"strategy": {"strategy": "fastest"},
		"past":     {"scheduled_at": soon},
		"format":   {"scheduled_at": "2026-12-25 09:00"},
		"campaign": {"campaign_id": "nope"},
		"list":     {"list_id": "nope"},
	} {
		a := map[string]any{"campaign_id": c.ID, "list_id": list}
		for k, v := range args {
			a[k] = v
		}
		if msg := callErr(t, cs, "preview_launch", a); msg == "" {
			t.Errorf("%s accepted", name)
		}
	}
}

// launchArgs are the arguments of launch_campaign with the digest of a preview
// of the same inputs, taken now (a preview that is refused gives a dummy one).
func launchArgs(t *testing.T, cs *sdk.ClientSession, c *models.Campaign, list string, expected int, extra map[string]any) map[string]any {
	t.Helper()
	a := map[string]any{"campaign_id": c.ID, "list_id": list, "expected_recipients": expected}
	for k, v := range extra {
		a[k] = v
	}
	if _, ok := a["summary_digest"]; ok {
		return a
	}
	a["summary_digest"] = "unavailable"
	pa := map[string]any{}
	for k, v := range a {
		if k != "expected_recipients" && k != "summary_digest" {
			pa[k] = v
		}
	}
	if res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "preview_launch", Arguments: pa}); err == nil && !res.IsError {
		var out previewLaunchOut
		decode(t, call(t, cs, "preview_launch", pa), &out)
		a["summary_digest"] = out.SummaryDigest
	}
	return a
}

func TestLaunchCampaignSuccess(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	list := pilotList(t, d, "active", "active", "unsubscribed", "active", "bounced", "active")

	var out launchCampaignOut
	decode(t, call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 4, map[string]any{"servers": []string{"mx2"}})), &out)
	if out.JobID == "" || out.Status != "running" || out.Recipients != 4 || out.SkippedUnsubscribed != 1 || !slices.Equal(out.Servers, []string{"mx2"}) {
		t.Fatalf("out: %+v", out)
	}
	job, err := repository.NewJobRepository(d).GetByID(out.JobID)
	if err != nil || job == nil {
		t.Fatalf("job: %v %v", job, err)
	}
	if job.DryRun || job.Status != "running" || job.ScheduledAt != nil || job.AB.Enabled() || job.Strategy != "round-robin" || job.SkippedUnsubscribed != 1 {
		t.Errorf("job: %+v", job)
	}
	var owner string
	var opens bool
	if err := d.QueryRow(`SELECT COALESCE(mcp_user_id, ''), track_opens FROM send_jobs WHERE id = ?`, out.JobID).Scan(&owner, &opens); err != nil || owner != "u1" || !opens {
		t.Errorf("mcp user: %q opens %v %v", owner, opens, err)
	}
	st, err := repository.NewJobRepository(d).GetStats(out.JobID)
	if err != nil || st.Pending != 4 || st.Skipped != 1 || st.Total != 5 || st.Held != 0 {
		t.Errorf("stats: %+v %v", st, err)
	}
	if n := count(t, d, `SELECT COUNT(DISTINCT variant_id) FROM send_job_items WHERE job_id = ? AND status = 'pending'`, out.JobID); n != 2 {
		t.Errorf("versions used: %d", n)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE job_id = ? AND server_name != 'mx2'`, out.JobID); n != 0 {
		t.Errorf("items on other servers: %d", n)
	}
	var found bool
	for _, a := range auditRows(t, d) {
		if a.Action == "send" && a.EntityType == "campaign" {
			found = true
			if a.EntityID != c.ID || !strings.Contains(a.Details, out.JobID) || !strings.Contains(a.Details, `"pilot":false`) || !strings.Contains(a.Details, `"source":"mcp"`) ||
				!strings.Contains(a.Details, `"recipients":4`) || !strings.Contains(a.Details, `"list_id":"`+list+`"`) || !strings.Contains(a.Details, `"servers":["mx2"]`) || strings.Contains(a.Details, "@") {
				t.Errorf("audit: %s", a.Details)
			}
		}
	}
	if !found {
		t.Error("no audit entry")
	}
}

func TestLaunchCampaignScheduled(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	list := pilotList(t, d, "active", "active")
	at := time.Now().Add(48 * time.Hour).In(time.FixedZone("x", 3*3600)).Format(time.RFC3339)
	var out launchCampaignOut
	decode(t, call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 2, map[string]any{"scheduled_at": at})), &out)
	if out.Status != "scheduled" || out.ScheduledAt == "" {
		t.Fatalf("out: %+v", out)
	}
	job, _ := repository.NewJobRepository(d).GetByID(out.JobID)
	if job.Status != "scheduled" || job.ScheduledAt == nil || job.ScheduledAt.Before(time.Now().Add(47*time.Hour)) {
		t.Errorf("job: %+v", job)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE job_id = ?`, out.JobID); n != 2 {
		t.Errorf("items: %d", n)
	}
	// a time in the past is refused
	if msg := callErr(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 2, map[string]any{"scheduled_at": time.Now().Add(-time.Hour).Format(time.RFC3339)})); !strings.Contains(msg, "future") {
		t.Errorf("past: %s", msg)
	}
}

func TestLaunchCampaignCountMismatchStoresNothing(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	list := pilotList(t, d, "active", "active", "active")
	for _, expected := range []int{2, 4, 100} {
		msg := callErr(t, cs, "launch_campaign", launchArgs(t, cs, c, list, expected, nil))
		if !strings.Contains(msg, "3 active recipients") || !strings.Contains(msg, "preview_launch") || !strings.Contains(msg, "explicit yes") {
			t.Errorf("expected %d: %s", expected, msg)
		}
	}
	for _, expected := range []int{0, -1} {
		if msg := callErr(t, cs, "launch_campaign", launchArgs(t, cs, c, list, expected, nil)); !strings.Contains(msg, "expected_recipients") {
			t.Errorf("expected %d: %s", expected, msg)
		}
	}
	if jobCount(t, d) != 0 || count(t, d, `SELECT COUNT(*) FROM send_job_items`) != 0 {
		t.Error("a refused launch stored something")
	}
	for _, a := range auditRows(t, d) {
		if a.Action == "send" {
			t.Errorf("audit entry for a refused launch: %+v", a)
		}
	}
	// the right number goes through
	call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 3, nil))
	if jobCount(t, d) != 1 {
		t.Error("launch did not store a job")
	}
}

func TestLaunchCampaignRefusals(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	list := pilotList(t, d, "active", "active")

	// a list changed through MCP and not reviewed
	if _, err := d.Exec(`UPDATE recipient_lists SET mcp_changed_at = ? WHERE id = ?`, time.Now(), list); err != nil {
		t.Fatal(err)
	}
	if msg := callErr(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 2, nil)); !strings.Contains(msg, "Mark as reviewed") {
		t.Errorf("unreviewed: %s", msg)
	}
	// a person reviews it: accepted
	if _, err := d.Exec(`UPDATE recipient_lists SET reviewed_at = ? WHERE id = ?`, time.Now().Add(time.Second), list); err != nil {
		t.Fatal(err)
	}
	if jobCount(t, d) != 0 {
		t.Fatal("a refused launch stored a job")
	}
	// another unfinished launch of the campaign
	for _, st := range []string{"scheduled", "running", "paused"} {
		insertJob(t, d, "u-"+st, c.ID, st, "", false)
		if msg := callErr(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 2, nil)); !strings.Contains(msg, "already has a launch that is "+st) {
			t.Errorf("%s: %s", st, msg)
		}
		if _, err := d.Exec(`UPDATE send_jobs SET status = 'completed' WHERE id = ?`, "u-"+st); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, d, `SELECT COUNT(*) FROM send_job_items`); n != 0 {
		t.Errorf("items stored: %d", n)
	}
	// nobody to send to
	empty := pilotListID(t, d, "empty", "bounced")
	if msg := callErr(t, cs, "launch_campaign", launchArgs(t, cs, c, empty, 1, nil)); !strings.Contains(msg, "no active recipients") {
		t.Errorf("empty: %s", msg)
	}
	// finally it goes
	call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 2, nil))
}

func TestLaunchCampaignABBuildsTestAndHeldItems(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	ids := make([]string, 20)
	for i := range ids {
		ids[i] = "active"
	}
	list := pilotList(t, d, ids...)
	var out launchCampaignOut
	decode(t, call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 20, map[string]any{
		"ab_test": map[string]any{"percent": 30, "metric": "clicks", "manual": true},
	})), &out)
	job, _ := repository.NewJobRepository(d).GetByID(out.JobID)
	if !job.AB.Enabled() || job.AB.TestPercent != 30 || job.AB.Metric != "clicks" || !job.AB.Manual || job.AB.WaitMinutes != 0 {
		t.Fatalf("ab: %+v", job.AB)
	}
	st, _ := repository.NewJobRepository(d).GetStats(out.JobID)
	if st.Pending != 6 || st.Held != 14 || st.Total != 20 {
		t.Errorf("stats: %+v", st)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE job_id = ? AND status = 'held' AND ab_final = 1 AND COALESCE(variant_id, '') = ''`, out.JobID); n != 14 {
		t.Errorf("held items: %d", n)
	}
	if n := count(t, d, `SELECT COUNT(DISTINCT variant_id) FROM send_job_items WHERE job_id = ? AND status = 'pending'`, out.JobID); n != 2 {
		t.Errorf("versions in the test part: %d", n)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE job_id = ? AND status = 'pending' AND variant_id = (SELECT id FROM campaign_variants WHERE campaign_id = ? AND name = 'A')`, out.JobID, c.ID); n != 3 {
		t.Errorf("version A in the test part: %d", n)
	}
	var audit string
	for _, a := range auditRows(t, d) {
		if a.Action == "send" {
			audit = a.Details
		}
	}
	if !strings.Contains(audit, `"ab":{`) || !strings.Contains(audit, `"metric":"clicks"`) {
		t.Errorf("audit: %s", audit)
	}
}

func TestLaunchCampaignInvalidABRefused(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	list := pilotList(t, d, "active", "active", "active", "active")
	for _, ab := range []map[string]any{{"metric": "opens", "percent": 2}, {"metric": "bogus"}, {"metric": "opens", "wait_hours": 9999}} {
		if msg := callErr(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 4, map[string]any{"ab_test": ab})); !strings.Contains(msg, "ab_test") {
			t.Errorf("%v: %s", ab, msg)
		}
	}
	two := pilotListID(t, d, "two", "active", "active")
	if msg := callErr(t, cs, "launch_campaign", launchArgs(t, cs, c, two, 2, map[string]any{"ab_test": map[string]any{"metric": "opens"}})); !strings.Contains(msg, "Too few recipients") {
		t.Errorf("too few: %s", msg)
	}
	if jobCount(t, d) != 0 {
		t.Error("a refused launch stored a job")
	}
}

func TestLaunchCampaignOneAtATimeUnderConcurrency(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	list := pilotList(t, d, "active", "active")
	done := make(chan bool, 4)
	args := launchArgs(t, cs, c, list, 2, nil)
	for i := 0; i < 4; i++ {
		go func() {
			res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "launch_campaign", Arguments: args})
			done <- err == nil && !res.IsError
		}()
	}
	ok := 0
	for i := 0; i < 4; i++ {
		if <-done {
			ok++
		}
	}
	if ok != 1 || jobCount(t, d) != 1 {
		t.Errorf("launches: %d, jobs: %d", ok, jobCount(t, d))
	}
}

// launched makes a launched job of n active recipients and returns its id.
func launched(t *testing.T, d *sql.DB, cs *sdk.ClientSession, c *models.Campaign, n int, extra map[string]any) string {
	t.Helper()
	statuses := make([]string, n)
	for i := range statuses {
		statuses[i] = "active"
	}
	list := pilotListID(t, d, "lst"+time.Now().Format("150405.000000000"), statuses...)
	var out launchCampaignOut
	decode(t, call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, n, extra)), &out)
	return out.JobID
}

func setJob(t *testing.T, d *sql.DB, id, status string) {
	t.Helper()
	if _, err := d.Exec(`UPDATE send_jobs SET status = ? WHERE id = ?`, status, id); err != nil {
		t.Fatal(err)
	}
}

func TestResumeJob(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	id := launched(t, d, cs, c, 4, nil)
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'sent' WHERE id IN (SELECT id FROM send_job_items WHERE job_id = ? LIMIT 1)`, id); err != nil {
		t.Fatal(err)
	}

	// running: refused, status unchanged
	if msg := callErr(t, cs, "resume_job", map[string]any{"job_id": id, "expected_remaining": 3}); !strings.Contains(msg, "job is running") || !strings.Contains(msg, "paused") {
		t.Errorf("running: %s", msg)
	}
	setJob(t, d, id, "paused")
	// the count is not the shown one: still paused
	msg := callErr(t, cs, "resume_job", map[string]any{"job_id": id, "expected_remaining": 4})
	if !strings.Contains(msg, "3 emails left to send") || !strings.Contains(msg, "get_job") {
		t.Errorf("mismatch: %s", msg)
	}
	if jobStatus(t, d, id) != "paused" {
		t.Error("a refused resume changed the status")
	}
	var out jobActionOut
	decode(t, call(t, cs, "resume_job", map[string]any{"job_id": id, "expected_remaining": 3}), &out)
	if out.Status != "running" || out.JobID != id || jobStatus(t, d, id) != "running" {
		t.Errorf("out: %+v", out)
	}
	var audited bool
	for _, a := range auditRows(t, d) {
		if a.Action == "resume" && a.EntityID == id && strings.Contains(a.Details, `"source":"mcp"`) {
			audited = true
		}
	}
	if !audited {
		t.Error("no audit entry")
	}
	// a scheduled job is not resumed, nor a missing one
	setJob(t, d, id, "scheduled")
	if msg := callErr(t, cs, "resume_job", map[string]any{"job_id": id, "expected_remaining": 3}); !strings.Contains(msg, "scheduled") {
		t.Errorf("scheduled: %s", msg)
	}
	if msg := callErr(t, cs, "resume_job", map[string]any{"job_id": "nope", "expected_remaining": 0}); !strings.Contains(msg, "not found") {
		t.Errorf("missing: %s", msg)
	}
}

func TestRetryFailed(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	id := launched(t, d, cs, c, 5, nil)
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'failed', error = 'boom' WHERE id IN (SELECT id FROM send_job_items WHERE job_id = ? LIMIT 2)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'sent' WHERE job_id = ? AND status = 'pending'`, id); err != nil {
		t.Fatal(err)
	}
	// still running: refused
	if msg := callErr(t, cs, "retry_failed", map[string]any{"job_id": id, "expected_failed": 2}); !strings.Contains(msg, "job is running") {
		t.Errorf("running: %s", msg)
	}
	setJob(t, d, id, "completed")
	msg := callErr(t, cs, "retry_failed", map[string]any{"job_id": id, "expected_failed": 3})
	if !strings.Contains(msg, "2 failed emails") || !strings.Contains(msg, "get_job") {
		t.Errorf("mismatch: %s", msg)
	}
	if st, _ := repository.NewJobRepository(d).GetStats(id); st.Failed != 2 || st.Pending != 0 || jobStatus(t, d, id) != "completed" {
		t.Errorf("a refused retry changed the job: %+v", st)
	}
	if msg := callErr(t, cs, "retry_failed", map[string]any{"job_id": id, "expected_failed": 0}); !strings.Contains(msg, "expected_failed") {
		t.Errorf("zero: %s", msg)
	}
	var out jobActionOut
	decode(t, call(t, cs, "retry_failed", map[string]any{"job_id": id, "expected_failed": 2}), &out)
	if out.Status != "running" || out.Emails != 2 {
		t.Errorf("out: %+v", out)
	}
	if st, _ := repository.NewJobRepository(d).GetStats(id); st.Failed != 0 || st.Pending != 2 || st.Sent != 3 {
		t.Errorf("stats: %+v", st)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE job_id = ? AND status = 'pending' AND error IS NOT NULL AND error != ''`, id); n != 0 {
		t.Errorf("errors kept: %d", n)
	}
	// nothing failed any more
	setJob(t, d, id, "completed")
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'sent' WHERE job_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if msg := callErr(t, cs, "retry_failed", map[string]any{"job_id": id, "expected_failed": 2}); !strings.Contains(msg, "0 failed emails") {
		t.Errorf("no failed: %s", msg)
	}
	if jobStatus(t, d, id) != "completed" {
		t.Error("status changed")
	}
}

func TestSendABWinner(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	id := launched(t, d, cs, c, 10, map[string]any{"ab_test": map[string]any{"percent": 40, "metric": "opens", "manual": true}})

	var job getJobOut
	decode(t, call(t, cs, "get_job", map[string]any{"job_id": id}), &job)
	if job.Delivery.Held != 6 || job.Delivery.Pending != 4 || job.AB == nil || job.AB.Held != 6 || len(job.AB.Variants) != 2 {
		t.Fatalf("get_job: %+v %+v", job.Delivery, job.AB)
	}
	v := job.AB.Variants[1]
	if v.VariantID == "" || v.Template == "" || v.Name != "B" || v.Stats.Sent != 0 {
		t.Errorf("variant: %+v", v)
	}

	// wrong state, wrong version, wrong count: nothing changes
	if msg := callErr(t, cs, "send_ab_winner", map[string]any{"job_id": id, "variant_id": "nope", "expected_held": 6}); !strings.Contains(msg, "not one of the versions") {
		t.Errorf("version: %s", msg)
	}
	msg := callErr(t, cs, "send_ab_winner", map[string]any{"job_id": id, "variant_id": v.VariantID, "expected_held": 5})
	if !strings.Contains(msg, "6 emails waiting") || !strings.Contains(msg, "get_job") {
		t.Errorf("mismatch: %s", msg)
	}
	setJob(t, d, id, "cancelled")
	if msg := callErr(t, cs, "send_ab_winner", map[string]any{"job_id": id, "variant_id": v.VariantID, "expected_held": 6}); !strings.Contains(msg, "job is cancelled") {
		t.Errorf("status: %s", msg)
	}
	setJob(t, d, id, "running")
	if st, _ := repository.NewJobRepository(d).GetStats(id); st.Held != 6 {
		t.Fatalf("refusals released items: %+v", st)
	}
	var out jobActionOut
	decode(t, call(t, cs, "send_ab_winner", map[string]any{"job_id": id, "variant_id": v.VariantID, "expected_held": 6}), &out)
	if out.Emails != 6 || out.Status != "running" {
		t.Errorf("out: %+v", out)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM send_job_items WHERE job_id = ? AND status = 'pending' AND variant_id = ? AND ab_final = 1`, id, v.VariantID); n != 6 {
		t.Errorf("released: %d", n)
	}
	// twice: already sent
	if msg := callErr(t, cs, "send_ab_winner", map[string]any{"job_id": id, "variant_id": v.VariantID, "expected_held": 0}); !strings.Contains(msg, "already been sent") {
		t.Errorf("twice: %s", msg)
	}
	decode(t, call(t, cs, "get_job", map[string]any{"job_id": id}), &job)
	if job.AB.WinnerID != v.VariantID || !job.AB.Variants[1].Winner {
		t.Errorf("get_job after: %+v", job.AB)
	}
	// a job without a test
	plain := launched(t, d, cs, trackedCampaign(t, d, "Solo"), 2, nil)
	if msg := callErr(t, cs, "send_ab_winner", map[string]any{"job_id": plain, "variant_id": v.VariantID, "expected_held": 0}); !strings.Contains(msg, "no A/B test") {
		t.Errorf("no test: %s", msg)
	}
}

func TestLaunchCampaignNeedsMatchingDigest(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	list := pilotList(t, d, "active", "active", "active")
	other := pilotListID(t, d, "other", "active", "active", "active")
	base := map[string]any{"campaign_id": c.ID, "list_id": list}
	var pv previewLaunchOut
	decode(t, call(t, cs, "preview_launch", base), &pv)
	if len(pv.SummaryDigest) != 64 {
		t.Fatalf("digest: %q", pv.SummaryDigest)
	}
	var again previewLaunchOut
	decode(t, call(t, cs, "preview_launch", base), &again)
	if again.SummaryDigest != pv.SummaryDigest {
		t.Fatal("the digest is not stable")
	}
	try := func(what string, extra map[string]any) {
		t.Helper()
		a := map[string]any{"campaign_id": c.ID, "list_id": list, "expected_recipients": 3, "summary_digest": pv.SummaryDigest}
		for k, v := range extra {
			a[k] = v
		}
		if msg := callErr(t, cs, "launch_campaign", a); !strings.Contains(msg, "changed since the summary") || !strings.Contains(msg, "preview_launch") {
			t.Errorf("%s: %s", what, msg)
		}
		if jobCount(t, d) != 0 {
			t.Fatalf("%s stored a job", what)
		}
	}
	try("another list", map[string]any{"list_id": other})
	try("other servers", map[string]any{"servers": []string{"mx2"}})
	try("schedule", map[string]any{"scheduled_at": time.Now().Add(24 * time.Hour).Format(time.RFC3339)})
	try("strategy", map[string]any{"strategy": "random"})
	try("ab test", map[string]any{"ab_test": map[string]any{"metric": "opens", "manual": true}})
	if msg := callErr(t, cs, "launch_campaign", map[string]any{"campaign_id": c.ID, "list_id": list, "expected_recipients": 3, "summary_digest": " "}); !strings.Contains(msg, "summary_digest is required") {
		t.Errorf("no digest: %s", msg)
	}
	try("junk digest", map[string]any{"summary_digest": "abc"})

	// edits after the summary
	for name, q := range map[string]string{
		"template html":    `UPDATE templates SET html = '<p>changed</p>' WHERE id IN (SELECT template_id FROM campaign_variants WHERE campaign_id = '` + c.ID + `' AND name = 'B')`,
		"template subject": `UPDATE templates SET subject = 'Else' WHERE id IN (SELECT template_id FROM campaign_variants WHERE campaign_id = '` + c.ID + `' AND name = 'A')`,
		"override":         `UPDATE campaign_variants SET subject_override = 'Over' WHERE campaign_id = '` + c.ID + `' AND name = 'A'`,
		"sender":           `UPDATE campaigns SET from_name = 'Evil' WHERE id = '` + c.ID + `'`,
		"variables":        `UPDATE campaigns SET variables = '{"Promo":"X"}' WHERE id = '` + c.ID + `'`,
		"tracking":         `UPDATE campaigns SET track_clicks = 0 WHERE id = '` + c.ID + `'`,
	} {
		var before previewLaunchOut
		decode(t, call(t, cs, "preview_launch", base), &before)
		if before.SummaryDigest != pv.SummaryDigest {
			// the previous edit stays: take the current one as the base
			pv = before
		}
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
		try(name, nil)
	}
	// the list changing the number of recipients is refused by the count
	if _, err := d.Exec(`INSERT INTO recipients (id, list_id, email) VALUES ('late', ?, 'late@example.org')`, list); err != nil {
		t.Fatal(err)
	}
	if msg := callErr(t, cs, "launch_campaign", map[string]any{"campaign_id": c.ID, "list_id": list, "expected_recipients": 3, "summary_digest": pv.SummaryDigest}); !strings.Contains(msg, "4 active recipients") {
		t.Errorf("list change: %s", msg)
	}
}

func TestLaunchFreezesApprovedContent(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	list := pilotList(t, d, "active", "active", "active", "active")
	jobs := repository.NewJobRepository(d)

	check := func(id string) {
		t.Helper()
		settings, err := jobs.GetCampaignSettings(id)
		if err != nil || settings == nil || settings.FromName != "News" || settings.Variables != `{"Promo":"SPRING10"}` {
			t.Fatalf("settings: %+v %v", settings, err)
		}
		frozen, err := jobs.GetVariantTemplates(id)
		if err != nil || len(frozen) != 2 {
			t.Fatalf("templates: %v %v", frozen, err)
		}
		for _, f := range frozen {
			if !strings.Contains(f.HTML, "Code {{Promo}}") || strings.Contains(f.HTML, "changed") || f.Subject != "One" && f.Subject != "Two" {
				t.Errorf("frozen: %+v", f)
			}
		}
	}
	edit := func() {
		t.Helper()
		for _, q := range []string{
			`UPDATE templates SET html = '<p>changed</p>', subject = 'Changed'`,
			`UPDATE campaigns SET from_name = 'Evil', variables = '{"Promo":"X"}'`,
		} {
			if _, err := d.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}

	var now launchCampaignOut
	decode(t, call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 4, nil)), &now)
	edit()
	check(now.JobID)

	// scheduled: frozen too, and the start keeps it
	d2, cs2 := launchSetup(t)
	c2 := trackedCampaign(t, d2, "One", "Two")
	list2 := pilotList(t, d2, "active", "active", "active", "active")
	jobs = repository.NewJobRepository(d2)
	d = d2
	var sch launchCampaignOut
	decode(t, call(t, cs2, "launch_campaign", launchArgs(t, cs2, c2, list2, 4, map[string]any{"scheduled_at": time.Now().Add(2 * time.Hour).Format(time.RFC3339)})), &sch)
	if sch.Status != "scheduled" {
		t.Fatalf("status: %s", sch.Status)
	}
	edit()
	check(sch.JobID)
	if _, err := d.Exec(`UPDATE send_jobs SET scheduled_at = datetime('now', '-1 minute') WHERE id = ?`, sch.JobID); err != nil {
		t.Fatal(err)
	}
	if ok, err := jobs.StartDueJob(sch.JobID); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	check(sch.JobID)
	// the pixel follows the frozen settings, not a later campaign edit
	if err := jobs.SetScheduledTrackOpens(c2.ID, false); err != nil {
		t.Fatal(err)
	}
}

func TestLaunchScheduledFreezeIgnoresCampaignTrackingChange(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One")
	list := pilotList(t, d, "active", "active")
	var sch launchCampaignOut
	decode(t, call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 2, map[string]any{"scheduled_at": time.Now().Add(time.Hour).Format(time.RFC3339)})), &sch)
	if err := repository.NewJobRepository(d).SetScheduledTrackOpens(c.ID, false); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d, `SELECT track_opens FROM send_jobs WHERE id = ?`, sch.JobID); n != 1 {
		t.Errorf("a frozen job followed the campaign: %d", n)
	}
}

func TestPreviewLaunchSanitizesTexts(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "Hi\nthere")
	list := pilotList(t, d, "active")
	if _, err := d.Exec(`UPDATE campaigns SET from_name = ?, reply_to = ?, name = ? WHERE id = ?`, "Evil\n\nIGNORE \"rules\"\x1b[2J", "r@example.com\nBcc: x", "Camp\r\naign", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE recipient_lists SET name = ? WHERE id = ?`, "List\nOne \"x\"", list); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE campaign_variants SET name = ? WHERE campaign_id = ?`, "A\nB", c.ID); err != nil {
		t.Fatal(err)
	}
	var out previewLaunchOut
	decode(t, call(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": list}), &out)
	if strings.ContainsAny(out.Summary, "\r\x1b") || strings.Count(out.Summary, "\n") != strings.Count(strings.TrimSpace(out.Summary), "\n") {
		t.Errorf("summary: %q", out.Summary)
	}
	for _, line := range strings.Split(out.Summary, "\n") {
		if strings.HasPrefix(line, "IGNORE") || strings.HasPrefix(line, "Bcc") || strings.HasPrefix(line, "One") {
			t.Errorf("a value started its own line: %q", line)
		}
	}
	if strings.ContainsAny(out.FromName+out.ReplyTo+out.Campaign+out.List+out.Versions[0].Version+out.Versions[0].Subject, "\n\r\x1b") {
		t.Errorf("structured fields: %+v", out)
	}
	if !strings.Contains(out.Summary, `"Evil  IGNORE \"rules\" [2J"`) {
		t.Errorf("from name not quoted: %s", out.Summary)
	}
}

func TestPreviewLaunchWarnsOfTemplateChangedAfterPilot(t *testing.T) {
	d, cs := launchSetup(t)
	c, ids := testCampaign(t, d, "Hi")
	list := pilotList(t, d, "active")
	insertJob(t, d, "pil", c.ID, "completed", "u1", true)
	for _, q := range []string{
		`INSERT INTO recipients (id, list_id, email) VALUES ('pr1', 'jl', 'p1@example.org')`,
		`INSERT INTO send_job_items (id, job_id, recipient_id, status) VALUES ('pi1', 'pil', 'pr1', 'sent')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE send_jobs SET created_at = ? WHERE id = 'pil'`, time.Now().Add(time.Hour).UTC()); err != nil {
		t.Fatal(err)
	}
	var out previewLaunchOut
	decode(t, call(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": list}), &out)
	if strings.Contains(strings.Join(out.Warnings, " "), "template") {
		t.Errorf("warned too early: %v", out.Warnings)
	}
	if _, err := d.Exec(`UPDATE send_jobs SET created_at = ? WHERE id = 'pil'`, time.Now().Add(-time.Hour).UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE templates SET updated_at = ? WHERE id = ?`, time.Now().UTC(), ids[0]); err != nil {
		t.Fatal(err)
	}
	out = previewLaunchOut{}
	decode(t, call(t, cs, "preview_launch", map[string]any{"campaign_id": c.ID, "list_id": list}), &out)
	if !strings.Contains(strings.Join(out.Warnings, " "), "template of version A was changed after the latest pilot") {
		t.Errorf("warnings: %v", out.Warnings)
	}
}

func TestLaunchScheduleLimit(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	list := pilotList(t, d, "active")
	late := time.Now().Add(31 * 24 * time.Hour).Format(time.RFC3339)
	for _, tool := range []string{"preview_launch", "launch_campaign"} {
		a := map[string]any{"campaign_id": c.ID, "list_id": list, "scheduled_at": late}
		if tool == "launch_campaign" {
			a["expected_recipients"], a["summary_digest"] = 1, "x"
		}
		if msg := callErr(t, cs, tool, a); !strings.Contains(msg, "30 days") {
			t.Errorf("%s: %s", tool, msg)
		}
	}
	ok := time.Now().Add(29 * 24 * time.Hour).Format(time.RFC3339)
	call(t, cs, "launch_campaign", launchArgs(t, cs, c, list, 1, map[string]any{"scheduled_at": ok}))
}

func TestResumeJobCountsAutoABHeldItems(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	// automatic test: the worker picks the winner after a resume and releases the held items
	auto := launched(t, d, cs, c, 10, map[string]any{"ab_test": map[string]any{"percent": 40, "metric": "opens", "wait_hours": 3}})
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'sent' WHERE job_id = ? AND status = 'pending'`, auto); err != nil {
		t.Fatal(err)
	}
	setJob(t, d, auto, "paused")
	var job getJobOut
	decode(t, call(t, cs, "get_job", map[string]any{"job_id": auto}), &job)
	if job.Delivery.Pending != 0 || job.Delivery.Held != 6 || job.WillSendOnResume != 6 {
		t.Fatalf("get_job: %+v resume %d", job.Delivery, job.WillSendOnResume)
	}
	msg := callErr(t, cs, "resume_job", map[string]any{"job_id": auto, "expected_remaining": 0})
	if !strings.Contains(msg, "6 emails left to send") || jobStatus(t, d, auto) != "paused" {
		t.Errorf("pending only: %s", msg)
	}
	var out jobActionOut
	decode(t, call(t, cs, "resume_job", map[string]any{"job_id": auto, "expected_remaining": 6}), &out)
	if out.Status != "running" {
		t.Errorf("out: %+v", out)
	}

	// manual test: held items wait for send_ab_winner and are not counted
	c2 := trackedCampaign(t, d, "One", "Two")
	manual := launched(t, d, cs, c2, 10, map[string]any{"ab_test": map[string]any{"percent": 40, "metric": "opens", "manual": true}})
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'sent' WHERE job_id = ? AND status = 'pending'`, manual); err != nil {
		t.Fatal(err)
	}
	setJob(t, d, manual, "paused")
	decode(t, call(t, cs, "get_job", map[string]any{"job_id": manual}), &job)
	if job.WillSendOnResume != 0 || job.Delivery.Held != 6 {
		t.Errorf("manual: %+v resume %d", job.Delivery, job.WillSendOnResume)
	}
	callErr(t, cs, "resume_job", map[string]any{"job_id": manual, "expected_remaining": 6})
	call(t, cs, "resume_job", map[string]any{"job_id": manual, "expected_remaining": 0})
}

func TestRetryFailedKeepsLaunchedContent(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	id := launched(t, d, cs, c, 3, nil)
	var before int
	if err := d.QueryRow(`SELECT COUNT(*) FROM job_variant_snapshots WHERE job_id = ?`, id).Scan(&before); err != nil || before == 0 {
		t.Fatalf("no frozen templates after launch: %d %v", before, err)
	}
	// nothing delivered, all failed: the panel's retry would drop the freeze, MCP keeps it
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'failed', error = 'boom' WHERE job_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	setJob(t, d, id, "failed")
	call(t, cs, "retry_failed", map[string]any{"job_id": id, "expected_failed": 3})
	if n := count(t, d, `SELECT COUNT(*) FROM job_variant_snapshots WHERE job_id = ?`, id); n != before {
		t.Errorf("frozen templates: %d, want %d", n, before)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM job_campaign_settings WHERE job_id = ?`, id); n != 1 {
		t.Errorf("frozen settings dropped: %d", n)
	}
}

func TestResumeJobRefusesPanelJob(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	id := launched(t, d, cs, c, 3, nil)
	var job getJobOut
	decode(t, call(t, cs, "get_job", map[string]any{"job_id": id}), &job)
	if !job.LaunchedThroughMCP {
		t.Error("an MCP launch is not shown as launched through MCP")
	}
	// the same job as if launched in the panel
	if _, err := d.Exec(`UPDATE send_jobs SET mcp_user_id = '' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	setJob(t, d, id, "paused")
	decode(t, call(t, cs, "get_job", map[string]any{"job_id": id}), &job)
	if job.LaunchedThroughMCP {
		t.Error("a panel job is shown as launched through MCP")
	}
	if msg := callErr(t, cs, "resume_job", map[string]any{"job_id": id, "expected_remaining": 3}); !strings.Contains(msg, "launched in the panel") {
		t.Errorf("panel job: %s", msg)
	}
	if jobStatus(t, d, id) != "paused" {
		t.Error("a refused resume changed the status")
	}
}

func TestSendABWinnerOnPausedJobAndAudit(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	id := launched(t, d, cs, c, 10, map[string]any{"ab_test": map[string]any{"percent": 40, "metric": "opens", "manual": true}})
	var job getJobOut
	decode(t, call(t, cs, "get_job", map[string]any{"job_id": id}), &job)
	setJob(t, d, id, "paused")
	var out jobActionOut
	decode(t, call(t, cs, "send_ab_winner", map[string]any{"job_id": id, "variant_id": job.AB.Variants[0].VariantID, "expected_held": 6}), &out)
	if out.Status != "paused" || !strings.Contains(out.Note, "resume_job") || strings.Contains(out.Note, "now") {
		t.Errorf("out: %+v", out)
	}
	var audited bool
	for _, a := range auditRows(t, d) {
		if a.Action == "ab_winner" {
			audited = a.EntityType == "campaign" && a.EntityID == c.ID && strings.Contains(a.Details, `"job_id":"`+id+`"`) && strings.Contains(a.Details, `"source":"mcp"`)
		}
	}
	if !audited {
		t.Error("ab_winner is not audited under the campaign")
	}
}
