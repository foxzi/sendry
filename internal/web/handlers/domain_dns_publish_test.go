package handlers

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/dnsprovider"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// fakeNamedot is an in-memory namedot API with one zone.
type fakeNamedot struct {
	mu     sync.Mutex
	zone   string
	rrsets map[uint64]map[string]any
	nextID uint64
}

func (f *fakeNamedot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/zones":
		if r.URL.Query().Get("name") != f.zone {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": f.zone + "."})
	case r.URL.Path == "/zones/1/rrsets" && r.Method == http.MethodGet:
		list := []map[string]any{}
		for id, rs := range f.rrsets {
			c := map[string]any{"id": id}
			for k, v := range rs {
				c[k] = v
			}
			list = append(list, c)
		}
		_ = json.NewEncoder(w).Encode(list)
	case r.URL.Path == "/zones/1/rrsets" && r.Method == http.MethodPost:
		f.nextID++
		f.rrsets[f.nextID] = decodeBody(r)
		_, _ = w.Write([]byte("{}"))
	case strings.HasPrefix(r.URL.Path, "/zones/1/rrsets/") && r.Method == http.MethodPut:
		var id uint64
		fmt.Sscanf(strings.TrimPrefix(r.URL.Path, "/zones/1/rrsets/"), "%d", &id)
		f.rrsets[id] = decodeBody(r)
		_, _ = w.Write([]byte("{}"))
	default:
		http.NotFound(w, r)
	}
}

func decodeBody(r *http.Request) map[string]any {
	var m map[string]any
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &m)
	return m
}

