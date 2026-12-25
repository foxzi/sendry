package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
)

func addHandlerTestUser(t *testing.T, h *Handlers, id, role string) {
	t.Helper()
	if _, err := h.db.Exec(`INSERT INTO users (id, email, name, role, password_hash) VALUES (?, ?, '', ?, 'x')`, id, id+"@example.com", role); err != nil {
		t.Fatal(err)
	}
}

func mcpRequest(method, path string, form url.Values, userID, role string, pathValues ...string) *http.Request {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	for i := 0; i+1 < len(pathValues); i += 2 {
		req.SetPathValue(pathValues[i], pathValues[i+1])
	}
	return req.WithContext(middleware.WithUser(req.Context(), userID, userID+"@example.com", role))
}

func createMCPToken(h *Handlers, userID, role string, form url.Values) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.MCPTokenCreate(w, mcpRequest(http.MethodPost, "/account/mcp-tokens", form, userID, role))
	return w
}

func TestMCPTokenCreate_ShownOnceAndStoredHashed(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	addHandlerTestUser(t, h, "u1", "user")

	w := createMCPToken(h, "u1", "user", url.Values{"name": {"laptop"}, "expires_in_days": {"30"}, "permissions": {"templates", "pii"}})
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	i := strings.Index(body, "smcp_")
	if i < 0 {
		t.Fatal("raw token is not on the page after creation")
	}
	raw := body[i : i+5+64]

	var stored string
	d.QueryRow(`SELECT token_hash FROM mcp_tokens WHERE user_id = 'u1'`).Scan(&stored)
	if stored == "" || stored == raw {
		t.Errorf("stored value: %q", stored)
	}
	// the list page shows the prefix only
	w = httptest.NewRecorder()
	h.MCPTokensList(w, mcpRequest(http.MethodGet, "/account/mcp-tokens", nil, "u1", "user"))
	if strings.Contains(w.Body.String(), raw) || !strings.Contains(w.Body.String(), raw[:13]) {
		t.Error("list page must show the prefix and not the token")
	}
	// audit log
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'mcp_token' AND action = 'create'`).Scan(&n)
	if n != 1 {
		t.Errorf("audit entries: %d", n)
	}
	auth, err := h.mcpTokens.Authenticate(raw)
	if err != nil || !slices.Equal(auth.Permissions, []string{"read", "templates", "pii"}) {
		t.Errorf("auth: %v %v", auth, err)
	}
}

func TestMCPTokenCreate_Validation(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	addHandlerTestUser(t, h, "u1", "user")
	for name, form := range map[string]url.Values{
		"no name":      {"expires_in_days": {"7"}},
		"no expiry":    {"name": {"x"}},
		"bad expiry":   {"name": {"x"}, "expires_in_days": {"365"}},
		"unknown perm": {"name": {"x"}, "expires_in_days": {"7"}, "permissions": {"delete_everything"}},
		"old key":      {"name": {"x"}, "expires_in_days": {"7"}, "permissions": {"delete"}},
	} {
		if w := createMCPToken(h, "u1", "user", form); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM mcp_tokens`).Scan(&n)
	if n != 0 {
		t.Errorf("tokens saved: %d", n)
	}
}

