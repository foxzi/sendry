package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
	emailtpl "github.com/foxzi/sendry/internal/web/template"
	"github.com/foxzi/sendry/internal/web/tracking"
)

// Worker processes send jobs in the background
type Worker struct {
	cfg       *config.Config
	logger    *slog.Logger
	jobs      *repository.JobRepository
	sends     *repository.SendRepository
	campaigns *repository.CampaignRepository
	templates *repository.TemplateRepository
	settings  *repository.SettingsRepository
	tracking  *repository.TrackingRepository
	domains   *repository.DomainRepository
	rules     *repository.DeliveryRuleRepository
	sendry    *sendry.Manager

	batchSize    int
	pollInterval time.Duration
	concurrency  int

	// rowid of the last queued job item and send checked, so status tracking cycles through all of them
	queuedCursor     int64
	queuedSendCursor int64

	messagesPurgedAt time.Time

	// jobs already warned about sending without the public origin
	noOriginWarned sync.Map

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Config holds worker configuration
type Config struct {
	BatchSize    int
	PollInterval time.Duration
	Concurrency  int
}

// DefaultConfig returns default worker configuration
func DefaultConfig() Config {
	return Config{
		BatchSize:    10,
		PollInterval: 5 * time.Second,
		Concurrency:  5,
	}
}

// New creates a new worker
func New(cfg *config.Config, db *sql.DB, logger *slog.Logger, workerCfg Config) *Worker {
	ctx, cancel := context.WithCancel(context.Background())

	return &Worker{
		cfg:          cfg,
		logger:       logger.With("component", "worker"),
		jobs:         repository.NewJobRepository(db),
		sends:        repository.NewSendRepository(db),
		campaigns:    repository.NewCampaignRepository(db),
		templates:    repository.NewTemplateRepository(db),
		settings:     repository.NewSettingsRepository(db),
		tracking:     repository.NewTrackingRepository(db),
		domains:      repository.NewDomainRepository(db),
		rules:        repository.NewDeliveryRuleRepository(db),
		sendry:       sendry.NewManager(cfg.Sendry.Servers),
		batchSize:    workerCfg.BatchSize,
		pollInterval: workerCfg.PollInterval,
		concurrency:  workerCfg.Concurrency,
		ctx:          ctx,
		cancel:       cancel,
	}
}

// Start starts the worker
func (w *Worker) Start() {
	w.wg.Add(1)
	go w.run()
	w.logger.Info("worker started", "batch_size", w.batchSize, "poll_interval", w.pollInterval, "concurrency", w.concurrency)
}

// Stop stops the worker gracefully
func (w *Worker) Stop() {
	w.logger.Info("stopping worker...")
	w.cancel()
	w.wg.Wait()
	w.logger.Info("worker stopped")
}

func (w *Worker) run() {
	defer w.wg.Done()

	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.ctx.Done():
			return
		case <-ticker.C:
			w.processJobs()
		}
	}
}

func (w *Worker) processJobs() {
	// Check for scheduled jobs that are due to run
	w.startScheduledJobs()

	// Track status of queued items and API sends
	w.trackQueuedItems()
	w.trackQueuedSends()
	w.cleanUpRetries()

	// Get all running jobs
	jobs, err := w.jobs.GetRunningJobs()
	if err != nil {
		w.logger.Error("failed to get running jobs", "error", err)
		return
	}

	for _, job := range jobs {
		select {
		case <-w.ctx.Done():
			return
		default:
			w.processJob(&job)
		}
	}
}

