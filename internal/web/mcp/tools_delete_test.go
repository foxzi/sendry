package mcp

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

var deleteCreatePerms = []string{models.MCPPermTemplates, models.MCPPermRecip, models.MCPPermCampaigns, models.MCPPermDeleteTemplates, models.MCPPermDeleteLists, models.MCPPermDeleteCampaigns}

// addUser inserts a user with the role.
func addUser(t *testing.T, d *sql.DB, id, role string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO users (id, email, name, role, password_hash) VALUES (?, ?, '', ?, 'x')`, id, id+"@example.com", role); err != nil {
		t.Fatal(err)
	}
}

// sessionFor connects with a new token of the user.
func sessionFor(t *testing.T, d *sql.DB, url, userID string, perms ...string) *sdk.ClientSession {
	t.Helper()
	res, err := repository.NewMCPTokenRepository(d).Create(repository.MCPTokenCreateOptions{UserID: userID, Name: "t-" + userID, Permissions: perms})
	if err != nil {
		t.Fatal(err)
	}
	return connect(t, url, res.Token)
}

func previewDelete(t *testing.T, cs *sdk.ClientSession, typ, id string) previewDeleteOut {
	t.Helper()
	var out previewDeleteOut
	decode(t, call(t, cs, "preview_delete", map[string]any{"type": typ, "id": id}), &out)
	return out
}

func rowExists(t *testing.T, d *sql.DB, table, id string) bool {
	t.Helper()
	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE id = ?", id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestDeleteToolsNeedDeletePermission(t *testing.T) {
	d, srv := setup(t)
	without := listToolNames(t, connect(t, srv.URL, issue(t, d, deleteCreatePerms[:3]...).Token))
	for _, n := range []string{"preview_delete", "delete_object"} {
		if slices.Contains(without, n) {
			t.Errorf("%s exposed without delete", n)
		}
	}
	cs := connect(t, srv.URL, issue(t, d, deletePerms...).Token)
	names := listToolNames(t, cs)
	for _, n := range []string{"preview_delete", "delete_object"} {
		if !slices.Contains(names, n) {
			t.Errorf("%s missing with delete", n)
		}
	}
	res, _ := cs.ListTools(t.Context(), nil)
	for _, tl := range res.Tools {
		switch tl.Name {
		case "preview_delete":
			if !tl.Annotations.ReadOnlyHint {
				t.Error("preview_delete is not read-only")
			}
		case "delete_object":
			if tl.Annotations.DestructiveHint == nil || !*tl.Annotations.DestructiveHint {
				t.Error("delete_object is not marked destructive")
			}
		}
	}
}

func TestDeleteTemplateTwoSteps(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)
	tpl := createTpl(t, cs, "Mine")

	p := previewDelete(t, cs, "template", tpl.ID)
	if !p.CanDelete || len(p.Blockers) != 0 || p.SummaryDigest == "" || p.Name != "Mine" || !strings.Contains(p.Summary, "cannot be undone") {
		t.Fatalf("preview: %+v", p)
	}
	if !rowExists(t, d, "templates", tpl.ID) {
		t.Fatal("preview deleted the template")
	}
	// no digest, wrong digest
	if msg := callErr(t, cs, "delete_object", map[string]any{"type": "template", "id": tpl.ID, "summary_digest": " "}); !strings.Contains(msg, "summary_digest is required") {
		t.Errorf("no digest: %s", msg)
	}
	if msg := callErr(t, cs, "delete_object", map[string]any{"type": "template", "id": tpl.ID, "summary_digest": "abc"}); !strings.Contains(msg, "Nothing was deleted") {
		t.Errorf("wrong digest: %s", msg)
	}
	if !rowExists(t, d, "templates", tpl.ID) {
		t.Fatal("deleted with a wrong digest")
	}

	var out deleteObjectOut
	decode(t, call(t, cs, "delete_object", map[string]any{"type": "template", "id": tpl.ID, "summary_digest": p.SummaryDigest}), &out)
	if !out.Deleted || rowExists(t, d, "templates", tpl.ID) {
		t.Errorf("not deleted: %+v", out)
	}
	var audited bool
	for _, a := range auditRows(t, d) {
		if a.EntityType == "template" && a.Action == "delete" && a.EntityID == tpl.ID && strings.Contains(a.Details, `"source":"mcp"`) && strings.Contains(a.Details, `"name":"Mine"`) && a.UserID == "u1" {
			audited = true
		}
	}
	if !audited {
		t.Errorf("no audit row: %+v", auditRows(t, d))
	}
	// again: gone
	if msg := callErr(t, cs, "preview_delete", map[string]any{"type": "template", "id": tpl.ID}); !strings.Contains(msg, "not found") {
		t.Errorf("preview of a deleted one: %s", msg)
	}
}

func TestDeleteChangedAfterPreviewIsRefused(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)
	tpl := createTpl(t, cs, "Mine")
	p := previewDelete(t, cs, "template", tpl.ID)
	call(t, cs, "update_template", map[string]any{"id": tpl.ID, "change_note": "x", "subject": "Changed {{Name}}"})
	msg := callErr(t, cs, "delete_object", map[string]any{"type": "template", "id": tpl.ID, "summary_digest": p.SummaryDigest})
	if !strings.Contains(msg, "changed since the summary") || !rowExists(t, d, "templates", tpl.ID) {
		t.Errorf("stale digest: %s", msg)
	}
	// a fresh preview works
	p = previewDelete(t, cs, "template", tpl.ID)
	call(t, cs, "delete_object", map[string]any{"type": "template", "id": tpl.ID, "summary_digest": p.SummaryDigest})
	if rowExists(t, d, "templates", tpl.ID) {
		t.Error("not deleted after a new preview")
	}
}

func TestDeleteOnlyWhatThisUserCreatedThroughMCP(t *testing.T) {
	d, srv := setup(t)
	addUser(t, d, "u2", "user")
	addUser(t, d, "adm", "admin")
	// a person made these in the panel
	tpl := &models.Template{Name: "Panel", Subject: "s", HTML: "<p>x</p>"}
	if err := repository.NewTemplateRepository(d).Create(tpl, "person"); err != nil {
		t.Fatal(err)
	}
	list := &models.RecipientList{Name: "Panel list", SourceType: "manual"}
	if err := repository.NewRecipientRepository(d).CreateList(list); err != nil {
		t.Fatal(err)
	}
	camp := &models.Campaign{Name: "Panel campaign", FromEmail: "a@example.com"}
	if err := repository.NewCampaignRepository(d).Create(camp); err != nil {
		t.Fatal(err)
	}
	// u2 made these through MCP
	u2 := sessionFor(t, d, srv.URL, "u2", deleteCreatePerms...)
	u2tpl := createTpl(t, u2, "U2 template")
	u2list := newList(t, u2, "U2 list")

	u1 := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)
	adm := sessionFor(t, d, srv.URL, "adm", deleteCreatePerms...)
	for who, cs := range map[string]*sdk.ClientSession{"user": u1, "admin": adm} {
		for _, c := range []struct{ typ, table, id, want string }{
			{"template", "templates", tpl.ID, "not created through MCP"},
			{"recipient_list", "recipient_lists", list.ID, "not created through MCP"},
			{"campaign", "campaigns", camp.ID, "not created through MCP"},
			{"template", "templates", u2tpl.ID, "another user"},
			{"recipient_list", "recipient_lists", u2list, "another user"},
		} {
			p := previewDelete(t, cs, c.typ, c.id)
			if p.CanDelete || len(p.Blockers) == 0 || !strings.Contains(strings.Join(p.Blockers, " "), c.want) {
				t.Errorf("%s preview %s: %+v", who, c.id, p)
			}
			args := map[string]any{"type": c.typ, "id": c.id, "summary_digest": p.SummaryDigest}
			if c.typ == "recipient_list" {
				args["expected_recipients"] = 0
			}
			if msg := callErr(t, cs, "delete_object", args); !strings.Contains(msg, c.want) {
				t.Errorf("%s delete %s: %s", who, c.id, msg)
			}
			if !rowExists(t, d, c.table, c.id) {
				t.Errorf("%s deleted %s", who, c.id)
			}
		}
	}
}

func TestDeleteListNeedsExpectedRecipients(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)
	list := newList(t, cs, "Mine")
	addRecips(t, cs, list, false, rec("a@example.org"), rec("b@example.org"), rec("c@example.org"))

	p := previewDelete(t, cs, "recipient_list", list)
	if !p.CanDelete || p.ExpectedRecipients == nil || *p.ExpectedRecipients != 3 || p.ActiveRecipients != 3 {
		t.Fatalf("preview: %+v", p)
	}
	if strings.Contains(p.Summary, "@example.org") {
		t.Errorf("addresses in the summary: %s", p.Summary)
	}
	if msg := callErr(t, cs, "delete_object", map[string]any{"type": "recipient_list", "id": list, "summary_digest": p.SummaryDigest}); !strings.Contains(msg, "expected_recipients is required") {
		t.Errorf("missing count: %s", msg)
	}
	if msg := callErr(t, cs, "delete_object", map[string]any{"type": "recipient_list", "id": list, "summary_digest": p.SummaryDigest, "expected_recipients": 2}); !strings.Contains(msg, "has 3 recipients now, not the expected 2") {
		t.Errorf("count differs: %s", msg)
	}
	if !rowExists(t, d, "recipient_lists", list) {
		t.Fatal("deleted on a count mismatch")
	}
	// a recipient added after the preview: the number and the digest are stale
	addRecips(t, cs, list, false, rec("d@example.org"))
	if msg := callErr(t, cs, "delete_object", map[string]any{"type": "recipient_list", "id": list, "summary_digest": p.SummaryDigest, "expected_recipients": 3}); !strings.Contains(msg, "has 4 recipients now") {
		t.Errorf("stale count: %s", msg)
	}
	p = previewDelete(t, cs, "recipient_list", list)
	var out deleteObjectOut
	decode(t, call(t, cs, "delete_object", map[string]any{"type": "recipient_list", "id": list, "summary_digest": p.SummaryDigest, "expected_recipients": 4}), &out)
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM recipients WHERE list_id = ?`, list).Scan(&n)
	if !out.Deleted || rowExists(t, d, "recipient_lists", list) || n != 0 || !strings.Contains(out.Removed, "4 recipient") {
		t.Errorf("delete: %+v left=%d", out, n)
	}
}

