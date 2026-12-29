package server

import (
	"context"
	"fmt"
	"github.com/foxzi/sendry/internal/buildinfo"
	"log/slog"
	"net/http"
	"time"

	"github.com/foxzi/sendry/internal/web/auth"
	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/handlers"
	"github.com/foxzi/sendry/internal/web/mcp"
	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/static"
	"github.com/foxzi/sendry/internal/web/views"
	"github.com/foxzi/sendry/internal/web/worker"
)

type Server struct {
	cfg    *config.Config
	logger *slog.Logger
	db     *db.DB
	views  *views.Engine
	http   *http.Server
	worker *worker.Worker
	oidc   *auth.OIDCProvider
}

func New(cfg *config.Config, logger *slog.Logger) (*Server, error) {
	// Initialize database
	database, err := db.New(cfg.Database.Path)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize database: %w", err)
	}

	// Run migrations
	if err := database.Migrate(); err != nil {
		return nil, fmt.Errorf("failed to run migrations: %w", err)
	}

	// Initialize views
	viewEngine, err := views.New()
	if err != nil {
		return nil, fmt.Errorf("failed to initialize views: %w", err)
	}

	// Initialize OIDC provider if enabled
	var oidcProvider *auth.OIDCProvider
	if cfg.Auth.OIDC.Enabled {
		oidcProvider, err = auth.NewOIDCProvider(context.Background(), &cfg.Auth.OIDC)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize OIDC provider: %w", err)
		}
		logger.Info("OIDC provider initialized", "issuer", cfg.Auth.OIDC.IssuerURL)
	}

	// Create server
	s := &Server{
		cfg:    cfg,
		logger: logger,
		db:     database,
		views:  viewEngine,
		oidc:   oidcProvider,
	}

	// Before the wrapper rebuild: it assembles templates from sections
	if err := runSectionsMigration(database, viewEngine, cfg, oidcProvider, logger); err != nil {
		logger.Error("template sections migration failed", "error", err)
	}
	if err := runWrapperRebuildMigration(database, viewEngine, cfg, oidcProvider, logger); err != nil {
		logger.Error("wrapper rebuild migration failed", "error", err)
	}

	// Setup HTTP server
	s.http = &http.Server{
		Addr:              cfg.Server.ListenAddr,
		Handler:           s.setupRoutes(),
		ReadTimeout:       30 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		// Tracking endpoints are public: keep headers (User-Agent, cookies) small
		MaxHeaderBytes: 16 << 10,
	}

	// Initialize worker
	s.worker = worker.New(cfg, database.DB, logger, worker.DefaultConfig())

	return s, nil
}

