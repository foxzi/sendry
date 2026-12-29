package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

func setup(t *testing.T) (*sql.DB, *httptest.Server) {
	t.Helper()
	return setupWith(t, nil)
}

// setupWith is setup with a hook that tunes the server before it starts.
func setupWith(t *testing.T, configure func(*Server)) (*sql.DB, *httptest.Server) {
	t.Helper()
	d, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.DB.Exec(`INSERT INTO users (id, email, name, role, password_hash) VALUES ('u1', 'u1@example.com', '', 'admin', 'x')`); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := New(d.DB, logger, "test")
	if configure != nil {
		configure(m)
	}
	srv := httptest.NewServer(m.Handler())
	t.Cleanup(srv.Close)
	return d.DB, srv
}

func issue(t *testing.T, d *sql.DB, perms ...string) *models.MCPTokenCreateResult {
	t.Helper()
	res, err := repository.NewMCPTokenRepository(d).Create(repository.MCPTokenCreateOptions{UserID: "u1", Name: "t", Permissions: perms})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, url, token string) *sdk.ClientSession {
	t.Helper()
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint: url, HTTPClient: &http.Client{Transport: bearer{token}}, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func TestMCP_RejectsMissingAndBadTokens(t *testing.T) {
	d, srv := setup(t)
	for name, header := range map[string]string{
		"none":    "",
		"api key": "Bearer sk_something",
		"unknown": "Bearer smcp_0000000000000000",
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{}`))
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d", name, resp.StatusCode)
		}
	}

	tok := issue(t, d)
	if _, err := repository.NewMCPTokenRepository(d).Revoke(tok.ID, "u1"); err != nil {
		t.Fatal(err)
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	if _, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint: srv.URL, HTTPClient: &http.Client{Transport: bearer{tok.Token}}, MaxRetries: -1,
	}, nil); err == nil {
		t.Error("revoked token connected")
	}
}

// A reverse proxy on the same host connects over loopback and passes the
// public Host; the endpoint must serve it.
func TestMCP_ServesPublicHostBehindLoopbackProxy(t *testing.T) {
	d, srv := setup(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body))
	req.Host = "panel.example.com"
	req.Header.Set("Authorization", "Bearer "+issue(t, d).Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
}

func TestMCP_ListsReadToolsAndCallsThem(t *testing.T) {
	d, srv := setup(t)
	camp := &models.Campaign{Name: "Winter sale", FromEmail: "news@example.com"}
	if err := repository.NewCampaignRepository(d).Create(camp); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d).Token)
	ctx := context.Background()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
		if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s is not marked read-only", tl.Name)
		}
	}
	for _, want := range []string{"list_campaigns", "list_jobs", "get_job", "list_templates"} {
		if !slices.Contains(names, want) {
			t.Errorf("tool %s missing in %v", want, names)
		}
	}

	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "list_campaigns", Arguments: map[string]any{"search": "Winter"}})
	if err != nil || res.IsError {
		t.Fatalf("list_campaigns: %v %+v", err, res)
	}
	var out listCampaignsOut
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || len(out.Campaigns) != 1 || out.Campaigns[0].ID != camp.ID {
		t.Errorf("campaigns: %+v", out)
	}

	res, err = cs.CallTool(ctx, &sdk.CallToolParams{Name: "get_job", Arguments: map[string]any{"job_id": "nope"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Error("unknown job is not an error")
	}
}

func TestCleanErrorHidesAddressesWithoutPII(t *testing.T) {
	msg := "550 5.1.1 <john.doe@example.com>: user unknown"
	if got := cleanError(msg, false); strings.Contains(got, "john.doe") || !strings.Contains(got, "<address>") {
		t.Errorf("without pii: %q", got)
	}
	if got := cleanError(msg, true); got != msg {
		t.Errorf("with pii: %q", got)
	}
	if got := cleanError(strings.Repeat("x", 1000), true); len([]rune(got)) != maxErrorLen+1 {
		t.Errorf("long error not cut: %d", len([]rune(got)))
	}
}

func TestToolNamesFollowPermissions(t *testing.T) {
	s := &Server{}
	if got := s.ToolNames(nil); len(got) != 0 {
		t.Errorf("no permissions: %v", got)
	}
	if got := s.ToolNames([]string{models.MCPPermRead}); len(got) != 16 {
		t.Errorf("read: %v", got)
	}
	if got := s.ToolNames([]string{models.MCPPermRead, models.MCPPermInfra}); !slices.Contains(got, "get_queue") || !slices.Contains(got, "list_dlq") || len(got) != 18 {
		t.Errorf("read+infra: %v", got)
	}
	want := []string{"list_campaigns", "get_campaign", "list_jobs", "get_job", "list_templates", "get_template", "list_domains", "check_domain_dns", "list_recipient_lists", "list_sends", "get_send", "get_send_stats", "create_template", "update_template", "preview_template",
		"get_template_sections", "list_blocks", "get_block", "list_media", "update_template_section", "set_template_sections", "create_block", "update_block", "upload_media", "create_upload_link", "create_builder_template", "restore_template_version"}
	got := s.ToolNames([]string{models.MCPPermRead, models.MCPPermTemplates})
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("read+templates: %v", got)
	}
}

func TestToolNamesRecipientsGroup(t *testing.T) {
	s := &Server{}
	want := []string{"create_recipient_list", "add_recipients", "import_recipients_csv", "update_recipient_list", "update_recipient"}
	got := s.ToolNames([]string{models.MCPPermRecip})
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("recipients: %v", got)
	}
}

func TestMCPRejectsBatchesAndHugeBodies(t *testing.T) {
	d, srv := setup(t)
	tok := issue(t, d)
	post := func(body string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok.Token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	batch := `[{"jsonrpc":"2.0","id":1,"method":"tools/list"},{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`
	if got := post(batch); got != http.StatusBadRequest {
		t.Errorf("batch: %d", got)
	}
	if got := post("  \n" + batch); got != http.StatusBadRequest {
		t.Errorf("batch with leading whitespace: %d", got)
	}
	if got := post(`{"x":"` + strings.Repeat("a", MaxBodyBytes) + `"}`); got != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized: %d", got)
	}
}
