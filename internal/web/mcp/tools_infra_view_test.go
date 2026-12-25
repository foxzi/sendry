package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// infraMTA is one live server (mx1) and one that does not answer (mx2).
func infraMTA(t *testing.T) func(*Server) {
	t.Helper()
	mux := http.NewServeMux()
	reply := func(path string, v any) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(v) })
	}
	reply("/health", map[string]any{"status": "ok", "version": "0.4.21", "uptime": "3h0m0s", "queue": map[string]int{"pending": 7}})
	reply("/api/v1/server", map[string]any{"hostname": "mx1.example.com", "ipv4": "8.8.4.4"})
	reply("/api/v1/dlq", map[string]any{"stats": map[string]int{"total": 2}})
	reply("/api/v1/domains", map[string]any{"domains": []any{map[string]any{"domain": "shop.example", "mode": "production"}}})
	reply("/api/v1/ip/check/8.8.4.4", map[string]any{"ip": "8.8.4.4", "results": []any{
		map[string]any{"dnsbl": map[string]string{"name": "Good"}},
		map[string]any{"dnsbl": map[string]string{"name": "Bad"}, "listed": true},
		map[string]any{"dnsbl": map[string]string{"name": "Mute"}, "error": "timeout"},
	}})
	mux.HandleFunc("/api/v1/sandbox/messages", func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("domain") != "shop.example" || q.Get("limit") != "2" || q.Get("offset") != "3" {
			t.Errorf("sandbox query: %s", r.URL.RawQuery)
		}
		m := map[string]any{"id": "s1", "from": "news@shop.example", "to": []string{"john@gmail.com"}, "subject": "Hi john@gmail.com",
			"domain": "shop.example", "mode": "sandbox", "captured_at": time.Now(), "client_ip": "10.1.2.3"}
		json.NewEncoder(w).Encode(map[string]any{"messages": []any{m, m}, "total": 2})
	})
	live := httptest.NewServer(mux)
	t.Cleanup(live.Close)
	dead := httptest.NewServer(nil)
	dead.Close()
	return func(s *Server) {
		s.WithSendry(sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: live.URL, Env: "prod"}, {Name: "mx2", BaseURL: dead.URL}}))
	}
}

func TestInfraViewRight(t *testing.T) {
	s := &Server{}
	want := []string{"check_server_blacklists", "get_domain", "list_dkim_keys", "list_sandbox_messages", "list_servers"}
	got := s.ToolNames([]string{models.MCPPermInfraView})
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("infra_view: %v", got)
	}
	for _, n := range s.ToolNames([]string{models.MCPPermRead, models.MCPPermInfra, models.MCPPermInfraWrite, models.MCPPermPII}) {
		if slices.Contains(want, n) {
			t.Errorf("%s exposed without infra_view", n)
		}
	}
}

func TestListServersAndBlacklists(t *testing.T) {
	d, srv := setupWith(t, infraMTA(t))
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfraView).Token)
	list := func() listServersOut {
		t.Helper()
		var out listServersOut
		raw := call(t, cs, "list_servers", nil)
		if strings.Contains(raw, "127.0.0.1") {
			t.Errorf("internal address shown: %s", raw)
		}
		decode(t, raw, &out)
		return out
	}
	out := list()
	if len(out.Servers) != 2 {
		t.Fatalf("servers: %+v", out)
	}
	mx1, mx2 := out.Servers[0], out.Servers[1]
	if !mx1.Online || mx1.Version != "0.4.21" || mx1.Queue != 7 || mx1.DLQ == nil || *mx1.DLQ != 2 || len(mx1.Addresses) != 1 || !mx1.Addresses[0].Public || mx1.Blacklist != nil {
		t.Errorf("mx1: %+v", mx1)
	}
	if mx2.Online || mx2.Error != "server unreachable" || mx2.DLQ != nil {
		t.Errorf("mx2: %+v", mx2)
	}

	var bl blacklistOut
	decode(t, call(t, cs, "check_server_blacklists", map[string]any{"server": "mx1"}), &bl)
	if bl.IP != "8.8.4.4" || !slices.Equal(bl.Listed, []string{"Bad"}) || bl.Clean != 1 || !slices.Equal(bl.Failed, []string{"Mute"}) {
		t.Errorf("check: %+v", bl)
	}
	if c, _ := repository.NewDNSBLRepository(d).Get("mx1", "8.8.4.4"); c == nil || c.Result == "" {
		t.Errorf("not saved for the panel: %+v", c)
	}
	if b := list().Servers[0].Blacklist; b == nil || !slices.Equal(b.Listed, []string{"Bad"}) {
		t.Errorf("last check: %+v", b)
	}
	callErr(t, cs, "check_server_blacklists", map[string]any{"server": "mx2"})
	callErr(t, cs, "check_server_blacklists", map[string]any{"server": "nope"})
	callErr(t, cs, "check_server_blacklists", map[string]any{"server": ""})
}

