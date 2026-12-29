package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/sendry"
)

func TestDeliveryRulePages(t *testing.T) {
	h, _ := newSectionsTestHandlers(t)
	h.sendry = sendry.NewManager([]config.SendryServer{{Name: "mx1"}, {Name: "mx2"}})

	page := func(handler http.HandlerFunc, url, id string) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, url, nil)
		r.SetPathValue("id", id)
		handler(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	page(h.DeliveryRules, "/delivery-rules", "") // without rules
	domain := &models.Domain{Domain: "shop.example", Mode: "production"}
	if err := h.domains.Create(domain); err != nil {
		t.Fatal(err)
	}
	if err := h.domains.CreateDeployment(domain.ID, "mx1", "deployed", "", ""); err != nil {
		t.Fatal(err)
	}
	if body := page(h.DeliveryRuleNew, "/delivery-rules/new?domain=shop.example", ""); !strings.Contains(body, `value="shop.example" data-servers="mx1" selected`) {
		t.Error("the domain is not chosen in the form opened from its page")
	}

	act(t, h.DeliveryRuleSave, url.Values{"domains": {" iCloud.com, @me.com;me.com "}, "servers": {"mx2", "unknown"}})
	wantAudit(t, h, "create", "delivery_rule", "", `"icloud.com, me.com"`, `["mx2"]`)
	rules, err := h.deliveryRules.List()
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules %v, %v", rules, err)
	}
	id := rules[0].ID
	body := page(h.DeliveryRuleEdit, "/delivery-rules/"+id, id)
	for _, want := range []string{`value="icloud.com, me.com"`, `value="mx2" checked`, `action="/delivery-rules/` + id + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s on the edit page", want)
		}
	}

	for name, tt := range map[string]struct {
		form url.Values
		code int
	}{
		"bad domain":     {url.Values{"domains": {"a@icloud.com"}, "servers": {"mx1"}}, http.StatusBadRequest},
		"no servers":     {url.Values{"domains": {"mail.ru"}}, http.StatusBadRequest},
		"all mail":       {url.Values{"servers": {"mx1"}, "retry_on": {"spam"}}, http.StatusBadRequest},
		"unknown sender": {url.Values{"from_domain": {"gone.example"}, "servers": {"mx1"}}, http.StatusBadRequest},
		"no errors":      {url.Values{"kind": {"retry"}, "domains": {"mail.ru"}, "servers": {"mx1"}}, http.StatusBadRequest},
		"useless error":  {url.Values{"kind": {"retry"}, "retry_on": {"mailbox_full"}}, http.StatusBadRequest},
		"unknown server": {url.Values{"domains": {"mail.ru"}, "servers": {"mx9"}}, http.StatusBadRequest},
		"taken domain":   {url.Values{"domains": {"me.com"}, "servers": {"mx1"}}, http.StatusConflict},
	} {
		r := httptest.NewRequest(http.MethodPost, "/delivery-rules", strings.NewReader(tt.form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.DeliveryRuleSave(w, r)
		if w.Code != tt.code {
			t.Errorf("%s: status %d, want %d", name, w.Code, tt.code)
		}
		if body := w.Body.String(); !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `value="`+strings.Trim(tt.form.Get("domains"), " ,")+`"`) {
			t.Errorf("%s: the form is not shown again as filled in", name)
		}
		if retry := strings.Contains(w.Body.String(), `value="retry" checked`); retry != (tt.form.Get("kind") == "retry") {
			t.Errorf("%s: the kind of the rule is lost", name)
		}
	}

	act(t, h.DeliveryRuleSave, url.Values{"domains": {"me.com"}, "servers": {"mx1"}}, "id", id)
	wantAudit(t, h, "update", "delivery_rule", id, `["mx1"]`)

	// a retry rule of the domain is on its page, and saving it leads back there
	form := url.Values{"from_domain": {"shop.example"}, "kind": {"retry"}, "retry_on": {"spam", "rejected"}, "servers": {"mx2"}, "back": {"shop.example"}}
	r := httptest.NewRequest(http.MethodPost, "/delivery-rules", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.DeliveryRuleSave(w, r)
	if got := w.Header().Get("Location"); got != "/domains/"+domain.ID+"#delivery-rules" {
		t.Errorf("after saving: %d %q", w.Code, got)
	}
	body = page(h.CentralDomainsView, "/domains/"+domain.ID, domain.ID)
	if !strings.Contains(body, `data-i18n="error_type.spam"`) || !strings.Contains(body, "?back=shop.example") {
		t.Error("the rule is not on the page of the domain")
	}
	page(h.DeliveryRules, "/delivery-rules", "")
	rules, _ = h.deliveryRules.List()
	if err := h.deliveryRules.Delete(rules[1].ID); err != nil {
		t.Fatal(err)
	}

	act(t, h.DeliveryRuleDelete, url.Values{}, "id", id)
	wantAudit(t, h, "delete", "delivery_rule", id)
	if rules, _ := h.deliveryRules.List(); len(rules) != 0 {
		t.Errorf("left after delete: %v", rules)
	}
}
