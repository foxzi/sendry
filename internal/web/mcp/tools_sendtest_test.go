package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// recordingMTA accepts every send and keeps the requests; with fail set it
// answers 500.
type recordingMTA struct {
	mu   sync.Mutex
	reqs []sendry.SendRequest
	fail bool
	srv  *httptest.Server
}

func newRecordingMTA(t *testing.T) *recordingMTA {
	t.Helper()
	m := &recordingMTA{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.fail {
			http.Error(w, "secret internal detail", http.StatusInternalServerError)
			return
		}
		var req sendry.SendRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		m.reqs = append(m.reqs, req)
		json.NewEncoder(w).Encode(map[string]string{"id": "msg-" + req.To[0], "status": "queued"})
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *recordingMTA) sent() []sendry.SendRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.reqs)
}

func (m *recordingMTA) config(s *Server) {
	s.WithSendry(sendry.NewManager([]config.SendryServer{
		{Name: "mx1", BaseURL: m.srv.URL}, {Name: "mx2", BaseURL: m.srv.URL},
	}))
}

// sendTestSetup has a panel with two MTA servers, a second user, a token of
// the owner u1 with the given groups.
func sendTestSetup(t *testing.T, tune func(*Server), perms ...string) (*sql.DB, *sdk.ClientSession, *recordingMTA) {
	t.Helper()
	mta := newRecordingMTA(t)
	d, srv := setupWith(t, func(s *Server) {
		mta.config(s)
		if tune != nil {
			tune(s)
		}
	})
	if _, err := d.Exec(`INSERT INTO users (id, email, name, role, password_hash) VALUES ('u2', 'Colleague@Example.com', '', 'user', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := repository.NewDomainRepository(d).Create(&models.Domain{Domain: "example.com", Mode: "production"}); err != nil {
		t.Fatal(err)
	}
	return d, connect(t, srv.URL, issue(t, d, perms...).Token), mta
}

// testTemplate makes a template with a variable in every part.
func testTemplate(t *testing.T, d *sql.DB, name string) string {
	t.Helper()
	tpl := &models.Template{Name: name, Subject: "Hello {{Promo}}", HTML: `<p>Code {{Promo}} for {{email}} {{unsubscribe_url}}</p><img src="/uploads/a.png">`, Text: "Code {{Promo}}"}
	if err := repository.NewTemplateRepository(d).Create(tpl, "test"); err != nil {
		t.Fatal(err)
	}
	return tpl.ID
}

// testArgs are the arguments of a test email of the template, with extra ones.
func testArgs(tpl string, extra map[string]any) map[string]any {
	args := map[string]any{"template_id": tpl, "from": "news@example.com"}
	for k, v := range extra {
		args[k] = v
	}
	return args
}

// testCampaign makes a campaign with versions of the given templates.
func testCampaign(t *testing.T, d *sql.DB, subjects ...string) (*models.Campaign, []string) {
	t.Helper()
	c := &models.Campaign{
		Name: "Spring", FromEmail: "news@example.com", FromName: "News", ReplyTo: "reply@example.com",
		Variables: `{"Promo":"SPRING10"}`,
	}
	repo := repository.NewCampaignRepository(d)
	if err := repo.Create(c); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, subj := range subjects {
		tpl := &models.Template{Name: c.ID + string(rune('A'+i)), Subject: subj, HTML: `<p>Code {{Promo}} for {{email}} {{unsubscribe_url}}</p><img src="/uploads/a.png">`, Text: "Code {{Promo}}"}
		if err := repository.NewTemplateRepository(d).Create(tpl, "test"); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, tpl.ID)
		v := &models.CampaignVariant{CampaignID: c.ID, Name: string(rune('A' + i)), TemplateID: tpl.ID, Weight: repository.VariantOnWeight}
		if err := repo.AddVariant(v); err != nil {
			t.Fatal(err)
		}
	}
	return c, ids
}

func testSends(t *testing.T, d *sql.DB) []models.SendWithDetails {
	t.Helper()
	rows, _, err := repository.NewSendRepository(d).List(models.SendFilter{Kind: models.SendKindTest, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestToolNamesTestAndPilotGroups(t *testing.T) {
	s := &Server{}
	for key, tool := range map[string]string{models.MCPPermTestEmail: "send_test_email", models.MCPPermPilot: "launch_pilot"} {
		if got := s.ToolNames([]string{key}); !slices.Equal(got, []string{tool}) {
			t.Errorf("%s: %v", key, got)
		}
		var others []string
		for _, d := range models.MCPPermissions {
			if d.Key != key {
				others = append(others, d.Key)
			}
		}
		if slices.Contains(s.ToolNames(others), tool) {
			t.Errorf("%s exposed without %s", tool, key)
		}
	}
}

func TestSendTestEmailToOwnerByDefault(t *testing.T) {
	d, cs, mta := sendTestSetup(t, func(s *Server) { s.WithPublicURL("https://panel.example.com") }, models.MCPPermTestEmail, models.MCPPermPilot)
	tpl := testTemplate(t, d, "Promo")

	var out sendTestOut
	decode(t, call(t, cs, "send_test_email", testArgs(tpl, map[string]any{
		"from_name": "News", "reply_to": "reply@example.com", "variables": map[string]any{"Promo": "SPRING10"},
	})), &out)
	if out.Queued != 1 || out.Failed != 0 || out.Server != "mx1" || out.TemplateID != tpl || out.Template != "Promo" || out.Version != 1 || len(out.Results) != 1 ||
		out.Results[0].To != "u1@example.com" || out.Results[0].Status != "queued" || out.Results[0].MessageID != "msg-u1@example.com" {
		t.Fatalf("out: %+v", out)
	}
	reqs := mta.sent()
	if len(reqs) != 1 {
		t.Fatalf("requests: %d", len(reqs))
	}
	r := reqs[0]
	if r.From != "News <news@example.com>" || !slices.Equal(r.To, []string{"u1@example.com"}) || r.Subject != "[TEST] Hello SPRING10" ||
		r.Headers["Reply-To"] != "reply@example.com" {
		t.Errorf("request: %+v", r)
	}
	if !strings.Contains(r.HTML, "Code SPRING10 for u1@example.com") || !strings.Contains(r.HTML, `src="https://panel.example.com/uploads/a.png"`) || r.Body != "Code SPRING10" {
		t.Errorf("html/text: %s | %s", r.HTML, r.Body)
	}

	// recorded as a test send, delivery tracked by the worker
	sends := testSends(t, d)
	if len(sends) != 1 || sends[0].Kind != models.SendKindTest || sends[0].Status != models.SendStatusQueued || sends[0].ServerMsgID != "msg-u1@example.com" ||
		sends[0].SenderDomain != "example.com" || sends[0].ServerName != "mx1" || sends[0].TemplateID != tpl {
		t.Errorf("sends: %+v", sends)
	}
	var found bool
	for _, a := range auditRows(t, d) {
		if a.Action == "test_send" {
			found = true
			if a.EntityType != "template" || a.EntityID != tpl || !strings.Contains(a.Details, `"to":["u1@example.com"]`) || !strings.Contains(a.Details, `"source":"mcp"`) || !strings.Contains(a.Details, `"recipients":1`) {
				t.Errorf("audit: %+v", a)
			}
		}
	}
	if !found {
		t.Error("no audit entry")
	}
}

// The template by name, its own subject replaced, sample values for the rest.
func TestSendTestEmailByNameWithSubject(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	testTemplate(t, d, "Promo")
	call(t, cs, "send_test_email", map[string]any{"template_name": "Promo", "from": "news@example.com", "subject": "Look: {{Promo}}", "variables": map[string]any{"Promo": "X"}})
	call(t, cs, "send_test_email", map[string]any{"template_name": "Promo", "from": "news@example.com"})
	reqs := mta.sent()
	if len(reqs) != 2 || reqs[0].Subject != "[TEST] Look: X" || reqs[0].From != "news@example.com" || strings.Contains(reqs[1].Subject, "{{") {
		t.Errorf("requests: %+v", reqs)
	}
}

func TestSendTestEmailServer(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	tpl := testTemplate(t, d, "Promo")
	server := func(extra map[string]any) string {
		var out sendTestOut
		decode(t, call(t, cs, "send_test_email", testArgs(tpl, extra)), &out)
		return out.Server
	}
	if got := server(map[string]any{"server": "mx2"}); got != "mx2" {
		t.Errorf("given server: %s", got)
	}
	// by default the server the sender domain is deployed to
	domains := repository.NewDomainRepository(d)
	dom, err := domains.GetByDomain("example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := domains.CreateDeployment(dom.ID, "mx1", "failed", "", "x"); err != nil {
		t.Fatal(err)
	}
	if err := domains.CreateDeployment(dom.ID, "mx2", "deployed", "h", ""); err != nil {
		t.Fatal(err)
	}
	if got := server(nil); got != "mx2" {
		t.Errorf("default server: %s", got)
	}
	if msg := callErr(t, cs, "send_test_email", testArgs(tpl, map[string]any{"server": "nope"})); !strings.Contains(msg, "not found") {
		t.Errorf("server: %s", msg)
	}
	if len(mta.sent()) != 2 {
		t.Errorf("sent: %d", len(mta.sent()))
	}
}

func TestSendTestEmailRecipientRestriction(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	tpl := testTemplate(t, d, "Promo")
	send := func(to ...string) string {
		return callErr(t, cs, "send_test_email", testArgs(tpl, map[string]any{"to": to}))
	}
	// an outsider, another panel user without the addresses right, a bad address
	for _, to := range [][]string{{"victim@gmail.com"}, {"u1@example.com", "victim@gmail.com"}, {"colleague@example.com"}, {"not an address"}} {
		if msg := send(to...); msg == "" {
			t.Errorf("%v accepted", to)
		}
	}
	if msg := send("colleague@example.com"); strings.Contains(msg, "panel user") {
		t.Errorf("the message tells that a panel user exists: %s", msg)
	}
	if n := len(mta.sent()); n != 0 {
		t.Fatalf("mail went out: %d", n)
	}
	// own address in any case, listed twice: one email
	var out sendTestOut
	decode(t, call(t, cs, "send_test_email", testArgs(tpl, map[string]any{"to": []string{"U1@Example.com", "u1@example.com"}})), &out)
	if out.Queued != 1 || len(mta.sent()) != 1 {
		t.Errorf("own address twice: %+v", out)
	}
}

func TestSendTestEmailPanelUsersNeedAddressesRight(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot, models.MCPPermPII)
	tpl := testTemplate(t, d, "Promo")
	var out sendTestOut
	decode(t, call(t, cs, "send_test_email", testArgs(tpl, map[string]any{"to": []string{"u1@example.com", "colleague@example.com"}})), &out)
	if out.Queued != 2 || len(mta.sent()) != 2 {
		t.Fatalf("out: %+v", out)
	}
	if msg := callErr(t, cs, "send_test_email", testArgs(tpl, map[string]any{"to": []string{"victim@gmail.com"}})); !strings.Contains(msg, "not allowed") {
		t.Errorf("outsider: %s", msg)
	}
}

// The "any address" right alone is enough: it brings the test tool with it.
func TestSendTestEmailAnyAddress(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermSendTestAny)
	tpl := testTemplate(t, d, "Promo")
	var out sendTestOut
	decode(t, call(t, cs, "send_test_email", testArgs(tpl, map[string]any{"to": []string{"someone@gmail.com"}})), &out)
	if reqs := mta.sent(); out.Queued != 1 || len(reqs) != 1 || !slices.Equal(reqs[0].To, []string{"someone@gmail.com"}) || !strings.HasPrefix(reqs[0].Subject, "[TEST] ") {
		t.Fatalf("out: %+v", out)
	}
	if msg := callErr(t, cs, "send_test_email", testArgs(tpl, map[string]any{"to": []string{"not an address"}})); !strings.Contains(msg, "not a valid address") {
		t.Errorf("bad address: %s", msg)
	}
	many := []string{"a@x.com", "b@x.com", "c@x.com", "d@x.com", "e@x.com", "f@x.com"}
	if msg := callErr(t, cs, "send_test_email", testArgs(tpl, map[string]any{"to": many})); !strings.Contains(msg, "at most 5") {
		t.Errorf("too many: %s", msg)
	}
}

func TestSendTestEmailRefusals(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	tpl := testTemplate(t, d, "Promo")
	for name, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"no template":      {map[string]any{"from": "news@example.com"}, "template id or name"},
		"unknown template": {testArgs("nope", nil), "not found"},
		"foreign domain":   {testArgs(tpl, map[string]any{"from": "ceo@bank.com"}), "not managed in the panel"},
		"empty sender":     {testArgs(tpl, map[string]any{"from": " "}), "from is required"},
		"name in address":  {testArgs(tpl, map[string]any{"from": "News <news@example.com>"}), "not a valid address"},
		"header injection": {testArgs(tpl, map[string]any{"from_name": "A\r\nBcc: x@x.com"}), "line breaks"},
	} {
		if msg := callErr(t, cs, "send_test_email", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s: %s", name, msg)
		}
	}
	if _, err := d.Exec(`UPDATE templates SET html = '<p>{{ .Broken | nosuchfunc }}</p>' WHERE id = ?`, tpl); err != nil {
		t.Fatal(err)
	}
	if msg := callErr(t, cs, "send_test_email", testArgs(tpl, nil)); msg == "" {
		t.Error("broken template accepted")
	}
	if len(mta.sent()) != 0 || len(testSends(t, d)) != 0 {
		t.Error("a refused call sent or recorded mail")
	}
}

func TestSendTestEmailNoMTA(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTestEmail, models.MCPPermPilot).Token)
	c, ids := testCampaign(t, d, "Hi")
	if msg := callErr(t, cs, "send_test_email", testArgs(ids[0], nil)); !strings.Contains(msg, "no MTA server") {
		t.Errorf("no MTA: %s", msg)
	}
	if msg := callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": "x"}); !strings.Contains(msg, "no MTA server") {
		t.Errorf("pilot, no MTA: %s", msg)
	}
}

func TestSendTestEmailMTAFailureIsRecordedAndHidden(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	tpl := testTemplate(t, d, "Promo")
	mta.fail = true
	var out sendTestOut
	decode(t, call(t, cs, "send_test_email", testArgs(tpl, nil)), &out)
	if out.Failed != 1 || out.Queued != 0 || out.Results[0].Status != "failed" || strings.Contains(out.Results[0].Error, "secret") {
		t.Errorf("out: %+v", out)
	}
	sends := testSends(t, d)
	if len(sends) != 1 || sends[0].Status != models.SendStatusFailed || sends[0].ErrorMessage == "" {
		t.Errorf("sends: %+v", sends)
	}
}

func TestSendTestEmailRateLimit(t *testing.T) {
	d, cs, mta := sendTestSetup(t, func(s *Server) { s.testQuota = newQuota(3, time.Hour) }, models.MCPPermSendTestAny)
	tpl := testTemplate(t, d, "Promo")
	two := testArgs(tpl, map[string]any{"to": []string{"a@x.com", "b@x.com"}})
	call(t, cs, "send_test_email", two)
	// two more do not fit in the one left; one does
	if msg := callErr(t, cs, "send_test_email", two); !strings.Contains(msg, "limit reached") {
		t.Errorf("second call: %s", msg)
	}
	if len(mta.sent()) != 2 {
		t.Fatalf("a refused call sent mail: %d", len(mta.sent()))
	}
	call(t, cs, "send_test_email", testArgs(tpl, nil))
	if msg := callErr(t, cs, "send_test_email", testArgs(tpl, nil)); !strings.Contains(msg, "limit reached") {
		t.Errorf("fourth email: %s", msg)
	}
}

func TestQuota(t *testing.T) {
	now := time.Now()
	q := newQuota(3, time.Hour)
	q.now = func() time.Time { return now }
	if ok, _ := q.take("a", 2); !ok {
		t.Fatal("2 of 3")
	}
	if ok, wait := q.take("a", 2); ok || wait != time.Hour {
		t.Errorf("2 more: %v %v", ok, wait)
	}
	if ok, _ := q.take("b", 3); !ok {
		t.Error("another key has its own quota")
	}
	if ok, _ := q.take("a", 4); ok {
		t.Error("more than the limit at once")
	}
	now = now.Add(30 * time.Minute)
	if ok, _ := q.take("a", 1); !ok {
		t.Error("the last one")
	}
	if ok, wait := q.take("a", 1); ok || wait != 30*time.Minute {
		t.Errorf("full: %v %v", ok, wait)
	}
	now = now.Add(31 * time.Minute)
	if ok, _ := q.take("a", 2); !ok {
		t.Error("the first two expired")
	}
}

// ---- launch_pilot

func pilotList(t *testing.T, d *sql.DB, statuses ...string) string {
	t.Helper()
	return pilotListID(t, d, "pl1", statuses...)
}

// pilotListID makes a list the way a person would in the panel: no audit
// entry from MCP.
func pilotListID(t *testing.T, d *sql.DB, list string, statuses ...string) string {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO recipient_lists (id, name, description, source_type) VALUES (?, 'l', '', 'manual')`, list); err != nil {
		t.Fatal(err)
	}
	for i, st := range statuses {
		id := "r" + string(rune('a'+i))
		if list != "pl1" {
			id = list + "-" + id
		}
		if _, err := d.Exec(`INSERT INTO recipients (id, list_id, email, status, created_at) VALUES (?, ?, ?, ?, ?)`,
			id, list, id+"@example.org", st, time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	return list
}

func TestLaunchPilotMirrorsPanelPilot(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	c, _ := testCampaign(t, d, "One", "Two")
	list := pilotList(t, d, "active", "active", "active", "unsubscribed", "active", "bounced")

	var out launchPilotOut
	decode(t, call(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list, "limit": 3}), &out)
	if out.JobID == "" || out.Status != "running" || out.Recipients != 3 || out.SkippedUnsubscribed != 1 || out.Versions != 2 || !slices.Equal(out.Servers, []string{"mx1", "mx2"}) {
		t.Fatalf("out: %+v", out)
	}
	if len(mta.sent()) != 0 {
		t.Error("the tool itself sent mail: the worker does")
	}
	job, err := repository.NewJobRepository(d).GetByID(out.JobID)
	if err != nil || job == nil {
		t.Fatalf("job: %v %v", job, err)
	}
	if !job.DryRun || job.DryRunLimit != 3 || job.Status != "running" || job.ScheduledAt != nil || job.AB.Enabled() || job.Strategy != "round-robin" ||
		job.Segment != "" || job.RecipientListID != list || job.CampaignID != c.ID {
		t.Errorf("job: %+v", job)
	}
	items, _, err := repository.NewJobRepository(d).ListItems(models.JobItemFilter{JobID: out.JobID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var live, skipped int
	versions, servers := map[string]int{}, map[string]int{}
	for _, it := range items {
		if it.Status == models.JobItemStatusSkipped {
			skipped++
			if it.Error != models.SkipReasonUnsubscribed || it.RecipientID != "rd" {
				t.Errorf("skipped item: %+v", it)
			}
			continue
		}
		live++
		if it.RecipientID == "ra" || it.RecipientID == "rf" {
			t.Errorf("recipient past the limit or bounced: %+v", it)
		}
		versions[it.VariantID]++
		servers[it.ServerName]++
	}
	if live != 3 || skipped != 1 || len(versions) != 2 || servers["mx1"] != 2 || servers["mx2"] != 1 {
		t.Errorf("items: live %d skipped %d versions %v servers %v", live, skipped, versions, servers)
	}
	if job.SkippedUnsubscribed != 1 {
		t.Errorf("skipped count: %d", job.SkippedUnsubscribed)
	}
	var audited bool
	for _, a := range auditRows(t, d) {
		if a.Action == "send" && a.EntityType == "campaign" {
			audited = true
			if !strings.Contains(a.Details, out.JobID) || !strings.Contains(a.Details, `"pilot":true`) || strings.Contains(a.Details, "@") || !strings.Contains(a.Details, `"source":"mcp"`) {
				t.Errorf("audit: %s", a.Details)
			}
		}
	}
	if !audited {
		t.Error("no audit entry")
	}
}

func TestLaunchPilotLimitsAndDefaults(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	c, _ := testCampaign(t, d, "One")
	statuses := make([]string, 30)
	for i := range statuses {
		statuses[i] = "active"
	}
	list := pilotList(t, d, statuses...)
	for _, n := range []int{11, 100, -1} {
		if msg := callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list, "limit": n}); !strings.Contains(msg, "1 to 10") {
			t.Errorf("limit %d: %s", n, msg)
		}
	}
	var out launchPilotOut
	decode(t, call(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list, "servers": []string{"mx2", "mx2"}}), &out)
	if out.Recipients != defaultPilotRecipients || !slices.Equal(out.Servers, []string{"mx2"}) {
		t.Errorf("defaults: %+v", out)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM send_jobs`).Scan(&n); err != nil || n != 1 {
		t.Errorf("jobs after refusals: %d %v", n, err)
	}
}

func TestLaunchPilotRefusals(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	c, _ := testCampaign(t, d, "One")
	list := pilotList(t, d, "active")
	empty := &models.Campaign{Name: "Empty", FromEmail: "news@example.com"}
	if err := repository.NewCampaignRepository(d).Create(empty); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO recipient_lists (id, name, description, source_type) VALUES ('pl2', 'none', '', 'manual')`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"campaign_id": "nope", "list_id": list}, "not found"},
		{map[string]any{"campaign_id": c.ID, "list_id": "nope"}, "not found"},
		{map[string]any{"campaign_id": c.ID, "list_id": " "}, "list_id is required"},
		{map[string]any{"campaign_id": empty.ID, "list_id": list}, "no template version"},
		{map[string]any{"campaign_id": c.ID, "list_id": "pl2"}, "no active recipients"},
		{map[string]any{"campaign_id": c.ID, "list_id": list, "servers": []string{"nope"}}, "not found"},
	} {
		if msg := callErr(t, cs, "launch_pilot", tc.args); !strings.Contains(msg, tc.want) {
			t.Errorf("%v: %s", tc.args, msg)
		}
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM send_jobs`).Scan(&n)
	if n != 0 {
		t.Errorf("jobs created by refused calls: %d", n)
	}

	// a launch that is not finished blocks the next one; a finished one does not
	var out launchPilotOut
	decode(t, call(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list}), &out)
	if msg := callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list}); !strings.Contains(msg, "already has a launch") {
		t.Errorf("second launch: %s", msg)
	}
	if err := repository.NewJobRepository(d).UpdateStatus(out.JobID, "completed"); err != nil {
		t.Fatal(err)
	}
	// finished, but the same list rests for an hour
	if msg := callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list}); !strings.Contains(msg, "had a pilot within the last 1 hour") {
		t.Errorf("same list again: %s", msg)
	}
	other := pilotListID(t, d, "pl3", "active")
	call(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": other})
}

func TestSendTestToolsNeedPermission(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermCampaigns, models.MCPPermJobs, models.MCPPermPII)
	names := listToolNames(t, cs)
	for _, n := range []string{"send_test_email", "launch_pilot"} {
		if slices.Contains(names, n) {
			t.Errorf("%s exposed without send_test", n)
		}
	}
	_ = d
}

// pilotTarget makes a campaign and a list of its own, so several pilots do not
// meet the one-launch-per-campaign or the list-rests rules.
func pilotTarget(t *testing.T, d *sql.DB, n int) (campaignID, listID string) {
	t.Helper()
	c, _ := testCampaign(t, d, "Subject")
	return c.ID, pilotListID(t, d, "pt"+string(rune('a'+n)), "active", "active")
}

func pilotCount(t *testing.T, d *sql.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM send_jobs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLaunchPilotQuotaIsPerUserAcrossTokensAndSurvivesRestart(t *testing.T) {
	d, cs1, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	cs2 := connect(t, serverURL(t, d, mta), issue(t, d, models.MCPPermTestEmail, models.MCPPermPilot).Token)
	sessions := []*sdk.ClientSession{cs1, cs2, cs1}
	for i, cs := range sessions {
		cid, lid := pilotTarget(t, d, i)
		call(t, cs, "launch_pilot", map[string]any{"campaign_id": cid, "list_id": lid})
	}
	cid, lid := pilotTarget(t, d, 3)
	for _, cs := range []*sdk.ClientSession{cs1, cs2} {
		if msg := callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": cid, "list_id": lid}); !strings.Contains(msg, "pilot limit reached") {
			t.Errorf("fourth pilot: %s", msg)
		}
	}
	if pilotCount(t, d) != 3 {
		t.Errorf("jobs: %d", pilotCount(t, d))
	}
	// a restart (a new Server) and a brand-new token change nothing: the count is in the database
	cs3 := connect(t, serverURL(t, d, mta), issue(t, d, models.MCPPermTestEmail, models.MCPPermPilot).Token)
	if msg := callErr(t, cs3, "launch_pilot", map[string]any{"campaign_id": cid, "list_id": lid}); !strings.Contains(msg, "pilot limit reached") {
		t.Errorf("after restart: %s", msg)
	}
	// another user has their own
	if _, err := d.Exec(`INSERT INTO users (id, email, name, role, password_hash) VALUES ('u3', 'u3@example.com', '', 'user', 'x')`); err != nil {
		t.Fatal(err)
	}
	res, err := repository.NewMCPTokenRepository(d).Create(repository.MCPTokenCreateOptions{UserID: "u3", Name: "t3", Permissions: []string{models.MCPPermTestEmail, models.MCPPermPilot}})
	if err != nil {
		t.Fatal(err)
	}
	call(t, connect(t, serverURL(t, d, mta), res.Token), "launch_pilot", map[string]any{"campaign_id": cid, "list_id": lid})
}

// serverURL starts one more MCP server over the same database, as after a restart.
func serverURL(t *testing.T, d *sql.DB, mta *recordingMTA) string {
	t.Helper()
	s := New(d, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	mta.config(s)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestRefusedPilotsSpendNoQuota(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	cid, lid := pilotTarget(t, d, 0)
	for i := 0; i < 2*PilotsPerHour; i++ {
		callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": cid, "list_id": "nope"})
		callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": cid, "list_id": lid, "limit": 99})
	}
	for i := 0; i < PilotsPerHour; i++ {
		c, l := pilotTarget(t, d, i+1)
		call(t, cs, "launch_pilot", map[string]any{"campaign_id": c, "list_id": l})
	}
	if pilotCount(t, d) != PilotsPerHour {
		t.Errorf("jobs: %d", pilotCount(t, d))
	}
}

func TestLaunchPilotOneAtATimeUnderConcurrency(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	c, _ := testCampaign(t, d, "Subject")
	const n = 6
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < n; i++ {
		list := pilotListID(t, d, "cc"+string(rune('a'+i)), "active")
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "launch_pilot", Arguments: map[string]any{"campaign_id": c.ID, "list_id": list}})
			if err == nil && !res.IsError {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 || pilotCount(t, d) != 1 {
		t.Errorf("succeeded %d, jobs %d", ok, pilotCount(t, d))
	}
}

func TestLaunchPilotRefusesListsTouchedThroughMCP(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot, models.MCPPermRecip)
	c, _ := testCampaign(t, d, "Subject")
	var created createListOut
	decode(t, call(t, cs, "create_recipient_list", map[string]any{"name": "mine"}), &created)
	call(t, cs, "add_recipients", map[string]any{"list_id": created.ID, "recipients": []any{map[string]any{"email": "anyone@example.net"}}})
	msg := callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": created.ID})
	if !strings.Contains(msg, "prepared in the panel by a person") {
		t.Errorf("message: %s", msg)
	}
	// a list a person made is fine, until MCP changes it
	own := pilotListID(t, d, "pl9", "active")
	call(t, cs, "add_recipients", map[string]any{"list_id": own, "recipients": []any{map[string]any{"email": "extra@example.net"}}})
	if msg := callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": own}); !strings.Contains(msg, "prepared in the panel by a person") {
		t.Errorf("changed list: %s", msg)
	}
	if pilotCount(t, d) != 0 {
		t.Error("a job was created")
	}
}

func TestLaunchPilotListRestsAfterAnyPilot(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	c, _ := testCampaign(t, d, "Subject")
	list := pilotList(t, d, "active")
	// a pilot started from the panel 10 minutes ago
	if _, err := d.Exec(`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, dry_run, dry_run_limit, created_at) VALUES ('ui1', ?, ?, 'completed', 1, 10, ?)`,
		c.ID, list, time.Now().Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if msg := callErr(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list}); !strings.Contains(msg, "had a pilot within the last 1 hour") {
		t.Errorf("repeat: %s", msg)
	}
	// a full launch (not a pilot) does not count
	if _, err := d.Exec(`UPDATE send_jobs SET dry_run = 0 WHERE id = 'ui1'`); err != nil {
		t.Fatal(err)
	}
	call(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list})
	// and an old pilot does not
	if _, err := d.Exec(`UPDATE send_jobs SET dry_run = 1, status = 'completed', created_at = ?`, time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	call(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list})
}

func TestLaunchPilotListSmallerThanLimit(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot)
	c, _ := testCampaign(t, d, "Subject")
	list := pilotList(t, d, "active", "bounced", "active")
	var out launchPilotOut
	decode(t, call(t, cs, "launch_pilot", map[string]any{"campaign_id": c.ID, "list_id": list, "limit": 10}), &out)
	if out.Recipients != 2 {
		t.Errorf("recipients: %+v", out)
	}
	job, _ := repository.NewJobRepository(d).GetByID(out.JobID)
	if job.DryRunLimit != 10 {
		t.Errorf("job: %+v", job)
	}
}

func TestSendTestEmailInvalidOwnerAddress(t *testing.T) {
	var srv *Server
	d, cs, mta := sendTestSetup(t, func(s *Server) { srv = s; s.testQuota = newQuota(1, time.Hour) }, models.MCPPermTestEmail, models.MCPPermPilot)
	tpl := testTemplate(t, d, "Promo")
	if _, err := d.Exec(`UPDATE users SET email = 'not-an-address' WHERE id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	msg := callErr(t, cs, "send_test_email", testArgs(tpl, nil))
	if !strings.Contains(msg, "not a valid address") || strings.Contains(msg, "not-an-address") {
		t.Errorf("message: %s", msg)
	}
	if len(mta.sent()) != 0 || len(testSends(t, d)) != 0 {
		t.Error("mail or a record was made")
	}
	if ok, _ := srv.testQuota.take("u1", 1); !ok {
		t.Error("quota was spent")
	}
}