// trackQueuedItems checks status of queued items via Sendry API
func (w *Worker) trackQueuedItems() {
	limit := w.batchSize * 2
	items, lastRowID, err := w.jobs.GetQueuedItems(w.queuedCursor, limit)
	if err != nil {
		w.logger.Error("failed to get queued items", "error", err)
		return
	}

	// Start over from the oldest item once the end of the queue is reached
	if len(items) < limit {
		w.queuedCursor = 0
	} else {
		w.queuedCursor = lastRowID
	}

	for _, item := range items {
		select {
		case <-w.ctx.Done():
			return
		default:
		}

		client, err := w.sendry.GetClient(item.ServerName)
		if err != nil {
			continue
		}

		status, err := client.GetStatus(w.ctx, item.SendryMsgID)
		if err != nil {
			w.logger.Debug("failed to get status", "item_id", item.ID, "sendry_id", item.SendryMsgID, "error", err)
			continue
		}

		newStatus, errorMsg, changed := deliveryUpdate(item.Status, item.Error, status)
		if changed {
			if err := w.jobs.UpdateItemStatus(item.ID, newStatus, item.SendryMsgID, errorMsg); err != nil {
				w.logger.Error("failed to update item status", "item_id", item.ID, "error", err)
			} else {
				w.logger.Debug("status updated", "item_id", item.ID, "old", item.Status, "new", newStatus)
			}
		}
	}
}

// trackQueuedSends checks delivery status of API sends accepted by Sendry
func (w *Worker) trackQueuedSends() {
	limit := w.batchSize * 2
	sends, lastRowID, err := w.sends.GetQueuedSends(w.queuedSendCursor, limit)
	if err != nil {
		w.logger.Error("failed to get queued sends", "error", err)
		return
	}

	// Start over from the oldest send once the end of the queue is reached
	if len(sends) < limit {
		w.queuedSendCursor = 0
	} else {
		w.queuedSendCursor = lastRowID
	}

	for _, send := range sends {
		select {
		case <-w.ctx.Done():
			return
		default:
		}

		client, err := w.sendry.GetClient(send.ServerName)
		if err != nil {
			continue
		}

		status, err := client.GetStatus(w.ctx, send.ServerMsgID)
		if err != nil {
			w.logger.Debug("failed to get send status", "send_id", send.ID, "sendry_id", send.ServerMsgID, "error", err)
			continue
		}

		newStatus, errorMsg, changed := deliveryUpdate(send.Status, send.ErrorMessage, status)
		if !changed {
			continue
		}

		if newStatus == models.SendStatusFailed {
			retried, err := w.retryElsewhere(send.ID, errorMsg)
			if err != nil {
				w.logger.Error("failed to send the email again through another server", "send_id", send.ID, "error", err)
			}
			if retried || err != nil {
				continue
			}
		}

		var sentAt *time.Time
		if newStatus == models.SendStatusSent {
			now := time.Now()
			sentAt = &now
		}
		if err := w.sends.UpdateStatus(send.ID, newStatus, errorMsg, send.ServerMsgID, sentAt); err != nil {
			w.logger.Error("failed to update send status", "send_id", send.ID, "error", err)
		} else {
			if newStatus != models.SendStatusQueued {
				if err := w.sends.DeleteMessage(send.ID); err != nil {
					w.logger.Error("failed to delete the kept message", "send_id", send.ID, "error", err)
				}
			}
			w.logger.Debug("send status updated", "send_id", send.ID, "old", send.Status, "new", newStatus)
		}
	}
}

// deliveryUpdate returns the local status and error for a queued message from its Sendry status,
// and whether the record has to be updated. Deferred messages stay queued but keep the last
// delivery error, so problems are visible before the message finally fails.
func deliveryUpdate(curStatus, curError string, status *sendry.StatusResponse) (string, string, bool) {
	newStatus := mapSendryStatus(status.Status)
	if newStatus == "" {
		return "", "", false
	}

	errorMsg := ""
	if newStatus != "sent" {
		errorMsg = status.LastError
	}

	return newStatus, errorMsg, newStatus != curStatus || errorMsg != curError
}

// mapSendryStatus maps Sendry API status to local status
func mapSendryStatus(status string) string {
	switch status {
	case "queued", "pending", "processing", "sending", "deferred":
		return "queued"
	case "sent", "delivered":
		return "sent"
	case "failed", "rejected":
		return "failed"
	case "bounced":
		return "failed"
	default:
		return ""
	}
}

