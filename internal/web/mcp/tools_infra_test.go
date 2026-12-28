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
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/dnscheck"
	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/dnssync"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// fakeMTA serves a queue with one message and a DLQ with one entry.
func fakeMTA(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	msg := map[string]any{
		"id": "m1", "from": "news@example.com", "to": []string{"john.doe@gmail.com"},
		"subject": "=?UTF-8?B?0J/RgNC40LLQtdGC?=", "status": "pending", "created_at": time.Now(),
	}
	mux.HandleFunc("/api/v1/queue", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"stats": map[string]int{"pending": 1}, "messages": []any{msg}})
	})
	mux.HandleFunc("/api/v1/dlq", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"stats": map[string]int{"total": 1}, "messages": []any{msg}})
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func withMTA(t *testing.T) func(*Server) {
	mta := fakeMTA(t)
	return func(s *Server) {
		s.WithSendry(sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: mta.URL}}))
	}
}

func listToolNames(t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	return names
}

func call(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("%s: %v %+v", name, err, res)
	}
	b, _ := json.Marshal(res.StructuredContent)
	return string(b)
}

func TestInfraToolsNeedInfraPermission(t *testing.T) {
	d, srv := setupWith(t, withMTA(t))
	without := listToolNames(t, connect(t, srv.URL, issue(t, d).Token))
	for _, n := range []string{"get_queue", "list_dlq"} {
		if slices.Contains(without, n) {
			t.Errorf("%s exposed without infra", n)
		}
	}
	for _, n := range []string{"list_domains", "check_domain_dns", "list_recipient_lists", "list_sends"} {
		if !slices.Contains(without, n) {
			t.Errorf("%s missing with read", n)
		}
	}
	with := listToolNames(t, connect(t, srv.URL, issue(t, d, models.MCPPermInfra).Token))
	for _, n := range []string{"get_queue", "list_dlq"} {
		if !slices.Contains(with, n) {
			t.Errorf("%s missing with infra", n)
		}
	}
}

func TestQueueAndDLQHideAddressesWithoutPII(t *testing.T) {
	d, srv := setupWith(t, withMTA(t))
	plain := connect(t, srv.URL, issue(t, d, models.MCPPermInfra).Token)
	full := connect(t, srv.URL, issue(t, d, models.MCPPermInfra, models.MCPPermPII).Token)

	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"get_queue", map[string]any{"include_messages": true}},
		{"list_dlq", nil},
	} {
		out := call(t, plain, c.tool, c.args)
		if strings.Contains(out, "john.doe") || strings.Contains(out, "news@") || !strings.Contains(out, "@gmail.com") {
			t.Errorf("%s without pii: %s", c.tool, out)
		}
		if !strings.Contains(out, "Привет") {
			t.Errorf("%s: subject not decoded: %s", c.tool, out)
		}
		if out := call(t, full, c.tool, c.args); !strings.Contains(out, "john.doe@gmail.com") {
			t.Errorf("%s with pii: %s", c.tool, out)
		}
	}
	// Counters only by default.
	if out := call(t, plain, "get_queue", nil); strings.Contains(out, "gmail") || !strings.Contains(out, `"pending":1`) {
		t.Errorf("queue counters: %s", out)
	}
}

func TestListRecipientListsNeverReturnsAddresses(t *testing.T) {
	d, srv := setup(t)
	rr := repository.NewRecipientRepository(d)
	list := &models.RecipientList{Name: "Customers", SourceType: "manual"}
	if err := rr.CreateList(list); err != nil {
		t.Fatal(err)
	}
	if err := rr.AddRecipient(&models.Recipient{ListID: list.ID, Email: "secret.person@example.org", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermPII).Token)
	out := call(t, cs, "list_recipient_lists", nil)
	if strings.Contains(out, "secret.person") || strings.Contains(out, "@") || !strings.Contains(out, "Customers") || !strings.Contains(out, `"total":1`) {
		t.Errorf("lists: %s", out)
	}
}

