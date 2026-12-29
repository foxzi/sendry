package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/audit"
	"github.com/foxzi/sendry/internal/web/localtime"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// APIKeysList shows the API keys management page
func (h *Handlers) APIKeysList(w http.ResponseWriter, r *http.Request) {
	search := r.URL.Query().Get("search")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	limit := 20
	offset := (page - 1) * limit

	filter := models.APIKeyFilter{
		Search: search,
		Limit:  limit,
		Offset: offset,
	}

	keys, total, err := h.apiKeys.List(filter)
	if err != nil {
		h.logger.Error("failed to list API keys", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load API keys")
		return
	}

	totalPages := (total + limit - 1) / limit

	// Check for newly created key in query params
	newKey := r.URL.Query().Get("new_key")

	// Get available domains for selection
	domains, _ := h.domains.List(models.DomainFilter{})

	data := map[string]any{
		"Title":       "API Keys",
		"Active":      "apikeys",
		"User":        h.getUserFromContext(r),
		"APIKeys":     keys,
		"Total":       total,
		"Page":        page,
		"TotalPages":  totalPages,
		"Search":      search,
		"NewKey":      newKey,
		"Domains":     domains,
		"Permissions": models.APIKeyPermissions,
	}

	h.render(w, r, "apikeys_list", data)
}

// APIKeyCreate creates a new API key
func (h *Handlers) APIKeyCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	name := r.FormValue("name")
	if name == "" {
		h.error(w, r, http.StatusBadRequest, "Name is required")
		return
	}

	// Parse expiration
	var expiresAt *time.Time
	if exp := r.FormValue("expires_at"); exp != "" {
		t, err := time.ParseInLocation("2006-01-02", exp, localtime.OrUTC(r))
		if err == nil {
			t = t.UTC()
			expiresAt = &t
		}
	}

	// Parse rate limits
	rateLimitMinute, _ := strconv.Atoi(r.FormValue("rate_limit_minute"))
	rateLimitHour, _ := strconv.Atoi(r.FormValue("rate_limit_hour"))

	// Parse allowed domains (multi-value form field)
	var allowedDomains []string
	if domains := r.Form["allowed_domains"]; len(domains) > 0 {
		for _, d := range domains {
			d = strings.TrimSpace(d)
			if d != "" {
				allowedDomains = append(allowedDomains, d)
			}
		}
	}

	permissions, ok := h.apiKeyPermissionsFromForm(w, r)
	if !ok {
		return
	}

	user := h.getUserFromContext(r)
	opts := repository.APIKeyCreateOptions{
		Name:            name,
		CreatedBy:       user["Email"].(string),
		Permissions:     permissions,
		AllowedDomains:  allowedDomains,
		ExpiresAt:       expiresAt,
		RateLimitMinute: rateLimitMinute,
		RateLimitHour:   rateLimitHour,
	}

	result, err := h.apiKeys.Create(opts)
	if err != nil {
		h.logger.Error("failed to create API key", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to create API key")
		return
	}

	h.logger.Info("API key created", "id", result.ID, "name", name, "user", user["Email"].(string))

	details := map[string]any{"name": name, "permissions": permissions}
	if len(allowedDomains) > 0 {
		details["allowed_domains"] = allowedDomains
	}
	if expiresAt != nil {
		details["expires_at"] = expiresAt.Format("2006-01-02")
	}
	if rateLimitMinute > 0 {
		details["rate_limit_minute"] = rateLimitMinute
	}
	if rateLimitHour > 0 {
		details["rate_limit_hour"] = rateLimitHour
	}
	h.logAudit(r, "create", "api_key", result.ID, details)

	// Redirect with the new key shown (only time it's visible)
	http.Redirect(w, r, "/settings/api-keys?new_key="+result.Key, http.StatusSeeOther)
}

// APIKeyDelete deletes an API key
func (h *Handlers) APIKeyDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		h.error(w, r, http.StatusBadRequest, "API key ID is required")
		return
	}

	old := h.apiKeyForAudit(id)
	if err := h.apiKeys.Delete(id); err != nil {
		h.logger.Error("failed to delete API key", "id", id, "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to delete API key")
		return
	}

	user := h.getUserFromContext(r)
	h.logger.Info("API key deleted", "id", id, "user", user["Email"].(string))

	h.logAudit(r, "delete", "api_key", id, map[string]any{"name": old.Name})

	http.Redirect(w, r, "/settings/api-keys", http.StatusSeeOther)
}