// abStep moves the A/B test of a job whose test part has been sent: it starts
// the wait for the winner, and when the wait is over picks the winner and
// releases the held items of the final part with it. A test with the manual
// decision waits for a person (handlers.JobABWinner); so does an automatic one
// whose results have no opens (clicks) to pick by.
func (w *Worker) abStep(job *models.SendJob) {
	ab := job.AB
	if !ab.Enabled() || ab.Decided() || ab.Manual {
		return
	}
	now := time.Now()
	if ab.DecideAt == nil {
		at := now.Add(time.Duration(ab.WaitMinutes) * time.Minute)
		if err := w.jobs.SetABDecideAt(job.ID, at); err != nil {
			w.logger.Error("failed to start the A/B test wait", "job_id", job.ID, "error", err)
			return
		}
		w.logger.Info("A/B test part sent, waiting for the winner", "job_id", job.ID, "decide_at", at)
		return
	}
	if now.Before(*ab.DecideAt) {
		return
	}

	results, err := w.tracking.ABResults(job.ID)
	if err != nil {
		w.logger.Error("failed to count A/B test results", "job_id", job.ID, "error", err)
		return
	}
	if !models.ABHasSignal(results, ab.Metric) {
		// Nothing sent or no opens/clicks at all: every version has 0, an
		// automatic pick would send version A by chance. A person decides.
		if err := w.jobs.SetABManual(job.ID); err != nil {
			w.logger.Error("failed to switch the A/B test to the manual decision", "job_id", job.ID, "error", err)
			return
		}
		w.logger.Warn("A/B test has no results to pick the winner by, waiting for a manual choice",
			"job_id", job.ID, "metric", ab.Metric)
		return
	}
	best := models.ABWinner(results, ab.Metric)
	winner := results[best]
	n, err := w.jobs.ReleaseABHeld(job.ID, winner.VariantID)
	if errors.Is(err, repository.ErrABDecided) {
		return // picked by a person meanwhile
	}
	if err != nil {
		w.logger.Error("failed to send the A/B test winner", "job_id", job.ID, "error", err)
		return
	}
	w.logger.Info("A/B test winner picked", "job_id", job.ID, "variant", winner.VariantName,
		"metric", ab.Metric, "rate", winner.Rate(ab.Metric), "final_items", n)
}

// startScheduledJobs checks for scheduled jobs that are due and starts them
func (w *Worker) startScheduledJobs() {
	scheduledJobs, err := w.jobs.GetScheduledJobsDue()
	if err != nil {
		w.logger.Error("failed to get scheduled jobs", "error", err)
		return
	}

	for _, job := range scheduledJobs {
		select {
		case <-w.ctx.Done():
			return
		default:
		}

		// Guarded: a job cancelled or rescheduled since the list was read stays as is
		started, err := w.jobs.StartDueJob(job.ID)
		if err != nil {
			w.logger.Error("failed to start scheduled job", "job_id", job.ID, "error", err)
			continue
		}
		if !started {
			continue
		}

		w.logger.Info("started scheduled job", "job_id", job.ID, "campaign", job.CampaignName, "scheduled_at", job.ScheduledAt)
	}
}

// jobRunning re-reads the status of a job: the one the worker holds can be
// stale after a pause or cancel. On an error it says no, nothing is sent.
func (w *Worker) jobRunning(id string) bool {
	st, err := w.jobs.JobStatus(id)
	if err != nil {
		w.logger.Error("failed to read job status", "job_id", id, "error", err)
		return false
	}
	return st == "running"
}

