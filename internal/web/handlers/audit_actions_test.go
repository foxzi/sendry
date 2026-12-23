package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

// act calls a handler with a form and path values given as key, value pairs.
func act(t *testing.T, f http.HandlerFunc, form url.Values, path ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for i := 0; i+1 < len(path); i += 2 {
		r.SetPathValue(path[i], path[i+1])
	}
	w := httptest.NewRecorder()
	f(w, r)
	if w.Code >= 400 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	return w
}

// lastAudit is the newest entry of the log.
func lastAudit(t *testing.T, h *Handlers) models.AuditLogEntry {
	t.Helper()
	list, _, err := h.settings.ListAuditLog(models.AuditLogFilter{Limit: 1})
	if err != nil || len(list) == 0 {
		t.Fatalf("audit log: %v, %d entries", err, len(list))
	}
	return list[0]
}

func wantAudit(t *testing.T, h *Handlers, action, typ, id string, details ...string) {
	t.Helper()
	e := lastAudit(t, h)
	if e.Action != action || e.EntityType != typ || id != "" && e.EntityID != id {
		t.Errorf("logged %s %s %s, want %s %s %s", e.Action, e.EntityType, e.EntityID, action, typ, id)
	}
	for _, d := range details {
		if !strings.Contains(e.Details, d) {
			t.Errorf("%s %s: no %s in %s", action, typ, d, e.Details)
		}
	}
}

func TestDomainChangesAreAudited(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	act(t, h.CentralDomainsCreate, url.Values{"domain": {"shop.example"}, "mode": {"sandbox"}})
	d, err := h.domains.GetByDomain("shop.example")
	if err != nil || d == nil {
		t.Fatal(err)
	}
	wantAudit(t, h, "create", "domain", d.ID, `"name":"shop.example"`, `"mode":{"old":"","new":"sandbox"}`)

	act(t, h.CentralDomainsUpdate, url.Values{"mode": {"redirect"}, "redirect_to": {"a@example.com\nb@example.com"}, "rate_limit_hour": {"50"}}, "id", d.ID)
	wantAudit(t, h, "update", "domain", d.ID, `"mode":{"old":"sandbox","new":"redirect"}`,
		`"redirect_to":{"old":"","new":"a@example.com, b@example.com"}`, `"rate_limit_hour":{"old":0,"new":50}`)

	// an unknown server: the failed attempt is logged too
	act(t, h.CentralDomainsDeploy, url.Values{"servers": {"mx-none"}}, "id", d.ID)
	wantAudit(t, h, "deploy", "domain", d.ID, `"server":"mx-none"`, `"outcome":"error"`)

	act(t, h.CentralDomainsDelete, nil, "id", d.ID)
	wantAudit(t, h, "delete", "domain", d.ID, `"name":"shop.example"`)
	wantAll(t, auditPage(t, h), "shop.example", `data-i18n="audit.f.redirect_to"`)
}

func TestKeyChangesAreAuditedWithoutSecrets(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	act(t, h.CentralDKIMCreate, url.Values{"domain": {"shop.example"}, "selector": {"mail"}})
	wantAudit(t, h, "create", "dkim_key", "", `"name":"mail._domainkey.shop.example"`)
	e := lastAudit(t, h)
	if strings.Contains(e.Details, "PRIVATE") {
		t.Error("the private key is in the log")
	}
	act(t, h.CentralDKIMDelete, nil, "id", e.EntityID)
	wantAudit(t, h, "delete", "dkim_key", e.EntityID)

	perm := models.APIKeyPermissions[0]
	w := act(t, h.APIKeyCreate, url.Values{"name": {"CRM"}, "permissions": {perm}})
	loc, _ := url.Parse(w.Header().Get("Location"))
	key := loc.Query().Get("new_key")
	wantAudit(t, h, "create", "api_key", "", `"name":"CRM"`, perm)
	e = lastAudit(t, h)
	if key == "" || strings.Contains(e.Details, key) {
		t.Errorf("the key %q is in the log: %s", key, e.Details)
	}
	act(t, h.APIKeyEdit, url.Values{"name": {"CRM 2"}, "permissions": {perm}, "allowed_domains": {"shop.example"}}, "id", e.EntityID)
	wantAudit(t, h, "update", "api_key", e.EntityID, `"name":{"old":"CRM","new":"CRM 2"}`, `"allowed_domains":{"old":"","new":"shop.example"}`)
	act(t, h.APIKeyToggle, nil, "id", e.EntityID)
	wantAudit(t, h, "update", "api_key", e.EntityID, `"active":{"old":true,"new":false}`)
	act(t, h.APIKeyDelete, nil, "id", e.EntityID)
	wantAudit(t, h, "delete", "api_key", e.EntityID, `"name":"CRM 2"`)
}

func TestListAndJobActionsAreAudited(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	act(t, h.RecipientListCreate, url.Values{"name": {"Clients"}})
	wantAudit(t, h, "create", "recipient_list", "", `"name":"Clients"`)
	id := lastAudit(t, h).EntityID
	act(t, h.RecipientListUpdate, url.Values{"name": {"Buyers"}}, "id", id)
	wantAudit(t, h, "update", "recipient_list", id, `"name":{"old":"Clients","new":"Buyers"}`)
	act(t, h.RecipientAdd, url.Values{"email": {"new@example.org"}}, "id", id)
	wantAudit(t, h, "recipients_add", "recipient_list", id, "new@example.org")
	act(t, h.RecipientListDelete, nil, "id", id)
	wantAudit(t, h, "delete", "recipient_list", id, `"name":"Buyers"`)

	if _, err := d.Exec(`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, servers, strategy, stats) VALUES ('j1', 'c1', 'l1', 'running', '[]', 'round-robin', '{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO send_job_items (id, job_id, recipient_id, variant_id, server_name, status) VALUES ('i1', 'j1', 'ra', 'v1', 'mx1', 'failed')`); err != nil {
		t.Fatal(err)
	}
	act(t, h.JobPause, nil, "id", "j1")
	wantAudit(t, h, "pause", "job", "j1", `"from":"running"`, `"to":"paused"`, `"campaign_id":"c1"`)
	act(t, h.JobResume, nil, "id", "j1")
	wantAudit(t, h, "resume", "job", "j1", `"to":"running"`)
	if _, err := d.Exec(`UPDATE send_jobs SET status = 'completed' WHERE id = 'j1'`); err != nil {
		t.Fatal(err)
	}
	act(t, h.JobRetry, nil, "id", "j1")
	wantAudit(t, h, "retry", "job", "j1", `"from":"completed"`, `"emails":1`)
	act(t, h.JobCancel, nil, "id", "j1")
	wantAudit(t, h, "cancel", "job", "j1", `"to":"cancelled"`)
}

// A short ID without a name used to break the whole page.
func TestAuditLogShortID(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	for _, id := range []string{"m1", ""} {
		h.settings.LogActionIP("", "", "", "delete_queue", "mta_message", id, `{"server":"mx1"}`)
	}
	h.settings.LogActionIP("", "", "", "purge_queue", "server", "mx1", `{"deleted":3}`)
	wantAll(t, auditPage(t, h), `title="m1">m1</span>`, `<a href="/servers/mx1">mx1</a>`)
}