func TestDeleteBlockedWhenInUseOrWithHistory(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)
	tpl := createTpl(t, cs, "Used")
	camp := newCampaign(t, cs, map[string]any{"variants": []map[string]any{{"template_id": tpl.ID}}})
	list := newList(t, cs, "Sent to")

	// the template is used by a campaign
	p := previewDelete(t, cs, "template", tpl.ID)
	if p.CanDelete || !strings.Contains(strings.Join(p.Blockers, " "), "used by 1 campaign") || len(p.UsedBy) != 1 {
		t.Errorf("template in use: %+v", p)
	}
	if msg := callErr(t, cs, "delete_object", map[string]any{"type": "template", "id": tpl.ID, "summary_digest": p.SummaryDigest}); !strings.Contains(msg, "used by 1 campaign") {
		t.Errorf("delete in use: %s", msg)
	}

	// a launch in every status blocks both the list and the campaign
	for _, st := range []string{"running", "paused", "scheduled", "completed", "cancelled"} {
		insertJobFor(t, d, "j-"+st, camp.ID, list, st)
		pl := previewDelete(t, cs, "recipient_list", list)
		pc := previewDelete(t, cs, "campaign", camp.ID)
		if pl.CanDelete || pc.CanDelete || len(pl.Blockers) == 0 || len(pc.Blockers) == 0 {
			t.Errorf("%s: list %+v campaign %+v", st, pl, pc)
		}
		unfinished := st == "running" || st == "paused" || st == "scheduled"
		if got := strings.Contains(strings.Join(pc.Blockers, " "), "scheduled, running or paused"); got != unfinished {
			t.Errorf("%s: unfinished text %v: %v", st, got, pc.Blockers)
		}
		if !unfinished && !strings.Contains(strings.Join(pc.Blockers, " "), "send history") {
			t.Errorf("%s: no history text: %v", st, pc.Blockers)
		}
		if msg := callErr(t, cs, "delete_object", map[string]any{"type": "campaign", "id": camp.ID, "summary_digest": pc.SummaryDigest}); !strings.Contains(msg, "not deleted") {
			t.Errorf("%s: campaign delete: %s", st, msg)
		}
		if msg := callErr(t, cs, "delete_object", map[string]any{"type": "recipient_list", "id": list, "summary_digest": pl.SummaryDigest, "expected_recipients": 0}); !strings.Contains(msg, "not deleted") {
			t.Errorf("%s: list delete: %s", st, msg)
		}
		if _, err := d.Exec(`DELETE FROM send_jobs`); err != nil {
			t.Fatal(err)
		}
	}
	if !rowExists(t, d, "campaigns", camp.ID) || !rowExists(t, d, "recipient_lists", list) || !rowExists(t, d, "templates", tpl.ID) {
		t.Fatal("something was deleted")
	}

	// without history the campaign goes, and then the template is free
	pc := previewDelete(t, cs, "campaign", camp.ID)
	if !pc.CanDelete || pc.CampaignVersions != 1 {
		t.Fatalf("campaign preview: %+v", pc)
	}
	call(t, cs, "delete_object", map[string]any{"type": "campaign", "id": camp.ID, "summary_digest": pc.SummaryDigest})
	if rowExists(t, d, "campaigns", camp.ID) || !rowExists(t, d, "templates", tpl.ID) {
		t.Error("campaign not deleted, or its template went too")
	}
	p = previewDelete(t, cs, "template", tpl.ID)
	if !p.CanDelete {
		t.Errorf("template should be free now: %+v", p)
	}
}