func (w *Worker) processJob(job *models.SendJob) {
	if !w.jobRunning(job.ID) {
		return
	}
	// Get pending items
	items, err := w.jobs.GetPendingItems(job.ID, w.batchSize)
	if err != nil {
		w.logger.Error("failed to get pending items", "job_id", job.ID, "error", err)
		return
	}

	if len(items) == 0 {
		// No more pending items, check if job is complete
		stats, err := w.jobs.GetStats(job.ID)
		if err != nil {
			w.logger.Error("failed to get job stats", "job_id", job.ID, "error", err)
			return
		}

		if stats.Pending == 0 && stats.Held > 0 {
			// The test part of the A/B test is sent, the rest waits for the winner
			w.abStep(job)
			return
		}
		if stats.Pending == 0 {
			// Job complete
			status := "completed"
			if stats.Failed > 0 && stats.Sent == 0 {
				status = "failed"
			}
			// guarded: a job paused or cancelled since it was read stays so
			var se *repository.JobStatusError
			if err := w.jobs.FinishJob(job.ID, status); errors.As(err, &se) {
				w.logger.Info("job not finished, it is no longer running", "job_id", job.ID, "status", se.Status)
			} else if err != nil {
				w.logger.Error("failed to update job status", "job_id", job.ID, "error", err)
			} else {
				w.logger.Info("job completed", "job_id", job.ID, "status", status, "sent", stats.Sent, "failed", stats.Failed)
			}
		}
		return
	}

	// The unsubscribe link and opens/clicks tracking need the public origin.
	// Without it mail is sent with no unsubscribe link and no tracking.
	env, err := w.loadTrackingEnv()
	if err != nil {
		w.logger.Error("failed to load tracking settings, job items stay pending", "job_id", job.ID, "error", err)
		return
	}
	if env == nil {
		if _, warned := w.noOriginWarned.LoadOrStore(job.ID, true); !warned {
			w.logger.Warn("public URL is not configured (tracking base URL or server.public_url), "+
				"campaign mail goes without unsubscribe links, List-Unsubscribe headers and tracking", "job_id", job.ID)
		}
	}

	// Get variants for this campaign
	variants, err := w.campaigns.GetVariants(job.CampaignID)
	if err != nil {
		w.logger.Error("failed to get variants", "job_id", job.ID, "error", err)
		return
	}

	// The campaign settings are frozen for the job when it is set running (the
	// launch, the start of a scheduled job, a restart). A job without them
	// (running at upgrade time, or a retry dropped them) freezes here, on its
	// next batch: editing the campaign mid-run changes only future launches
	settings, err := w.jobs.GetCampaignSettings(job.ID)
	if err != nil {
		w.logger.Error("failed to load frozen campaign settings", "job_id", job.ID, "error", err)
		return
	}
	if settings == nil {
		settings, err = w.jobs.FreezeJobSettings(job.ID)
		if err != nil || settings == nil {
			w.logger.Error("failed to freeze campaign settings, job items stay pending", "job_id", job.ID, "error", err)
			return
		}
	}
	campaign := settings.Campaign()

	variantMap := make(map[string]*models.CampaignVariant)
	for i := range variants {
		// a variant added after the freeze keeps its own subject override
		if so, ok := settings.SubjectOverrides[variants[i].ID]; ok {
			variants[i].SubjectOverride = so
		}
		variantMap[variants[i].ID] = &variants[i]
	}

	// Global variables as the job froze them (a snapshot without them reads the live ones)
	globalVars := settings.GlobalVariables
	if globalVars == nil {
		globalVars, err = w.settings.GetGlobalVariablesMap()
		if err != nil {
			w.logger.Error("failed to get global variables", "job_id", job.ID, "error", err)
			globalVars = make(map[string]string)
		}
	}

	// Parse campaign variables
	var campaignVars map[string]string
	if campaign.Variables != "" {
		if err := json.Unmarshal([]byte(campaign.Variables), &campaignVars); err != nil {
			w.logger.Error("failed to parse campaign variables", "job_id", job.ID, "error", err)
		}
	}

	// Templates are frozen per job when a variant sends its first message, so
	// an edit of the template mid-job changes neither the mail nor the data-sl
	// link numbers the click map snapshot was built with
	frozen, err := w.jobs.GetVariantTemplates(job.ID)
	if err != nil {
		w.logger.Error("failed to load frozen templates", "job_id", job.ID, "error", err)
		return
	}
	tried := map[string]bool{}
	for _, item := range items {
		variant := variantMap[item.VariantID]
		if variant == nil || frozen[variant.ID] != nil || tried[variant.ID] {
			continue
		}
		tried[variant.ID] = true
		if t := w.freezeVariant(job, variant, globalVars, campaignVars); t != nil {
			frozen[variant.ID] = t
		}
	}

	// Process items concurrently
	sem := make(chan struct{}, w.concurrency)
	var wg sync.WaitGroup

	for _, item := range items {
		select {
		case <-w.ctx.Done():
			return
		default:
		}

		sem <- struct{}{}
		// a pause or cancel stops the items not yet started; the remaining
		// ones stay pending
		if !w.jobRunning(job.ID) {
			<-sem
			break
		}
		wg.Add(1)

		go func(item models.SendJobItem) {
			defer func() {
				<-sem
				wg.Done()
			}()

			w.processItem(&item, campaign, variantMap, frozen, env, globalVars, campaignVars)
		}(item)
	}

	wg.Wait()

	// Update job stats
	stats, err := w.jobs.GetStats(job.ID)
	if err == nil {
		if err := w.jobs.UpdateStats(job.ID, stats); err != nil {
			w.logger.Error("failed to update job stats", "job_id", job.ID, "error", err)
		}
	}
}

