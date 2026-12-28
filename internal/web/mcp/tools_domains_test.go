package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/dnsprovider"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// domainMTA keeps the domains it is given, as a server does.
type domainMTA struct {
	mu      sync.Mutex
	domains map[string]map[string]any
	uploads int
	writes  int
}

func (f *domainMTA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	name := strings.TrimPrefix(r.URL.Path, "/api/v1/domains/")
	switch {
	case r.URL.Path == "/api/v1/dkim/upload":
		f.uploads++
		json.NewEncoder(w).Encode(map[string]any{"key_file": "/keys/x.key"})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/domains"):
		list := []any{}
		for _, d := range f.domains {
			list = append(list, d)
		}
		json.NewEncoder(w).Encode(map[string]any{"domains": list})
	case r.Method == http.MethodPut && f.domains[name] != nil:
		f.writes++
		body["domain"] = name
		f.domains[name] = body
		json.NewEncoder(w).Encode(body)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/domains":
		f.writes++
		f.domains[body["domain"].(string)] = body
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(body)
	default:
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	}
}

func TestDomainRights(t *testing.T) {
	s := &Server{}
	for perm, want := range map[string][]string{
		models.MCPPermDomains:    {"create_dkim_key", "create_domain", "deploy_domain", "update_domain"},
		models.MCPPermDNSPublish: {"preview_dns_publish", "publish_dns"},
	} {
		got := s.ToolNames([]string{perm})
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", perm, got)
		}
		var others []string
		for _, d := range models.MCPPermissions {
			if d.Key != perm {
				others = append(others, d.Key)
			}
		}
		for _, n := range s.ToolNames(others) {
			if slices.Contains(want, n) {
				t.Errorf("%s exposed without %s", n, perm)
			}
		}
	}
}