// A job created between the preview and the delete is caught inside the transaction.
func TestDeleteRechecksInsideTransaction(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)
	camp := newCampaign(t, cs, map[string]any{})
	p := previewDelete(t, cs, "campaign", camp.ID)
	list := newList(t, cs, "L")
	insertJobFor(t, d, "late", camp.ID, list, "completed")
	if msg := callErr(t, cs, "delete_object", map[string]any{"type": "campaign", "id": camp.ID, "summary_digest": p.SummaryDigest}); !strings.Contains(msg, "send history") {
		t.Errorf("late job: %s", msg)
	}
	if !rowExists(t, d, "campaigns", camp.ID) || !rowExists(t, d, "send_jobs", "late") {
		t.Error("history lost")
	}
}

// Each kind of object has its own right, though the tools are shared.
func TestDeleteRightIsPerKind(t *testing.T) {
	d, srv := setup(t)
	maker := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, maker, "Mine")

	other := connect(t, srv.URL, issue(t, d, models.MCPPermDeleteTemplates, models.MCPPermDeleteCampaigns).Token)
	in := map[string]any{"type": "recipient_list", "id": list, "summary_digest": "x", "expected_recipients": 0}
	if msg := callErr(t, other, "delete_object", in); !strings.Contains(msg, "no right") {
		t.Errorf("delete_object: %s", msg)
	}
	if msg := callErr(t, other, "preview_delete", map[string]any{"type": "recipient_list", "id": list}); !strings.Contains(msg, "no right") {
		t.Errorf("preview_delete: %s", msg)
	}
	if !rowExists(t, d, "recipient_lists", list) {
		t.Fatal("list deleted without the right")
	}

	cs := connect(t, srv.URL, issue(t, d, models.MCPPermDeleteLists).Token)
	p := previewDelete(t, cs, "recipient_list", list)
	in["summary_digest"] = p.SummaryDigest
	call(t, cs, "delete_object", in)
	if rowExists(t, d, "recipient_lists", list) {
		t.Error("list not deleted with the right")
	}
}

