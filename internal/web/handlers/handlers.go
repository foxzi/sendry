package handlers

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/foxzi/sendry/internal/web/auth"
	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/crypto"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/dnsprovider"
	"github.com/foxzi/sendry/internal/web/localtime"
	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/router"
	"github.com/foxzi/sendry/internal/web/sendry"
	"github.com/foxzi/sendry/internal/web/tracking"
	"github.com/foxzi/sendry/internal/web/views"
)

type Handlers struct {
	cfg           *config.Config
	db            *db.DB
	logger        *slog.Logger
	views         *views.Engine
	sendry        *sendry.Manager
	oidc          *auth.OIDCProvider
	templates     *repository.TemplateRepository
	recipients    *repository.RecipientRepository
	campaigns     *repository.CampaignRepository
	jobs          *repository.JobRepository
	settings      *repository.SettingsRepository
	dkim          *repository.DKIMRepository
	domains       *repository.DomainRepository
	sends         *repository.SendRepository
	apiKeys       *repository.APIKeyRepository
	mcpTokens     *repository.MCPTokenRepository
	blocks        *repository.BlockRepository
	media         *repository.MediaRepository
	userSMTP      *repository.UserSMTPRepository
	cipher        *crypto.Cipher
	router        *router.EmailRouter
	tracking      *repository.TrackingRepository
	unsubs        *repository.UnsubscribeRepository
	dnsbl         *repository.DNSBLRepository
	deliveryRules *repository.DeliveryRuleRepository
	proxies       tracking.TrustedProxies // reverse proxies allowed to set the client IP

	dnsProviders []dnsprovider.Provider // DNS hosting accounts from dns_providers

	testEmailTokens sendTokens // one-time tokens of the admin test email form

	serverDomainsCache *serverDomainsCache // per-MTA domain lists for drift checks
}

func New(cfg *config.Config, db *db.DB, logger *slog.Logger, v *views.Engine, oidcProvider *auth.OIDCProvider) *Handlers {
	var ciph *crypto.Cipher
	if key, derived, err := crypto.LoadKey(cfg.Auth.EncryptionKey, cfg.Auth.SessionSecret); err == nil {
		if derived {
			logger.Warn("auth.encryption_key is empty — derived from session_secret. " +
				"Rotating session_secret will invalidate every stored SMTP password. " +
				"Set auth.encryption_key in web.yaml to a 64-char hex value (openssl rand -hex 32) before going to prod.")
		}
		if c, cerr := crypto.NewCipher(key); cerr == nil {
			ciph = c
		} else {
			logger.Error("failed to init cipher", "error", cerr)
		}
	} else {
		logger.Error("failed to load encryption key", "error", err)
	}
	proxies, err := tracking.ParseTrustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		logger.Error("invalid server.trusted_proxies, client IP headers are ignored", "error", err)
	}
	sendryMgr := sendry.NewManager(cfg.Sendry.Servers)
	templates := repository.NewTemplateRepository(db.DB)
	settings := repository.NewSettingsRepository(db.DB)
	settings.SetTrustedProxies(proxies)
	domains := repository.NewDomainRepository(db.DB)
	sends := repository.NewSendRepository(db.DB)
	apiKeys := repository.NewAPIKeyRepository(db.DB)
	deliveryRules := repository.NewDeliveryRuleRepository(db.DB)

	emailRouter := router.NewEmailRouter(router.RouterConfig{
		Domains:         domains,
		Templates:       templates,
		Sends:           sends,
		Settings:        settings,
		Rules:           deliveryRules,
		Sendry:          sendryMgr,
		MultiSend:       &cfg.Sendry.MultiSend,
		PublicURL:       cfg.Server.PublicURL,
		PublicUploadURL: cfg.Server.PublicUploadURL,
		Logger:          logger.With("component", "router"),
	})

	return &Handlers{
		cfg:           cfg,
		db:            db,
		logger:        logger,
		views:         v,
		sendry:        sendryMgr,
		oidc:          oidcProvider,
		templates:     templates,
		recipients:    repository.NewRecipientRepository(db.DB),
		campaigns:     repository.NewCampaignRepository(db.DB),
		jobs:          repository.NewJobRepository(db.DB),
		settings:      settings,
		dkim:          repository.NewDKIMRepository(db.DB),
		domains:       domains,
		sends:         sends,
		apiKeys:       apiKeys,
		mcpTokens:     repository.NewMCPTokenRepository(db.DB),
		blocks:        repository.NewBlockRepository(db.DB),
		media:         repository.NewMediaRepository(db.DB),
		userSMTP:      repository.NewUserSMTPRepository(db.DB),
		cipher:        ciph,
		router:        emailRouter,
		tracking:      repository.NewTrackingRepository(db.DB),
		unsubs:        repository.NewUnsubscribeRepository(db.DB),
		dnsbl:         repository.NewDNSBLRepository(db.DB),
		deliveryRules: deliveryRules,
		proxies:       proxies,

		dnsProviders: dnsprovider.FromConfig(cfg.DNSProviders),

		serverDomainsCache: newServerDomainsCache(),
	}
}

