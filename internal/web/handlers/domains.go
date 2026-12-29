package handlers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/dnscheck"
	"github.com/foxzi/sendry/internal/web/audit"
	"github.com/foxzi/sendry/internal/web/dnsprovider"
	"github.com/foxzi/sendry/internal/web/dnssync"
	"github.com/foxzi/sendry/internal/web/domainops"
	"github.com/foxzi/sendry/internal/web/drift"
	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// panelLink tells how a domain found on an MTA relates to the panel's own
// domain list. ID is empty when the domain exists only on the server (its
// config file or a direct API call). Status is the panel's deployment of the
// domain to that server, one of the state* constants; Diff lists what differs
// from the panel when Status is stateDiffers.
type panelLink struct {
	ID     string
	Status string
	Diff   []string
}

// panelLinkFor compares a domain as the server reports it with the panel's.
func (h *Handlers) panelLinkFor(sd *sendry.Domain, serverName string) panelLink {
	d, err := h.domains.GetByDomain(sd.Domain)
	if err != nil {
		h.logger.Error("failed to look up panel domain", "error", err, "domain", sd.Domain)
		return panelLink{}
	}
	if d == nil {
		return panelLink{}
	}
	link := panelLink{ID: d.ID, Status: stateNotDeployed}
	snap := map[string]serverDomainsEntry{serverName: newServerDomainsEntry([]*sendry.Domain{sd}, nil)}
	if st, ok := h.deploymentStates(d, snap)[serverName]; ok {
		link.Status = st.Status
		link.Diff = st.Diff
	}
	return link
}

// DomainsList shows domains for a server
func (h *Handlers) DomainsList(w http.ResponseWriter, r *http.Request) {
	serverName := r.PathValue("server")

	client, err := h.sendry.GetClient(serverName)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}

	domains, err := client.ListDomains(r.Context())
	if err != nil {
		h.logger.Error("failed to list domains", "error", err, "server", serverName)
		h.error(w, r, http.StatusInternalServerError, "Failed to load domains")
		return
	}

	// Get DKIM keys for linking
	dkimKeys, _ := h.dkim.List()

	h.serverDomainsCache.store(serverName, domains.Domains)

	data := map[string]any{
		"Title":      fmt.Sprintf("%s - Domains", serverName),
		"Active":     "servers",
		"User":       h.getUserFromContext(r),
		"ServerName": serverName,
		"DKIMKeys":   dkimKeys,
	}
	// The server returns domains in no fixed order, pages need one
	list := slices.Clone(domains.Domains)
	slices.SortFunc(list, func(a, b *sendry.Domain) int { return strings.Compare(a.Domain, b.Domain) })
	list = listPage(r, data, list)
	panel := make(map[string]panelLink, len(list))
	for _, d := range list {
		panel[d.Domain] = h.panelLinkFor(d, serverName)
	}
	data["Domains"] = list
	data["Panel"] = panel

	h.render(w, r, "domains_list", data)
}

// DomainsNew shows new domain form
func (h *Handlers) DomainsNew(w http.ResponseWriter, r *http.Request) {
	serverName := r.PathValue("server")

	// Get DKIM keys for selection
	dkimKeys, _ := h.dkim.List()

	data := map[string]any{
		"Title":      "New Domain",
		"Active":     "servers",
		"User":       h.getUserFromContext(r),
		"ServerName": serverName,
		"DKIMKeys":   dkimKeys,
		"Modes":      []string{"production", "sandbox", "redirect", "bcc"},
	}

	h.render(w, r, "domain_new", data)
}

