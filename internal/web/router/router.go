package router

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"slices"
	"strings"
	"sync"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
	emailtpl "github.com/foxzi/sendry/internal/web/template"
	"github.com/foxzi/sendry/internal/web/tracking"
)

var (
	ErrDomainNotFound     = errors.New("domain not configured")
	ErrNoServersAvailable = errors.New("no healthy servers available for domain")
	ErrAllServersFailed   = errors.New("all servers failed to send")
	ErrTemplateNotFound   = errors.New("template not found")
	ErrInvalidRequest     = errors.New("invalid request")
)

// APISendRequest represents the API request for sending email
type APISendRequest struct {
	From string `json:"from"`
	// FromName is the sender display name shown next to the address
	FromName     string            `json:"from_name,omitempty"`
	To           []string          `json:"to"`
	CC           []string          `json:"cc,omitempty"`
	BCC          []string          `json:"bcc,omitempty"`
	Subject      string            `json:"subject,omitempty"`
	Body         string            `json:"body,omitempty"`
	HTML         string            `json:"html,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	TemplateID   string            `json:"template_id,omitempty"`
	TemplateName string            `json:"template_name,omitempty"`
	Data         map[string]any    `json:"data,omitempty"`
	PreferServer string            `json:"prefer_server,omitempty"`

	// TrackOpens and TrackClicks turn on the open pixel and click tracking (off by default)
	TrackOpens  bool `json:"track_opens,omitempty"`
	TrackClicks bool `json:"track_clicks,omitempty"`
}

// APISendResponse represents the API response
type APISendResponse struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	ServerName  string `json:"server_name"`
	ServerMsgID string `json:"server_msg_id,omitempty"`
}

// ServerInfo holds information about a server for routing
type ServerInfo struct {
	Name    string
	Client  *sendry.Client
	Weight  int
	Healthy bool
}

// EmailRouter routes emails to appropriate MTA servers
type EmailRouter struct {
	domains         *repository.DomainRepository
	templates       *repository.TemplateRepository
	sends           *repository.SendRepository
	settings        *repository.SettingsRepository
	rules           *repository.DeliveryRuleRepository
	sendry          *sendry.Manager
	cfg             *config.MultiSendConfig
	publicURL       string
	publicUploadURL string
	logger          *slog.Logger

	mu         sync.Mutex
	rrCounters map[string]int // Round-robin counters, by counterKey
}

// RouterConfig contains configuration for the router
type RouterConfig struct {
	Domains         *repository.DomainRepository
	Templates       *repository.TemplateRepository
	Sends           *repository.SendRepository
	Settings        *repository.SettingsRepository
	Rules           *repository.DeliveryRuleRepository // nil: no delivery rules
	Sendry          *sendry.Manager
	MultiSend       *config.MultiSendConfig
	PublicURL       string
	PublicUploadURL string
	Logger          *slog.Logger
}

// NewEmailRouter creates a new email router
func NewEmailRouter(cfg RouterConfig) *EmailRouter {
	if cfg.MultiSend != nil && cfg.Logger != nil {
		switch cfg.MultiSend.Strategy {
		case config.StrategyDomainAffinity:
			cfg.Logger.Warn("multi_send strategy domain_affinity is not implemented yet, falling back to round_robin")
		case config.StrategyWeightedRoundRobin:
			cfg.Logger.Warn("multi_send strategy weighted_round_robin is deprecated, use weighted")
		}
	}
	return &EmailRouter{
		domains:         cfg.Domains,
		templates:       cfg.Templates,
		sends:           cfg.Sends,
		settings:        cfg.Settings,
		rules:           cfg.Rules,
		sendry:          cfg.Sendry,
		cfg:             cfg.MultiSend,
		publicURL:       cfg.PublicURL,
		publicUploadURL: cfg.PublicUploadURL,
		logger:          cfg.Logger,
		rrCounters:      make(map[string]int),
	}
}

// trackHTML applies open/click tracking to the HTML of an API message.
// Raw HTML is numbered by tracking.Apply itself. API mail gets no unsubscribe link.
func trackHTML(html, baseURL string, signer *tracking.Signer, sendID string, opens, clicks bool) string {
	if html == "" || (!opens && !clicks) || baseURL == "" || signer == nil || sendID == "" {
		return html
	}
	return tracking.Apply(html, tracking.Options{
		BaseURL:     baseURL,
		Signer:      signer,
		SourceType:  models.SourceSend,
		SourceID:    sendID,
		TrackOpens:  opens,
		TrackClicks: clicks,
	})
}

// applyTracking loads tracking settings and applies tracking to sendReq.HTML.
// Tracking problems are logged and never fail a send.
func (r *EmailRouter) applyTracking(sendReq *sendry.SendRequest, sendID string, opens, clicks bool) {
	if (!opens && !clicks) || sendReq.HTML == "" || sendID == "" || r.settings == nil {
		return
	}
	ts, err := r.settings.GetTrackingSettings()
	if err != nil || ts == nil || ts.Secret == "" {
		r.logger.Error("tracking settings unavailable, sending without tracking", "send_id", sendID, "error", err)
		return
	}
	base := tracking.ResolveBaseURL(ts.BaseURL, r.publicURL)
	if base == "" {
		r.logger.Warn("tracking base URL is not configured, sending without tracking", "send_id", sendID)
		return
	}
	sendReq.HTML = trackHTML(sendReq.HTML, base, tracking.NewSigner([]byte(ts.Secret)), sendID, opens, clicks)
}

// Send sends an email through the appropriate MTA server.
// apiKey may be nil.
func (r *EmailRouter) Send(ctx context.Context, req *APISendRequest, apiKey *models.APIKey, clientIP string) (*APISendResponse, error) {
	apiKeyID := ""
	if apiKey != nil {
		apiKeyID = apiKey.ID
	}
	trackOpens, trackClicks := req.TrackOpens, req.TrackClicks

	// Validate request
	if req.From == "" {
		return nil, fmt.Errorf("%w: from is required", ErrInvalidRequest)
	}
	if len(req.To) == 0 {
		return nil, fmt.Errorf("%w: to is required", ErrInvalidRequest)
	}

	// Extract sender domain
	senderDomain := extractDomain(req.From)
	if senderDomain == "" {
		return nil, fmt.Errorf("%w: invalid from address", ErrInvalidRequest)
	}
	from, err := senderWithName(req.From, req.FromName)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid from address", ErrInvalidRequest)
	}

	// Find domain in database
	domain, err := r.domains.GetByDomain(senderDomain)
	if err != nil {
		r.logger.Error("failed to lookup domain", "domain", senderDomain, "error", err)
		return nil, fmt.Errorf("domain lookup failed: %w", err)
	}
	if domain == nil {
		return nil, ErrDomainNotFound
	}

	// Get servers where domain is deployed
	servers, err := r.getDeployedServers(ctx, domain)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, ErrNoServersAvailable
	}

	// Build send request (resolve template if needed)
	sendReq, templateID, err := r.buildSendRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	sendReq.From = from

	// Select server: the preferred ones for the recipients come first, the
	// others are left for failover
	rules := r.deliveryRules()
	servers, preferred := preferServers(rules, servers, req.From, slices.Concat(req.To, req.CC, req.BCC))
	var selectedServer *ServerInfo
	if req.PreferServer != "" {
		// Try to use preferred server
		for i := range servers {
			if servers[i].Name == req.PreferServer {
				selectedServer = &servers[i]
				break
			}
		}
	}
	if selectedServer == nil {
		selectedServer = r.selectServer(senderDomain, servers[:preferred])
	}

	// Create send record
	send := &models.Send{
		APIKeyID:     apiKeyID,
		FromAddress:  req.From,
		ToAddresses:  repository.ToJSON(req.To),
		CCAddresses:  repository.ToJSON(req.CC),
		BCCAddresses: repository.ToJSON(req.BCC),
		Subject:      sendReq.Subject,
		TemplateID:   templateID,
		SenderDomain: senderDomain,
		ServerName:   selectedServer.Name,
		Status:       models.SendStatusPending,
		ClientIP:     clientIP,
	}
	if err := r.sends.Create(send); err != nil {
		r.logger.Error("failed to create send record", "error", err)
		// Continue anyway - don't fail the send because of logging
	}

	// The send ID is known now: add the pixel and tracked links
	r.applyTracking(sendReq, send.ID, trackOpens, trackClicks)

	// Keep the message if a rule may have to send it again through another
	// server. Only for one recipient: the MTA fails a message as a whole, so
	// others may have got it already.
	kept := len(req.To) == 1 && len(req.CC)+len(req.BCC) == 0 && len(servers) > 1 &&
		domain.DeliversOnlyToRecipients() && rules.Retry(req.From, req.To[0]) != nil
	if kept {
		if err := r.sends.SaveMessage(send.ID, repository.ToJSON(sendReq)); err != nil {
			r.logger.Error("failed to keep the message, it will not be sent again on an error", "send_id", send.ID, "error", err)
		}
	}

	// Send with failover
	resp, actualServer, err := r.sendWithFailover(ctx, sendReq, servers, selectedServer)

	// Update send record with result. Delivery is confirmed later by the worker polling the MTA.
	if err != nil {
		r.sends.UpdateStatus(send.ID, models.SendStatusFailed, err.Error(), "", nil)
		if kept {
			if err := r.sends.DeleteMessage(send.ID); err != nil {
				r.logger.Error("failed to delete the kept message", "send_id", send.ID, "error", err)
			}
		}
		return nil, err
	}

	// The worker asks this server for the result
	if actualServer != send.ServerName {
		if err := r.sends.SetServer(send.ID, actualServer); err != nil {
			r.logger.Error("failed to record the server of the send", "send_id", send.ID, "error", err)
		}
	}
	r.sends.UpdateStatus(send.ID, models.SendStatusQueued, "", resp.ID, nil)

	r.logger.Info("email sent via API",
		"send_id", send.ID,
		"from", req.From,
		"to", req.To,
		"server", actualServer,
		"server_msg_id", resp.ID,
	)

	return &APISendResponse{
		ID:          send.ID,
		Status:      models.SendStatusSent,
		ServerName:  actualServer,
		ServerMsgID: resp.ID,
	}, nil
}

// deliveryRules returns the rules. Problems with them are logged and never
// fail a send.
func (r *EmailRouter) deliveryRules() models.DeliveryRules {
	if r.rules == nil {
		return nil
	}
	rules, err := r.rules.List()
	if err != nil {
		r.logger.Error("delivery rules unavailable, sending without them", "error", err)
		return nil
	}
	return rules
}

// preferServers puts the servers preferred by the rules for mail from the
// sender to the recipients first and returns their number (all of them without
// a matching rule).
func preferServers(rules models.DeliveryRules, servers []ServerInfo, from string, recipients []string) ([]ServerInfo, int) {
	names := make([]string, len(servers))
	for i, s := range servers {
		names[i] = s.Name
	}
	preferred := rules.Prefer(names, from, recipients...)
	ordered := make([]ServerInfo, 0, len(servers))
	var rest []ServerInfo
	for _, s := range servers {
		if slices.Contains(preferred, s.Name) {
			ordered = append(ordered, s)
		} else {
			rest = append(rest, s)
		}
	}
	return append(ordered, rest...), len(preferred)
}

// counterKey names the rotation counter of a set of servers: a counter is an
// index into its own set, sets of different size must not share it.
func counterKey(prefix string, servers []ServerInfo) string {
	for _, s := range servers {
		prefix += "\n" + s.Name
	}
	return prefix
}

// getDeployedServers returns servers where domain is deployed
func (r *EmailRouter) getDeployedServers(ctx context.Context, domain *models.Domain) ([]ServerInfo, error) {
	var servers []ServerInfo

	for _, dep := range domain.Deployments {
		// Only use "deployed" status servers
		if dep.Status != "deployed" {
			continue
		}

		// Get server client
		client, err := r.sendry.GetClient(dep.ServerName)
		if err != nil {
			r.logger.Warn("failed to get client for server", "server", dep.ServerName, "error", err)
			continue
		}

		// Get weight from config
		weight := 1
		if r.cfg != nil && r.cfg.Weights != nil {
			if w, ok := r.cfg.Weights[dep.ServerName]; ok {
				weight = w
			}
		}

		servers = append(servers, ServerInfo{
			Name:    dep.ServerName,
			Client:  client,
			Weight:  weight,
			Healthy: true, // Assume healthy, will check on send
		})
	}

	return servers, nil
}

// buildSendRequest creates a sendry.SendRequest from APISendRequest
func (r *EmailRouter) buildSendRequest(ctx context.Context, req *APISendRequest) (*sendry.SendRequest, string, error) {
	// If template is specified, resolve it
	if req.TemplateID != "" || req.TemplateName != "" {
		return r.resolveTemplate(ctx, req)
	}

	// Validate raw content
	if req.Subject == "" && req.Body == "" && req.HTML == "" {
		return nil, "", fmt.Errorf("%w: subject, body or html is required", ErrInvalidRequest)
	}

	return &sendry.SendRequest{
		From:    req.From,
		To:      req.To,
		CC:      req.CC,
		BCC:     req.BCC,
		Subject: req.Subject,
		Body:    req.Body,
		HTML:    req.HTML,
		Headers: req.Headers,
	}, "", nil
}

// resolveTemplate loads and renders a template
func (r *EmailRouter) resolveTemplate(ctx context.Context, req *APISendRequest) (*sendry.SendRequest, string, error) {
	var tmpl *models.Template
	var err error

	if req.TemplateID != "" {
		tmpl, err = r.templates.GetByID(req.TemplateID)
	} else if req.TemplateName != "" {
		tmpl, err = r.templates.GetByName(req.TemplateName)
	}

	if err != nil {
		return nil, "", fmt.Errorf("template lookup failed: %w", err)
	}
	if tmpl == nil {
		return nil, "", ErrTemplateNotFound
	}

	// Get global variables
	globalVars, _ := r.settings.GetGlobalVariablesMap()

	// Merge variables (request data takes precedence)
	data := mergeVariables(globalVars, req.Data)

	// Add built-in variables
	if len(req.To) > 0 {
		data["email"] = req.To[0]
		data["recipient_email"] = req.To[0]
	}

	// Render template
	subject, err := renderVars("subject", tmpl.Subject, data, false)
	if err != nil {
		return nil, "", fmt.Errorf("render subject: %w", err)
	}
	html, err := renderVars("html", tmpl.HTML, data, true)
	if err != nil {
		return nil, "", fmt.Errorf("render html: %w", err)
	}
	preheader, err := renderVars("preheader", tmpl.Preheader, data, false)
	if err != nil {
		return nil, "", fmt.Errorf("render preheader: %w", err)
	}
	html = emailtpl.InsertPreheader(html, preheader)
	text, err := renderVars("text", tmpl.Text, data, false)
	if err != nil {
		return nil, "", fmt.Errorf("render text: %w", err)
	}

	if r.publicURL != "" || r.publicUploadURL != "" {
		html = rewriteAssetURLs(html, r.publicURL, r.publicUploadURL)
	}

	return &sendry.SendRequest{
		From:    req.From,
		To:      req.To,
		CC:      req.CC,
		BCC:     req.BCC,
		Subject: subject,
		HTML:    html,
		Body:    text,
		Headers: req.Headers,
	}, tmpl.ID, nil
}

// selectServer chooses a server based on strategy
func (r *EmailRouter) selectServer(domain string, servers []ServerInfo) *ServerInfo {
	if len(servers) == 1 {
		return &servers[0]
	}

	strategy := config.StrategyRoundRobin
	if r.cfg != nil && r.cfg.Strategy != "" {
		strategy = r.cfg.Strategy
	}

	switch strategy {
	case config.StrategyWeighted, config.StrategyWeightedRoundRobin:
		return r.weightedSelect(domain, servers)
	case config.StrategyFirstHealthy:
		return r.firstHealthySelect(servers)
	default:
		// round_robin; domain_affinity is not implemented yet and falls back here
		return r.roundRobinSelect(domain, servers)
	}
}

// roundRobinSelect selects server using round-robin
func (r *EmailRouter) roundRobinSelect(domain string, servers []ServerInfo) *ServerInfo {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := counterKey(domain, servers)
	counter := r.rrCounters[key]
	r.rrCounters[key] = (counter + 1) % len(servers)

	return &servers[counter]
}

// weightedSelect selects server based on weights
func (r *EmailRouter) weightedSelect(domain string, servers []ServerInfo) *ServerInfo {
	totalWeight := 0
	for _, s := range servers {
		if s.Weight > 0 {
			totalWeight += s.Weight
		}
	}
	if totalWeight == 0 {
		// All weights are zero: nothing to weigh, spread evenly
		return r.roundRobinSelect(domain, servers)
	}

	// Simple weighted selection (deterministic for now)
	r.mu.Lock()
	defer r.mu.Unlock()

	key := counterKey("_weighted", servers)
	counter := r.rrCounters[key]
	r.rrCounters[key] = (counter + 1) % totalWeight

	cumulative := 0
	for i := range servers {
		if servers[i].Weight <= 0 {
			continue
		}
		cumulative += servers[i].Weight
		if counter < cumulative {
			return &servers[i]
		}
	}

	return &servers[0]
}

// firstHealthySelect returns first server (assumes all are healthy)
func (r *EmailRouter) firstHealthySelect(servers []ServerInfo) *ServerInfo {
	return &servers[0]
}

// sendWithFailover attempts to send with failover to other servers
func (r *EmailRouter) sendWithFailover(ctx context.Context, req *sendry.SendRequest, servers []ServerInfo, primary *ServerInfo) (*sendry.SendResponse, string, error) {
	failoverEnabled := r.cfg != nil && r.cfg.Failover.Enabled
	maxRetries := 1
	if failoverEnabled && r.cfg.Failover.MaxRetries > 0 {
		maxRetries = r.cfg.Failover.MaxRetries
	}

	// Try primary first
	resp, err := primary.Client.Send(ctx, req)
	if err == nil {
		return resp, primary.Name, nil
	}

	r.logger.Warn("primary server failed", "server", primary.Name, "error", err)

	if !failoverEnabled || len(servers) <= 1 {
		return nil, primary.Name, fmt.Errorf("send failed on %s: %w", primary.Name, err)
	}

	// Failover to other servers
	tried := map[string]bool{primary.Name: true}
	for attempt := 0; attempt < maxRetries && attempt < len(servers)-1; attempt++ {
		for i := range servers {
			if tried[servers[i].Name] {
				continue
			}
			tried[servers[i].Name] = true

			r.logger.Info("failover attempt", "server", servers[i].Name, "attempt", attempt+1)

			resp, err = servers[i].Client.Send(ctx, req)
			if err == nil {
				return resp, servers[i].Name, nil
			}

			r.logger.Warn("failover server failed", "server", servers[i].Name, "error", err)
			break // Only try one server per attempt
		}
	}

	return nil, primary.Name, ErrAllServersFailed
}

// senderWithName puts the display name into the sender address, encoded for a
// message header. An empty name leaves the address as it was given.
func senderWithName(from, name string) (string, error) {
	name = strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(name))
	if name == "" {
		return from, nil
	}
	addr, err := mail.ParseAddress(from)
	if err != nil {
		return "", err
	}
	addr.Name = name
	return addr.String(), nil
}

// extractDomain extracts domain from email address
func extractDomain(email string) string {
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		// Handle "Name <email@domain>" format
		if idx := strings.Index(email, "<"); idx >= 0 {
			email = email[idx+1:]
			if idx := strings.Index(email, ">"); idx >= 0 {
				email = email[:idx]
			}
			parts = strings.Split(email, "@")
		}
	}
	if len(parts) != 2 {
		return ""
	}
	return strings.ToLower(parts[1])
}

// mergeVariables merges global and request variables
func mergeVariables(global map[string]string, data map[string]any) map[string]any {
	result := make(map[string]any)

	// Add global variables
	for k, v := range global {
		result[k] = v
	}

	// Override with request data
	for k, v := range data {
		result[k] = v
	}

	return result
}

func renderVars(name, src string, data map[string]any, html bool) (string, error) {
	if html {
		return emailtpl.RenderHTML(name, src, data)
	}
	return emailtpl.RenderText(name, src, data)
}

// rewriteAssetURLs expands relative /uploads/ and /static/ src attributes in
// rendered email HTML into absolute URLs. Uploads use publicUploadURL when
// configured, falling back to publicURL; static assets always use publicURL.
func rewriteAssetURLs(html, publicURL, publicUploadURL string) string {
	uploadsBase := strings.TrimRight(publicUploadURL, "/")
	if uploadsBase == "" {
		uploadsBase = strings.TrimRight(publicURL, "/")
	}
	if uploadsBase != "" {
		html = strings.ReplaceAll(html, `src="/uploads/`, `src="`+uploadsBase+`/uploads/`)
	}
	staticBase := strings.TrimRight(publicURL, "/")
	if staticBase != "" {
		html = strings.ReplaceAll(html, `src="/static/`, `src="`+staticBase+`/static/`)
	}
	return html
}