// The role mapping is checked on the server, whatever the form says.
func TestMCPTokenCreate_RejectsGroupNotAllowedForRole(t *testing.T) {
	old := models.MCPPermissions
	t.Cleanup(func() { models.MCPPermissions = old })
	models.MCPPermissions = slices.Clone(old)
	for i := range models.MCPPermissions {
		if models.MCPPermissions[i].Key == models.MCPPermJobs {
			models.MCPPermissions[i].MinRole = models.RoleAdmin
		}
	}
	h, d := newCampaignTestHandlers(t, "")
	addHandlerTestUser(t, h, "u1", "user")
	addHandlerTestUser(t, h, "a1", "admin")

	form := url.Values{"name": {"x"}, "expires_in_days": {"7"}, "permissions": {"templates", "jobs"}}
	if w := createMCPToken(h, "u1", "user", form); w.Code != http.StatusForbidden {
		t.Errorf("user with admin-only group: %d", w.Code)
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM mcp_tokens`).Scan(&n)
	if n != 0 {
		t.Errorf("token saved: %d", n)
	}
	if w := createMCPToken(h, "a1", "admin", form); w.Code != http.StatusOK {
		t.Errorf("admin: %d", w.Code)
	}

	// the form of a user does not offer the group either
	w := httptest.NewRecorder()
	h.MCPTokensList(w, mcpRequest(http.MethodGet, "/account/mcp-tokens", nil, "u1", "user"))
	if strings.Contains(w.Body.String(), `value="jobs"`) || !strings.Contains(w.Body.String(), `value="templates"`) {
		t.Error("form offers the wrong groups to a user")
	}
	w = httptest.NewRecorder()
	h.MCPTokensList(w, mcpRequest(http.MethodGet, "/account/mcp-tokens", nil, "a1", "admin"))
	if !strings.Contains(w.Body.String(), `value="jobs"`) {
		t.Error("form does not offer the group to an admin")
	}
}

func TestMCPTokens_PersonalListAndRevoke(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addHandlerTestUser(t, h, "u1", "user")
	addHandlerTestUser(t, h, "u2", "user")
	createMCPToken(h, "u1", "user", url.Values{"name": {"alpha-token"}, "expires_in_days": {"7"}})
	createMCPToken(h, "u2", "user", url.Values{"name": {"beta-token"}, "expires_in_days": {"7"}})
	t2, _ := h.mcpTokens.ListByUser("u2")

	w := httptest.NewRecorder()
	h.MCPTokensList(w, mcpRequest(http.MethodGet, "/account/mcp-tokens", nil, "u1", "user"))
	if !strings.Contains(w.Body.String(), "alpha-token") || strings.Contains(w.Body.String(), "beta-token") {
		t.Error("a user must see only their own tokens")
	}

	// u1 cannot revoke the token of u2
	w = httptest.NewRecorder()
	h.MCPTokenRevoke(w, mcpRequest(http.MethodPost, "/", url.Values{}, "u1", "user", "id", t2[0].ID))
	if w.Code != http.StatusNotFound {
		t.Errorf("foreign revoke: %d", w.Code)
	}
	if got, _ := h.mcpTokens.GetByID(t2[0].ID); got.Revoked() {
		t.Error("foreign token was revoked")
	}
	// the owner can; it is audited
	w = httptest.NewRecorder()
	h.MCPTokenRevoke(w, mcpRequest(http.MethodPost, "/", url.Values{}, "u2", "user", "id", t2[0].ID))
	if w.Code != http.StatusSeeOther {
		t.Errorf("revoke: %d", w.Code)
	}
	if got, _ := h.mcpTokens.GetByID(t2[0].ID); !got.Revoked() {
		t.Error("token not revoked")
	}
	var n int
	h.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'mcp_token' AND action = 'revoke'`).Scan(&n)
	if n != 1 {
		t.Errorf("audit entries: %d", n)
	}
}

func TestMCPPermissionsMapping(t *testing.T) {
	for _, role := range []models.UserRole{models.RoleUser, models.RoleAdmin} {
		if !models.MCPPermissionAllowedForRole("read", role) {
			t.Errorf("read must be allowed to %s", role)
		}
	}
	if models.MCPPermissionAllowedForRole("read", "nobody") || models.MCPPermissionAllowedForRole("nope", models.RoleAdmin) {
		t.Error("unknown role or group must be refused")
	}
}