// DomainsCreate creates a new domain
func (h *Handlers) DomainsCreate(w http.ResponseWriter, r *http.Request) {
	serverName := r.PathValue("server")

	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	client, err := h.sendry.GetClient(serverName)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}

	domain := strings.TrimSpace(r.FormValue("domain"))
	if domain == "" {
		h.error(w, r, http.StatusBadRequest, "Domain name is required")
		return
	}

	req := &sendry.DomainCreateRequest{
		Domain:      domain,
		Mode:        r.FormValue("mode"),
		DefaultFrom: r.FormValue("default_from"),
	}

	// Parse DKIM settings
	if r.FormValue("dkim_enabled") == "on" {
		selector := r.FormValue("dkim_selector")
		if selector == "" {
			selector = "mail"
		}
		req.DKIM = &sendry.DKIMConfig{
			Enabled:  true,
			Selector: selector,
		}

		// Deploy DKIM key if selected
		dkimKeyID := r.FormValue("dkim_key_id")
		if dkimKeyID != "" {
			key, err := h.dkim.GetByID(dkimKeyID)
			if err == nil && key != nil && key.Domain == domain {
				_, err := client.UploadDKIM(r.Context(), key.Domain, key.Selector, key.PrivateKey)
				if err != nil {
					h.logger.Error("failed to deploy DKIM key", "error", err)
				} else {
					h.dkim.CreateDeployment(key.ID, serverName, "deployed", "")
				}
			}
		}
	}

	// Parse rate limits
	msgsPerHour, _ := strconv.Atoi(r.FormValue("rate_limit_hour"))
	msgsPerDay, _ := strconv.Atoi(r.FormValue("rate_limit_day"))
	recipientsPerMsg, _ := strconv.Atoi(r.FormValue("rate_limit_recipients"))
	if msgsPerHour > 0 || msgsPerDay > 0 || recipientsPerMsg > 0 {
		req.RateLimit = &sendry.RateLimitCfg{
			MessagesPerHour:      msgsPerHour,
			MessagesPerDay:       msgsPerDay,
			RecipientsPerMessage: recipientsPerMsg,
		}
	}

	// Parse redirect/bcc addresses
	if req.Mode == "redirect" {
		redirectTo := strings.TrimSpace(r.FormValue("redirect_to"))
		if redirectTo != "" {
			req.RedirectTo = strings.Split(redirectTo, "\n")
			for i := range req.RedirectTo {
				req.RedirectTo[i] = strings.TrimSpace(req.RedirectTo[i])
			}
		}
	}
	if req.Mode == "bcc" {
		bccTo := strings.TrimSpace(r.FormValue("bcc_to"))
		if bccTo != "" {
			req.BCCTo = strings.Split(bccTo, "\n")
			for i := range req.BCCTo {
				req.BCCTo[i] = strings.TrimSpace(req.BCCTo[i])
			}
		}
	}

	_, err = client.CreateDomain(r.Context(), req)
	if err != nil {
		h.logger.Error("failed to create domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, fmt.Sprintf("Failed to create domain: %v", err))
		return
	}

	details := map[string]any{"name": domain, "server": serverName}
	details["changes"] = audit.Domain(&models.Domain{}, domainFromServer(&sendry.Domain{
		Domain: domain, Mode: req.Mode, DefaultFrom: req.DefaultFrom, DKIM: req.DKIM, RateLimit: req.RateLimit, RedirectTo: req.RedirectTo, BCCTo: req.BCCTo,
	}))
	h.logAudit(r, "create", "domain", domain, details)
	h.serverDomainsCache.invalidate(serverName)
	http.Redirect(w, r, "/servers/"+serverName+"/domains", http.StatusSeeOther)
}

// DomainsView shows domain details
func (h *Handlers) DomainsView(w http.ResponseWriter, r *http.Request) {
	serverName := r.PathValue("server")
	domainName := r.PathValue("domain")

	client, err := h.sendry.GetClient(serverName)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}

	domain, err := client.GetDomain(r.Context(), domainName)
	if err != nil {
		h.logger.Error("failed to get domain", "error", err)
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	// Get DKIM keys
	dkimKeys, _ := h.dkim.List()

	data := map[string]any{
		"Title":      fmt.Sprintf("%s on %s", domainName, serverName),
		"Active":     "servers",
		"User":       h.getUserFromContext(r),
		"ServerName": serverName,
		"Domain":     domain,
		"Panel":      h.panelLinkFor(domain, serverName),
		"DKIMKeys":   dkimKeys,
		"Modes":      []string{"production", "sandbox", "redirect", "bcc"},
	}

	h.render(w, r, "domain_view", data)
}

// DomainsEdit shows domain edit form
func (h *Handlers) DomainsEdit(w http.ResponseWriter, r *http.Request) {
	serverName := r.PathValue("server")
	domainName := r.PathValue("domain")

	client, err := h.sendry.GetClient(serverName)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}

	domain, err := client.GetDomain(r.Context(), domainName)
	if err != nil {
		h.logger.Error("failed to get domain", "error", err)
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	// Get DKIM keys
	dkimKeys, _ := h.dkim.List()

	data := map[string]any{
		"Title":      fmt.Sprintf("Edit Domain: %s", domainName),
		"Active":     "servers",
		"User":       h.getUserFromContext(r),
		"ServerName": serverName,
		"Domain":     domain,
		"DKIMKeys":   dkimKeys,
		"Modes":      []string{"production", "sandbox", "redirect", "bcc"},
	}

	h.render(w, r, "domain_edit", data)
}

