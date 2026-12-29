package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

const maxMCPTokenNameLen = 100

// MCPTokensList shows the personal MCP tokens of the current user.
func (h *Handlers) MCPTokensList(w http.ResponseWriter, r *http.Request) {
	h.renderMCPTokens(w, r, "", false)
}

func (h *Handlers) renderMCPTokens(w http.ResponseWriter, r *http.Request, newToken string, limitHit bool) {
	tokens, err := h.mcpTokens.ListByUser(middleware.GetUserID(r))
	if err != nil {
		h.logger.Error("failed to list MCP tokens", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load MCP tokens")
		return
	}
	role := models.UserRole(middleware.GetUserRole(r))
	now := time.Now()
	rows := make([]map[string]any, 0, len(tokens))
	activeCount := 0
	for _, t := range tokens {
		status := mcpTokenStatus(t, now)
		if status == "active" {
			activeCount++
		}
		rows = append(rows, map[string]any{"Token": t, "Status": status})
	}
	data := map[string]any{
		"Title":       "MCP connection",
		"Active":      "mcptokens",
		"User":        h.getUserFromContext(r),
		"Sections":    models.MCPPermissionSectionsForRole(role),
		"Lifetimes":   models.MCPTokenLifetimesDays,
		"NewToken":    newToken,
		"ActiveCount": activeCount,
		"MaxTokens":   models.MaxActiveMCPTokensPerUser,
		"LimitHit":    limitHit,
	}
	data["Tokens"] = listPage(r, data, rows)
	h.render(w, r, "mcp_tokens", data)
}

func mcpTokenStatus(t *models.MCPToken, now time.Time) string {
	switch {
	case t.Revoked():
		return "revoked"
	case t.Expired(now):
		return "expired"
	}
	return "active"
}

// MCPTokenCreate issues a token to the current user. The raw token is shown once,
// in the response of this request.
func (h *Handlers) MCPTokenCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}
	userID := middleware.GetUserID(r)
	role := models.UserRole(middleware.GetUserRole(r))

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" || len([]rune(name)) > maxMCPTokenNameLen {
		h.error(w, r, http.StatusBadRequest, "Name is required (up to 100 characters)")
		return
	}
	days, err := strconv.Atoi(r.FormValue("expires_in_days"))
	if err != nil || !slices.Contains(models.MCPTokenLifetimesDays, days) {
		h.error(w, r, http.StatusBadRequest, "Choose a lifetime: 7, 30 or 90 days, or no expiry")
		return
	}

	// The form is not trusted: every group must exist and be allowed to the role.
	perms := r.Form["permissions"]
	if _, err := models.NormalizeMCPPermissions(perms); err != nil {
		h.error(w, r, http.StatusBadRequest, err.Error())
		return
	}
	for _, p := range perms {
		if !models.MCPPermissionAllowedForRole(p, role) {
			h.error(w, r, http.StatusForbidden, "Permission not allowed for your role: "+p)
			return
		}
	}

	var expiresAt *time.Time
	if days > 0 {
		t := time.Now().AddDate(0, 0, days)
		expiresAt = &t
	}
	result, err := h.mcpTokens.Create(repository.MCPTokenCreateOptions{
		UserID: userID, Name: name, Permissions: perms, ExpiresAt: expiresAt,
	})
	if errors.Is(err, repository.ErrMCPTokenLimit) {
		// Re-show the form with a message instead of the bare error page.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		h.renderMCPTokens(w, r, "", true)
		return
	}
	if err != nil {
		h.logger.Error("failed to create MCP token", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to create MCP token")
		return
	}

	details, _ := json.Marshal(map[string]any{
		"name": name, "prefix": result.Prefix, "permissions": result.Permissions, "expires_at": result.ExpiresAt,
	})
	h.settings.LogAction(r, userID, middleware.GetUserEmail(r), "create", "mcp_token", result.ID, string(details))

	// Rendered here, not redirected: the token must not get into a URL or history.
	w.Header().Set("Cache-Control", "no-store")
	h.renderMCPTokens(w, r, result.Token, false)
}

// MCPTokenRevoke revokes a token of the current user. Other users' tokens are not found.
func (h *Handlers) MCPTokenRevoke(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	userID := middleware.GetUserID(r)
	ok, err := h.mcpTokens.Revoke(id, userID)
	if err != nil {
		h.logger.Error("failed to revoke MCP token", "id", id, "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to revoke MCP token")
		return
	}
	if !ok {
		h.error(w, r, http.StatusNotFound, "Token not found")
		return
	}
	h.settings.LogAction(r, userID, middleware.GetUserEmail(r), "revoke", "mcp_token", id, "")
	http.Redirect(w, r, "/account/mcp-tokens", http.StatusSeeOther)
}

// MCPTokensAdmin lists the MCP tokens of all users (admin only).
func (h *Handlers) MCPTokensAdmin(w http.ResponseWriter, r *http.Request) {
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	showRevoked := r.URL.Query().Get("revoked") == "1"
	tokens, err := h.mcpTokens.ListAll(search, showRevoked)
	if err != nil {
		h.logger.Error("failed to list all MCP tokens", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load MCP tokens")
		return
	}
	now := time.Now()
	rows := make([]map[string]any, 0, len(tokens))
	for _, t := range tokens {
		rows = append(rows, map[string]any{"Token": t, "Status": mcpTokenStatus(&t.MCPToken, now)})
	}
	data := map[string]any{
		"Title":       "MCP tokens",
		"Active":      "mcptokens_admin",
		"User":        h.getUserFromContext(r),
		"Search":      search,
		"ShowRevoked": showRevoked,
	}
	data["Tokens"] = listPage(r, data, rows)
	h.render(w, r, "mcp_tokens_admin", data)
}

// MCPTokenRevokeAdmin revokes a token of any user (admin only) and audits whose it was.
func (h *Handlers) MCPTokenRevokeAdmin(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	t, err := h.mcpTokens.GetByID(id)
	if err != nil {
		h.logger.Error("failed to load MCP token", "id", id, "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to revoke MCP token")
		return
	}
	if t == nil {
		h.error(w, r, http.StatusNotFound, "Token not found")
		return
	}
	ok, err := h.mcpTokens.RevokeAny(id)
	if err != nil {
		h.logger.Error("failed to revoke MCP token", "id", id, "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to revoke MCP token")
		return
	}
	if ok {
		ownerEmail := ""
		if owner, _ := h.settings.GetUserByID(t.UserID); owner != nil {
			ownerEmail = owner.Email
		}
		details, _ := json.Marshal(map[string]any{
			"revoked_by_admin": true, "owner_id": t.UserID, "owner_email": ownerEmail,
			"name": t.Name, "prefix": t.Prefix,
		})
		h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r), "revoke", "mcp_token", id, string(details))
	}
	http.Redirect(w, r, "/settings/mcp-tokens", http.StatusSeeOther)
}