func TestListSendsHidesAddressesWithoutPII(t *testing.T) {
	d, srv := setup(t)
	if err := repository.NewSendRepository(d).Create(&models.Send{
		FromAddress: "news@example.com", ToAddresses: `["john.doe@gmail.com"]`, Subject: "Hi",
		SenderDomain: "example.com", ServerName: "mx1", Status: "failed", ErrorMessage: "550 <john.doe@gmail.com> unknown",
	}); err != nil {
		t.Fatal(err)
	}
	out := call(t, connect(t, srv.URL, issue(t, d).Token), "list_sends", nil)
	if strings.Contains(out, "john.doe") || strings.Contains(out, "news@") || !strings.Contains(out, "@gmail.com") {
		t.Errorf("without pii: %s", out)
	}
	out = call(t, connect(t, srv.URL, issue(t, d, models.MCPPermPII).Token), "list_sends", nil)
	if !strings.Contains(out, "john.doe@gmail.com") {
		t.Errorf("with pii: %s", out)
	}
}

func TestRateLimitReturns429(t *testing.T) {
	d, srv := setupWith(t, func(s *Server) { s.limiter = newRateLimiter(3, 1000) })
	tok := issue(t, d)
	other := issue(t, d)
	do := func(token string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	for i := 0; i < 3; i++ {
		if r := do(tok.Token); r.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("request %d limited", i)
		}
	}
	r := do(tok.Token)
	if r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" {
		t.Errorf("status %d, Retry-After %q", r.StatusCode, r.Header.Get("Retry-After"))
	}
	if r := do(other.Token); r.StatusCode == http.StatusTooManyRequests {
		t.Error("limit leaked to another token")
	}
}

func TestRateLimiterWindowsAndCleanup(t *testing.T) {
	now := time.Now()
	l := newRateLimiter(2, 3)
	l.now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		if ok, _ := l.allow("a"); !ok {
			t.Fatal("limited too early")
		}
	}
	if ok, wait := l.allow("a"); ok || wait <= 0 || wait > time.Minute {
		t.Errorf("minute limit: %v %v", ok, wait)
	}
	now = now.Add(61 * time.Second)
	if ok, _ := l.allow("a"); !ok {
		t.Error("not released after a minute")
	}
	if ok, wait := l.allow("a"); ok || wait <= time.Minute {
		t.Errorf("hour limit: %v %v", ok, wait)
	}
	now = now.Add(2 * time.Hour)
	l.allow("b")
	if _, ok := l.hits["a"]; ok {
		t.Error("idle key not cleaned up")
	}
}

func TestAddrOutHandlesDisplayName(t *testing.T) {
	for in, want := range map[string]string{
		"Name <a@b.com>":     "@b.com",
		`"Doe, J" <a@b.com>`: "@b.com",
		"a@b.com":            "@b.com",
		"garbage":            "<address>",
		"<a@b.com>":          "@b.com",
	} {
		if got := addrOut(in, false); got != want {
			t.Errorf("addrOut(%q) = %q, want %q", in, got, want)
		}
	}
	if got := addrOut("Name <a@b.com>", true); got != "Name <a@b.com>" {
		t.Errorf("pii: %q", got)
	}
}

func TestSubjectOutRedactsAddressesWithoutPII(t *testing.T) {
	if got := subjectOut("Hello john.doe@gmail.com, welcome", false); got != "Hello <address>, welcome" {
		t.Errorf("without pii: %q", got)
	}
	if got := subjectOut("Hello john.doe@gmail.com", true); got != "Hello john.doe@gmail.com" {
		t.Errorf("with pii: %q", got)
	}
}

func TestMTAErrorsAreGeneric(t *testing.T) {
	if got := mtaError(errorf("do request: Get \"http://10.0.0.5:8080/api/v1/queue\": refused")); got != "server unreachable" {
		t.Errorf("%q", got)
	}
	if got := mtaError(errorf("HTTP 500")); got != "server error" {
		t.Errorf("%q", got)
	}
}