// DomainsUpdate updates a domain
func (h *Handlers) DomainsUpdate(w http.ResponseWriter, r *http.Request) {
	serverName := r.PathValue("server")
	domainName := r.PathValue("domain")

	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	client, err := h.sendry.GetClient(serverName)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}

	req := &sendry.DomainUpdateRequest{
		Mode:        r.FormValue("mode"),
		DefaultFrom: r.FormValue("default_from"),
	}

	// Parse DKIM settings
	if r.FormValue("dkim_enabled") == "on" {
		selector := r.FormValue("dkim_selector")
		if selector == "" {
			selector = "mail"
		}
		req.DKIM = &sendry.DKIMConfig{
			Enabled:  true,
			Selector: selector,
		}

		// Deploy DKIM key if selected
		dkimKeyID := r.FormValue("dkim_key_id")
		if dkimKeyID != "" {
			key, err := h.dkim.GetByID(dkimKeyID)
			if err == nil && key != nil && key.Domain == domainName {
				_, err := client.UploadDKIM(r.Context(), key.Domain, key.Selector, key.PrivateKey)
				if err != nil {
					h.logger.Error("failed to deploy DKIM key", "error", err)
				} else {
					h.dkim.CreateDeployment(key.ID, serverName, "deployed", "")
				}
			}
		}
	} else {
		req.DKIM = &sendry.DKIMConfig{Enabled: false}
	}

	// Parse rate limits
	msgsPerHour, _ := strconv.Atoi(r.FormValue("rate_limit_hour"))
	msgsPerDay, _ := strconv.Atoi(r.FormValue("rate_limit_day"))
	recipientsPerMsg, _ := strconv.Atoi(r.FormValue("rate_limit_recipients"))
	if msgsPerHour > 0 || msgsPerDay > 0 || recipientsPerMsg > 0 {
		req.RateLimit = &sendry.RateLimitCfg{
			MessagesPerHour:      msgsPerHour,
			MessagesPerDay:       msgsPerDay,
			RecipientsPerMessage: recipientsPerMsg,
		}
	}

	// Parse redirect/bcc addresses
	if req.Mode == "redirect" {
		redirectTo := strings.TrimSpace(r.FormValue("redirect_to"))
		if redirectTo != "" {
			req.RedirectTo = strings.Split(redirectTo, "\n")
			for i := range req.RedirectTo {
				req.RedirectTo[i] = strings.TrimSpace(req.RedirectTo[i])
			}
		}
	}
	if req.Mode == "bcc" {
		bccTo := strings.TrimSpace(r.FormValue("bcc_to"))
		if bccTo != "" {
			req.BCCTo = strings.Split(bccTo, "\n")
			for i := range req.BCCTo {
				req.BCCTo[i] = strings.TrimSpace(req.BCCTo[i])
			}
		}
	}

	details := map[string]any{"name": domainName, "server": serverName}
	if old, err := client.GetDomain(r.Context(), domainName); err != nil {
		h.logger.Warn("domain not read before the update, the audit log will not tell what changed", "domain", domainName, "server", serverName, "error", err)
	} else {
		details["changes"] = audit.Domain(domainFromServer(old), domainFromServer(&sendry.Domain{
			Domain: domainName, Mode: req.Mode, DefaultFrom: req.DefaultFrom, DKIM: req.DKIM, RateLimit: req.RateLimit, RedirectTo: req.RedirectTo, BCCTo: req.BCCTo,
		}))
	}
	_, err = client.UpdateDomain(r.Context(), domainName, req)
	if err != nil {
		h.logger.Error("failed to update domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, fmt.Sprintf("Failed to update domain: %v", err))
		return
	}

	h.logAudit(r, "update", "domain", domainName, details)
	h.serverDomainsCache.invalidate(serverName)
	http.Redirect(w, r, "/servers/"+serverName+"/domains/"+domainName, http.StatusSeeOther)
}

// DomainsDelete deletes a domain
func (h *Handlers) DomainsDelete(w http.ResponseWriter, r *http.Request) {
	serverName := r.PathValue("server")
	domainName := r.PathValue("domain")

	client, err := h.sendry.GetClient(serverName)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}

	err = client.DeleteDomain(r.Context(), domainName)
	if err != nil {
		h.logger.Error("failed to delete domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, fmt.Sprintf("Failed to delete domain: %v", err))
		return
	}

	h.logAudit(r, "delete", "domain", domainName, map[string]any{"name": domainName, "server": serverName})
	h.serverDomainsCache.invalidate(serverName)
	http.Redirect(w, r, "/servers/"+serverName+"/domains", http.StatusSeeOther)
}

