package mcp

import (
	"maps"
	"regexp"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

var codeRe = regexp.MustCompile(`confirm_code "([0-9a-f]+)"`)

// confirmed makes the call that must be refused with a warning holding the
// given texts, and returns its arguments with the code added.
func confirmed(t *testing.T, cs *sdk.ClientSession, tool string, args map[string]any, want ...string) map[string]any {
	t.Helper()
	msg := callErr(t, cs, tool, args)
	m := codeRe.FindStringSubmatch(msg)
	if m == nil || !strings.HasPrefix(msg, "WARNING") {
		t.Fatalf("%s: no warning with a code: %s", tool, msg)
	}
	for _, w := range want {
		if !strings.Contains(msg, w) {
			t.Errorf("%s: the warning has no %q: %s", tool, w, msg)
		}
	}
	args = maps.Clone(args)
	args["confirm_code"] = m[1]
	return args
}

// A launch made in the panel is known by the audit log: the owner of the token
// is not asked about their own one.
func TestPanelLaunchOfTheTokenOwnerIsOwn(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermJobs, models.MCPPermPII)
	c, _ := testCampaign(t, d, "One")
	settings := repository.NewSettingsRepository(d)
	for id, user := range map[string]string{"mine-panel": "u1", "their-panel": "u2"} {
		insertJob(t, d, id, c.ID, "running", "", false)
		settings.LogActionIP("", user, user+"@example.com", "send", "campaign", c.ID, `{"job_id":"`+id+`"}`)
	}
	call(t, cs, "cancel_job", map[string]any{"job_id": "mine-panel"})
	args := confirmed(t, cs, "cancel_job", map[string]any{"job_id": "their-panel"}, "u2@example.com in the panel")
	call(t, cs, "cancel_job", args)
	var marked int
	for _, a := range auditRows(t, d) {
		if a.Action == "cancel" && strings.Contains(a.Details, `"foreign_launch":true`) {
			marked++
			if a.EntityID != "their-panel" {
				t.Errorf("own launch marked as foreign: %s", a.EntityID)
			}
		}
	}
	if marked != 1 {
		t.Errorf("%d entries are marked, want 1", marked)
	}
}

func TestForeignLaunchHidesAddressWithoutRight(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermJobs)
	c, _ := testCampaign(t, d, "One")
	insertJob(t, d, "theirs", c.ID, "running", "u2", false)
	if msg := callErr(t, cs, "cancel_job", map[string]any{"job_id": "theirs"}); strings.Contains(strings.ToLower(msg), "colleague@") || !strings.Contains(msg, "another panel user") {
		t.Errorf("warning: %s", msg)
	}
}

func TestConfirmCodes(t *testing.T) {
	c := &confirmCodes{m: map[string]issuedCode{}}
	_, code := c.use("token1 state", "")
	if _, again := c.use("token1 state", "wrong"); again != code {
		t.Error("a repeated call got another code")
	}
	for _, key := range []string{"token2 state", "token1 other"} {
		if ok, _ := c.use(key, code); ok {
			t.Errorf("code accepted for %q", key)
		}
	}
	if ok, _ := c.use("token1 state", code); !ok {
		t.Error("code refused")
	}
	if ok, _ := c.use("token1 state", code); ok {
		t.Error("code accepted twice")
	}
	_, code = c.use("token1 state", "")
	c.m["token1 state"] = issuedCode{code, time.Now().Add(-time.Second)}
	if ok, _ := c.use("token1 state", code); ok {
		t.Error("expired code accepted")
	}
}