func TestMTAFailureDoesNotLeakURL(t *testing.T) {
	d, srv := setupWith(t, func(s *Server) {
		s.WithSendry(sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: "http://127.0.0.1:1"}}))
	})
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfra).Token)
	for _, tool := range []string{"get_queue", "list_dlq"} {
		out := call(t, cs, tool, nil)
		if strings.Contains(out, "127.0.0.1") || !strings.Contains(out, "server unreachable") {
			t.Errorf("%s: %s", tool, out)
		}
	}
}

// bigMTA serves 100 queue/DLQ messages while the DLQ stats say 250.
func bigMTA(t *testing.T) func(*Server) {
	t.Helper()
	var msgs []any
	for i := 0; i < mtaWindow; i++ {
		msgs = append(msgs, map[string]any{"id": "m", "from": "a@b.com", "to": []string{"c@d.com"}, "status": "pending", "created_at": time.Now()})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/queue", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"stats": map[string]int{"pending": 500}, "messages": msgs})
	})
	mux.HandleFunc("/api/v1/dlq", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"stats": map[string]int{"total": 250}, "messages": msgs})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return func(s *Server) {
		s.WithSendry(sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: ts.URL}}))
	}
}

func TestQueueAndDLQReportTruncation(t *testing.T) {
	d, srv := setupWith(t, bigMTA(t))
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfra).Token)

	out := call(t, cs, "get_queue", map[string]any{"include_messages": true, "limit": 100})
	if !strings.Contains(out, `"messages_listed":100`) || !strings.Contains(out, `"truncated":true`) || strings.Contains(out, "messages_total") {
		t.Errorf("queue: %.300s", out)
	}
	out = call(t, cs, "list_dlq", map[string]any{"limit": 50, "offset": 0})
	if !strings.Contains(out, `"total":250`) || !strings.Contains(out, `"truncated":true`) || !strings.Contains(out, `"has_more":true`) {
		t.Errorf("dlq first page: %.300s", out)
	}
	// Offset beyond the visible window: nothing, and no promise of more.
	out = call(t, cs, "list_dlq", map[string]any{"offset": 150})
	if !strings.Contains(out, `"has_more":false`) || !strings.Contains(out, `"messages":[]`) || !strings.Contains(out, `"truncated":true`) {
		t.Errorf("dlq past window: %.300s", out)
	}
}

func TestQueueSubjectHidesAddressesWithoutPII(t *testing.T) {
	mux := http.NewServeMux()
	msg := map[string]any{"id": "m1", "from": "a@b.com", "to": []string{"c@d.com"}, "subject": "Hi john.doe@gmail.com", "status": "pending", "created_at": time.Now()}
	mux.HandleFunc("/api/v1/queue", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"stats": map[string]int{}, "messages": []any{msg}})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	d, srv := setupWith(t, func(s *Server) {
		s.WithSendry(sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: ts.URL}}))
	})
	out := call(t, connect(t, srv.URL, issue(t, d, models.MCPPermInfra).Token), "get_queue", map[string]any{"include_messages": true})
	if strings.Contains(out, "john.doe") || !strings.Contains(out, `Hi \u003caddress\u003e`) {
		t.Errorf("subject: %s", out)
	}
}