// DomainsImport adds a domain that exists only on a server (its config file
// or a direct API call) to the panel, with the settings the server has, and
// records it as deployed there so the drift check starts from "in sync".
//
// The panel cannot read a DKIM private key back from a server. When the
// server signs the domain with a key the panel does not have (same domain
// and selector), the domain is imported with DKIM on but no key linked, and
// the card warns; deployDomainToServer refuses to deploy it until a key is
// linked, so a sync cannot strip DKIM from the server.
func (h *Handlers) DomainsImport(w http.ResponseWriter, r *http.Request) {
	serverName := r.PathValue("server")
	domainName := r.PathValue("domain")

	if existing, err := h.domains.GetByDomain(domainName); err != nil {
		h.logger.Error("failed to look up panel domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to import domain")
		return
	} else if existing != nil {
		http.Redirect(w, r, "/domains/"+existing.ID, http.StatusSeeOther)
		return
	}

	client, err := h.sendry.GetClient(serverName)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}
	sd, err := client.GetDomain(r.Context(), domainName)
	if err != nil {
		h.logger.Error("failed to get domain", "error", err, "server", serverName)
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	d := domainFromServer(sd)
	missingKey := false
	if d.DKIMEnabled {
		key, err := h.dkim.GetByDomainSelector(sd.Domain, sd.DKIM.Selector)
		if err != nil {
			h.logger.Error("failed to look up DKIM key", "error", err)
		}
		if key != nil {
			d.DKIMKeyID = key.ID
		} else {
			missingKey = true
		}
	}

	if err := h.domains.Create(d); err != nil {
		h.logger.Error("failed to create domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to import domain")
		return
	}
	if err := h.domains.CreateDeployment(d.ID, serverName, "deployed", d.ConfigHash(), ""); err != nil {
		h.logger.Error("failed to record deployment", "error", err)
	}
	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r),
		"import", "domain", d.ID, auditJSON(map[string]any{"name": d.Domain, "server": serverName}))

	target := "/domains/" + d.ID
	if missingKey {
		target += "?imported=nokey"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// ============================================================================
// Central Domain Management Handlers
// ============================================================================

// CentralDomainsList shows all locally stored domains
func (h *Handlers) CentralDomainsList(w http.ResponseWriter, r *http.Request) {
	domains, err := h.domains.List(models.DomainFilter{NewestFirst: true})
	if err != nil {
		h.logger.Error("failed to list domains", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load domains")
		return
	}

	data := map[string]any{
		"Title":   "Domains",
		"Active":  "domains",
		"User":    h.getUserFromContext(r),
		"Servers": h.getServersStatus(),
	}
	domains = listPage(r, data, domains)

	// Compare the domains of the page with what their servers report. Full domains are
	// needed for the settings comparison; one cached request per server.
	full := make([]*models.Domain, 0, len(domains))
	var servers []string
	for i := range domains {
		d, err := h.domains.GetByID(domains[i].ID)
		if err != nil || d == nil {
			continue
		}
		domains[i].Deployments = d.Deployments
		full = append(full, d)
		servers = append(servers, deployedServers(d)...)
	}
	snap := h.serverDomains(r.Context(), servers, false)
	known := make([]string, 0, len(h.cfg.Sendry.Servers))
	for _, srv := range h.cfg.Sendry.Servers {
		known = append(known, srv.Name)
	}
	drift := make(map[string]driftSummary, len(full))
	for _, d := range full {
		drift[d.ID] = summarizeStates(h.deploymentStates(d, snap), known...)
	}

	data["Domains"] = domains
	data["Drift"] = drift

	h.render(w, r, "central_domains_list", data)
}

// CentralDomainsNew shows the new domain form
func (h *Handlers) CentralDomainsNew(w http.ResponseWriter, r *http.Request) {
	dkimKeys, _ := h.dkim.List()

	data := map[string]any{
		"Title":    "New Domain",
		"Active":   "domains",
		"User":     h.getUserFromContext(r),
		"Servers":  h.getServersStatus(),
		"DKIMKeys": dkimKeys,
		"Domain":   &models.Domain{Mode: "production"},
	}

	h.render(w, r, "central_domain_new", data)
}

// signWithKey turns DKIM signing on with a key of the panel. The servers sign
// with the selector of the key, so the domain has it too. Without a key the
// domain keeps the selector it has, e.g. the one imported from a server.
func (h *Handlers) signWithKey(d *models.Domain, keyID string) error {
	d.DKIMEnabled, d.DKIMKeyID = true, ""
	if keyID != "" {
		key, err := h.dkim.GetByID(keyID)
		if err != nil {
			return fmt.Errorf("get DKIM key: %w", err)
		}
		if key == nil {
			return &domainFormError{"err.domain_key", "The selected DKIM key no longer exists. Go back and choose another one."}
		}
		d.DKIMKeyID, d.DKIMSelector = key.ID, key.Selector
	} else if d.DKIMSelector == "" {
		d.DKIMSelector = "mail"
	}
	return nil
}

// domainFormError is a mistake in the domain form: an i18n key and its English text.
type domainFormError struct{ key, message string }

func (e *domainFormError) Error() string { return e.message }

// readDomainForm puts the submitted settings into the domain. The browser
// checks most of them itself, a script posting the form does not.
func (h *Handlers) readDomainForm(r *http.Request, d *models.Domain) error {
	d.Mode = drift.ModeOrDefault(r.FormValue("mode"))
	if !slices.Contains([]string{"production", "sandbox", "redirect", "bcc"}, d.Mode) {
		return &domainFormError{"err.domain_mode", "Unknown domain mode."}
	}
	d.DefaultFrom = strings.TrimSpace(r.FormValue("default_from"))
	if d.DefaultFrom != "" && repository.ValidateEmail(d.DefaultFrom) != "" {
		return &domainFormError{"err.domain_default_from", "The default sender is not a valid email address."}
	}

	if r.FormValue("dkim_enabled") == "on" {
		if err := h.signWithKey(d, r.FormValue("dkim_key_id")); err != nil {
			return err
		}
	} else {
		d.DKIMEnabled, d.DKIMSelector, d.DKIMKeyID = false, "", ""
	}

	for field, to := range map[string]*int{"rate_limit_hour": &d.RateLimitHour, "rate_limit_day": &d.RateLimitDay, "rate_limit_recipients": &d.RateLimitRecipients} {
		*to = 0
		if v := strings.TrimSpace(r.FormValue(field)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return &domainFormError{"err.domain_limit", "A limit must be a whole number, 0 or more."}
			}
			*to = n
		}
	}

	d.RedirectTo, d.BCCTo = nil, nil
	var addresses []string
	switch d.Mode {
	case "redirect":
		d.RedirectTo = parseAddresses(r.FormValue("redirect_to"))
		addresses = d.RedirectTo
	case "bcc":
		d.BCCTo = parseAddresses(r.FormValue("bcc_to"))
		addresses = d.BCCTo
	default:
		return nil
	}
	if len(addresses) == 0 {
		return &domainFormError{"err.domain_no_addresses", "This mode needs at least one address to send emails to."}
	}
	for _, a := range addresses {
		if repository.ValidateEmail(a) != "" {
			return &domainFormError{"err.domain_addresses", "One of the addresses is not a valid email. Write one address per line."}
		}
	}
	return nil
}

// domainFormFailed answers a form that readDomainForm refused.
func (h *Handlers) domainFormFailed(w http.ResponseWriter, r *http.Request, err error) {
	var bad *domainFormError
	if errors.As(err, &bad) {
		h.errorKey(w, r, http.StatusBadRequest, bad.key, bad.message)
		return
	}
	h.logger.Error("failed to read domain form", "error", err)
	h.error(w, r, http.StatusInternalServerError, "Failed to save domain")
}

// CentralDomainsCreate creates a new domain locally
func (h *Handlers) CentralDomainsCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	domainName := strings.ToLower(strings.TrimSpace(r.FormValue("domain")))
	if dnscheck.ValidateDomain(domainName) != nil || !strings.Contains(domainName, ".") {
		h.errorKey(w, r, http.StatusBadRequest, "err.domain_name", "The domain name must look like example.com.")
		return
	}

	// Check if domain already exists
	existing, err := h.domains.GetByDomain(domainName)
	if err != nil {
		h.logger.Error("failed to look up domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to create domain")
		return
	}
	if existing != nil {
		h.error(w, r, http.StatusConflict, "Domain already exists")
		return
	}

	domain := &models.Domain{Domain: domainName}
	if err := h.readDomainForm(r, domain); err != nil {
		h.domainFormFailed(w, r, err)
		return
	}

	if err := h.domains.Create(domain); err != nil {
		h.logger.Error("failed to create domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to create domain")
		return
	}

	h.logAudit(r, "create", "domain", domain.ID, map[string]any{"name": domain.Domain, "changes": audit.Domain(&models.Domain{}, domain)})

	// Deploy to selected servers
	deployServers := r.Form["servers"]
	for _, srvName := range deployServers {
		h.deployDomainToServer(r, domain, srvName)
	}

	http.Redirect(w, r, fmt.Sprintf("/domains/%s", domain.ID), http.StatusSeeOther)
}