func TestGetDomainAndDKIMKeys(t *testing.T) {
	d, srv := setupWith(t, infraMTA(t))
	keys, domains := repository.NewDKIMRepository(d), repository.NewDomainRepository(d)
	key := &models.DKIMKey{Domain: "shop.example", Selector: "s1", PrivateKey: "TOP-SECRET-PEM", DNSRecord: "v=DKIM1; k=rsa; p=PUB"}
	spare := &models.DKIMKey{Domain: "old.example", Selector: "s0", PrivateKey: "TOP-SECRET-PEM", DNSRecord: "v=DKIM1; p=OLD"}
	for _, k := range []*models.DKIMKey{key, spare} {
		if err := keys.Create(k); err != nil {
			t.Fatal(err)
		}
	}
	dom := &models.Domain{Domain: "shop.example", Mode: "production", DKIMEnabled: true, DKIMSelector: "s1", DKIMKeyID: key.ID, BCCTo: []string{"boss@corp.example"}}
	if err := domains.Create(dom); err != nil {
		t.Fatal(err)
	}
	stored, _ := domains.GetByID(dom.ID)
	if err := domains.CreateDeployment(dom.ID, "mx1", "deployed", stored.ConfigHash(), ""); err != nil {
		t.Fatal(err)
	}
	if err := domains.CreateDeployment(dom.ID, "gone", "failed", stored.ConfigHash(), `do request: Post "http://10.0.0.5:8080/x": refused`); err != nil {
		t.Fatal(err)
	}

	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfraView).Token)
	raw := call(t, cs, "get_domain", map[string]any{"domain": "Shop.example"})
	for _, bad := range []string{"SECRET", "boss@", "10.0.0.5"} {
		if strings.Contains(raw, bad) {
			t.Errorf("%q leaked: %s", bad, raw)
		}
	}
	var out getDomainOut
	decode(t, raw, &out)
	if !out.DKIM.KeyLinked || out.DKIM.DNSName != "s1._domainkey.shop.example" || !slices.Equal(out.BCCTo, []string{"@corp.example"}) {
		t.Errorf("domain: %+v", out)
	}
	states := map[string]domainServerOut{}
	for _, s := range out.Servers {
		states[s.Server] = s
	}
	// the server has the domain without DKIM and without the copy address
	if s := states["mx1"]; s.State != "differs" || !slices.Equal(s.Differs, []string{"dkim", "bcc_to"}) {
		t.Errorf("mx1: %+v", s)
	}
	if states["mx2"].State != "not_deployed" || states["gone"].State != "failed" || states["gone"].Error != "server unreachable" {
		t.Errorf("states: %+v", states)
	}
	callErr(t, cs, "get_domain", map[string]any{"domain": "nope.example"})
	full := connect(t, srv.URL, issue(t, d, models.MCPPermInfraView, models.MCPPermPII).Token)
	if !strings.Contains(call(t, full, "get_domain", map[string]any{"domain": "shop.example"}), "boss@corp.example") {
		t.Error("address hidden with the pii right")
	}

	var list listDKIMOut
	raw = call(t, cs, "list_dkim_keys", nil)
	if strings.Contains(raw, "SECRET") {
		t.Fatalf("private key leaked: %s", raw)
	}
	decode(t, raw, &list)
	if list.Total != 2 || list.HasMore {
		t.Fatalf("keys: %+v", list)
	}
	for _, k := range list.Keys {
		if (k.Domain == "shop.example") != (len(k.UsedBy) == 1) {
			t.Errorf("used_by: %+v", k)
		}
	}
	list = listDKIMOut{}
	decode(t, call(t, cs, "list_dkim_keys", map[string]any{"search": "OLD"}), &list)
	if list.Total != 1 || list.Keys[0].Selector != "s0" {
		t.Errorf("search: %+v", list)
	}
}

func TestListSandboxMessages(t *testing.T) {
	d, srv := setupWith(t, infraMTA(t))
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfraView).Token)
	in := map[string]any{"domain": "Shop.example", "limit": 1, "offset": 3}
	raw := call(t, cs, "list_sandbox_messages", in)
	if strings.Contains(raw, "john") || strings.Contains(raw, "10.1.2.3") {
		t.Errorf("address leaked: %s", raw)
	}
	var out listSandboxOut
	decode(t, raw, &out)
	if len(out.Servers) != 2 || len(out.Servers[0].Messages) != 1 || !out.Servers[0].HasMore || out.Servers[1].Error != "server unreachable" {
		t.Errorf("out: %+v", out)
	}
	full := connect(t, srv.URL, issue(t, d, models.MCPPermInfraView, models.MCPPermPII).Token)
	in["server"] = "mx1"
	if raw = call(t, full, "list_sandbox_messages", in); !strings.Contains(raw, "john@gmail.com") {
		t.Errorf("address hidden with pii: %s", raw)
	}
}