func (w *Worker) processItem(
	item *models.SendJobItem,
	campaign *models.Campaign,
	variantMap map[string]*models.CampaignVariant,
	frozen map[string]*models.JobVariantTemplate,
	env *trackingEnv,
	globalVars map[string]string,
	campaignVars map[string]string,
) {
	// Get variant
	variant, ok := variantMap[item.VariantID]
	if !ok {
		w.updateItemFailed(item.ID, "variant not found")
		return
	}

	// Get the template frozen for this job
	tmpl, ok := frozen[variant.ID]
	if !ok || tmpl == nil {
		w.updateItemFailed(item.ID, "template not found")
		return
	}

	// Get Sendry client
	client, err := w.sendry.GetClient(item.ServerName)
	if err != nil {
		w.updateItemFailed(item.ID, "server not found: "+item.ServerName)
		return
	}

	// Build merged variables map (priority: recipient > campaign > global)
	vars := mergeVariables(globalVars, campaignVars, item.RecipientVariables)

	// Add built-in variables
	vars["email"] = item.Email
	vars["recipient_email"] = item.Email
	if item.RecipientName != "" {
		vars["name"] = item.RecipientName
		vars["recipient_name"] = item.RecipientName
	}

	// Built-in unsubscribe link; set last so recipient or campaign variables cannot override it
	vars["unsubscribe_url"] = env.unsubscribeURL(item.ID, item.RecipientID)

	// Build email subject with variable substitution
	subjectSrc := tmpl.Subject
	if variant.SubjectOverride != "" {
		subjectSrc = variant.SubjectOverride
	}
	subject, err := renderTextTemplate("subject", subjectSrc, vars)
	if err != nil {
		w.updateItemFailed(item.ID, "render subject: "+err.Error())
		return
	}

	preheader, err := renderTextTemplate("preheader", tmpl.Preheader, vars)
	if err != nil {
		w.updateItemFailed(item.ID, "render preheader: "+err.Error())
		return
	}

	// Without the public origin there is no unsubscribe link: drop the links
	// and text lines that would carry it
	htmlSrc, textSrc := tmpl.HTML, tmpl.Text
	if env == nil {
		htmlSrc = tracking.RemoveUnsubscribeLinks(htmlSrc)
		textSrc = tracking.RemoveUnsubscribeLines(textSrc)
	}

	// Render HTML (links already numbered) and text with variable substitution
	html, err := buildCampaignHTML(htmlSrc, preheader, vars, env, campaign, item.ID)
	if err != nil {
		w.updateItemFailed(item.ID, "render html: "+err.Error())
		return
	}
	text, err := renderTextTemplate("text", textSrc, vars)
	if err != nil {
		w.updateItemFailed(item.ID, "render text: "+err.Error())
		return
	}

	// Build email request
	req := &sendry.SendRequest{
		From:    formatFrom(campaign.FromEmail, campaign.FromName),
		To:      []string{item.Email},
		Subject: subject,
		Body:    text,
		HTML:    html,
	}

	req.Headers = campaignHeaders(campaign, env, item.ID, item.RecipientID)

	// Send email
	resp, err := client.Send(w.ctx, req)
	if err != nil {
		w.updateItemFailed(item.ID, err.Error())
		w.logger.Debug("failed to send email", "item_id", item.ID, "email", item.Email, "error", err)
		return
	}

	// Update item as queued
	if err := w.jobs.UpdateItemStatus(item.ID, "queued", resp.ID, ""); err != nil {
		w.logger.Error("failed to update item status", "item_id", item.ID, "error", err)
		return
	}

	w.logger.Debug("email queued", "item_id", item.ID, "email", item.Email, "sendry_id", resp.ID)
}

