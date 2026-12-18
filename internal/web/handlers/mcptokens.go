package handlers

import (
	"encoding/json"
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
	h.renderMCPTokens(w, r, "")
}

func (h *Handlers) renderMCPTokens(w http.ResponseWriter, r *http.Request, newToken string) {
	tokens, err := h.mcpTokens.ListByUser(middleware.GetUserID(r))
	if err != nil {
		h.logger.Error("failed to list MCP tokens", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load MCP tokens")
		return
	}
	role := models.UserRole(middleware.GetUserRole(r))
	now := time.Now()
	rows := make([]map[string]any, 0, len(tokens))
	for _, t := range tokens {
		status := "active"
		switch {
		case t.Revoked():
			status = "revoked"
		case t.Expired(now):
			status = "expired"
		}
		rows = append(rows, map[string]any{"Token": t, "Status": status})
	}
	data := map[string]any{
		"Title":       "MCP connection",
		"Active":      "mcptokens",
		"User":        h.getUserFromContext(r),
		"Tokens":      rows,
		"Permissions": models.MCPPermissionsForRole(role),
		"Lifetimes":   models.MCPTokenLifetimesDays,
		"NewToken":    newToken,
	}
	h.render(w, "mcp_tokens", data)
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
	h.renderMCPTokens(w, r, result.Token)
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