// APIKeyToggle toggles the active status of an API key
func (h *Handlers) APIKeyToggle(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		h.error(w, r, http.StatusBadRequest, "API key ID is required")
		return
	}

	newActive, err := h.apiKeys.ToggleActive(id)
	if err != nil {
		h.logger.Error("failed to toggle API key", "id", id, "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to toggle API key")
		return
	}

	user := h.getUserFromContext(r)
	action := "deactivated"
	if newActive {
		action = "activated"
	}
	h.logger.Info("API key "+action, "id", id, "user", user["Email"].(string))

	h.logAudit(r, "update", "api_key", id, map[string]any{
		"name": h.apiKeyForAudit(id).Name, "changes": audit.Changes{"active": {Old: !newActive, New: newActive}},
	})

	http.Redirect(w, r, "/settings/api-keys", http.StatusSeeOther)
}

// APIKeyEdit updates an API key
func (h *Handlers) APIKeyEdit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		h.error(w, r, http.StatusBadRequest, "API key ID is required")
		return
	}

	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	name := r.FormValue("name")
	if name == "" {
		h.error(w, r, http.StatusBadRequest, "Name is required")
		return
	}

	// Parse rate limits
	rateLimitMinute, _ := strconv.Atoi(r.FormValue("rate_limit_minute"))
	rateLimitHour, _ := strconv.Atoi(r.FormValue("rate_limit_hour"))

	// Parse allowed domains (multi-value form field)
	var allowedDomains []string
	if domains := r.Form["allowed_domains"]; len(domains) > 0 {
		for _, d := range domains {
			d = strings.TrimSpace(d)
			if d != "" {
				allowedDomains = append(allowedDomains, d)
			}
		}
	}

	permissions, ok := h.apiKeyPermissionsFromForm(w, r)
	if !ok {
		return
	}

	old := h.apiKeyForAudit(id)
	if err := h.apiKeys.Update(id, name, permissions, allowedDomains, rateLimitMinute, rateLimitHour); err != nil {
		h.logger.Error("failed to update API key", "id", id, "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to update API key")
		return
	}

	user := h.getUserFromContext(r)
	h.logger.Info("API key updated", "id", id, "user", user["Email"].(string))

	h.logAudit(r, "update", "api_key", id, map[string]any{"name": name, "changes": audit.APIKey(old, h.apiKeyForAudit(id))})

	http.Redirect(w, r, "/settings/api-keys", http.StatusSeeOther)
}

// apiKeyForAudit loads a key to describe it in the audit log. A failure must
// not stop the action itself, so it gives an empty key.
func (h *Handlers) apiKeyForAudit(id string) *models.APIKey {
	k, err := h.apiKeys.GetByID(id)
	if err != nil {
		h.logger.Error("failed to load API key for the audit log", "id", id, "error", err)
	}
	if k == nil {
		return &models.APIKey{}
	}
	return k
}

// apiKeyPermissionsFromForm reads the permission checkboxes. A key without
// any permission, or with an unknown one, is rejected with 400.
func (h *Handlers) apiKeyPermissionsFromForm(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	perms := r.Form["permissions"]
	for _, p := range perms {
		if !models.ValidAPIKeyPermission(p) {
			h.error(w, r, http.StatusBadRequest, "Unknown permission: "+p)
			return nil, false
		}
	}
	if len(perms) == 0 {
		h.error(w, r, http.StatusBadRequest, "Select at least one permission")
		return nil, false
	}
	return perms, true
}