func mergeVariables(global, campaign map[string]string, recipientJSON string) map[string]any {
	result := make(map[string]any)

	// Start with global variables (lowest priority)
	for k, v := range global {
		result[k] = v
	}

	// Add campaign variables (medium priority)
	for k, v := range campaign {
		result[k] = v
	}

	if recipientJSON != "" {
		var recipientVars map[string]any
		if err := json.Unmarshal([]byte(recipientJSON), &recipientVars); err == nil {
			for k, v := range recipientVars {
				result[k] = v
			}
		} else {
			var flat map[string]string
			if err := json.Unmarshal([]byte(recipientJSON), &flat); err == nil {
				for k, v := range flat {
					result[k] = v
				}
			}
		}
	}

	return result
}

func renderTemplate(name, src string, vars map[string]any) (string, error) {
	return emailtpl.RenderHTML(name, src, vars)
}

func renderTextTemplate(name, src string, vars map[string]any) (string, error) {
	return emailtpl.RenderText(name, src, vars)
}

func (w *Worker) updateItemFailed(itemID, errorMsg string) {
	if err := w.jobs.UpdateItemStatus(itemID, "failed", "", errorMsg); err != nil {
		w.logger.Error("failed to update item status", "item_id", itemID, "error", err)
	}
}

func formatFrom(email, name string) string {
	if name == "" {
		return email
	}
	return name + " <" + email + ">"
}

// trackingEnv is the public origin and token signer of campaign mail: the
// unsubscribe link and opens/clicks tracking need it; mail goes without them
// when it is not configured.
type trackingEnv struct {
	baseURL string
	signer  *tracking.Signer
}

// loadTrackingEnv loads tracking settings and the token signer. It returns
// (nil, nil) when no public origin (tracking base URL or server.public_url)
// is configured.
func (w *Worker) loadTrackingEnv() (*trackingEnv, error) {
	ts, err := w.settings.GetTrackingSettings()
	if err != nil {
		return nil, err
	}
	if ts == nil || ts.Secret == "" {
		return nil, errors.New("tracking secret is missing")
	}
	base := tracking.ResolveBaseURL(ts.BaseURL, w.cfg.Server.PublicURL)
	if base == "" {
		return nil, nil
	}
	return &trackingEnv{baseURL: base, signer: tracking.NewSigner([]byte(ts.Secret))}, nil
}

// unsubscribeURL returns the signed unsubscribe link of a job item, or "" without env.
// The recipient id keeps the link working after the item is deleted.
func (e *trackingEnv) unsubscribeURL(itemID, recipientID string) string {
	if e == nil {
		return ""
	}
	return tracking.UnsubscribeURL(e.baseURL, e.signer, models.SourceJobItem, itemID, recipientID)
}