// The code is for the number of emails that was shown.
func TestForeignResumeAsksAgainWhenTheNumberChanged(t *testing.T) {
	d, cs := launchSetup(t)
	c, _ := testCampaign(t, d, "One")
	id := launched(t, d, cs, c, 3, nil)
	if _, err := d.Exec(`UPDATE send_jobs SET mcp_user_id = 'u2', status = 'paused' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	args := confirmed(t, cs, "resume_job", map[string]any{"job_id": id}, "sends 3 real email(s)")
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'sent' WHERE id IN (SELECT id FROM send_job_items WHERE job_id = ? LIMIT 1)`, id); err != nil {
		t.Fatal(err)
	}
	again := confirmed(t, cs, "resume_job", args, "sends 2 real email(s)")
	if st := jobStatus(t, d, id); st != "paused" {
		t.Fatalf("resumed with an old code: %s", st)
	}
	call(t, cs, "resume_job", again)
}

func TestForeignABWinnerNeedsConfirmation(t *testing.T) {
	d, cs := launchSetup(t)
	c := trackedCampaign(t, d, "One", "Two")
	id := launched(t, d, cs, c, 10, map[string]any{"ab_test": map[string]any{"percent": 40, "metric": "opens", "manual": true}})
	if _, err := d.Exec(`UPDATE send_jobs SET mcp_user_id = 'u2' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	var job getJobOut
	decode(t, call(t, cs, "get_job", map[string]any{"job_id": id}), &job)
	args := confirmed(t, cs, "send_ab_winner", map[string]any{"job_id": id, "variant_id": job.AB.Variants[0].VariantID}, "6 recipient(s)")
	other := maps.Clone(args)
	other["variant_id"] = job.AB.Variants[1].VariantID
	callErr(t, cs, "send_ab_winner", other) // the code was for the other version
	call(t, cs, "send_ab_winner", args)
}

func TestUpdateTemplateOfScheduledPanelLaunch(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTemplates)
	c, tpls := testCampaign(t, d, "One")
	insertJob(t, d, "later", c.ID, "scheduled", "", false)
	if _, err := d.Exec(`INSERT INTO recipients (id, list_id, email, name, variables, tags, status) VALUES ('r1', 'jl', 'a@example.org', '', '', '', 'active')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO send_job_items (id, job_id, recipient_id, variant_id, server_name, status)
		SELECT 'i1', 'later', 'r1', id, 'mx1', 'pending' FROM campaign_variants WHERE campaign_id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	edit := map[string]any{"id": tpls[0], "subject": "New", "change_note": "n"}
	args := confirmed(t, cs, "update_template", edit, "later", "Spring", "WILL CHANGE THE EMAIL")
	if tpl, _ := repository.NewTemplateRepository(d).GetByID(tpls[0]); tpl.Subject != "One" {
		t.Errorf("saved without the code: %q", tpl.Subject)
	}
	// the folder does not reach the email
	call(t, cs, "update_template", map[string]any{"id": tpls[0], "folder": "F", "change_note": "n"})
	args = confirmed(t, cs, "update_template", args) // a newer version: asked again
	call(t, cs, "update_template", args)
	if tpl, _ := repository.NewTemplateRepository(d).GetByID(tpls[0]); tpl.Subject != "New" {
		t.Errorf("subject: %q", tpl.Subject)
	}
}

func TestSendTestEmailHidesSecretVariables(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot, models.MCPPermSendTestAny)
	for k, v := range map[string]string{"api_token": "hunter2", "company": "Acme", "plain": "sk_live_hunter3"} {
		if _, err := d.Exec(`INSERT INTO global_variables (key, value) VALUES (?, ?)`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	var out sendTestOut
	decode(t, call(t, cs, "send_test_email", testArgs(testTemplate(t, d, "T"), map[string]any{
		"to": []string{"someone@example.org"}, "subject": "{{company}} {{api_token}} {{plain}}",
	})), &out)
	sent := mta.sent()
	if len(sent) != 1 {
		t.Fatalf("sent: %d", len(sent))
	}
	if s := sent[0].Subject; strings.Contains(s, "hunter") || !strings.Contains(s, "Acme") {
		t.Errorf("subject: %q", s)
	}
	if !strings.Contains(out.Note, "api_token, plain") || strings.Contains(out.Note, "hunter") {
		t.Errorf("note: %q", out.Note)
	}
}