func TestSendTestQuotaSharedByTokensAndNotSpentByRefusals(t *testing.T) {
	mta := newRecordingMTA(t)
	d, srv := setupWith(t, func(s *Server) {
		mta.config(s)
		s.testQuota = newQuota(2, time.Hour)
	})
	if err := repository.NewDomainRepository(d).Create(&models.Domain{Domain: "example.com", Mode: "production"}); err != nil {
		t.Fatal(err)
	}
	cs1 := connect(t, srv.URL, issue(t, d, models.MCPPermTestEmail, models.MCPPermPilot).Token)
	cs2 := connect(t, srv.URL, issue(t, d, models.MCPPermTestEmail, models.MCPPermPilot).Token) // same user u1
	tpl := testTemplate(t, d, "Promo")
	for i := 0; i < 5; i++ {
		callErr(t, cs1, "send_test_email", testArgs(tpl, map[string]any{"to": []string{"victim@gmail.com"}}))
		callErr(t, cs1, "send_test_email", testArgs("nope", nil))
	}
	call(t, cs1, "send_test_email", testArgs(tpl, nil))
	call(t, cs2, "send_test_email", testArgs(tpl, nil))
	for _, cs := range []*sdk.ClientSession{cs1, cs2} {
		if msg := callErr(t, cs, "send_test_email", testArgs(tpl, nil)); !strings.Contains(msg, "limit reached") {
			t.Errorf("third email: %s", msg)
		}
	}
	if len(mta.sent()) != 2 {
		t.Errorf("sent: %d", len(mta.sent()))
	}
}

func TestSendTestEmailMixedCaseUserEmail(t *testing.T) {
	d, cs, mta := sendTestSetup(t, nil, models.MCPPermTestEmail, models.MCPPermPilot, models.MCPPermPII)
	tpl := testTemplate(t, d, "Promo")
	var out sendTestOut
	decode(t, call(t, cs, "send_test_email", testArgs(tpl, map[string]any{"to": []string{"COLLEAGUE@example.COM"}})), &out)
	if out.Queued != 1 || mta.sent()[0].To[0] != "colleague@example.com" {
		t.Errorf("out: %+v", out)
	}
}