// overallState sums up a domain's servers for the top of its page: the state
// that asks for attention first, or "none" when it is not deployed.
func overallState(states map[string]deploymentState) string {
	if len(states) == 0 {
		return "none"
	}
	var failed, sync, unknown bool
	for _, st := range states {
		switch {
		case st.Status == drift.Failed:
			failed = true
		case st.NeedsSync():
			sync = true
		case st.Status != drift.Synced:
			unknown = true
		}
	}
	switch {
	case failed:
		return "failed"
	case sync:
		return "sync"
	case unknown:
		return "unknown"
	}
	return "synced"
}

// overallIcons are the srv_status_icon colours of overallState.
var overallIcons = map[string]string{"synced": "success", "sync": "warning", "failed": "failed", "unknown": "draft", "none": "draft"}

// dnsResultsByRecord keys the results of a DNS check by the record they are
// about, the first word of their type: "DKIM Record (mail._domainkey)" is DKIM.
func dnsResultsByRecord(results []dnscheck.CheckResult) map[string]*dnscheck.CheckResult {
	byRecord := make(map[string]*dnscheck.CheckResult, len(results))
	for i := range results {
		record, _, _ := strings.Cut(results[i].Type, " ")
		byRecord[record] = &results[i]
	}
	return byRecord
}