func (s *Server) setupRoutes() http.Handler {
	mux := http.NewServeMux()

	// Create handlers
	h := handlers.New(s.cfg, s.db, s.logger, s.views, s.oidc)

	// Health check
	mux.HandleFunc("GET /health", h.Health)

	// Static files (embedded)
	mux.Handle("GET /static/", http.StripPrefix("/static/", static.Handler()))

	mux.Handle("GET /uploads/", http.StripPrefix("/uploads/", middleware.Uploads(s.cfg.Server.UploadPath)))

	// Auth routes (public)
	// Public tracking endpoints (signed tokens, no auth, not IP-filtered)
	mux.HandleFunc("GET /t/o/{token}", h.TrackOpen)
	mux.HandleFunc("GET /t/c/{token}", h.TrackClick)
	mux.HandleFunc("GET /u/{token}", h.UnsubscribePage)
	mux.HandleFunc("POST /u/{token}", h.UnsubscribeConfirm)

	mux.HandleFunc("GET /auth/login", h.LoginPage)
	mux.HandleFunc("POST /auth/login", h.Login)
	mux.HandleFunc("GET /auth/logout", h.Logout)
	mux.HandleFunc("GET /auth/oidc/login", h.OIDCLogin)
	mux.HandleFunc("GET /auth/callback", h.OIDCCallback)

	// Public API routes (API key auth)
	apiMux := http.NewServeMux()
	send := func(f http.HandlerFunc) http.HandlerFunc {
		return middleware.RequireAPIPermission(models.PermissionSend, f)
	}
	lists := func(f http.HandlerFunc) http.HandlerFunc {
		return middleware.RequireAPIPermission(models.PermissionLists, f)
	}
	apiMux.HandleFunc("POST /api/v1/send", send(h.APISend))
	apiMux.HandleFunc("POST /api/v1/send/template", send(h.APISendTemplate))
	apiMux.HandleFunc("GET /api/v1/send/{id}/status", send(h.APIGetStatus))
	apiMux.HandleFunc("GET /api/v1/lists", lists(h.APIListLists))
	apiMux.HandleFunc("POST /api/v1/lists/{id}/recipients", lists(h.APIAddRecipients))
	apiMux.HandleFunc("DELETE /api/v1/lists/{id}/recipients/{email}", lists(h.APIDeleteRecipient))
	apiMux.HandleFunc("GET /api/v1/lists/{id}/recipients/{email}", lists(h.APIGetRecipient))
	apiMux.HandleFunc("POST /api/v1/lists/{id}/recipients/{email}/unsubscribe", lists(h.APIUnsubscribeRecipient))
	apiMux.HandleFunc("POST /api/v1/lists/{id}/recipients/{email}/resubscribe", lists(h.APIResubscribeRecipient))

	apiKeysRepo := repository.NewAPIKeyRepository(s.db.DB)
	apiAuth := middleware.APIAuth(apiKeysRepo, s.logger)
	mux.Handle("/api/", apiAuth(apiMux))

	// MCP endpoint for AI assistants (personal MCP token auth, see internal/web/mcp)
	mcpServer := mcp.New(s.db.DB, s.logger, buildinfo.Version).WithSendry(h.Sendry()).WithTrustedProxies(h.TrustedProxies()).WithPublicURL(s.cfg.Server.PublicURL).WithPublicUploadURL(s.cfg.Server.PublicUploadURL).WithMultiSendWeights(s.cfg.Sendry.MultiSend.Weights).WithDNSProviders(h.DNSProviders()).WithDeployHook(h.ForgetServerDomains).WithUploadPath(s.cfg.Server.UploadPath)
	mux.Handle(mcp.Path, mcpServer.Handler())
	mux.Handle(mcp.UploadPattern, mcpServer.UploadHandler())

	// Protected routes
	protected := http.NewServeMux()

	// Dashboard
	protected.HandleFunc("GET /{$}", h.Dashboard)
	// Any other unmatched GET: a trailing slash is redirected to the same
	// page without it, everything else is 404 (not the dashboard).
	protected.HandleFunc("GET /", h.NotFound)

	// Templates
	protected.HandleFunc("GET /templates", h.TemplateList)
	protected.HandleFunc("GET /templates/builder", h.BuilderPage)
	protected.HandleFunc("POST /templates/builder", h.BuilderCreate)
	protected.HandleFunc("GET /templates/{id}/builder", h.BuilderPage)
	protected.HandleFunc("POST /templates/{id}/builder", h.BuilderUpdate)
	protected.HandleFunc("POST /builder/render-preview", h.BuilderRenderPreview)
	protected.HandleFunc("GET /templates/import", h.TemplateImportPage)
	protected.HandleFunc("POST /templates/import", h.TemplateImport)
	protected.HandleFunc("GET /templates/{id}", h.TemplateView)
	protected.HandleFunc("DELETE /templates/{id}", h.TemplateDelete)
	protected.HandleFunc("POST /templates/{id}/copy", h.TemplateCopy)
	protected.HandleFunc("GET /templates/{id}/versions", h.TemplateVersions)
	protected.HandleFunc("POST /templates/{id}/versions/{version}/restore", h.TemplateVersionRestore)
	protected.HandleFunc("GET /templates/{id}/diff", h.TemplateDiff)
	protected.HandleFunc("GET /templates/{id}/export", h.TemplateExport)
	protected.HandleFunc("GET /templates/{id}/test", h.TemplateTestPage)
	protected.HandleFunc("POST /templates/{id}/test", h.TemplateTest)
	protected.HandleFunc("GET /templates/{id}/preview", h.TemplatePreview)
	protected.HandleFunc("GET /templates/{id}/frame", h.TemplateFrame)

	// Media
	protected.HandleFunc("GET /media", h.MediaList)
	protected.HandleFunc("POST /media/upload", h.MediaUpload)
	protected.HandleFunc("GET /media/api", h.MediaListJSON)
	protected.HandleFunc("POST /media/{id}/delete", h.MediaDelete)

	// Blocks
	protected.HandleFunc("GET /blocks", h.BlockList)
	protected.HandleFunc("GET /blocks/new", h.BlockNew)
	protected.HandleFunc("POST /blocks", h.BlockCreate)
	protected.HandleFunc("GET /blocks/{id}", h.BlockView)
	protected.HandleFunc("GET /blocks/{id}/edit", h.BlockEdit)
	protected.HandleFunc("POST /blocks/{id}", h.BlockUpdate)
	protected.HandleFunc("POST /blocks/{id}/preview", h.BlockPreview)
	protected.HandleFunc("POST /blocks/{id}/appearance", h.BlockUpdateAppearance)
	protected.HandleFunc("POST /blocks/{id}/delete", h.BlockDelete)

	protected.HandleFunc("GET /settings/smtp", h.SMTPList)
	protected.HandleFunc("GET /settings/smtp/new", h.SMTPNew)
	protected.HandleFunc("POST /settings/smtp", h.SMTPCreate)
	protected.HandleFunc("GET /settings/smtp/{id}/edit", h.SMTPEdit)
	protected.HandleFunc("POST /settings/smtp/{id}", h.SMTPUpdate)
	protected.HandleFunc("POST /settings/smtp/{id}/delete", h.SMTPDelete)
	protected.HandleFunc("POST /settings/smtp/{id}/test", h.SMTPTestConnection)

	// Recipients
	protected.HandleFunc("GET /recipients", h.RecipientListList)
	protected.HandleFunc("GET /recipients/new", h.RecipientListNew)
	protected.HandleFunc("POST /recipients", h.RecipientListCreate)
	protected.HandleFunc("GET /recipients/{id}", h.RecipientListView)
	protected.HandleFunc("GET /recipients/{id}/edit", h.RecipientListEdit)
	protected.HandleFunc("POST /recipients/{id}/review", h.RecipientListReview)
	protected.HandleFunc("PUT /recipients/{id}", h.RecipientListUpdate)
	protected.HandleFunc("DELETE /recipients/{id}", h.RecipientListDelete)
	protected.HandleFunc("GET /recipients/{id}/import", h.RecipientImportPage)
	protected.HandleFunc("POST /recipients/{id}/import", h.RecipientImport)
	protected.HandleFunc("GET /recipients/{id}/export", h.RecipientListExport)
	protected.HandleFunc("GET /recipients/{id}/segment-fields", h.RecipientSegmentFields)
	protected.HandleFunc("POST /recipients/{id}/add", h.RecipientAdd)
	protected.HandleFunc("GET /recipients/{id}/recipients/{recipientId}", h.RecipientView)
	protected.HandleFunc("PUT /recipients/{id}/recipients/{recipientId}", h.RecipientUpdate)
	protected.HandleFunc("POST /recipients/{id}/recipients/{recipientId}/unsubscribe", h.RecipientUnsubscribe)
	protected.HandleFunc("POST /recipients/{id}/recipients/{recipientId}/resubscribe", h.RecipientResubscribe)
	protected.HandleFunc("DELETE /recipients/{id}/recipients/{recipientId}", h.RecipientDelete)

	// Campaigns: the step-by-step wizard
	protected.HandleFunc("GET /campaigns", h.CampaignList)
	protected.HandleFunc("GET /campaigns/new", h.CampaignNew)
	protected.HandleFunc("POST /campaigns", h.CampaignCreate)
	protected.HandleFunc("POST /campaigns/wizard/preview", h.CampaignWizardPreview)
	protected.HandleFunc("POST /campaigns/segment/count", h.CampaignSegmentCount)
	protected.HandleFunc("POST /campaigns/wizard/test", h.CampaignWizardTest)
	protected.HandleFunc("GET /campaigns/{id}", h.CampaignView)
	protected.HandleFunc("POST /campaigns/{id}/section/{row}", h.CampaignSection)
	protected.HandleFunc("DELETE /campaigns/{id}", h.CampaignDelete)
	protected.HandleFunc("POST /campaigns/{id}/copy", h.CampaignCopy)
	protected.HandleFunc("POST /campaigns/{id}/send", h.CampaignSend)
	// pages that were folded into the wizard
	protected.HandleFunc("GET /campaigns/{id}/edit", h.CampaignRedirect)
	protected.HandleFunc("GET /campaigns/{id}/variables", h.CampaignRedirect)
	protected.HandleFunc("GET /campaigns/{id}/variants", h.CampaignRedirect)
	protected.HandleFunc("GET /campaigns/{id}/send", h.CampaignSendRedirect)
	protected.HandleFunc("GET /campaigns/{id}/launch", h.CampaignLaunchRedirect)
	protected.HandleFunc("GET /campaigns/{id}/jobs", h.CampaignJobs)

	// Jobs
	protected.HandleFunc("GET /jobs", h.JobList)
	protected.HandleFunc("GET /jobs/{id}", h.JobView)
	protected.HandleFunc("GET /jobs/{id}/items", h.JobItems)
	protected.HandleFunc("POST /jobs/{id}/pause", h.JobPause)
	protected.HandleFunc("POST /jobs/{id}/resume", h.JobResume)
	protected.HandleFunc("POST /jobs/{id}/cancel", h.JobCancel)
	protected.HandleFunc("POST /jobs/{id}/schedule", h.JobSchedule)
	protected.HandleFunc("POST /jobs/{id}/retry", h.JobRetry)
	protected.HandleFunc("POST /jobs/{id}/ab-winner", h.JobABWinner)

	// Central DKIM Management
	protected.HandleFunc("GET /dkim", h.CentralDKIMList)
	protected.HandleFunc("GET /dkim/new", h.CentralDKIMNew)
	protected.HandleFunc("POST /dkim", h.CentralDKIMCreate)
	protected.HandleFunc("GET /dkim/{id}", h.CentralDKIMView)
	protected.HandleFunc("DELETE /dkim/{id}", h.CentralDKIMDelete)

	// Central Domain Management
	protected.HandleFunc("GET /domains", h.CentralDomainsList)
	protected.HandleFunc("GET /domains/new", h.CentralDomainsNew)
	protected.HandleFunc("POST /domains", h.CentralDomainsCreate)
	protected.HandleFunc("GET /domains/{id}", h.CentralDomainsView)
	protected.HandleFunc("GET /domains/{id}/edit", h.CentralDomainsEdit)
	protected.HandleFunc("PUT /domains/{id}", h.CentralDomainsUpdate)
	protected.HandleFunc("DELETE /domains/{id}", h.CentralDomainsDelete)
	protected.HandleFunc("POST /domains/{id}/deploy", h.CentralDomainsDeploy)
	protected.HandleFunc("POST /domains/{id}/sync", h.CentralDomainsSync)
	protected.HandleFunc("POST /domains/{id}/dns-publish", h.CentralDomainsPublishDNS)

	// Queue overview (all servers)
	protected.HandleFunc("GET /queue", h.QueueOverview)

	// Servers
	protected.HandleFunc("GET /servers", h.ServerList)
	protected.HandleFunc("GET /servers/{name}", h.ServerView)
	protected.HandleFunc("POST /servers/{name}/dnsbl", h.ServerDNSBLCheck)
	protected.HandleFunc("GET /servers/{name}/queue", h.ServerQueue)
	protected.HandleFunc("POST /servers/{name}/queue/purge", h.QueuePurge)
	protected.HandleFunc("GET /servers/{name}/queue/{id}", h.QueueMessageView)
	protected.HandleFunc("POST /servers/{name}/queue/{id}/delete", h.QueueMessageDelete)
	protected.HandleFunc("GET /servers/{name}/dlq", h.ServerDLQ)
	protected.HandleFunc("POST /servers/{name}/dlq/purge", h.DLQPurge)
	protected.HandleFunc("POST /servers/{name}/dlq/{id}/retry", h.DLQMessageRetry)
	protected.HandleFunc("POST /servers/{name}/dlq/{id}/delete", h.DLQMessageDelete)
	protected.HandleFunc("GET /servers/{name}/sandbox", h.ServerSandbox)
	protected.HandleFunc("POST /servers/{name}/sandbox", h.ServerSandbox)

	// Domains (per server)
	protected.HandleFunc("GET /servers/{server}/domains", h.DomainsList)
	protected.HandleFunc("GET /servers/{server}/domains/new", h.DomainsNew)
	protected.HandleFunc("POST /servers/{server}/domains", h.DomainsCreate)
	protected.HandleFunc("GET /servers/{server}/domains/{domain}", h.DomainsView)
	protected.HandleFunc("GET /servers/{server}/domains/{domain}/edit", h.DomainsEdit)
	protected.HandleFunc("POST /servers/{server}/domains/{domain}", h.DomainsUpdate)
	protected.HandleFunc("POST /servers/{server}/domains/{domain}/delete", h.DomainsDelete)
	protected.HandleFunc("POST /servers/{server}/domains/{domain}/import", h.DomainsImport)

	// Send History
	protected.HandleFunc("GET /sends", h.SendsList)
	protected.HandleFunc("GET /sends/{id}", h.SendView)

	// Internal endpoints
	protected.HandleFunc("GET /nav-stats", h.NavStats)

	// Personal MCP tokens: every role, each user sees only their own
	protected.HandleFunc("GET /account/mcp-tokens", h.MCPTokensList)
	protected.HandleFunc("POST /account/mcp-tokens", h.MCPTokenCreate)
	protected.HandleFunc("POST /account/mcp-tokens/{id}/revoke", h.MCPTokenRevoke)

	// Monitoring
	protected.HandleFunc("GET /monitoring", h.Monitoring)
	protected.HandleFunc("GET /monitoring/api/stats", h.MonitoringAPIStats)
	protected.HandleFunc("GET /monitoring/api/servers", h.MonitoringAPIServers)

	// Settings — admin only
	adminOnly := middleware.AdminOnly(h.Forbidden)
	protected.HandleFunc("GET /settings", adminOnly(http.HandlerFunc(h.Settings)).ServeHTTP)
	protected.HandleFunc("GET /settings/variables", adminOnly(http.HandlerFunc(h.GlobalVariables)).ServeHTTP)
	protected.HandleFunc("PUT /settings/variables", adminOnly(http.HandlerFunc(h.GlobalVariablesUpdate)).ServeHTTP)
	protected.HandleFunc("GET /settings/users", adminOnly(http.HandlerFunc(h.UserList)).ServeHTTP)
	protected.HandleFunc("GET /settings/users/new", adminOnly(http.HandlerFunc(h.UserNew)).ServeHTTP)
	protected.HandleFunc("POST /settings/users", adminOnly(http.HandlerFunc(h.UserCreate)).ServeHTTP)
	protected.HandleFunc("GET /settings/users/{id}/edit", adminOnly(http.HandlerFunc(h.UserEdit)).ServeHTTP)
	protected.HandleFunc("POST /settings/users/{id}", adminOnly(http.HandlerFunc(h.UserUpdate)).ServeHTTP)
	protected.HandleFunc("POST /settings/users/{id}/password", adminOnly(http.HandlerFunc(h.UserChangePassword)).ServeHTTP)
	protected.HandleFunc("DELETE /settings/users/{id}", adminOnly(http.HandlerFunc(h.UserDelete)).ServeHTTP)
	protected.HandleFunc("GET /settings/audit", adminOnly(http.HandlerFunc(h.AuditLog)).ServeHTTP)
	protected.HandleFunc("GET /settings/api-keys", adminOnly(http.HandlerFunc(h.APIKeysList)).ServeHTTP)
	protected.HandleFunc("POST /settings/api-keys", adminOnly(http.HandlerFunc(h.APIKeyCreate)).ServeHTTP)
	protected.HandleFunc("POST /settings/api-keys/{id}/edit", adminOnly(http.HandlerFunc(h.APIKeyEdit)).ServeHTTP)
	protected.HandleFunc("POST /settings/api-keys/{id}/toggle", adminOnly(http.HandlerFunc(h.APIKeyToggle)).ServeHTTP)
	protected.HandleFunc("DELETE /settings/api-keys/{id}", adminOnly(http.HandlerFunc(h.APIKeyDelete)).ServeHTTP)
	protected.HandleFunc("GET /settings/mcp-tokens", adminOnly(http.HandlerFunc(h.MCPTokensAdmin)).ServeHTTP)
	protected.HandleFunc("POST /settings/mcp-tokens/{id}/revoke", adminOnly(http.HandlerFunc(h.MCPTokenRevokeAdmin)).ServeHTTP)
	protected.HandleFunc("GET /settings/test-email", adminOnly(http.HandlerFunc(h.SettingsTestEmail)).ServeHTTP)
	protected.HandleFunc("POST /settings/test-email", adminOnly(http.HandlerFunc(h.SettingsTestEmail)).ServeHTTP)
	protected.HandleFunc("POST /settings/test-email/preview", adminOnly(http.HandlerFunc(h.SettingsTestEmailPreview)).ServeHTTP)

	// DKIM (per server)
	protected.HandleFunc("GET /servers/{server}/dkim", h.DKIMList)
	protected.HandleFunc("GET /servers/{server}/dkim/new", h.DKIMNew)
	protected.HandleFunc("POST /servers/{server}/dkim", h.DKIMCreate)
	protected.HandleFunc("GET /servers/{server}/dkim/{id}", h.DKIMView)

	// DNS/IP Checks (per server)

	// Tracking settings, stop list, click map
	protected.HandleFunc("GET /settings/tracking", adminOnly(http.HandlerFunc(h.TrackingSettings)).ServeHTTP)
	protected.HandleFunc("POST /settings/tracking", adminOnly(http.HandlerFunc(h.TrackingSettingsSave)).ServeHTTP)
	protected.HandleFunc("POST /settings/tracking/rotate-secret", adminOnly(http.HandlerFunc(h.TrackingSecretRotate)).ServeHTTP)
	protected.HandleFunc("GET /jobs/{id}/clickmap", h.JobClickMap)
	protected.HandleFunc("GET /jobs/{id}/clickmap/snapshot", h.JobClickMapSnapshot)

	// Wrap protected routes with auth middleware
	authMiddleware := middleware.Auth(s.cfg, s.db, s.logger)
	mux.Handle("/", authMiddleware(middleware.SameOrigin(protected)))

	// Apply global middleware
	handler := middleware.MethodOverride(mux)
	handler = middleware.Logger(s.logger)(handler)
	handler = middleware.SecurityHeaders(handler)
	handler = middleware.Recovery(s.logger)(handler)

	// Apply IP filter if configured. Public tracking paths (/t/, /u/) are
	// reached by email readers from anywhere, so they bypass the filter.
	if len(s.cfg.Server.AllowedIPs) > 0 {
		filtered := middleware.IPFilter(s.cfg.Server.AllowedIPs, h.TrustedProxies(), s.logger)(handler)
		open := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if middleware.IsPublicTrackingPath(r.URL.Path) {
				open.ServeHTTP(w, r)
				return
			}
			filtered.ServeHTTP(w, r)
		})
	}

	return handler
}

func (s *Server) Run(ctx context.Context) error {
	// Start background worker
	s.worker.Start()

	// Purge expired sessions and old send history in the background
	cleanupCtx, cancelCleanup := context.WithCancel(ctx)
	defer cancelCleanup()
	go s.sessionCleanupLoop(cleanupCtx)
	go s.sendsCleanupLoop(cleanupCtx)

	errCh := make(chan error, 1)

	go func() {
		s.logger.Info("starting web server", "addr", s.cfg.Server.ListenAddr)
		if s.cfg.Server.TLS.Enabled {
			errCh <- s.http.ListenAndServeTLS(s.cfg.Server.TLS.CertFile, s.cfg.Server.TLS.KeyFile)
		} else {
			errCh <- s.http.ListenAndServe()
		}
	}()

	select {
	case err := <-errCh:
		s.worker.Stop()
		return err
	case <-ctx.Done():
		// Stop worker first
		s.worker.Stop()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.http.Shutdown(shutdownCtx); err != nil {
			s.logger.Error("shutdown error", "error", err)
		}
		s.db.Close()
		return nil
	}
}