func TestMCPTokenCreate_NoExpiry(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	addHandlerTestUser(t, h, "u1", "user")

	w := createMCPToken(h, "u1", "user", url.Values{"name": {"server"}, "expires_in_days": {"0"}})
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM mcp_tokens WHERE user_id = 'u1' AND expires_at IS NULL`).Scan(&n)
	if n != 1 {
		t.Errorf("tokens without expiry: %d", n)
	}
}

func adminMCPRequest(method, path string, userID, role string, pathValues ...string) *http.Request {
	return mcpRequest(method, path, nil, userID, role, pathValues...)
}

func TestMCPTokensAdmin_ForbiddenForUser(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addHandlerTestUser(t, h, "u1", "user")
	createMCPToken(h, "u1", "user", url.Values{"name": {"mine"}, "expires_in_days": {"7"}})
	tok, _ := h.mcpTokens.ListByUser("u1")

	guard := middleware.AdminOnly(h.Forbidden)
	for name, hf := range map[string]http.HandlerFunc{"list": h.MCPTokensAdmin, "revoke": h.MCPTokenRevokeAdmin} {
		w := httptest.NewRecorder()
		guard(hf).ServeHTTP(w, adminMCPRequest(http.MethodPost, "/settings/mcp-tokens", "u1", "user", "id", tok[0].ID))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if got, _ := h.mcpTokens.GetByID(tok[0].ID); got.Revoked() {
		t.Error("token revoked by a non-admin")
	}
}

func TestMCPTokensAdmin_ListAndRevoke(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	addHandlerTestUser(t, h, "u1", "user")
	addHandlerTestUser(t, h, "a1", "admin")
	createMCPToken(h, "u1", "user", url.Values{"name": {"alpha-token"}, "expires_in_days": {"7"}})
	tok, _ := h.mcpTokens.ListByUser("u1")

	w := httptest.NewRecorder()
	h.MCPTokensAdmin(w, adminMCPRequest(http.MethodGet, "/settings/mcp-tokens", "a1", "admin"))
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "alpha-token") || !strings.Contains(body, "u1@example.com") {
		t.Fatalf("admin must see the token and its owner: %d", w.Code)
	}
	if strings.Contains(body, tok[0].Hash) {
		t.Error("hash leaked")
	}

	w = httptest.NewRecorder()
	h.MCPTokenRevokeAdmin(w, adminMCPRequest(http.MethodPost, "/", "a1", "admin", "id", tok[0].ID))
	if w.Code != http.StatusSeeOther {
		t.Fatalf("revoke: %d", w.Code)
	}
	if got, _ := h.mcpTokens.GetByID(tok[0].ID); !got.Revoked() {
		t.Error("token not revoked")
	}
	var details, actor string
	d.QueryRow(`SELECT details, user_id FROM audit_log WHERE entity_type = 'mcp_token' AND action = 'revoke'`).Scan(&details, &actor)
	if actor != "a1" || !strings.Contains(details, "revoked_by_admin") || !strings.Contains(details, "u1@example.com") {
		t.Errorf("audit: %q %q", actor, details)
	}

	w = httptest.NewRecorder()
	h.MCPTokenRevokeAdmin(w, adminMCPRequest(http.MethodPost, "/", "a1", "admin", "id", "nope"))
	if w.Code != http.StatusNotFound {
		t.Errorf("unknown token: %d", w.Code)
	}
}

func TestMCPTokenCreate_LimitRefused(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	addHandlerTestUser(t, h, "u1", "user")
	form := url.Values{"name": {"x"}, "expires_in_days": {"7"}}
	for i := 0; i < models.MaxActiveMCPTokensPerUser; i++ {
		if w := createMCPToken(h, "u1", "user", form); w.Code != http.StatusOK {
			t.Fatalf("token %d: %d", i, w.Code)
		}
	}
	w := createMCPToken(h, "u1", "user", form)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "mcp.limit_reached") {
		t.Errorf("11th token: %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "smcp_") && strings.Contains(w.Body.String(), `id="mcp-new-token"`) {
		t.Error("a token was shown")
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM mcp_tokens`).Scan(&n)
	if n != models.MaxActiveMCPTokensPerUser {
		t.Errorf("tokens: %d", n)
	}
}

// Every group is offered on the form exactly once: a group without a section
// would silently disappear from it.
func TestMCPPermissionSectionsCoverAllGroups(t *testing.T) {
	seen := map[string]int{}
	for _, sec := range models.MCPPermissionSectionsForRole(models.RoleAdmin) {
		for _, p := range sec.Permissions {
			seen[p.Key]++
		}
	}
	for _, p := range models.MCPPermissions {
		if seen[p.Key] != 1 {
			t.Errorf("%s is shown %d times", p.Key, seen[p.Key])
		}
	}
	if got, _ := models.NormalizeMCPPermissions([]string{"send_test_any"}); !slices.Equal(got, []string{"read", "test_email", "send_test_any"}) {
		t.Errorf("send_test_any must bring test_email: %v", got)
	}
}