// CentralDomainsView shows domain details
func (h *Handlers) CentralDomainsView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	domain, err := h.domains.GetByID(id)
	if err != nil {
		h.logger.Error("failed to get domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load domain")
		return
	}
	if domain == nil {
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	// Load DKIM key if linked
	if domain.DKIMKeyID != "" {
		dkimKey, _ := h.dkim.GetByID(domain.DKIMKeyID)
		domain.DKIMKey = dkimKey
	}

	servers := h.getServersStatus()
	deployedMap := make(map[string]models.DomainDeployment)
	for _, d := range domain.Deployments {
		deployedMap[d.ServerName] = d
	}

	globalVars, err := h.settings.GetGlobalVariablesMap()
	if err != nil {
		h.logger.Error("failed to load global variables", "error", err)
	}
	spfInclude := strings.TrimSpace(globalVars["spf_include"])
	serverIPs, unknownServers := h.sendry.OutgoingIPs(r.Context())
	recommended := dnssync.WithSPFServers(dnssync.BuildRecommended(domain, spfInclude), spfInclude, serverIPs, len(unknownServers) == 0)
	var spf dnssync.PlanEntry
	for _, e := range recommended {
		if e.Kind == dnssync.RecordSPF {
			spf = e
		}
	}

	// Compare with what the servers report; ?refresh=1 skips the cache.
	snap := h.serverDomains(r.Context(), deployedServers(domain), r.URL.Query().Get("refresh") == "1")
	states := h.deploymentStates(domain, snap)
	syncCount := 0
	var checkedAt time.Time
	for _, st := range states {
		if st.NeedsSync() {
			syncCount++
		}
		if !st.CheckedAt.IsZero() && (checkedAt.IsZero() || st.CheckedAt.Before(checkedAt)) {
			checkedAt = st.CheckedAt
		}
	}

	rules, err := h.deliveryRules.List()
	if err != nil {
		h.logger.Error("failed to load delivery rules", "error", err)
	}

	data := map[string]any{
		"Title":       fmt.Sprintf("Domain: %s", domain.Domain),
		"Active":      "domains",
		"Routes":      deliveryRoutes(rules, domain.Domain),
		"User":        h.getUserFromContext(r),
		"Domain":      domain,
		"Servers":     servers,
		"DeployedMap": deployedMap,
		"States":      states,
		"SyncCount":   syncCount,
		"CheckedAt":   checkedAt,
		"ImportNoKey": r.URL.Query().Get("imported") == "nokey",
		"Overall":     overallState(states),
		"OverallIcon": overallIcons,
		"SPF":         spf,
		"SPFInclude":  spfInclude,
		"CanPublishDNS": slices.ContainsFunc(h.dnsProviders, func(p dnsprovider.Provider) bool {
			return dnsprovider.CanPublish(p.Name())
		}),
		"DNSResults": map[string]*dnscheck.CheckResult{}, // by record (SPF, DKIM...), filled by the check
		// Servers missing from the SPF form with addresses.
		"SPFUnknownServers": strings.Join(unknownServers, ", "),
	}
	if q := r.URL.Query(); q.Has("published") {
		// Only the known record kinds are shown back from the address.
		var stale []string
		for _, kind := range strings.Split(q.Get("stale"), ",") {
			switch dnssync.RecordType(kind) {
			case dnssync.RecordSPF, dnssync.RecordDKIM, dnssync.RecordDMARC:
				stale = append(stale, kind)
			}
		}
		data["Published"] = map[string]any{
			"Provider": q.Get("published"),
			"Count":    q.Get("count"),
			"Error":    q.Get("publish_error"),
			"Stale":    strings.Join(stale, ", "),
		}
	}

	// Run DNS check if requested
	if r.URL.Query().Get("check") == "true" {
		selector := domain.DKIMSelector
		if selector == "" {
			selector = "mail"
		}

		// Everything is looked up by the panel itself, no MTA involved:
		// the records are public, so any resolver sees the same answer.
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		hostingDone := make(chan *dnsHosting, 1)
		go func() {
			hostingDone <- checkDNSHosting(ctx, domain.Domain, h.dnsProviders, recommended, net.DefaultResolver.LookupNS)
		}()

		if result, err := checkDomainRecords(ctx, domain.Domain, selector, recommended, net.DefaultResolver.LookupTXT); err != nil {
			data["DNSCheckError"] = err.Error()
		} else {
			data["DNSResults"] = dnsResultsByRecord(result.Results)
		}

		hosting := <-hostingDone
		for _, p := range hosting.Providers {
			if p.Error != "" {
				h.logger.Warn("dns provider zone lookup failed", "domain", domain.Domain, "provider", p.Provider, "error", p.Error)
			}
		}
		data["DNSHosting"] = hosting
		data["DNSCheckRan"] = true
	}

	h.render(w, r, "central_domain_view", data)
}