func TestDeleteBadInput(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deletePerms...).Token)
	for _, args := range []map[string]any{
		{"type": "user", "id": "u1"}, {"type": "api_key", "id": "x"}, {"type": "template"}, {"type": "template", "id": "nope"},
	} {
		callErr(t, cs, "preview_delete", args)
		args["summary_digest"] = "x"
		callErr(t, cs, "delete_object", args)
	}
}

func insertJobFor(t *testing.T, d *sql.DB, id, campaignID, listID, status string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, servers, strategy, stats) VALUES (?, ?, ?, ?, '[]', 'round-robin', '{}')`,
		id, campaignID, listID, status); err != nil {
		t.Fatal(err)
	}
}

func TestMCPCreatedObjectsRecordTheCreator(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)
	tpl := createTpl(t, cs, "T")
	list := newList(t, cs, "L")
	camp := newCampaign(t, cs, map[string]any{})
	for table, id := range map[string]string{"templates": tpl.ID, "recipient_lists": list, "campaigns": camp.ID} {
		var by string
		if err := d.QueryRow("SELECT mcp_created_by FROM "+table+" WHERE id = ?", id).Scan(&by); err != nil || by != "u1" {
			t.Errorf("%s: %q %v", table, by, err)
		}
	}
}

func TestDeleteBlockedAfterPanelChanges(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)

	// a person edits an MCP template in the panel
	tpl := createTpl(t, cs, "Edited")
	stored, _ := repository.NewTemplateRepository(d).GetByID(tpl.ID)
	stored.Subject = "Changed by a person"
	if err := repository.NewTemplateRepository(d).Update(stored, "edit", "person@example.com"); err != nil {
		t.Fatal(err)
	}
	if p := previewDelete(t, cs, "template", tpl.ID); p.CanDelete || !strings.Contains(strings.Join(p.Blockers, " "), "changed in the panel") {
		t.Errorf("template: %+v", p)
	}
	// an MCP edit keeps a clean template deletable
	clean := createTpl(t, cs, "Clean")
	call(t, cs, "update_template", map[string]any{"id": clean.ID, "change_note": "x", "subject": "S {{Name}}"})
	if p := previewDelete(t, cs, "template", clean.ID); !p.CanDelete {
		t.Errorf("clean template: %+v", p)
	}
	// single sends point at a template: API integrations
	if _, err := d.Exec(`INSERT INTO sends (id, template_id, status, from_address, to_addresses, subject, sender_domain, server_name) VALUES ('s1', ?, 'sent', 'a@example.com', '[]', 's', 'example.com', 'mx1')`, clean.ID); err != nil {
		t.Fatal(err)
	}
	if p := previewDelete(t, cs, "template", clean.ID); p.CanDelete || !strings.Contains(strings.Join(p.Blockers, " "), "single send") {
		t.Errorf("sends: %+v", p)
	}

	// a list: a person adds a recipient in the panel
	list := newList(t, cs, "Panel touched")
	addRecips(t, cs, list, false, rec("a@example.org"))
	if p := previewDelete(t, cs, "recipient_list", list); !p.CanDelete {
		t.Fatalf("list before the panel: %+v", p)
	}
	if err := repository.NewRecipientRepository(d).AddRecipient(&models.Recipient{ListID: list, Email: "panel@example.org", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if p := previewDelete(t, cs, "recipient_list", list); p.CanDelete || !strings.Contains(strings.Join(p.Blockers, " "), "changed in the panel") {
		t.Errorf("list: %+v", p)
	}
	// MCP adding more does not wash the panel change away
	addRecips(t, cs, list, false, rec("b@example.org"))
	if p := previewDelete(t, cs, "recipient_list", list); p.CanDelete {
		t.Errorf("list after more MCP writes: %+v", p)
	}
	// a list with an unsubscribed recipient is suppression data
	sup := newList(t, cs, "Suppression")
	addRecips(t, cs, sup, false, rec("u@example.org"))
	if _, err := d.Exec(`UPDATE recipients SET status = 'unsubscribed' WHERE list_id = ?`, sup); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE recipient_lists SET mcp_seen_seq = change_seq WHERE id = ?`, sup); err != nil {
		t.Fatal(err)
	}
	if p := previewDelete(t, cs, "recipient_list", sup); p.CanDelete || !strings.Contains(strings.Join(p.Blockers, " "), "suppression") {
		t.Errorf("suppression: %+v", p)
	}
	// reviewed by a person
	rev := newList(t, cs, "Reviewed")
	if _, err := d.Exec(`UPDATE recipient_lists SET reviewed_at = CURRENT_TIMESTAMP WHERE id = ?`, rev); err != nil {
		t.Fatal(err)
	}
	if p := previewDelete(t, cs, "recipient_list", rev); p.CanDelete || !strings.Contains(strings.Join(p.Blockers, " "), "reviewed") {
		t.Errorf("reviewed: %+v", p)
	}

	// a campaign: MCP edits are fine, a panel edit is not
	camp := newCampaign(t, cs, map[string]any{"variants": []map[string]any{{"template_id": clean.ID}}})
	call(t, cs, "update_campaign", map[string]any{"campaign_id": camp.ID, "description": "by mcp"})
	if p := previewDelete(t, cs, "campaign", camp.ID); !p.CanDelete {
		t.Fatalf("campaign after MCP edits: %+v", p)
	}
	c, _ := repository.NewCampaignRepository(d).GetByID(camp.ID)
	c.FromName = "Someone"
	if err := repository.NewCampaignRepository(d).Update(c); err != nil {
		t.Fatal(err)
	}
	if p := previewDelete(t, cs, "campaign", camp.ID); p.CanDelete || !strings.Contains(strings.Join(p.Blockers, " "), "changed in the panel") {
		t.Errorf("campaign: %+v", p)
	}
}

