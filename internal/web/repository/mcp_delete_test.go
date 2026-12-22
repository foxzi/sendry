package repository

import (
	"errors"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

// deleteFixture has, owned by u1 through MCP: template t-own, list l-own,
// campaign c-own (with a version on t-own-used); by a person: t-panel, l-panel,
// c-panel; by u2 through MCP: t-other, l-other, c-other.
func deleteFixture(t *testing.T) *MCPDeleter {
	t.Helper()
	db := setupTestDB(t)
	for _, q := range []string{
		`INSERT INTO templates (id, name, subject, mcp_created_by) VALUES ('t-own', 'own', 's', 'u1'), ('t-own-used', 'own used', 's', 'u1'), ('t-panel', 'panel', 's', ''), ('t-other', 'other', 's', 'u2')`,
		`INSERT INTO recipient_lists (id, name, source_type, mcp_created_by) VALUES ('l-own', 'own', 'manual', 'u1'), ('l-panel', 'panel', 'manual', ''), ('l-other', 'other', 'manual', 'u2')`,
		`INSERT INTO campaigns (id, name, description, from_email, from_name, reply_to, variables, tags, mcp_created_by) VALUES ('c-own', 'own', '', 'a@example.com', '', '', '', '', 'u1'), ('c-panel', 'panel', '', 'a@example.com', '', '', '', '', ''), ('c-other', 'other', '', 'a@example.com', '', '', '', '', 'u2')`,
		`INSERT INTO campaign_variants (id, campaign_id, name, template_id, weight) VALUES ('v1', 'c-own', 'A', 't-own-used', 100)`,
		`INSERT INTO recipients (id, list_id, email, status) VALUES ('r1', 'l-own', 'a@example.org', 'active'), ('r2', 'l-own', 'b@example.org', 'active')`,
	} {
		mustExec(t, db, q)
	}
	// what the fixture wrote counts as MCP's own
	mustExec(t, db, `UPDATE campaigns SET mcp_seen_seq = change_seq`)
	mustExec(t, db, `UPDATE recipient_lists SET mcp_seen_seq = change_seq`)
	return NewMCPDeleter(db)
}

func exists(t *testing.T, d *MCPDeleter, table, id string) bool {
	t.Helper()
	var n int
	if err := d.db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE id = ?", id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestMCPDeleteOnlyOwnObjects(t *testing.T) {
	d := deleteFixture(t)
	for _, c := range []struct {
		kind  MCPDeleteKind
		table string
		id    string
	}{
		{MCPDeleteTemplate, "templates", "t-panel"}, {MCPDeleteTemplate, "templates", "t-other"},
		{MCPDeleteList, "recipient_lists", "l-panel"}, {MCPDeleteList, "recipient_lists", "l-other"},
		{MCPDeleteCampaign, "campaigns", "c-panel"}, {MCPDeleteCampaign, "campaigns", "c-other"},
	} {
		if _, err := d.Delete(c.kind, c.id, "u1", nil, nil); !errors.Is(err, ErrMCPDeleteNotOwned) {
			t.Errorf("%s: %v", c.id, err)
		}
		if !exists(t, d, c.table, c.id) {
			t.Errorf("%s was deleted", c.id)
		}
	}
	// an empty owner never matches the panel's empty mcp_created_by
	if _, err := d.Delete(MCPDeleteTemplate, "t-panel", "", nil, nil); !errors.Is(err, ErrMCPDeleteNotOwned) {
		t.Errorf("empty user: %v", err)
	}
	f, err := d.Facts(MCPDeleteTemplate, "t-other", "u1")
	if err != nil || f.Owned || !f.FromMCP {
		t.Errorf("facts of another user's: %+v %v", f, err)
	}
	if f, _ := d.Facts(MCPDeleteTemplate, "t-panel", "u1"); f.Owned || f.FromMCP {
		t.Errorf("facts of a panel template: %+v", f)
	}
	if _, err := d.Delete(MCPDeleteTemplate, "nope", "u1", nil, nil); !errors.Is(err, ErrMCPDeleteNotFound) {
		t.Errorf("missing: %v", err)
	}
}

func TestMCPDeleteTemplate(t *testing.T) {
	d := deleteFixture(t)
	f, err := d.Facts(MCPDeleteTemplate, "t-own-used", "u1")
	if err != nil || len(f.UsedByCampaigns) != 1 || f.UsedByCampaigns[0].ID != "c-own" || !f.Blocked() {
		t.Fatalf("facts: %+v %v", f, err)
	}
	if _, err := d.Delete(MCPDeleteTemplate, "t-own-used", "u1", nil, nil); !errors.Is(err, ErrMCPDeleteBlocked) {
		t.Errorf("in use: %v", err)
	}
	if !exists(t, d, "templates", "t-own-used") {
		t.Error("used template deleted")
	}
	done, err := d.Delete(MCPDeleteTemplate, "t-own", "u1", nil, nil)
	if err != nil || done.Name != "own" {
		t.Fatalf("delete: %+v %v", done, err)
	}
	if exists(t, d, "templates", "t-own") {
		t.Error("template still there")
	}
	var n int
	d.db.QueryRow(`SELECT COUNT(*) FROM template_versions WHERE template_id = 't-own'`).Scan(&n)
	if n != 0 {
		t.Errorf("versions left: %d", n)
	}
}

func TestMCPDeleteListAndGuards(t *testing.T) {
	d := deleteFixture(t)
	f, err := d.Facts(MCPDeleteList, "l-own", "u1")
	if err != nil || f.Recipients != 2 || f.ActiveRecipients != 2 || f.Jobs != 0 || f.Blocked() {
		t.Fatalf("facts: %+v %v", f, err)
	}
	// the check runs inside the transaction and a refusal rolls back
	refuse := errors.New("count differs")
	if _, err := d.Delete(MCPDeleteList, "l-own", "u1", func(f *MCPDeleteFacts) error {
		if f.Recipients != 2 {
			t.Errorf("recipients in tx: %d", f.Recipients)
		}
		return refuse
	}, nil); !errors.Is(err, refuse) {
		t.Errorf("check: %v", err)
	}
	if !exists(t, d, "recipient_lists", "l-own") {
		t.Fatal("list deleted despite a refused check")
	}

	// a launch (any status) to the list blocks it
	mustExec(t, d.db, `INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, servers, strategy, stats) VALUES ('j1', 'c-panel', 'l-own', 'completed', '[]', 'round-robin', '{}')`)
	f, _ = d.Facts(MCPDeleteList, "l-own", "u1")
	if f.Jobs != 1 || f.JobStatuses["completed"] != 1 || len(f.CampaignsSentTo) != 1 || f.UnfinishedOn != 0 || !f.Blocked() {
		t.Errorf("facts with a job: %+v", f)
	}
	if _, err := d.Delete(MCPDeleteList, "l-own", "u1", nil, nil); !errors.Is(err, ErrMCPDeleteBlocked) {
		t.Errorf("with a job: %v", err)
	}
	mustExec(t, d.db, `UPDATE send_jobs SET status = 'paused'`)
	if f, _ := d.Facts(MCPDeleteList, "l-own", "u1"); f.UnfinishedOn != 1 {
		t.Errorf("unfinished: %+v", f)
	}
	mustExec(t, d.db, `DELETE FROM send_jobs`)

	done, err := d.Delete(MCPDeleteList, "l-own", "u1", nil, nil)
	if err != nil || done.Recipients != 2 {
		t.Fatalf("delete: %+v %v", done, err)
	}
	var n int
	d.db.QueryRow(`SELECT COUNT(*) FROM recipients WHERE list_id = 'l-own'`).Scan(&n)
	if n != 0 || exists(t, d, "recipient_lists", "l-own") {
		t.Errorf("list or recipients left: %d", n)
	}
}

func TestMCPDeleteCampaign(t *testing.T) {
	d := deleteFixture(t)
	mustExec(t, d.db, `INSERT INTO email_events (type, source_type, source_id, campaign_id, email, link_id, is_machine, created_at) VALUES ('open', 'job', 'x', 'c-own', 'a@example.org', 0, 0, CURRENT_TIMESTAMP)`)
	mustExec(t, d.db, `INSERT INTO email_events (type, source_type, source_id, campaign_id, email, link_id, is_machine, created_at) VALUES ('open', 'job', 'x', 'c-panel', 'a@example.org', 0, 0, CURRENT_TIMESTAMP)`)

	// send history blocks the deletion, whatever its status
	mustExec(t, d.db, `INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, servers, strategy, stats) VALUES ('j1', 'c-own', 'l-panel', 'cancelled', '[]', 'round-robin', '{}')`)
	if _, err := d.Delete(MCPDeleteCampaign, "c-own", "u1", nil, nil); !errors.Is(err, ErrMCPDeleteBlocked) {
		t.Errorf("with history: %v", err)
	}
	if !exists(t, d, "campaigns", "c-own") || !exists(t, d, "send_jobs", "j1") {
		t.Fatal("history deleted")
	}
	mustExec(t, d.db, `DELETE FROM send_jobs`)

	f, err := d.Facts(MCPDeleteCampaign, "c-own", "u1")
	if err != nil || f.Variants != 1 || f.Events != 1 {
		t.Fatalf("facts: %+v %v", f, err)
	}
	if _, err := d.Delete(MCPDeleteCampaign, "c-own", "u1", nil, nil); err != nil {
		t.Fatal(err)
	}
	var variants, events, other int
	d.db.QueryRow(`SELECT COUNT(*) FROM campaign_variants WHERE campaign_id = 'c-own'`).Scan(&variants)
	d.db.QueryRow(`SELECT COUNT(*) FROM email_events WHERE campaign_id = 'c-own'`).Scan(&events)
	d.db.QueryRow(`SELECT COUNT(*) FROM email_events WHERE campaign_id = 'c-panel'`).Scan(&other)
	if variants != 0 || events != 0 || other != 1 || exists(t, d, "campaigns", "c-own") {
		t.Errorf("variants=%d events=%d others' events=%d", variants, events, other)
	}
	// the template of the version stays
	if !exists(t, d, "templates", "t-own-used") {
		t.Error("template deleted with the campaign")
	}
}

func TestMCPCreatedByIsSetByMCPCreates(t *testing.T) {
	db := setupTestDB(t)
	tpl, camp := &models.Template{Name: "t", Subject: "s", MCPCreatedBy: "u1"}, &models.Campaign{Name: "c", FromEmail: "a@example.com", MCPCreatedBy: "u1"}
	if err := NewTemplateRepository(db).Create(tpl, "x"); err != nil {
		t.Fatal(err)
	}
	if err := NewCampaignRepository(db).Create(camp); err != nil {
		t.Fatal(err)
	}
	rr := NewRecipientRepository(db)
	mcpList, panelList := &models.RecipientList{Name: "m", SourceType: "manual"}, &models.RecipientList{Name: "p", SourceType: "manual"}
	if err := rr.CreateListFromMCP(mcpList, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := rr.CreateList(panelList); err != nil {
		t.Fatal(err)
	}
	// copies of MCP objects are the panel's
	cpT, err := NewTemplateRepository(db).Copy(tpl.ID, " copy", "person")
	if err != nil {
		t.Fatal(err)
	}
	cpC, err := NewCampaignRepository(db).Copy(camp.ID, " copy")
	if err != nil {
		t.Fatal(err)
	}
	d := NewMCPDeleter(db)
	for _, c := range []struct {
		kind  MCPDeleteKind
		id    string
		owned bool
	}{
		{MCPDeleteTemplate, tpl.ID, true}, {MCPDeleteCampaign, camp.ID, true}, {MCPDeleteList, mcpList.ID, true},
		{MCPDeleteList, panelList.ID, false}, {MCPDeleteTemplate, cpT.ID, false}, {MCPDeleteCampaign, cpC.ID, false},
	} {
		f, err := d.Facts(c.kind, c.id, "u1")
		if err != nil || f.Owned != c.owned {
			t.Errorf("%s %s: owned=%v err=%v", c.kind, c.id, f != nil && f.Owned, err)
		}
	}
}

func blockedWith(t *testing.T, d *MCPDeleter, kind MCPDeleteKind, id string, want bool) {
	t.Helper()
	f, err := d.Facts(kind, id, "u1")
	if err != nil || f.Blocked() != want {
		t.Errorf("%s %s: blocked=%v err=%v facts=%+v", kind, id, f != nil && f.Blocked(), err, f)
	}
}

func TestMCPDeleteTemplateBlockers(t *testing.T) {
	d := deleteFixture(t)
	blockedWith(t, d, MCPDeleteTemplate, "t-own", false)
	// single sends (API integrations, tests) that point at it
	mustExec(t, d.db, `INSERT INTO sends (id, template_id, status, from_address, to_addresses, subject, sender_domain, server_name) VALUES ('s1', 't-own', 'sent', 'a@example.com', '[]', 's', 'example.com', 'mx1')`)
	blockedWith(t, d, MCPDeleteTemplate, "t-own", true)
	mustExec(t, d.db, `DELETE FROM sends`)
	blockedWith(t, d, MCPDeleteTemplate, "t-own", false)
	// a version saved by a person
	mustExec(t, d.db, `INSERT INTO template_versions (template_id, version, subject, html, created_by) VALUES ('t-own', 1, 's', 'h', 'me@example.com (MCP: tok)')`)
	blockedWith(t, d, MCPDeleteTemplate, "t-own", false)
	mustExec(t, d.db, `INSERT INTO template_versions (template_id, version, subject, html, created_by) VALUES ('t-own', 2, 's', 'h', 'me@example.com')`)
	blockedWith(t, d, MCPDeleteTemplate, "t-own", true)
	if f, _ := d.Facts(MCPDeleteTemplate, "t-own", "u1"); f.PanelVersions != 1 || f.Versions != 2 {
		t.Errorf("facts: %+v", f)
	}

	// a retired version that a launch used keeps the template for good
	f, _ := d.Facts(MCPDeleteTemplate, "t-own-used", "u1")
	if len(f.UsedByCampaigns) != 1 || len(f.UsedWithHistory) != 0 {
		t.Errorf("active use: %+v", f)
	}
	mustExec(t, d.db, `INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, servers, strategy, stats) VALUES ('j1', 'c-own', 'l-panel', 'completed', '[]', 'round-robin', '{}')`)
	mustExec(t, d.db, `INSERT INTO send_job_items (id, job_id, recipient_id, variant_id) VALUES ('i1', 'j1', 'r1', 'v1')`)
	mustExec(t, d.db, `UPDATE campaign_variants SET weight = 0`)
	if f, _ = d.Facts(MCPDeleteTemplate, "t-own-used", "u1"); len(f.UsedWithHistory) != 1 || !f.Blocked() {
		t.Errorf("retired with history: %+v", f)
	}
}

func TestMCPDeleteListBlockers(t *testing.T) {
	d := deleteFixture(t)
	blockedWith(t, d, MCPDeleteList, "l-own", false)
	// suppression data: a non-active recipient, or a journal row
	mustExec(t, d.db, `UPDATE recipients SET status = 'bounced' WHERE id = 'r2'`)
	mustExec(t, d.db, `UPDATE recipient_lists SET mcp_seen_seq = change_seq`)
	if f, _ := d.Facts(MCPDeleteList, "l-own", "u1"); f.NonActive != 1 || !f.Blocked() {
		t.Errorf("non-active: %+v", f)
	}
	mustExec(t, d.db, `UPDATE recipients SET status = 'active'`)
	mustExec(t, d.db, `UPDATE recipient_lists SET mcp_seen_seq = change_seq`)
	blockedWith(t, d, MCPDeleteList, "l-own", false)
	mustExec(t, d.db, `INSERT INTO unsubscribes (list_id, email, source_type, created_at) VALUES ('l-own', 'x@example.org', 'link', CURRENT_TIMESTAMP)`)
	blockedWith(t, d, MCPDeleteList, "l-own", true)
	mustExec(t, d.db, `DELETE FROM unsubscribes`)
	blockedWith(t, d, MCPDeleteList, "l-own", false)
	// reviewed by a person
	mustExec(t, d.db, `UPDATE recipient_lists SET reviewed_at = CURRENT_TIMESTAMP, reviewed_by = 'me'`)
	blockedWith(t, d, MCPDeleteList, "l-own", true)
}

func TestMCPDeleteChangedOutsideMCP(t *testing.T) {
	d := deleteFixture(t)
	rr := NewRecipientRepository(d.db)
	// a person adds a recipient in the panel, edits the list name
	blockedWith(t, d, MCPDeleteList, "l-own", false)
	if err := rr.AddRecipient(&models.Recipient{ListID: "l-own", Email: "c@example.org", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if f, _ := d.Facts(MCPDeleteList, "l-own", "u1"); !f.ChangedOutside || !f.Blocked() {
		t.Errorf("panel recipient: %+v", f)
	}
	// MCP writing afterwards does not take the panel change as its own
	if _, err := rr.UpsertRecipientsMarked("l-own", []RecipientUpsert{{Email: "d@example.org"}}, false, 50, true); err != nil {
		t.Fatal(err)
	}
	blockedWith(t, d, MCPDeleteList, "l-own", true)

	// an MCP-only change keeps it deletable
	mustExec(t, d.db, `UPDATE recipient_lists SET mcp_seen_seq = change_seq`)
	if _, err := rr.UpsertRecipientsMarked("l-own", []RecipientUpsert{{Email: "e@example.org"}}, false, 50, true); err != nil {
		t.Fatal(err)
	}
	blockedWith(t, d, MCPDeleteList, "l-own", false)
	// a counter refresh or the review of a person's list is not a change of the recipients
	if err := rr.UpdateListCounts("l-own"); err != nil {
		t.Fatal(err)
	}
	blockedWith(t, d, MCPDeleteList, "l-own", false)
	if err := rr.UpdateList(&models.RecipientList{ID: "l-own", Name: "renamed"}); err != nil {
		t.Fatal(err)
	}
	blockedWith(t, d, MCPDeleteList, "l-own", true)

	// campaign: settings and versions
	cr := NewCampaignRepository(d.db)
	blockedWith(t, d, MCPDeleteCampaign, "c-own", false)
	if err := cr.AddVariant(&models.CampaignVariant{CampaignID: "c-own", Name: "B", TemplateID: "t-own", Weight: 100}); err != nil {
		t.Fatal(err)
	}
	if f, _ := d.Facts(MCPDeleteCampaign, "c-own", "u1"); !f.ChangedOutside || !f.Blocked() {
		t.Errorf("panel variant: %+v", f)
	}
	mustExec(t, d.db, `UPDATE campaigns SET mcp_seen_seq = change_seq`)
	c, _ := cr.GetByID("c-own")
	c.Name = "edited"
	if err := cr.Update(c); err != nil {
		t.Fatal(err)
	}
	blockedWith(t, d, MCPDeleteCampaign, "c-own", true)
	// the MCP path: start, write, count the delta only
	mustExec(t, d.db, `UPDATE campaigns SET mcp_seen_seq = change_seq`)
	err := cr.InTx(func(tx *CampaignRepository) error {
		start, err := tx.ChangeSeq("c-own")
		if err != nil {
			return err
		}
		c.Name = "by mcp"
		if err := tx.Update(c); err != nil {
			return err
		}
		return tx.AddMCPSeen("c-own", start)
	})
	if err != nil {
		t.Fatal(err)
	}
	blockedWith(t, d, MCPDeleteCampaign, "c-own", false)
}

func TestMCPDeleteWritesAuditInTheTransaction(t *testing.T) {
	d := deleteFixture(t)
	audit := func(f *MCPDeleteFacts) *models.AuditLogEntry {
		return &models.AuditLogEntry{UserID: "u1", Action: "delete", EntityType: string(f.Kind), EntityID: f.ID, Details: `{"source":"mcp"}`}
	}
	count := func() int {
		var n int
		d.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'delete'`).Scan(&n)
		return n
	}
	// a refused check rolls the audit row back with the rest
	if _, err := d.Delete(MCPDeleteTemplate, "t-own", "u1", func(*MCPDeleteFacts) error { return errors.New("no") }, audit); err == nil || count() != 0 {
		t.Fatalf("refused: %v, audit rows %d", err, count())
	}
	if _, err := d.Delete(MCPDeleteTemplate, "t-own", "u1", nil, audit); err != nil || count() != 1 || exists(t, d, "templates", "t-own") {
		t.Fatalf("deleted: %v, audit rows %d", err, count())
	}
	// an audit that cannot be written stops the delete
	bad := func(f *MCPDeleteFacts) *models.AuditLogEntry {
		return &models.AuditLogEntry{Action: "delete", Details: "x"}
	}
	mustExec(t, d.db, `DROP TABLE audit_log`)
	if _, err := d.Delete(MCPDeleteList, "l-own", "u1", nil, bad); err == nil || !exists(t, d, "recipient_lists", "l-own") {
		t.Errorf("deleted without an audit row: %v", err)
	}
}