// CentralDomainsPublishDNS publishes the records chosen in the preview
// (form values "record") to the zone at the chosen DNS provider (namedot
// only, see dnsprovider.CanPublish). The value written is the one from the
// preview's edit field ("value_<kind>"), without it the recommended one.
func (h *Handlers) CentralDomainsPublishDNS(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	domain, err := h.domains.GetByID(id)
	if err != nil || domain == nil {
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}
	if domain.DKIMKeyID != "" {
		domain.DKIMKey, _ = h.dkim.GetByID(domain.DKIMKeyID)
	}
	provider := dnsprovider.FindPublisher(h.dnsProviders, r.FormValue("provider"))
	if provider == nil {
		h.error(w, r, http.StatusBadRequest, "Publishing to this DNS provider is not available")
		return
	}
	display := dnsprovider.DisplayName(provider.Name())

	// stale lists the kinds of the records that changed after the preview.
	var stale []string
	back := func(count int, errMsg string) {
		q := url.Values{"check": {"true"}, "published": {display}, "count": {strconv.Itoa(count)}}
		if len(stale) > 0 {
			q.Set("stale", strings.Join(stale, ","))
		}
		if errMsg != "" {
			if len(errMsg) > 300 {
				errMsg = errMsg[:300] + "..."
			}
			q.Set("publish_error", errMsg)
		}
		http.Redirect(w, r, "/domains/"+id+"?"+q.Encode()+"#dns-check", http.StatusSeeOther)
	}

	globalVars, err := h.settings.GetGlobalVariablesMap()
	if err != nil {
		h.logger.Error("failed to load global variables", "error", err)
	}
	recommended := dnssync.BuildRecommended(domain, strings.TrimSpace(globalVars["spf_include"]))

	// Only the records ticked in the preview are published. All values are
	// checked first, so a typo in one leaves nothing half published.
	selected := make(map[string]bool)
	values := make(map[dnssync.RecordType]string)
	for _, kind := range r.Form["record"] {
		selected[kind] = true
		if !r.Form.Has("value_" + kind) {
			continue
		}
		value := r.FormValue("value_" + kind)
		if err := dnssync.ValidateValue(dnssync.RecordType(kind), value); err != nil {
			back(0, fmt.Sprintf("%s: %v", kind, err))
			return
		}
		values[dnssync.RecordType(kind)] = value
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	zone, err := provider.ResolveZone(ctx, domain.Domain)
	if err != nil {
		back(0, err.Error())
		return
	}

	// A record is written only if it still holds the value the preview was
	// built from.
	syncer := &dnssync.Syncer{Provider: provider, Zone: zone, Values: values}
	syncer.Confirm = func(res dnssync.SyncResult) (bool, string) {
		if !selected[string(res.Kind)] {
			return false, ""
		}
		if dnssync.NormalizeTXT(r.FormValue("seen_"+string(res.Kind))) != dnssync.NormalizeTXT(res.Current) {
			return false, dnsPreviewStale
		}
		return true, ""
	}
	results, _ := syncer.Apply(ctx, recommended)

	applied := 0
	var errs []string
	published := audit.Changes{}
	for _, res := range results {
		switch {
		case res.Error == dnsPreviewStale:
			h.logger.Warn("dns record changed after the preview, not published", "domain", domain.Domain, "provider", provider.Name(), "record", res.Name)
			stale = append(stale, string(res.Kind))
		case res.Error != "":
			h.logger.Error("dns publish failed", "domain", domain.Domain, "provider", provider.Name(), "record", res.Name, "error", res.Error)
			errs = append(errs, fmt.Sprintf("%s: %s", res.Kind, res.Error))
		case res.Applied:
			applied++
			published.Add(string(res.Kind), res.Current, res.Proposed)
			h.logger.Info("dns record published", "domain", domain.Domain, "provider", provider.Name(),
				"record", res.Name, "action", res.Action, "old", res.Current, "new", res.Proposed)
		}
	}
	if applied > 0 || len(errs) > 0 {
		details := map[string]any{"name": domain.Domain, "provider": display, "changes": published}
		if len(errs) > 0 {
			details["error"] = strings.Join(errs, "; ")
		}
		h.logAudit(r, "dns_publish", "domain", id, details)
	}
	back(applied, strings.Join(errs, "; "))
}

// dnsPreviewStale is the reason a ticked record is not published: its value
// is no longer the one the preview showed. The page shows it translated.
const dnsPreviewStale = "the record changed after the preview was opened, check the changes again"

// CentralDomainsEdit shows domain edit form
func (h *Handlers) CentralDomainsEdit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	domain, err := h.domains.GetByID(id)
	if err != nil || domain == nil {
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	dkimKeys, _ := h.dkim.List()

	data := map[string]any{
		"Title":    fmt.Sprintf("Edit Domain: %s", domain.Domain),
		"Active":   "domains",
		"User":     h.getUserFromContext(r),
		"Domain":   domain,
		"DKIMKeys": dkimKeys,
	}

	h.render(w, r, "central_domain_edit", data)
}

// CentralDomainsUpdate updates a domain
func (h *Handlers) CentralDomainsUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	domain, err := h.domains.GetByID(id)
	if err != nil || domain == nil {
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	old := *domain
	if err := h.readDomainForm(r, domain); err != nil {
		h.domainFormFailed(w, r, err)
		return
	}

	if err := h.domains.Update(id, domain); err != nil {
		h.logger.Error("failed to update domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to update domain")
		return
	}

	h.logAudit(r, "update", "domain", id, map[string]any{"name": domain.Domain, "changes": audit.Domain(&old, domain)})

	http.Redirect(w, r, fmt.Sprintf("/domains/%s", id), http.StatusSeeOther)
}

// CentralDomainsDelete deletes a domain
func (h *Handlers) CentralDomainsDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	domain, err := h.domains.GetByID(id)
	if err != nil || domain == nil {
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	// Optionally delete from servers
	for _, d := range domain.Deployments {
		client, err := h.sendry.GetClient(d.ServerName)
		if err == nil {
			_ = client.DeleteDomain(r.Context(), domain.Domain)
		}
		h.serverDomainsCache.invalidate(d.ServerName)
	}

	if err := h.domains.Delete(id); err != nil {
		h.logger.Error("failed to delete domain", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to delete domain")
		return
	}

	servers := []string{}
	for _, d := range domain.Deployments {
		servers = append(servers, d.ServerName)
	}
	h.logAudit(r, "delete", "domain", id, map[string]any{"name": domain.Domain, "servers": servers})

	http.Redirect(w, r, "/domains", http.StatusSeeOther)
}

// CentralDomainsDeploy deploys a domain to selected servers
func (h *Handlers) CentralDomainsDeploy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	domain, err := h.domains.GetByID(id)
	if err != nil || domain == nil {
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	servers := r.Form["servers"]
	if len(servers) == 0 {
		h.error(w, r, http.StatusBadRequest, "No servers selected")
		return
	}

	for _, srvName := range servers {
		h.deployDomainToServer(r, domain, srvName)
	}

	http.Redirect(w, r, fmt.Sprintf("/domains/%s#deployments", id), http.StatusSeeOther)
}

// CentralDomainsSync syncs all outdated deployments
func (h *Handlers) CentralDomainsSync(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	domain, err := h.domains.GetByID(id)
	if err != nil || domain == nil {
		h.error(w, r, http.StatusNotFound, "Domain not found")
		return
	}

	// Redeploy wherever the server does not have what the panel has:
	// outdated in the panel, or deleted or changed on the server. Ask the
	// servers afresh so a sync never acts on a stale snapshot.
	snap := h.serverDomains(r.Context(), deployedServers(domain), true)
	for server, st := range h.deploymentStates(domain, snap) {
		if st.NeedsSync() {
			h.deployDomainToServer(r, domain, server)
		}
	}

	http.Redirect(w, r, fmt.Sprintf("/domains/%s", id), http.StatusSeeOther)
}

// deployDomainToServer sends a domain to a server and records the result, in
// the deployments of the domain and in the audit log.
func (h *Handlers) deployDomainToServer(r *http.Request, domain *models.Domain, serverName string) {
	d := domainops.Deployer{Sendry: h.sendry, Domains: h.domains, DKIM: h.dkim, Logger: h.logger}
	err := d.Deploy(r.Context(), domain, serverName)
	h.serverDomainsCache.invalidate(serverName)
	h.logAudit(r, "deploy", "domain", domain.ID, auditOutcome(map[string]any{"name": domain.Domain, "server": serverName}, err))
}

// domainFromServer gives the settings of a domain as a server has them, in
// the form the panel keeps.
func domainFromServer(sd *sendry.Domain) *models.Domain {
	d := &models.Domain{
		Domain:      sd.Domain,
		Mode:        drift.ModeOrDefault(sd.Mode),
		DefaultFrom: sd.DefaultFrom,
		RedirectTo:  sd.RedirectTo,
		BCCTo:       sd.BCCTo,
	}
	if sd.RateLimit != nil {
		d.RateLimitHour = sd.RateLimit.MessagesPerHour
		d.RateLimitDay = sd.RateLimit.MessagesPerDay
		d.RateLimitRecipients = sd.RateLimit.RecipientsPerMessage
	}
	if sd.DKIM != nil && sd.DKIM.Enabled {
		d.DKIMEnabled = true
		d.DKIMSelector = sd.DKIM.Selector
	}
	return d
}

// Helper to parse newline-separated addresses
func parseAddresses(s string) []string {
	lines := strings.Split(s, "\n")
	var result []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			result = append(result, line)
		}
	}
	return result
}