// buildCampaignHTML renders numbered template HTML with the recipient variables
// and applies open/click tracking and UTM, as the campaign asks. UTM does not
// depend on click tracking. A nil env only strips the numbering (and adds UTM).
func buildCampaignHTML(numbered, preheader string, vars map[string]any, env *trackingEnv, campaign *models.Campaign, itemID string) (string, error) {
	html, err := renderTemplate("html", numbered, vars)
	if err != nil {
		return "", err
	}

	// Before tracking, so the final HTML carries it
	html = emailtpl.InsertPreheader(html, preheader)

	opts := tracking.Options{SourceType: models.SourceJobItem, SourceID: itemID}
	if env != nil {
		opts.BaseURL = env.baseURL
		opts.Signer = env.signer
		opts.TrackOpens = campaign.TrackOpens
		opts.TrackClicks = campaign.TrackClicks
	}
	if campaign.AddUTM {
		opts.UTM = &tracking.UTM{
			Source:   "email",
			Medium:   "email",
			Campaign: campaign.Name,
			SC:       campaign.ID,
			SR:       itemID,
			AddSL:    true,
		}
	}
	return tracking.Apply(html, opts), nil
}

// campaignHeaders returns the extra headers of campaign mail: Reply-To and the
// List-Unsubscribe pair. Returns nil when there are none.
func campaignHeaders(campaign *models.Campaign, env *trackingEnv, itemID, recipientID string) map[string]string {
	headers := map[string]string{}
	if campaign.ReplyTo != "" {
		headers["Reply-To"] = campaign.ReplyTo
	}
	if env != nil {
		for k, v := range tracking.ListUnsubscribeHeaders(env.unsubscribeURL(itemID, recipientID)) {
			headers[k] = v
		}
	}
	if len(headers) == 0 {
		return nil
	}
	return headers
}

// freezeVariant loads the current template of a variant, numbers its links
// and stores it as the job's frozen source together with the click map
// snapshot. Returns nil if the template is missing. A failed save is only
// logged: the batch is still sent with this source.
func (w *Worker) freezeVariant(
	job *models.SendJob,
	variant *models.CampaignVariant,
	globalVars map[string]string,
	campaignVars map[string]string,
) *models.JobVariantTemplate {
	tmpl, err := w.templates.GetByID(variant.TemplateID)
	if err != nil || tmpl == nil {
		w.logger.Error("failed to get template", "job_id", job.ID, "template_id", variant.TemplateID, "error", err)
		return nil
	}

	t := &models.JobVariantTemplate{
		VariantID:       variant.ID,
		TemplateID:      tmpl.ID,
		TemplateVersion: tmpl.CurrentVersion,
		Subject:         tmpl.Subject,
		Preheader:       tmpl.Preheader,
		HTML:            tracking.NumberLinks(tmpl.HTML),
		Text:            tmpl.Text,
	}

	snap := &models.JobVariantSnapshot{
		JobID:       job.ID,
		VariantID:   variant.ID,
		VariantName: variant.Name,
		HTML:        t.HTML,
		Links:       tracking.ExtractLinks(t.HTML),
	}
	if html, err := renderTemplate("html", t.HTML, snapshotVars(globalVars, campaignVars)); err != nil {
		w.logger.Error("failed to render snapshot", "job_id", job.ID, "variant_id", variant.ID, "error", err)
	} else {
		snap.HTML = html
	}

	if err := w.jobs.FreezeVariantTemplate(snap, t); err != nil {
		w.logger.Error("failed to save snapshot", "job_id", job.ID, "variant_id", variant.ID, "error", err)
	}
	return t
}

// snapshotVars are the variables the click map snapshot is rendered with:
// global and campaign variables, and placeholders instead of recipient data,
// so no personal data of a real recipient is stored.
func snapshotVars(global, campaign map[string]string) map[string]any {
	vars := mergeVariables(global, campaign, "")
	for _, k := range []string{"email", "recipient_email", "name", "recipient_name"} {
		vars[k] = "{{" + k + "}}"
	}
	vars["unsubscribe_url"] = "#"
	return vars
}