func TestCentralDomainsPublishDNS(t *testing.T) {
	h, database, cleanup := newDomainViewTestHandlers(t)
	defer cleanup()
	domainID := createTestDomain(t, database, "pub.example")

	ns := &fakeNamedot{zone: "pub.example", nextID: 10, rrsets: map[uint64]map[string]any{
		10: {"name": "pub.example.", "type": "TXT", "records": []any{map[string]any{"data": `"google-site-verification=x"`}}},
	}}
	srv := httptest.NewServer(ns)
	defer srv.Close()
	h.dnsProviders = []dnsprovider.Provider{dnsprovider.NewNamedot(srv.URL, "tok")}

	// The preview offers the records and a dialog to pick them in.
	req := httptest.NewRequest(http.MethodGet, "/domains/"+domainID+"?check=true", nil)
	req.SetPathValue("id", domainID)
	w := httptest.NewRecorder()
	h.CentralDomainsView(w, req)
	for _, want := range []string{`<dialog class="dns-dialog"`, `name="record" value="SPF" checked`, `name="record" value="DMARC" checked`, `<ins>v=spf1</ins>`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("preview has no %s", want)
		}
	}

	// Nothing ticked: nothing published.
	req = httptest.NewRequest(http.MethodPost, "/domains/"+domainID+"/dns-publish", strings.NewReader("provider=namedot"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", domainID)
	w = httptest.NewRecorder()
	h.CentralDomainsPublishDNS(w, req)
	if loc, _ := url.Parse(w.Header().Get("Location")); loc.Query().Get("count") != "0" || len(ns.rrsets) != 1 {
		t.Fatalf("with no records ticked: redirect = %s, rrsets = %v", loc, ns.rrsets)
	}

	req = httptest.NewRequest(http.MethodPost, "/domains/"+domainID+"/dns-publish", strings.NewReader("provider=namedot&record=SPF&record=DMARC"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", domainID)
	w = httptest.NewRecorder()
	h.CentralDomainsPublishDNS(w, req)

	if w.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	if q := loc.Query(); q.Get("count") != "2" || q.Get("publish_error") != "" || q.Get("published") != "namedot" {
		t.Fatalf("redirect = %s, want 2 records (SPF, DMARC; DKIM has no key) and no error", loc)
	}

	apex := ns.rrsets[10]["records"].([]any)
	if len(apex) != 2 || apex[0].(map[string]any)["data"] != `"google-site-verification=x"` ||
		apex[1].(map[string]any)["data"] != `"v=spf1 a mx ~all"` {
		t.Errorf("apex TXT = %v, want verification kept and SPF added", apex)
	}
	if len(ns.rrsets) != 2 {
		t.Errorf("rrsets = %v, want apex + _dmarc", ns.rrsets)
	}

	// The check now sees nothing left to publish.
	req = httptest.NewRequest(http.MethodGet, "/domains/"+domainID+"?check=true", nil)
	req.SetPathValue("id", domainID)
	w = httptest.NewRecorder()
	h.CentralDomainsView(w, req)
	body := w.Body.String()
	if !strings.Contains(body, `data-i18n="infra.dns_action_noop"`) || strings.Contains(body, `data-i18n="infra.dns_preview_open"`) ||
		!strings.Contains(body, `data-i18n="infra.dns_edit_open"`) || !strings.Contains(body, `name="record" value="SPF" disabled`) {
		t.Errorf("after publishing the plan should be up to date, with records only to edit")
	}

	// Unknown provider.
	req = httptest.NewRequest(http.MethodPost, "/domains/"+domainID+"/dns-publish", strings.NewReader("provider=cloudflare"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", domainID)
	w = httptest.NewRecorder()
	h.CentralDomainsPublishDNS(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("unconfigured provider: status = %d", w.Code)
	}
}

// An existing SPF record gets the missing terms, a DMARC policy of the
// domain's own is replaced only when ticked, and a record that changed
// after the preview was opened is not touched.
func TestCentralDomainsPublishDNS_MergeAndStalePreview(t *testing.T) {
	h, database, cleanup := newDomainViewTestHandlers(t)
	defer cleanup()
	domainID := createTestDomain(t, database, "merge.example")

	const spf = "v=spf1 ip4:1.2.3.4 include:mail.other.example -all"
	ns := &fakeNamedot{zone: "merge.example", nextID: 11, rrsets: map[uint64]map[string]any{
		10: {"name": "merge.example.", "type": "TXT", "records": []any{map[string]any{"data": `"` + spf + `"`}}},
		11: {"name": "_dmarc.merge.example.", "type": "TXT", "records": []any{map[string]any{"data": `"v=DMARC1; p=none"`}}},
	}}
	srv := httptest.NewServer(ns)
	defer srv.Close()
	h.dnsProviders = []dnsprovider.Provider{dnsprovider.NewNamedot(srv.URL, "tok")}

	req := httptest.NewRequest(http.MethodGet, "/domains/"+domainID+"?check=true", nil)
	req.SetPathValue("id", domainID)
	w := httptest.NewRecorder()
	h.CentralDomainsView(w, req)
	body := w.Body.String()
	for _, want := range []string{
		`name="record" value="SPF" checked`,
		`<input type="checkbox" name="record" value="DMARC">`,
		`<span>include:mail.other.example</span> <ins>a</ins> <ins>mx</ins> <span>-all</span>`,
		`<del>p=none;</del> <ins>p=quarantine;</ins>`,
		`data-i18n="infra.dns_note_dmarc_differs"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("preview has no %s", want)
		}
	}

	publish := func(form url.Values) url.Values {
		form.Set("provider", "namedot")
		req := httptest.NewRequest(http.MethodPost, "/domains/"+domainID+"/dns-publish", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", domainID)
		w := httptest.NewRecorder()
		h.CentralDomainsPublishDNS(w, req)
		loc, _ := url.Parse(w.Header().Get("Location"))
		return loc.Query()
	}
	data := func(id uint64) any {
		return ns.rrsets[id]["records"].([]any)[0].(map[string]any)["data"]
	}

	// The preview was built from another SPF value: refused.
	q := publish(url.Values{"record": {"SPF"}, "seen_SPF": {"v=spf1 -all"}})
	if q.Get("count") != "0" || q.Get("stale") != "SPF" || q.Get("publish_error") != "" || data(10) != `"`+spf+`"` {
		t.Fatalf("stale preview: redirect = %v, SPF = %v", q, data(10))
	}

	q = publish(url.Values{"record": {"SPF"}, "seen_SPF": {spf}, "seen_DMARC": {"v=DMARC1; p=none"}})
	if q.Get("count") != "1" || q.Get("publish_error") != "" {
		t.Fatalf("redirect = %v, want one record and no error", q)
	}
	if want := `"v=spf1 ip4:1.2.3.4 include:mail.other.example a mx -all"`; data(10) != want {
		t.Errorf("SPF = %v, want %s", data(10), want)
	}
	if data(11) != `"v=DMARC1; p=none"` {
		t.Errorf("DMARC = %v, want the domain's own policy kept", data(11))
	}
}

// The value typed in the preview is written as it is, a broken one stops
// the whole publish, and SPF comes in two forms when server IPs are known.
func TestCentralDomainsPublishDNS_EditedValueAndSPFForms(t *testing.T) {
	h, database, cleanup := newDomainViewTestHandlers(t)
	defer cleanup()
	domainID := createTestDomain(t, database, "edit.example")
	if err := repository.NewSettingsRepository(database.DB).SetVariable("spf_include", "_spf.example.net", ""); err != nil {
		t.Fatal(err)
	}
	mta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"hostname":"mx1.example.net","ipv4":"203.0.113.10"}`))
	}))
	defer mta.Close()
	h.sendry = sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: mta.URL}})

	const spf = "v=spf1 a mx include:_spf.example.net -all"
	ns := &fakeNamedot{zone: "edit.example", nextID: 10, rrsets: map[uint64]map[string]any{
		10: {"name": "edit.example.", "type": "TXT", "records": []any{map[string]any{"data": `"` + spf + `"`}}},
	}}
	srv := httptest.NewServer(ns)
	defer srv.Close()
	h.dnsProviders = []dnsprovider.Provider{dnsprovider.NewNamedot(srv.URL, "tok")}

	req := httptest.NewRequest(http.MethodGet, "/domains/"+domainID+"?check=true", nil)
	req.SetPathValue("id", domainID)
	w := httptest.NewRecorder()
	h.CentralDomainsView(w, req)
	body := html.UnescapeString(w.Body.String())
	for _, want := range []string{
		`value="include" data-dns-form data-value="` + spf + `" checked`,
		`value="ips" data-dns-form data-value="v=spf1 a mx ip4:203.0.113.10 -all">`,
		`<code>v=spf1 a mx ip4:203.0.113.10 ~all</code>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page has no %s", want)
		}
	}

	publish := func(form url.Values) url.Values {
		form.Set("provider", "namedot")
		req := httptest.NewRequest(http.MethodPost, "/domains/"+domainID+"/dns-publish", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("id", domainID)
		w := httptest.NewRecorder()
		h.CentralDomainsPublishDNS(w, req)
		loc, _ := url.Parse(w.Header().Get("Location"))
		return loc.Query()
	}
	spfNow := func() any { return ns.rrsets[10]["records"].([]any)[0].(map[string]any)["data"] }

	const edited = "v=spf1 ip4:203.0.113.10 ip4:198.51.100.0/24 -all"
	q := publish(url.Values{"record": {"SPF", "DMARC"}, "seen_SPF": {spf}, "value_SPF": {edited}, "value_DMARC": {"v=DMARC1; p=nope"}})
	if q.Get("count") != "0" || !strings.Contains(q.Get("publish_error"), "DMARC") || spfNow() != `"`+spf+`"` || len(ns.rrsets) != 1 {
		t.Fatalf("bad DMARC: redirect = %v, rrsets = %v", q, ns.rrsets)
	}

	q = publish(url.Values{"record": {"SPF"}, "seen_SPF": {"v=spf1 -all"}, "value_SPF": {edited}})
	if q.Get("stale") != "SPF" || spfNow() != `"`+spf+`"` {
		t.Fatalf("stale preview: redirect = %v, SPF = %v", q, spfNow())
	}

	q = publish(url.Values{"record": {"SPF"}, "seen_SPF": {spf}, "value_SPF": {edited + "\r\n"}})
	if q.Get("count") != "1" || q.Get("publish_error") != "" || spfNow() != `"`+edited+`"` {
		t.Fatalf("redirect = %v, SPF = %v", q, spfNow())
	}
}
