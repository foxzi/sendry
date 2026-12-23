package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

func auditPage(t *testing.T, h *Handlers) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.AuditLog(w, httptest.NewRequest(http.MethodGet, "/settings/audit", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func wantAll(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Errorf("the page has no %q", p)
		}
	}
}

func TestAuditLogShowsWhatChanged(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	c := &models.Campaign{Name: "Autumn", FromEmail: "a@example.com", FromName: "Shop"}
	if err := h.campaigns.Create(c); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"from_email": {"a@example.com"}, "from_name": {"Shop <b>"}}
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetPathValue("id", c.ID)
	r.SetPathValue("row", "from")
	w := httptest.NewRecorder()
	h.CampaignSection(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}

	body := auditPage(t, h)
	wantAll(t, body, `<a href="/campaigns/`+c.ID+`">Autumn</a>`, `data-i18n="audit.f.from_name"`,
		`<span class="audit-value">Shop</span>`, `<span class="audit-value">Shop &lt;b&gt;</span>`)
	if strings.Contains(body, "Shop <b>") {
		t.Error("a value is not escaped")
	}
}

func TestAuditLogReadsOldEntries(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	for _, e := range []models.AuditLogEntry{
		{Action: "create", EntityType: "template", EntityID: "gone-1", Details: `{"name":"Old promo"}`},
		{Action: "delete", EntityType: "template", EntityID: "gone-1"},
		{Action: "api_recipient_resubscribe", EntityType: "recipient_list", EntityID: "l1", Details: "api_key=QA retest (temp) email=q@qa.test unsubscribed_by=api"},
		{Action: "pause", EntityType: "job", EntityID: "j1", Details: `{"from":"running","to":"paused","source":"mcp","token":"laptop"}`},
		{Action: "update", EntityType: "x", EntityID: "y", Details: `[1,`},
		{Action: "login", EntityType: "user", EntityID: "u1", Details: "oidc"},
	} {
		if err := h.settings.AddAuditLog(&e); err != nil {
			t.Fatal(err)
		}
	}
	body := auditPage(t, h)
	if n := strings.Count(body, `<span class="audit-name">Old promo</span>`); n != 2 {
		t.Errorf("the deleted template is named %d times, want 2 and no link", n)
	}
	wantAll(t, body, ">QA retest (temp)<", ">q@qa.test<", `data-i18n="audit.v.unsubscribed_by.api"`,
		`data-i18n="audit.v.status.paused"`, "laptop", "[1,", `data-i18n="audit.v.method.oidc"`)
}

func TestGlobalVariableAudit(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	save := func(form url.Values) {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		h.GlobalVariablesUpdate(httptest.NewRecorder(), r)
	}
	save(url.Values{"key": {"company"}, "value": {"One"}})
	save(url.Values{"key": {"company"}, "value": {"Two"}})
	save(url.Values{"key": {"smtp_password"}, "value": {"hunter2"}})
	save(url.Values{"key": {"smtp_password"}, "action": {"delete"}})

	var details string
	d.QueryRow(`SELECT details FROM audit_log WHERE entity_id = 'company' ORDER BY id DESC LIMIT 1`).Scan(&details)
	if details != `{"changes":{"value":{"old":"One","new":"Two"}}}` {
		t.Errorf("details = %s", details)
	}
	var leaked int
	d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE details LIKE '%hunter2%'`).Scan(&leaked)
	if leaked != 0 {
		t.Error("a secret is in the audit log")
	}
}
