package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

var checkedMode = regexp.MustCompile(`name="mode" value="(\w+)" checked`)

// The edit form shows the stored settings, and saving what it shows keeps them.
func TestCentralDomainsEditForm(t *testing.T) {
	h, _ := newDKIMTestHandlers(t)
	d := &models.Domain{Domain: "shop.example", Mode: "redirect", RedirectTo: []string{"qa@shop.example", "b@shop.example"}, DefaultFrom: "no-reply@shop.example", RateLimitDay: 500}
	if err := h.domains.Create(d); err != nil {
		t.Fatal(err)
	}

	body := domainForm(t, h, d.ID)
	if m := checkedMode.FindAllStringSubmatch(body, -1); len(m) != 1 || m[0][1] != "redirect" {
		t.Errorf("checked modes = %v, want only redirect", m)
	}
	for _, want := range []string{"qa@shop.example\nb@shop.example\n</textarea>", `value="no-reply@shop.example"`, `name="rate_limit_day" class="input" min="0" value="500"`, `name="rate_limit_hour" class="input" min="0" value=""`, `data-i18n="infra.df_after_save_none"`} {
		if !strings.Contains(body, want) {
			t.Errorf("edit form misses %q", want)
		}
	}

	form := url.Values{"mode": {"redirect"}, "redirect_to": {"qa@shop.example\r\nb@shop.example\r\n"}, "bcc_to": {""}, "dkim_key_id": {""},
		"default_from": {"no-reply@shop.example"}, "rate_limit_hour": {""}, "rate_limit_day": {"500"}, "rate_limit_recipients": {""}}
	req := httptest.NewRequest(http.MethodPut, "/domains/"+d.ID, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", d.ID)
	rec := httptest.NewRecorder()
	h.CentralDomainsUpdate(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	got, err := h.domains.GetByID(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != "redirect" || !slices.Equal(got.RedirectTo, d.RedirectTo) || got.DefaultFrom != d.DefaultFrom || got.RateLimitDay != 500 || got.RateLimitHour != 0 || got.DKIMEnabled {
		t.Errorf("saved domain = %+v", got)
	}
}

func TestCentralDomainsNewForm(t *testing.T) {
	h, _ := newDKIMTestHandlers(t)
	rec := httptest.NewRecorder()
	h.CentralDomainsNew(rec, httptest.NewRequest(http.MethodGet, "/domains/new", nil))
	if m := checkedMode.FindAllStringSubmatch(rec.Body.String(), -1); rec.Code != http.StatusOK || len(m) != 1 || m[0][1] != "production" {
		t.Errorf("new form: %d, checked modes = %v, want only production", rec.Code, m)
	}
}

func domainForm(t *testing.T, h *Handlers, id string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/domains/"+id+"/edit", nil)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	h.CentralDomainsEdit(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("edit form: %d %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// The selector always comes from the key: the servers sign with it, so a DNS
// record under another name would never match.
func TestCentralDomainSelectorIsOfTheKey(t *testing.T) {
	h, _ := newDKIMTestHandlers(t)
	key := createTestDKIMKey(t, h, "shop.example")

	post := func(fn http.HandlerFunc, id string, form url.Values) {
		req := httptest.NewRequest(http.MethodPost, "/domains/"+id, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		fn(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("save: %d %s", rec.Code, rec.Body)
		}
	}
	form := url.Values{"domain": {"new.example"}, "mode": {"production"}, "dkim_enabled": {"on"}, "dkim_key_id": {key.ID}, "dkim_selector": {"other"}}
	post(h.CentralDomainsCreate, "", form)
	if d, _ := h.domains.GetByDomain("new.example"); d == nil || d.DKIMSelector != key.Selector || d.DKIMKeyID != key.ID {
		t.Errorf("created domain = %+v, want selector %q", d, key.Selector)
	}

	// A domain saved earlier with another selector is read with the key's.
	old := createDKIMTestDomain(t, h, &models.Domain{Domain: "shop.example", DKIMEnabled: true, DKIMSelector: "old", DKIMKeyID: key.ID})
	if d, _ := h.domains.GetByID(old.ID); d.DKIMSelector != key.Selector {
		t.Errorf("GetByID selector = %q, want %q", d.DKIMSelector, key.Selector)
	}
	list, err := h.domains.List(models.DomainFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.DKIMSelector != key.Selector {
			t.Errorf("list: %s has selector %q, want %q", d.Domain, d.DKIMSelector, key.Selector)
		}
	}

	// Imported without a key: saving the form keeps the server's selector.
	imported := createDKIMTestDomain(t, h, &models.Domain{Domain: "imported.example", DKIMEnabled: true, DKIMSelector: "s9"})
	post(h.CentralDomainsUpdate, imported.ID, url.Values{"mode": {"production"}, "dkim_enabled": {"on"}, "dkim_key_id": {""}})
	if d, _ := h.domains.GetByID(imported.ID); d.DKIMSelector != "s9" || !d.DKIMEnabled {
		t.Errorf("imported domain = %+v, want selector s9 kept", d)
	}
}

// The server refuses what the browser form would not let through.
func TestCentralDomainsRefuseBadForm(t *testing.T) {
	h, _ := newDKIMTestHandlers(t)
	d := &models.Domain{Domain: "shop.example", Mode: "sandbox"}
	if err := h.domains.Create(d); err != nil {
		t.Fatal(err)
	}
	post := func(fn http.HandlerFunc, form url.Values) int {
		req := httptest.NewRequest(http.MethodPost, "/domains", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", d.ID)
		rec := httptest.NewRecorder()
		fn(rec, req)
		return rec.Code
	}
	for name, form := range map[string]url.Values{
		"name":         {"domain": {"bad domain!"}},
		"short name":   {"domain": {"localhost"}},
		"mode":         {"mode": {"zzz"}},
		"no addresses": {"mode": {"redirect"}},
		"address":      {"mode": {"bcc"}, "bcc_to": {"a@shop.example\nnope"}},
		"negative":     {"rate_limit_hour": {"-5"}},
		"not a number": {"rate_limit_day": {"many"}},
		"sender":       {"default_from": {"nope"}},
		"missing key":  {"dkim_enabled": {"on"}, "dkim_key_id": {"gone"}},
	} {
		if form.Get("domain") == "" {
			form.Set("domain", "new.example")
			if code := post(h.CentralDomainsUpdate, form); code != http.StatusBadRequest {
				t.Errorf("update, %s: %d", name, code)
			}
		}
		if code := post(h.CentralDomainsCreate, form); code != http.StatusBadRequest {
			t.Errorf("create, %s: %d", name, code)
		}
	}
	list, err := h.domains.List(models.DomainFilter{})
	if err != nil || len(list) != 1 || list[0].Mode != "sandbox" {
		t.Errorf("domains after refused forms: %+v, %v", list, err)
	}

	// a key that cannot be read must not unlink the one the domain has
	if _, err := h.db.Exec(`ALTER TABLE dkim_keys RENAME TO dkim_keys_gone`); err != nil {
		t.Fatal(err)
	}
	if err := h.signWithKey(&models.Domain{}, "some-key"); err == nil {
		t.Error("a database error was taken for a missing key")
	}
}