func TestDeleteRetiredVersionWithHistoryKeepsTemplate(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, deleteCreatePerms...).Token)
	tpl := createTpl(t, cs, "Used by history")
	camp := newCampaign(t, cs, map[string]any{"variants": []map[string]any{{"template_id": tpl.ID}}})
	list := newList(t, cs, "L")
	insertJobFor(t, d, "j1", camp.ID, list, "completed")
	var variant, rcp string
	d.QueryRow(`SELECT id FROM campaign_variants WHERE campaign_id = ?`, camp.ID).Scan(&variant)
	if _, err := d.Exec(`INSERT INTO recipients (id, list_id, email, status) VALUES ('r1', ?, 'a@example.org', 'active')`, list); err != nil {
		t.Fatal(err)
	}
	rcp = "r1"
	if _, err := d.Exec(`INSERT INTO send_job_items (id, job_id, recipient_id, variant_id) VALUES ('i1', 'j1', ?, ?)`, rcp, variant); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE campaign_variants SET weight = 0`); err != nil {
		t.Fatal(err)
	}
	p := previewDelete(t, cs, "template", tpl.ID)
	joined := strings.Join(p.Blockers, " ")
	if p.CanDelete || !strings.Contains(joined, "cannot be deleted through MCP") || strings.Contains(joined, "set_campaign_variants") {
		t.Errorf("blockers: %v", p.Blockers)
	}
}