func TestCreateUpdateDeployDomain(t *testing.T) {
	mta := &domainMTA{domains: map[string]map[string]any{}}
	live := httptest.NewServer(mta)
	defer live.Close()
	dead := httptest.NewServer(nil)
	dead.Close()
	var published []string // TXT at the selector name
	var dnsErr error
	var forgotten []string
	d, srv := setupWith(t, func(s *Server) {
		s.WithSendry(sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: live.URL}, {Name: "mx2", BaseURL: dead.URL}}))
		s.WithDeployHook(func(n string) { forgotten = append(forgotten, n) })
		s.lookupTXT = func(context.Context, string) ([]string, error) { return published, dnsErr }
	})
	domains := repository.NewDomainRepository(d)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermDomains).Token)

	// key
	raw := call(t, cs, "create_dkim_key", map[string]any{"domain": "Shop.example", "selector": "S1"})
	if strings.Contains(raw, "PRIVATE") {
		t.Fatalf("private key leaked: %s", raw)
	}
	var key createDKIMOut
	decode(t, raw, &key)
	if key.DNSName != "s1._domainkey.shop.example" || !strings.HasPrefix(key.DNSRecord, "v=DKIM1; k=rsa; p=") {
		t.Errorf("key: %+v", key)
	}
	for _, in := range []map[string]any{
		{"domain": "shop.example", "selector": "s1"}, {"domain": "shop.example", "selector": "a/b"},
		{"domain": "shop.example", "selector": ""}, {"domain": "shop", "selector": "x"}, {"domain": "../x.y", "selector": "x"},
	} {
		callErr(t, cs, "create_dkim_key", in)
	}

	// create
	for _, in := range []map[string]any{
		{"domain": "shop.example", "mode": "live"},
		{"domain": "shop.example", "mode": ""},
		{"domain": "shop.example", "mode": "bcc"},
		{"domain": "shop.example", "mode": "production", "bcc_to": []string{"a@b.example"}},
		{"domain": "shop.example", "mode": "redirect", "redirect_to": []string{"nope"}},
		{"domain": "shop.example", "mode": "production", "dkim_selector": "other"},
		{"domain": "shop.example", "mode": "production", "dkim_enabled": true},
		{"domain": "shop.example", "mode": "production", "messages_per_hour": -1},
	} {
		callErr(t, cs, "create_domain", in)
	}
	if got, _ := domains.GetByDomain("shop.example"); got != nil {
		t.Fatal("a refused call created the domain")
	}
	call(t, cs, "create_domain", map[string]any{"domain": "Shop.example", "mode": "sandbox", "dkim_selector": "s1", "messages_per_day": 500})
	got, _ := domains.GetByDomain("shop.example")
	if got == nil || got.Mode != "sandbox" || !got.DKIMEnabled || got.DKIMKeyID == "" || got.RateLimitDay != 500 {
		t.Fatalf("created: %+v", got)
	}
	callErr(t, cs, "create_domain", map[string]any{"domain": "shop.example", "mode": "sandbox"})
	if mta.writes+mta.uploads != 0 {
		t.Error("creating touched the server")
	}

	// deploy: refused without the code, with an unknown and with a dead server
	callErr(t, cs, "deploy_domain", map[string]any{"domain": "shop.example", "servers": []string{}})
	callErr(t, cs, "deploy_domain", map[string]any{"domain": "shop.example", "servers": []string{"mx9"}})
	if msg := callErr(t, cs, "deploy_domain", map[string]any{"domain": "shop.example", "servers": []string{"mx1", "mx2"}}); !strings.Contains(msg, "server unreachable") || strings.Contains(msg, "127.0.0.1") {
		t.Errorf("dead server: %s", msg)
	}
	in := map[string]any{"domain": "shop.example", "servers": []string{"mx1"}}
	dnsErr = &net.DNSError{IsNotFound: true}
	in = confirmed(t, cs, "deploy_domain", in, "will be added", "NOT PUBLISHED", "NOT delivered")
	// the DNS changed since: the warning is given again
	dnsErr, published = nil, []string{"v=DKIM1; p=OTHER"}
	msg := callErr(t, cs, "deploy_domain", in)
	if !strings.Contains(msg, "NOT the panel's key") {
		t.Errorf("foreign key: %s", msg)
	}
	dnsErr = errors.New("timeout")
	if msg = callErr(t, cs, "deploy_domain", in); !strings.Contains(msg, "could not be checked") {
		t.Errorf("dns timeout: %s", msg)
	}
	dnsErr, published = nil, []string{key.DNSRecord}
	if msg = callErr(t, cs, "deploy_domain", in); strings.Contains(msg, "DKIM record") {
		t.Errorf("published key still warned about: %s", msg)
	}
	if mta.writes+mta.uploads != 0 {
		t.Fatal("deployed without a confirmation")
	}
	in = confirmed(t, cs, "deploy_domain", in)
	var out deployDomainOut
	decode(t, call(t, cs, "deploy_domain", in), &out)
	if len(out.Servers) != 1 || !out.Servers[0].Deployed || mta.uploads != 1 || mta.domains["shop.example"]["mode"] != "sandbox" || !slices.Equal(forgotten, []string{"mx1"}) {
		t.Errorf("deploy: %+v, server %+v, forgotten %v", out, mta.domains, forgotten)
	}
	if msg = callErr(t, cs, "deploy_domain", in); !strings.HasPrefix(msg, "WARNING") {
		t.Errorf("the code worked twice: %s", msg)
	}
	if got, _ = domains.GetByDomain("shop.example"); len(got.Deployments) != 1 || got.Deployments[0].Status != "deployed" {
		t.Errorf("deployment not recorded: %+v", got.Deployments)
	}

	// update: only what is given, servers become outdated
	callErr(t, cs, "update_domain", map[string]any{"domain": "shop.example", "mode": "sandbox"})
	callErr(t, cs, "update_domain", map[string]any{"domain": "nope.example", "mode": "sandbox"})
	callErr(t, cs, "update_domain", map[string]any{"domain": "shop.example", "dkim_enabled": false, "dkim_selector": "s1"})
	var saved domainSavedOut
	decode(t, call(t, cs, "update_domain", map[string]any{"domain": "shop.example", "mode": "bcc", "bcc_to": []string{"boss@corp.example"}, "dkim_enabled": false}), &saved)
	if !slices.Equal(saved.Changed, []string{"bcc_to", "dkim_enabled", "dkim_key_id", "dkim_selector", "mode"}) || !slices.Equal(saved.Outdated, []string{"mx1"}) {
		t.Errorf("saved: %+v", saved)
	}
	if got, _ = domains.GetByDomain("shop.example"); got.RateLimitDay != 500 || got.DKIMKeyID != "" || got.Deployments[0].Status != "outdated" {
		t.Errorf("updated: %+v", got)
	}
	delete(in, "confirm_code")
	msg = callErr(t, cs, "deploy_domain", in)
	for _, want := range []string{"sandbox -> bcc", "STOPS signing", "copy of ALL mail", "boss@corp.example"} {
		if !strings.Contains(msg, want) {
			t.Errorf("no %q in: %s", want, msg)
		}
	}
	// leaving the mode clears its addresses
	call(t, cs, "update_domain", map[string]any{"domain": "shop.example", "mode": "production"})
	if got, _ = domains.GetByDomain("shop.example"); len(got.BCCTo) != 0 {
		t.Errorf("bcc_to kept: %v", got.BCCTo)
	}

	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE (entity_type = 'domain' AND action IN ('create', 'update', 'deploy')) OR (entity_type = 'dkim_key' AND action = 'create')`).Scan(&n); err != nil || n != 5 {
		t.Errorf("audit rows: %d, %v", n, err)
	}
}

// memZone is a DNS provider with one zone in memory.
type memZone struct {
	mu      sync.Mutex
	name    string
	zone    string
	records map[string]dnsprovider.Record // by ID
	fail    bool
	onList  func()
	writes  int
}

func (z *memZone) Name() string { return z.name }
func (z *memZone) ResolveZone(_ context.Context, fqdn string) (*dnsprovider.Zone, error) {
	if fqdn != z.zone {
		return nil, dnsprovider.ErrZoneNotFound
	}
	return &dnsprovider.Zone{ID: "1", Name: z.zone}, nil
}
func (z *memZone) ListRecords(_ context.Context, _, name, typ string) ([]dnsprovider.Record, error) {
	if z.onList != nil {
		z.onList()
	}
	if z.fail {
		return nil, errors.New("Get http://10.0.0.9/zones: refused")
	}
	var out []dnsprovider.Record
	for _, r := range z.records {
		if r.Name == name && r.Type == typ {
			out = append(out, r)
		}
	}
	return out, nil
}
func (z *memZone) CreateRecord(_ context.Context, _ string, r dnsprovider.Record) error {
	z.writes++
	r.ID = r.Name + "#new"
	z.records[r.ID] = r
	return nil
}
func (z *memZone) UpdateRecord(_ context.Context, _, id string, r dnsprovider.Record) error {
	z.writes++
	r.ID = id
	z.records[id] = r
	return nil
}

func TestPublishDNS(t *testing.T) {
	zone := &memZone{name: "namedot", zone: "shop.example", records: map[string]dnsprovider.Record{
		"spf":   {ID: "spf", Type: "TXT", Name: "shop.example", Content: "v=spf1 include:other.example -all"},
		"dmarc": {ID: "dmarc", Type: "TXT", Name: "_dmarc.shop.example", Content: "v=DMARC1; p=reject"},
	}}
	other := &memZone{name: "cloudflare", zone: "shop.example"}
	d, srv := setupWith(t, func(s *Server) { s.WithDNSProviders([]dnsprovider.Provider{other, zone}) })
	domains := repository.NewDomainRepository(d)
	for _, n := range []string{"shop.example", "far.example"} {
		if err := domains.Create(&models.Domain{Domain: n, Mode: "production"}); err != nil {
			t.Fatal(err)
		}
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermDNSPublish).Token)
	preview := func() previewDNSOut {
		t.Helper()
		var out previewDNSOut
		decode(t, call(t, cs, "preview_dns_publish", map[string]any{"domain": "shop.example"}), &out)
		return out
	}
	publish := func(digest string, records ...string) map[string]any {
		return map[string]any{"domain": "shop.example", "records": records, "summary_digest": digest}
	}

	callErr(t, cs, "preview_dns_publish", map[string]any{"domain": "far.example"}) // zone is elsewhere
	callErr(t, cs, "preview_dns_publish", map[string]any{"domain": "nope.example"})

	p := preview()
	recs := map[string]dnsPlanOut{}
	for _, r := range p.Records {
		recs[r.Record] = r
	}
	if p.Provider != "namedot" || recs["SPF"].Action != "update" || !strings.Contains(recs["SPF"].NewValue, "include:other.example") || recs["SPF"].Replaces ||
		recs["DMARC"].Action != "update" || !recs["DMARC"].Replaces || recs["DKIM"].Action != "skip" {
		t.Errorf("preview: %+v", p)
	}

	for _, in := range []map[string]any{
		publish("", "SPF"), publish("000000000000", "SPF"), publish(p.SummaryDigest), publish(p.SummaryDigest, "MX"),
		publish(p.SummaryDigest, "SPF", "DKIM"), // one that cannot be published stops all
	} {
		callErr(t, cs, "publish_dns", in)
	}
	// somebody changed another record after the preview
	zone.records["dmarc"] = dnsprovider.Record{ID: "dmarc", Type: "TXT", Name: "_dmarc.shop.example", Content: "v=DMARC1; p=none"}
	callErr(t, cs, "publish_dns", publish(p.SummaryDigest, "SPF"))
	if zone.writes != 0 {
		t.Fatalf("written without an agreement: %+v", zone.records)
	}

	// changed between the check of the digest and the write
	p = preview()
	lists := 0
	zone.onList = func() {
		if lists++; lists == 3 { // two reads for the plan, the third before the write
			zone.records["spf"] = dnsprovider.Record{ID: "spf", Type: "TXT", Name: "shop.example", Content: "v=spf1 -all"}
		}
	}
	var out publishDNSOut
	decode(t, call(t, cs, "publish_dns", publish(p.SummaryDigest, "SPF")), &out)
	if zone.writes != 0 || len(out.Records) != 1 || out.Records[0].Published || out.Records[0].Error == "" {
		t.Errorf("race: %+v, writes %d", out, zone.writes)
	}
	zone.onList = nil

	p, out = preview(), publishDNSOut{}
	decode(t, call(t, cs, "publish_dns", publish(p.SummaryDigest, "spf")), &out)
	if len(out.Records) != 1 || !out.Records[0].Published || zone.writes != 1 || other.writes != 0 {
		t.Errorf("published: %+v", out)
	}
	if zone.records["spf"].Content != "v=spf1 a mx -all" || zone.records["dmarc"].Content != "v=DMARC1; p=none" {
		t.Errorf("zone: %+v", zone.records)
	}
	var details string
	if err := d.QueryRow(`SELECT details FROM audit_log WHERE action = 'dns_publish'`).Scan(&details); err != nil || !strings.Contains(details, "v=spf1 a mx -all") || !strings.Contains(details, `"source":"mcp"`) {
		t.Errorf("audit: %s, %v", details, err)
	}
	callErr(t, cs, "publish_dns", publish(preview().SummaryDigest, "SPF")) // up to date

	zone.fail = true
	if msg := callErr(t, cs, "preview_dns_publish", map[string]any{"domain": "shop.example"}); strings.Contains(msg, "10.0.0.9") {
		t.Errorf("provider address leaked: %s", msg)
	}
}

func TestPublishDNSWithoutProvider(t *testing.T) {
	d, srv := setupWith(t, func(s *Server) {
		s.WithDNSProviders([]dnsprovider.Provider{&memZone{name: "cloudflare", zone: "shop.example"}})
	})
	if err := repository.NewDomainRepository(d).Create(&models.Domain{Domain: "shop.example", Mode: "production"}); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermDNSPublish).Token)
	if msg := callErr(t, cs, "preview_dns_publish", map[string]any{"domain": "shop.example"}); !strings.Contains(msg, "by hand") {
		t.Errorf("message: %s", msg)
	}
}
