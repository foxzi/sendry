package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/tracking"
)

// callErr calls a tool that must fail and returns the error text.
func callErr(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error()
	}
	if !res.IsError {
		t.Fatalf("%s: expected an error, got %+v", name, res.StructuredContent)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

func decode(t *testing.T, s string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
}

func createTpl(t *testing.T, cs *sdk.ClientSession, name string) templateSavedOut {
	t.Helper()
	var out templateSavedOut
	decode(t, call(t, cs, "create_template", map[string]any{
		"name": name, "subject": "Hello {{Name}}", "html": "<p>Hi {{Name}}, see {{unsubscribe_url}}</p>",
	}), &out)
	return out
}

func auditRows(t *testing.T, d *sql.DB) []models.AuditLogEntry {
	t.Helper()
	rows, _, err := repository.NewSettingsRepository(d).ListAuditLog(models.AuditLogFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestTemplateToolsNeedTemplatesPermission(t *testing.T) {
	d, srv := setup(t)
	without := listToolNames(t, connect(t, srv.URL, issue(t, d).Token))
	for _, n := range []string{"create_template", "update_template", "preview_template"} {
		if slices.Contains(without, n) {
			t.Errorf("%s exposed without templates", n)
		}
	}
	if !slices.Contains(without, "get_template") {
		t.Error("get_template missing with read")
	}
	with := listToolNames(t, connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token))
	for _, n := range []string{"create_template", "update_template", "preview_template", "get_template"} {
		if !slices.Contains(with, n) {
			t.Errorf("%s missing with templates", n)
		}
	}
}

func TestCreateAndGetTemplate(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	saved := createTpl(t, cs, "Welcome")
	if saved.ID == "" || saved.Version != 1 {
		t.Fatalf("saved: %+v", saved)
	}
	for _, args := range []map[string]any{{"id": saved.ID}, {"name": "Welcome"}} {
		var got getTemplateOut
		decode(t, call(t, cs, "get_template", args), &got)
		if got.ID != saved.ID || got.Builder || got.Version != 1 || got.HTMLTruncated ||
			!slices.Equal(got.Variables, []string{"Name", "unsubscribe_url"}) ||
			len(got.Versions) != 1 || got.Versions[0].ChangeNote != "Initial version" ||
			!strings.Contains(got.Versions[0].Author, "u1@example.com (MCP: t)") {
			t.Errorf("get_template(%v): %+v", args, got)
		}
	}
	if msg := callErr(t, cs, "get_template", map[string]any{"name": "nope"}); !strings.Contains(msg, "not found") {
		t.Errorf("missing template: %s", msg)
	}
}

func TestGetTemplateTruncatesLargeHTML(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	big := "<p>" + strings.Repeat("é", maxBodyOut) + "</p>"
	call(t, cs, "create_template", map[string]any{"name": "Big", "subject": "s", "html": big})
	var got getTemplateOut
	decode(t, call(t, cs, "get_template", map[string]any{"name": "Big"}), &got)
	if !got.HTMLTruncated || len(got.HTML) > maxBodyOut || !strings.HasPrefix(got.HTML, "<p>é") {
		t.Errorf("truncation: truncated=%v len=%d", got.HTMLTruncated, len(got.HTML))
	}
}

func TestCreateTemplateValidation(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	createTpl(t, cs, "Dup")
	if msg := callErr(t, cs, "create_template", map[string]any{"name": "Dup", "subject": "s", "html": "<p>x</p>"}); !strings.Contains(msg, "already exists") {
		t.Errorf("duplicate: %s", msg)
	}
	if msg := callErr(t, cs, "create_template", map[string]any{"name": "Bad", "subject": "s", "html": "<p>{{if}}</p>"}); !strings.Contains(msg, "not a valid template") {
		t.Errorf("bad html: %s", msg)
	}
	if msg := callErr(t, cs, "create_template", map[string]any{"name": " ", "subject": "s", "html": "<p>x</p>"}); !strings.Contains(msg, "name is required") {
		t.Errorf("empty name: %s", msg)
	}
	if msg := callErr(t, cs, "create_template", map[string]any{"name": "NoSubj", "subject": "", "html": "<p>x</p>"}); !strings.Contains(msg, "subject is required") {
		t.Errorf("empty subject: %s", msg)
	}
}

func TestUpdateTemplateCreatesVersion(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	saved := createTpl(t, cs, "Promo")

	var out templateSavedOut
	decode(t, call(t, cs, "update_template", map[string]any{
		"id": saved.ID, "html": "<p>New {{Name}}</p>", "change_note": "rewrite", "expected_version": 1,
	}), &out)
	if out.Version != 2 {
		t.Fatalf("version: %+v", out)
	}
	var got getTemplateOut
	decode(t, call(t, cs, "get_template", map[string]any{"id": saved.ID}), &got)
	if got.HTML != "<p>New {{Name}}</p>" || got.Subject != "Hello {{Name}}" || len(got.Versions) != 2 ||
		got.Versions[0].Version != 2 || got.Versions[0].ChangeNote != "rewrite" {
		t.Errorf("after update: %+v", got)
	}

	if msg := callErr(t, cs, "update_template", map[string]any{"id": saved.ID, "html": "<p>x</p>"}); !strings.Contains(msg, "change_note") {
		t.Errorf("no change_note: %s", msg)
	}
	if msg := callErr(t, cs, "update_template", map[string]any{"id": saved.ID, "change_note": "n"}); !strings.Contains(msg, "nothing to change") {
		t.Errorf("no fields: %s", msg)
	}
	if msg := callErr(t, cs, "update_template", map[string]any{"id": saved.ID, "html": "<p>{{if}}</p>", "change_note": "n"}); !strings.Contains(msg, "not a valid template") {
		t.Errorf("bad html: %s", msg)
	}
	other := createTpl(t, cs, "Other")
	if msg := callErr(t, cs, "update_template", map[string]any{"id": other.ID, "name": "Promo", "change_note": "n"}); !strings.Contains(msg, "already exists") {
		t.Errorf("rename to taken name: %s", msg)
	}
}

func TestUpdateTemplateExpectedVersionConflict(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	saved := createTpl(t, cs, "Race")
	call(t, cs, "update_template", map[string]any{"id": saved.ID, "subject": "v2", "change_note": "a"})
	msg := callErr(t, cs, "update_template", map[string]any{"id": saved.ID, "subject": "v3", "change_note": "b", "expected_version": 1})
	if !strings.Contains(msg, "version 2") {
		t.Errorf("conflict: %s", msg)
	}
	var got getTemplateOut
	decode(t, call(t, cs, "get_template", map[string]any{"id": saved.ID}), &got)
	if got.Subject != "v2" || got.Version != 2 {
		t.Errorf("conflicting update was applied: %+v", got)
	}
}

func TestUpdateRefusedForBlockBasedTemplate(t *testing.T) {
	d, srv := setup(t)
	tr := repository.NewTemplateRepository(d)
	bt := &models.Template{Name: "Built", Subject: "s", HTML: "<p>x</p>", UseBlocks: true, Sections: `[{"name":"a","html":"<p>x</p>"}]`}
	if err := tr.Create(bt, "u"); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	if msg := callErr(t, cs, "update_template", map[string]any{"id": bt.ID, "html": "<p>y</p>", "change_note": "n"}); !strings.Contains(msg, "block builder") {
		t.Errorf("block-based: %s", msg)
	}
	var got getTemplateOut
	decode(t, call(t, cs, "get_template", map[string]any{"id": bt.ID}), &got)
	if !got.Builder || got.Version != 1 || got.HTML != "<p>x</p>" {
		t.Errorf("block-based template changed: %+v", got)
	}
}

func TestPreviewTemplate(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	saved := createTpl(t, cs, "Prev")

	// Generated sample data.
	var out previewTemplateOut
	decode(t, call(t, cs, "preview_template", map[string]any{"id": saved.ID}), &out)
	if !out.OK || out.Subject != "Hello Sample Name" || !strings.Contains(out.HTML, "Hi Sample Name") {
		t.Errorf("auto data: %+v", out)
	}
	// Provided data overrides, the rest is generated.
	decode(t, call(t, cs, "preview_template", map[string]any{"name": "Prev", "data": map[string]any{"Name": "Ann"}}), &out)
	if !out.OK || out.Subject != "Hello Ann" || !strings.Contains(out.HTML, "https://example.com") {
		t.Errorf("given data: %+v", out)
	}
	// Draft without saving.
	decode(t, call(t, cs, "preview_template", map[string]any{"subject": "Draft {{Who}}", "html": "<b>{{Who}}</b>", "data": map[string]any{"Who": "Bob"}}), &out)
	if !out.OK || out.Subject != "Draft Bob" || out.HTML != "<b>Bob</b>" {
		t.Errorf("draft: %+v", out)
	}
	// Draft over a saved template.
	decode(t, call(t, cs, "preview_template", map[string]any{"id": saved.ID, "html": "<i>{{Name}}</i>"}), &out)
	if !out.OK || out.Subject != "Hello Sample Name" || out.HTML != "<i>Sample Name</i>" {
		t.Errorf("draft over saved: %+v", out)
	}
	// Render errors are reported in the result.
	decode(t, call(t, cs, "preview_template", map[string]any{"subject": "s", "html": "<p>{{if}}</p>"}), &out)
	if out.OK || len(out.Errors) == 0 {
		t.Errorf("errors: %+v", out)
	}
	if msg := callErr(t, cs, "preview_template", map[string]any{}); !strings.Contains(msg, "template id or name") {
		t.Errorf("empty preview: %s", msg)
	}
	// Nothing was saved or logged.
	var list listTemplatesOut
	decode(t, call(t, cs, "list_templates", nil), &list)
	if list.Total != 1 {
		t.Errorf("preview saved something: %+v", list)
	}
	for _, e := range auditRows(t, d) {
		if strings.Contains(e.Action, "preview") {
			t.Errorf("preview audited: %+v", e)
		}
	}
}

func TestTemplateChangesAreAudited(t *testing.T) {
	d, srv := setup(t)
	tok := issue(t, d, models.MCPPermTemplates)
	cs := connect(t, srv.URL, tok.Token)
	saved := createTpl(t, cs, "Audited")
	call(t, cs, "update_template", map[string]any{"id": saved.ID, "subject": "New", "change_note": "tweak"})
	// A refused change leaves no entry.
	callErr(t, cs, "update_template", map[string]any{"id": saved.ID, "change_note": "same"})

	rows := auditRows(t, d)
	if len(rows) != 2 {
		t.Fatalf("audit rows: %+v", rows)
	}
	seen := map[string]models.AuditLogEntry{}
	for _, e := range rows {
		seen[e.Action] = e
	}
	for _, action := range []string{"create", "update"} {
		e, ok := seen[action]
		if !ok {
			t.Fatalf("no %s entry: %+v", action, rows)
		}
		var det map[string]any
		decode(t, e.Details, &det)
		if e.UserID != "u1" || e.UserEmail != "u1@example.com" || e.EntityType != "template" || e.EntityID != saved.ID ||
			e.IPAddress != "127.0.0.1" || det["source"] != "mcp" || det["token"] != "t" || det["token_id"] == "" || det["name"] != "Audited" {
			t.Errorf("%s entry: %+v details %v", action, e, det)
		}
	}
	var det map[string]any
	decode(t, seen["update"].Details, &det)
	if det["change_note"] != "tweak" || det["version"] != float64(2) {
		t.Errorf("update details: %v", det)
	}
}

func TestRenderBombsAreRejected(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	start := time.Now()
	for _, html := range []string{"{{range 30000000}}x{{end}}", "{{range $i := 2000000000}}{{end}}", `{{define "a"}}{{template "a"}}{{template "a"}}{{end}}{{template "a"}}`} {
		if msg := callErr(t, cs, "create_template", map[string]any{"name": "Bomb", "subject": "s", "html": html}); !strings.Contains(msg, "not allowed") {
			t.Errorf("create %.30q: %s", html, msg)
		}
		var out previewTemplateOut
		decode(t, call(t, cs, "preview_template", map[string]any{"subject": "s", "html": html}), &out)
		if out.OK || len(out.Errors) == 0 {
			t.Errorf("preview %.30q: %+v", html, out)
		}
	}
	// Output blow-up through supplied data is cut by the output limit.
	items := make([]any, 200)
	for i := range items {
		items[i] = "v"
	}
	var out previewTemplateOut
	decode(t, call(t, cs, "preview_template", map[string]any{
		"subject": "s", "html": "{{range $.a}}{{range $.a}}{{range $.a}}" + strings.Repeat("x", 1000) + "{{end}}{{end}}{{end}}",
		"data": map[string]any{"a": items},
	}), &out)
	if out.OK || !strings.Contains(strings.Join(out.Errors, " "), "too large") {
		t.Errorf("output bomb: ok=%v %v", out.OK, out.Errors)
	}
	big := make([]any, maxListItems+1)
	if msg := callErr(t, cs, "preview_template", map[string]any{"subject": "s", "html": "x", "data": map[string]any{"a": big}}); !strings.Contains(msg, "more than") {
		t.Errorf("big list: %s", msg)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestDeepNestingDoesNotHang(t *testing.T) {
	d, srv := setup(t)
	deep := strings.Repeat("{{range a}}", 2000) + strings.Repeat("{{end}}", 2000)
	tr := repository.NewTemplateRepository(d)
	stored := &models.Template{Name: "Deep", Subject: "s", HTML: deep}
	if err := tr.Create(stored, "u"); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	start := time.Now()
	var got getTemplateOut
	decode(t, call(t, cs, "get_template", map[string]any{"id": stored.ID}), &got)
	if got.VarsSkipped == "" || got.Variables != nil {
		t.Errorf("variables not skipped: %+v", got.VarsSkipped)
	}
	if msg := callErr(t, cs, "create_template", map[string]any{"name": "Deep2", "subject": "s", "html": deep}); msg == "" {
		t.Error("deep create accepted")
	}
	var out previewTemplateOut
	decode(t, call(t, cs, "preview_template", map[string]any{"id": stored.ID}), &out)
	if out.OK {
		t.Error("deep preview ok")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestTruncatedBodyCannotBeSavedBack(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	full := "<p>" + strings.Repeat("abcdé", maxBodyOut/5+5000) + "</p>"
	saved := templateSavedOut{}
	decode(t, call(t, cs, "create_template", map[string]any{"name": "Long", "subject": "s", "html": full}), &saved)

	var first getTemplateOut
	decode(t, call(t, cs, "get_template", map[string]any{"id": saved.ID}), &first)
	if !first.HTMLTruncated || first.NextHTMLStart == 0 || first.HTMLBytes != len(full) {
		t.Fatalf("first part: %v %d %d", first.HTMLTruncated, first.NextHTMLStart, first.HTMLBytes)
	}
	parts := first.HTML
	next := first.NextHTMLStart
	for next != 0 {
		var g getTemplateOut
		decode(t, call(t, cs, "get_template", map[string]any{"id": saved.ID, "html_offset": next}), &g)
		parts += g.HTML
		next = g.NextHTMLStart
	}
	if parts != full {
		t.Errorf("parts do not add up: %d vs %d", len(parts), len(full))
	}
	for _, echo := range []string{first.HTML, full[:10]} {
		if msg := callErr(t, cs, "update_template", map[string]any{"id": saved.ID, "html": echo, "change_note": "n"}); !strings.Contains(msg, "cut-off") {
			t.Errorf("echo accepted: %s", msg)
		}
	}
	call(t, cs, "update_template", map[string]any{"id": saved.ID, "html": full + "<i>end</i>", "change_note": "n"})
}

func TestUpdateChecksOnlyChangedFields(t *testing.T) {
	d, srv := setup(t)
	tr := repository.NewTemplateRepository(d)
	legacy := &models.Template{Name: "Legacy", Subject: "s", HTML: "<p>{{if}}</p>"}
	if err := tr.Create(legacy, "u"); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	call(t, cs, "update_template", map[string]any{"id": legacy.ID, "folder": "Old", "change_note": "move"})
	if msg := callErr(t, cs, "update_template", map[string]any{"id": legacy.ID, "subject": "new", "change_note": "n"}); !strings.Contains(msg, "not a valid template") {
		t.Errorf("content change not validated: %s", msg)
	}
}

func TestLegacyBuilderMarkersAreRefused(t *testing.T) {
	d, srv := setup(t)
	tr := repository.NewTemplateRepository(d)
	withSections := &models.Template{Name: "Sec", Subject: "s", HTML: "<p>x</p>", Sections: `[{"name":"a","html":"<p>x</p>"}]`}
	refsOnly := &models.Template{Name: "Refs", Subject: "s", HTML: "<p>x</p>"}
	for _, x := range []*models.Template{withSections, refsOnly} {
		if err := tr.Create(x, "u"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO email_blocks (id, name, html) VALUES ('b1', 'b', '<p>b</p>')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO template_block_refs (template_id, block_id, position) VALUES (?, 'b1', 0)`, refsOnly.ID); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	for _, x := range []*models.Template{withSections, refsOnly} {
		if msg := callErr(t, cs, "update_template", map[string]any{"id": x.ID, "html": "<p>y</p>", "change_note": "n"}); !strings.Contains(msg, "block builder") {
			t.Errorf("%s: %s", x.Name, msg)
		}
		var g getTemplateOut
		decode(t, call(t, cs, "get_template", map[string]any{"id": x.ID}), &g)
		if !g.Builder {
			t.Errorf("%s not reported as builder", x.Name)
		}
	}
}

func TestPreviewDeepMergesData(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token)
	var out previewTemplateOut
	decode(t, call(t, cs, "preview_template", map[string]any{
		"subject": "s", "html": "{{.order.id}}/{{.order.total}}", "data": map[string]any{"order": map[string]any{"id": "A1"}},
	}), &out)
	if !out.OK || out.HTML != "A1/100" {
		t.Errorf("merge: %+v", out)
	}
}

func rawPost(t *testing.T, url, token, xff string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestAuditRecordsForwardedIP(t *testing.T) {
	proxies, err := tracking.ParseTrustedProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	d, srv := setupWith(t, func(s *Server) { s.WithTrustedProxies(proxies) })
	tok := issue(t, d, models.MCPPermTemplates)
	client := sdk.NewClient(&sdk.Implementation{Name: "t", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint: srv.URL, HTTPClient: &http.Client{Transport: xffTransport{tok.Token, "203.0.113.7"}}, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	createTpl(t, cs, "Fwd")
	rows := auditRows(t, d)
	if len(rows) != 1 || rows[0].IPAddress != "203.0.113.7" {
		t.Errorf("audit: %+v", rows)
	}
}

type xffTransport struct{ token, ip string }

func (x xffTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+x.token)
	r.Header.Set("X-Forwarded-For", x.ip)
	return http.DefaultTransport.RoundTrip(r)
}

func TestRejectedTokensAreAuditedOncePerMinutePerIP(t *testing.T) {
	d, srv := setup(t)
	for i := 0; i < 5; i++ {
		rawPost(t, srv.URL, "smcp_wrong", "")
	}
	rows := auditRows(t, d)
	if len(rows) != 1 || rows[0].Action != "mcp_auth_failed" || rows[0].IPAddress != "127.0.0.1" {
		t.Errorf("audit: %+v", rows)
	}
}

func TestPreviewTemplateUsesGlobalVariables(t *testing.T) {
	d, cs, _ := sendTestSetup(t, nil, models.MCPPermTemplates)
	if _, err := d.Exec(`INSERT INTO global_variables (key, value, description) VALUES ('Company', 'ACME', ''), ('Other', 'unused', ''), ('api_token', 'hush', '')`); err != nil {
		t.Fatal(err)
	}
	var out previewTemplateOut
	args := map[string]any{"subject": "{{Company}}", "html": "<p>{{Company}} {{Name}} {{api_token}}</p>"}
	decode(t, call(t, cs, "preview_template", args), &out)
	if !out.OK || out.Subject != "ACME" || !strings.Contains(out.HTML, "ACME Sample Name") || strings.Contains(out.HTML, "hush") {
		t.Errorf("out: %+v", out)
	}
	if _, listed := out.Data["Other"]; listed || out.Data["Company"] != "ACME" {
		t.Errorf("data: %v", out.Data)
	}
	args["data"] = map[string]any{"Company": "Mine"}
	decode(t, call(t, cs, "preview_template", args), &out)
	if out.Subject != "Mine" {
		t.Errorf("data over globals: %q", out.Subject)
	}
}