// DNSProviders are the DNS hosting accounts of the config.
func (h *Handlers) DNSProviders() []dnsprovider.Provider { return h.dnsProviders }

// Health check
func (h *Handlers) Health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"ok"}`))
}

// Dashboard
func (h *Handlers) Dashboard(w http.ResponseWriter, r *http.Request) {
	// Get stats from DB
	var templates, campaigns, recipients, activeJobs int
	h.db.QueryRow("SELECT COUNT(*) FROM templates").Scan(&templates)
	h.db.QueryRow("SELECT COUNT(*) FROM campaigns").Scan(&campaigns)
	h.db.QueryRow("SELECT COUNT(*) FROM recipients").Scan(&recipients)
	h.db.QueryRow("SELECT COUNT(*) FROM send_jobs WHERE status = 'running'").Scan(&activeJobs)

	recentJobs, _, _ := h.jobs.List(models.JobListFilter{Limit: 5})

	data := map[string]any{
		"Title":  "Overview",
		"Active": "dashboard",
		"User":   h.getUserFromContext(r),
		"Stats": map[string]int{
			"Templates":  templates,
			"Campaigns":  campaigns,
			"Recipients": recipients,
			"ActiveJobs": activeJobs,
		},
		"Servers":    h.getServersStatus(),
		"RecentJobs": h.jobsWithStats(recentJobs),
	}

	h.render(w, r, "dashboard", data)
}

// NotFound answers a GET no route matched. A link with a trailing slash
// (/recipients/{id}/) is redirected to the page without it; anything else
// gets the 404 page instead of silently showing the dashboard.
func (h *Handlers) NotFound(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if len(p) > 1 && strings.HasSuffix(p, "/") && safeRedirectPath(p) {
		// url.URL encodes back what the path decoded from: %3F, %23, %20
		// stay escaped instead of turning into a query or a fragment.
		target := (&url.URL{Path: strings.TrimRight(p, "/"), RawQuery: r.URL.RawQuery}).String()
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return
	}
	if !wantsHTMLPage(r) {
		http.NotFound(w, r)
		return
	}
	h.errorPage(w, r, http.StatusNotFound, "", "")
}

// safeRedirectPath reports whether a trailing-slash path can be redirected
// to itself without the slash and stay on this site. Browsers read "//host",
// "/\host" and a path with a tab or newline in it ("/<tab>/host") as a link to
// another host, so such paths get 404 instead.
func safeRedirectPath(p string) bool {
	trimmed := strings.TrimRight(p, "/")
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		return false
	}
	for _, c := range trimmed {
		if c == '\\' || c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// Helper to render templates
func (h *Handlers) render(w http.ResponseWriter, r *http.Request, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.views.RenderIn(w, name, data, localtime.FromRequest(r)); err != nil {
		h.logger.Error("failed to render template", "name", name, "error", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// Helper for JSON responses
func (h *Handlers) json(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		h.logger.Error("failed to encode JSON", "error", err)
	}
}

// Helper for errors. A page the browser navigates to gets the panel's error
// page; fetch() calls keep the plain text body, which scripts show as is.
func (h *Handlers) error(w http.ResponseWriter, r *http.Request, status int, message string) {
	h.logger.Error("request error", "status", status, "message", message)
	if !wantsHTMLPage(r) {
		http.Error(w, message, status)
		return
	}
	h.errorPage(w, r, status, message, "")
}

// errorKey is error for a message the user is meant to read and act on:
// the error page shows the translation under the i18n key, with message
// (English) as the fallback and as the text for scripts and logs.
func (h *Handlers) errorKey(w http.ResponseWriter, r *http.Request, status int, key, message string) {
	h.logger.Error("request error", "status", status, "message", message)
	if !wantsHTMLPage(r) {
		http.Error(w, message, status)
		return
	}
	h.errorPage(w, r, status, message, key)
}

// Forbidden answers a non-admin who opened an admin-only page.
func (h *Handlers) Forbidden(w http.ResponseWriter, r *http.Request) {
	if !wantsHTMLPage(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	h.errorPage(w, r, http.StatusForbidden, "", "")
}

func (h *Handlers) errorPage(w http.ResponseWriter, r *http.Request, status int, message, messageKey string) {
	data := map[string]any{
		"Title":      http.StatusText(status),
		"Status":     status,
		"Message":    message,
		"MessageKey": messageKey,
	}
	if middleware.GetUserEmail(r) != "" {
		data["User"] = h.getUserFromContext(r)
	}
	var buf bytes.Buffer
	if err := h.views.RenderIn(&buf, "error", data, localtime.FromRequest(r)); err != nil {
		h.logger.Error("failed to render error page", "error", err)
		http.Error(w, message, status)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// wantsHTMLPage reports whether the request is a page load (link, address
// bar, form submit) rather than a fetch() from a script.
func wantsHTMLPage(r *http.Request) bool {
	if r == nil {
		return false
	}
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate"
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// Get user from request context
func (h *Handlers) getUserFromContext(r *http.Request) map[string]any {
	email := middleware.GetUserEmail(r)
	if email == "" {
		email = "unknown"
	}
	role := middleware.GetUserRole(r)
	return map[string]any{
		"Email":   email,
		"Role":    role,
		"IsAdmin": role == "admin",
	}
}

// Get servers status from config (quick, no API calls)
func (h *Handlers) getServersStatus() []map[string]any {
	servers := make([]map[string]any, 0, len(h.cfg.Sendry.Servers))
	for _, s := range h.cfg.Sendry.Servers {
		servers = append(servers, map[string]any{
			"Name":      s.Name,
			"Env":       s.Env,
			"Online":    true,
			"QueueSize": 0,
		})
	}
	return servers
}

// TrustedProxies returns the parsed server.trusted_proxies, so other
// components use the same value instead of parsing the config again.
func (h *Handlers) TrustedProxies() tracking.TrustedProxies { return h.proxies }

// logAudit records an action of the panel user of the request.
func (h *Handlers) logAudit(r *http.Request, action, entityType, entityID string, details map[string]any) {
	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r), action, entityType, entityID, auditJSON(details))
}

// auditOutcome adds the result of an action that a mail server may refuse.
func auditOutcome(details map[string]any, err error) map[string]any {
	details["outcome"] = "ok"
	if err != nil {
		details["outcome"], details["error"] = "error", err.Error()
	}
	return details
}

func auditJSON(m map[string]any) string {
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// sanitizeFilename removes dangerous characters from filename for Content-Disposition header.
// Prevents HTTP header injection via CRLF and quote characters.
func sanitizeFilename(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.ReplaceAll(s, "\"", "")
	s = strings.ReplaceAll(s, "\\", "")
	s = strings.ReplaceAll(s, "/", "")
	return strings.TrimSpace(s)
}

// NavStats returns queue stats for the navbar badge
func (h *Handlers) NavStats(w http.ResponseWriter, r *http.Request) {
	statuses := h.sendry.GetAllStatus(r.Context())
	totalQueue := 0
	for _, s := range statuses {
		totalQueue += s.QueueSize
	}
	h.json(w, 200, map[string]any{
		"queue": totalQueue,
	})
}

// Sendry returns the MTA server manager shared with other components (MCP).
func (h *Handlers) Sendry() *sendry.Manager { return h.sendry }