func TestListToolsHaveHasMore(t *testing.T) {
	d, srv := setup(t)
	camp := &models.Campaign{Name: "C1", FromEmail: "n@example.com"}
	camp2 := &models.Campaign{Name: "C2", FromEmail: "n@example.com"}
	cr := repository.NewCampaignRepository(d)
	if err := cr.Create(camp); err != nil {
		t.Fatal(err)
	}
	if err := cr.Create(camp2); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d).Token)
	if out := call(t, cs, "list_campaigns", map[string]any{"limit": 1}); !strings.Contains(out, `"has_more":true`) || !strings.Contains(out, `"total":2`) {
		t.Errorf("first page: %s", out)
	}
	if out := call(t, cs, "list_campaigns", map[string]any{"limit": 1, "offset": 1}); !strings.Contains(out, `"has_more":false`) {
		t.Errorf("last page: %s", out)
	}
	for _, tool := range []string{"list_jobs", "list_templates", "list_domains", "list_recipient_lists", "list_sends"} {
		if out := call(t, cs, tool, nil); !strings.Contains(out, `"has_more":false`) {
			t.Errorf("%s: no has_more: %s", tool, out)
		}
	}
}

func TestDNSOutSharesPanelComparison(t *testing.T) {
	res := &dnscheck.DomainCheckResult{Domain: "example.com", Results: []dnscheck.CheckResult{
		{Type: "SPF Record", Status: "ok", Value: "v=spf1 a ~all"},
		{Type: "DMARC Record", Status: "ok", Value: "v=DMARC1; p=none"},
	}}
	recommended := []dnssync.PlanEntry{
		{Kind: dnssync.RecordSPF, Name: "example.com", Expected: "v=spf1 a mx ~all"},
		{Kind: dnssync.RecordDMARC, Name: "_dmarc.example.com", Expected: "v=DMARC1; p=quarantine"},
	}
	lookup := func(_ context.Context, name string) ([]string, error) {
		if name == "example.com" {
			return nil, &net.DNSError{IsNotFound: true}
		}
		return nil, errors.New("timeout")
	}
	out := dnsOut(context.Background(), res, recommended, lookup)
	spf, dmarc := out.Records[0], out.Records[1]
	if spf.Status != "warning" || spf.Actual != "v=spf1 a ~all" || spf.Expected != "v=spf1 a mx ~all" {
		t.Errorf("not found on recheck: %+v", spf)
	}
	if dmarc.Status != "ok" || dmarc.Expected != "v=DMARC1; p=quarantine" {
		t.Errorf("lookup timeout must keep the plain result: %+v", dmarc)
	}
	if out.Summary.OK != 1 || out.Summary.Warnings != 1 {
		t.Errorf("summary %+v", out.Summary)
	}
}

func TestListRecipientListsPilotAllowedAndNoReviewTool(t *testing.T) {
	d, srv := setup(t)
	rr := repository.NewRecipientRepository(d)
	list := &models.RecipientList{Name: "Customers", SourceType: "manual"}
	if err := rr.CreateList(list); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d).Token)
	if out := call(t, cs, "list_recipient_lists", nil); !strings.Contains(out, `"pilot_allowed":true`) {
		t.Errorf("untouched list: %s", out)
	}
	if _, err := rr.UpsertRecipientsMarked(list.ID, []repository.RecipientUpsert{{Email: "a@example.org"}}, false, 0, true); err != nil {
		t.Fatal(err)
	}
	if out := call(t, cs, "list_recipient_lists", nil); !strings.Contains(out, `"pilot_allowed":false`) {
		t.Errorf("list changed through MCP: %s", out)
	}
	l, _ := rr.GetListByID(list.ID)
	if err := rr.MarkReviewed(list.ID, "p@example.org", repository.ReviewToken(l)); err != nil {
		t.Fatal(err)
	}
	if out := call(t, cs, "list_recipient_lists", nil); !strings.Contains(out, `"pilot_allowed":true`) {
		t.Errorf("reviewed list: %s", out)
	}

	// a review is a person's act in the panel: no tool does it
	all := []string{models.MCPPermRead, models.MCPPermPII, models.MCPPermInfra, models.MCPPermTemplates, models.MCPPermRecip, models.MCPPermTestEmail, models.MCPPermPilot}
	for _, name := range (&Server{}).ToolNames(all) {
		if strings.Contains(name, "review") && !strings.Contains(name, "preview") {
			t.Errorf("tool %q can mark a list reviewed", name)
		}
	}
}
