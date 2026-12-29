package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/localtime"
	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/tracking"
)

// CampaignRedirect sends the old edit, variables and variants pages to the
// campaign wizard.
func (h *Handlers) CampaignRedirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/campaigns/"+r.PathValue("id"), http.StatusMovedPermanently)
}

func (h *Handlers) CampaignDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	details := map[string]any{}
	if c, err := h.campaigns.GetByID(id); err == nil && c != nil {
		details["name"] = c.Name
	}
	if err := h.campaigns.Delete(id); err != nil {
		h.logger.Error("failed to delete campaign", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to delete campaign")
		return
	}
	// email_events has no foreign key to campaigns
	if err := h.tracking.DeleteCampaignEvents(id); err != nil {
		h.logger.Error("failed to delete campaign events", "campaign_id", id, "error", err)
	}

	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r),
		"delete", "campaign", id, auditJSON(details))
	http.Redirect(w, r, "/campaigns", http.StatusSeeOther)
}

// CampaignLaunchRedirect sends the old launch page to the "when" step of the
// wizard; ?job=<id> (a scheduled launch to change) is kept.
func (h *Handlers) CampaignLaunchRedirect(w http.ResponseWriter, r *http.Request) {
	u := "/campaigns/" + r.PathValue("id") + "?step=check"
	if job := r.URL.Query().Get("job"); job != "" {
		u = "/campaigns/" + r.PathValue("id") + "?step=when&job=" + url.QueryEscape(job)
	}
	http.Redirect(w, r, u, http.StatusMovedPermanently)
}

// CampaignCopy makes a draft copy of a campaign and opens it.
func (h *Handlers) CampaignCopy(w http.ResponseWriter, r *http.Request) {
	suffix := " (copy)"
	if ck, err := r.Cookie("lang"); err == nil && ck.Value == "ru" {
		suffix = " (копия)"
	}

	cp, err := h.campaigns.Copy(r.PathValue("id"), suffix)
	if err != nil {
		h.logger.Error("failed to copy campaign", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to copy campaign")
		return
	}
	if cp == nil {
		h.error(w, r, http.StatusNotFound, "Campaign not found")
		return
	}

	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r),
		"copy", "campaign", cp.ID, auditJSON(map[string]any{"name": cp.Name, "copied_from": r.PathValue("id")}))
	http.Redirect(w, r, "/campaigns/"+cp.ID, http.StatusSeeOther)
}

// publicOrigin returns the public origin of unsubscribe and tracking links:
// the tracking base URL setting or server.public_url; "" if neither is set.
func (h *Handlers) publicOrigin() (string, error) {
	ts, err := h.settings.GetTrackingSettings()
	if err != nil {
		return "", err
	}
	return tracking.ResolveBaseURL(ts.BaseURL, h.cfg.Server.PublicURL), nil
}

// hasPublicOrigin reports whether unsubscribe and tracking links can be built.
// A settings load error is logged and counts as configured.
func (h *Handlers) hasPublicOrigin() bool {
	origin, err := h.publicOrigin()
	if err != nil {
		h.logger.Error("failed to load tracking settings", "error", err)
		return true
	}
	return origin != ""
}

// CampaignSendRedirect sends the old send page to the last step of the wizard.
func (h *Handlers) CampaignSendRedirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/campaigns/"+r.PathValue("id")+"?step=check", http.StatusMovedPermanently)
}

// launchPick is what the launch form has filled in: the choices of the
// scheduled launch being edited, or the ones just posted when the form comes
// back with an error. ScheduledUTC is RFC 3339 or "" for "now".
type launchPick struct {
	ListID       string
	Segment      string // JSON of the segment, "" for the whole list
	Servers      map[string]bool
	Strategy     string
	DryRun       bool
	DryRunLimit  int
	ScheduledUTC string
	AB           abParams
}

// defaultPick is a new launch: every server, no list, no pilot
func (h *Handlers) defaultPick() launchPick {
	servers := make(map[string]bool, len(h.cfg.Sendry.Servers))
	for _, s := range h.cfg.Sendry.Servers {
		servers[s.Name] = true
	}
	return launchPick{Servers: servers, DryRunLimit: defaultDryRunLimit, AB: defaultABParams()}
}

// defaultABParams is the A/B test of a new launch: on (it applies only with
// two versions), half of the audience, the winner automatically in a few hours.
// The metric is left to the page: opens when they are tracked, else clicks.
func defaultABParams() abParams {
	return abParams{On: true, Percent: defaultABPercent, Hours: defaultABHours}
}

// abParamsOf is the A/B test of a job as the launch form shows it
func abParamsOf(t models.ABTest) abParams {
	if !t.Enabled() {
		p := defaultABParams()
		p.On = false
		return p
	}
	return abParams{On: true, Percent: t.TestPercent, Metric: t.Metric, Manual: t.Manual,
		Days: t.WaitMinutes / (24 * 60), Hours: t.WaitMinutes / 60 % 24}
}

// pickAfterPilot fills the list and the segment of the last pilot of the
// campaign when it is the latest launch: the full send after a pilot goes to
// the same audience, and a segment left out would send to the whole list.
func (h *Handlers) pickAfterPilot(campaignID string, pick *launchPick) {
	jobs, _, err := h.jobs.List(models.JobListFilter{CampaignID: campaignID, Limit: 1})
	if err != nil {
		h.logger.Error("failed to load the last launch", "campaign_id", campaignID, "error", err)
		return
	}
	if len(jobs) == 0 || !jobs[0].DryRun {
		return
	}
	pick.ListID = jobs[0].RecipientListID
	pick.Segment = jobs[0].Segment
}

// pickFromJob is the form filled with a scheduled launch
func (h *Handlers) pickFromJob(job *models.SendJob) launchPick {
	var names []string
	if err := json.Unmarshal([]byte(job.Servers), &names); err != nil {
		h.logger.Error("job servers are not a JSON array", "job_id", job.ID, "error", err)
	}
	pick := launchPick{
		ListID:      job.RecipientListID,
		Segment:     job.Segment,
		Servers:     make(map[string]bool, len(names)),
		Strategy:    job.Strategy,
		DryRun:      job.DryRun,
		DryRunLimit: job.DryRunLimit,
		AB:          abParamsOf(job.AB),
	}
	if job.AB.Manual {
		pick.AB.Hours = defaultABHours // shown if switched to automatic
	}
	for _, name := range names {
		pick.Servers[name] = true
	}
	if job.ScheduledAt != nil {
		pick.ScheduledUTC = job.ScheduledAt.UTC().Format(time.RFC3339)
	}
	return pick
}

// activeVariants returns the variants that are sent (weight > 0), in order
func activeVariants(variants []models.CampaignVariant) []models.CampaignVariant {
	return repository.ActiveVariants(variants)
}

// The pilot (dry run) sends to the first recipients of the list only: this
// many without a number given, and never more than the maximum (the form
// says the same)
const (
	defaultDryRunLimit = 10
	maxDryRunLimit     = 100
)

// statusError is an error to answer a request with
type statusError struct {
	status  int
	message string
}

// jobParams are the send settings of a campaign send form
type jobParams struct {
	RecipientListID string
	// Segment narrows the list to the recipients matching its conditions;
	// nil sends to the whole list
	Segment *models.Segment
	// SegmentRaw is the segment field as posted, shown again when the form
	// is refused before the segment is parsed or because of it
	SegmentRaw  string
	Servers     []string
	Strategy    string
	DryRun      bool
	DryRunLimit int
	ScheduledAt *time.Time
	// AB is the A/B test as posted (ab_* fields); checked against the
	// campaign by abTest, which also drops it where it does not apply
	AB abParams
}

// abParams are the A/B test fields of the launch form
type abParams struct {
	On      bool // ab_test: test on a part, then the winner to the rest
	Percent int  // ab_test_percent: the test part, percent
	Metric  string
	Manual  bool // ab_decide=manual
	Days    int  // ab_wait_days
	Hours   int  // ab_wait_hours
}

// Defaults of a new A/B test on the launch form
const (
	defaultABPercent = 50
	defaultABHours   = 5
)

// parseJobParams reads and validates the send settings of a parsed form:
// recipient_list_id, segment, servers, strategy, dry_run, dry_run_limit,
// scheduled_at, tz and tz_offset.
func parseJobParams(r *http.Request) (jobParams, *statusError) {
	p := jobParams{
		RecipientListID: r.FormValue("recipient_list_id"),
		SegmentRaw:      strings.TrimSpace(r.FormValue("segment")),
		Servers:         r.Form["servers"],
		Strategy:        r.FormValue("strategy"),
	}
	// The pilot and the time are read first: a form refused for another field
	// must come back with them, or a scheduled launch would be sent at once on
	// the next submit
	p.DryRun = r.FormValue("dry_run") == "on"
	if p.DryRun {
		p.DryRunLimit, _ = strconv.Atoi(r.FormValue("dry_run_limit"))
		if p.DryRunLimit <= 0 {
			p.DryRunLimit = defaultDryRunLimit
		}
	}
	if scheduledAt := r.FormValue("scheduled_at"); scheduledAt != "" {
		t, err := parseScheduledAt(scheduledAt, r.FormValue("tz"), r.FormValue("tz_offset"))
		if err != nil {
			// Never fall back to sending right away; this error goes first,
			// as the form comes back without the time
			return p, &statusError{http.StatusBadRequest, "Invalid schedule time"}
		}
		p.ScheduledAt = &t
	}

	p.AB = abParams{
		On:      r.FormValue("ab_test") == "on",
		Metric:  r.FormValue("ab_metric"),
		Manual:  r.FormValue("ab_decide") == "manual",
		Percent: defaultABPercent,
		Hours:   defaultABHours,
	}
	if p.AB.On {
		p.AB.Percent, _ = strconv.Atoi(r.FormValue("ab_test_percent"))
		p.AB.Days, _ = strconv.Atoi(r.FormValue("ab_wait_days"))
		p.AB.Hours, _ = strconv.Atoi(r.FormValue("ab_wait_hours"))
	}

	if p.RecipientListID == "" {
		return p, &statusError{http.StatusBadRequest, "Recipient list is required"}
	}
	seg, err := models.ParseSegment(r.FormValue("segment"))
	if err != nil {
		return p, &statusError{http.StatusBadRequest, "Invalid segment: " + err.Error()}
	}
	seg.SetLocation(localtime.FromRequest(r))
	p.Segment = seg
	if len(p.Servers) == 0 {
		return p, &statusError{http.StatusBadRequest, "At least one server is required"}
	}

	if p.Strategy == "" {
		p.Strategy = jobStrategyRoundRobin
	}
	if p.Strategy != jobStrategyRoundRobin && p.Strategy != jobStrategyRandom && p.Strategy != jobStrategyWeighted {
		return p, &statusError{http.StatusBadRequest, "Unknown distribution strategy"}
	}

	if p.DryRun && p.DryRunLimit > maxDryRunLimit {
		return p, &statusError{http.StatusBadRequest, "The pilot sends to at most " + strconv.Itoa(maxDryRunLimit) + " recipients"}
	}
	return p, nil
}

// checkABTest validates the A/B test of a launch form for the campaign: its
// metric must be tracked, the test part and the wait must be in range. It is
// called only when the test is on and the launch is not a pilot.
func (h *Handlers) checkABTest(c *models.Campaign, variants []models.CampaignVariant, ab abParams) *statusError {
	if err := repository.CheckABTest(c, len(variants), repository.ABInput{
		Percent: ab.Percent, Metric: ab.Metric, Manual: ab.Manual, Days: ab.Days, Hours: ab.Hours,
	}, h.hasPublicOrigin()); err != nil {
		return &statusError{http.StatusBadRequest, err.Message}
	}
	return nil
}

// abTest is the A/B test of the job to create from the launch params: none
// for a pilot, a single version or the test switched off.
func abTest(p jobParams, variants []models.CampaignVariant) models.ABTest {
	if !p.AB.On || p.DryRun || len(variants) < 2 {
		return models.ABTest{}
	}
	return repository.NewABTest(repository.ABInput{
		Percent: p.AB.Percent, Metric: p.AB.Metric, Manual: p.AB.Manual, Days: p.AB.Days, Hours: p.AB.Hours,
	})
}

// startJob creates the send job of a campaign with an item per recipient of
// the list, and starts it unless it is scheduled. variants must not be empty.
func (h *Handlers) startJob(r *http.Request, c *models.Campaign, variants []models.CampaignVariant, p jobParams) (*models.SendJob, *statusError) {
	ab := abTest(p, variants)
	items, recipients, unsubscribed, perr := h.buildJobItems(variants, p, ab)
	if perr != nil {
		return nil, perr
	}

	// Create servers JSON
	serversJSON, _ := json.Marshal(p.Servers)

	// Create job
	job := &models.SendJob{
		CampaignID:      c.ID,
		RecipientListID: p.RecipientListID,
		Segment:         p.Segment.JSON(),
		Servers:         string(serversJSON),
		Strategy:        p.Strategy,
		DryRun:          p.DryRun,
		DryRunLimit:     p.DryRunLimit,
		TrackOpens:      c.TrackOpens && h.hasPublicOrigin(), // no pixel without the public origin
		ScheduledAt:     p.ScheduledAt,
		AB:              ab,
	}

	// The job, its items and its start are stored in one transaction; the
	// background worker picks up a running job
	if err := h.jobs.LaunchJob(job, items, unsubscribed, nil); err != nil {
		h.logger.Error("failed to create job", "error", err)
		return nil, &statusError{http.StatusInternalServerError, "Failed to create job"}
	}

	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r),
		"send", "campaign", c.ID, `{"job_id":"`+job.ID+`","recipients":`+strconv.Itoa(recipients)+`}`)
	return job, nil
}

// buildJobItems builds the items of a launch from the recipient list (narrowed
// by the segment, if any): one per
// active recipient (up to the dry-run limit) with the variant and server
// assigned, and skipped items for the unsubscribed ones passed over. The items
// have no JobID yet. It returns them with the number of active and of
// unsubscribed recipients; a list without active recipients is a 400.
// With an A/B test only a random test part of the recipients gets the
// versions, evenly whatever their weights; the rest are held items of the
// final part, without a variant until the winner is picked.
func (h *Handlers) buildJobItems(variants []models.CampaignVariant, p jobParams, ab models.ABTest) ([]models.SendJobItem, int, int, *statusError) {
	plan, err := h.recipients.PlanLaunch(repository.LaunchPlanSpec{
		ListID: p.RecipientListID, Segment: p.Segment, Limit: p.DryRunLimit,
		Variants: variants, Servers: p.Servers, Strategy: p.Strategy,
		Weights: h.cfg.Sendry.MultiSend.Weights, AB: ab,
	})
	var abErr *repository.ABTestError
	switch {
	case errors.Is(err, repository.ErrNoActiveRecipients):
		// Nobody to send to: an empty run would only show up as "completed"
		if p.Segment != nil {
			return nil, 0, 0, &statusError{http.StatusBadRequest, "No active recipients of the list match the segment"}
		}
		return nil, 0, 0, &statusError{http.StatusBadRequest, "The recipient list has no active recipients"}
	case errors.As(err, &abErr):
		return nil, 0, 0, &statusError{http.StatusBadRequest, abErr.Message}
	case err != nil:
		h.logger.Error("failed to get recipients", "error", err)
		return nil, 0, 0, &statusError{http.StatusInternalServerError, "Failed to get recipients"}
	}
	return plan.Items, plan.Recipients, plan.Unsubscribed, nil
}

// abTestPart picks the recipients of the test part of an A/B test at random
// (repository.ABTestPart); too few recipients for it is a 400.
func abTestPart(n, versions, percent int) ([]bool, *statusError) {
	inTest, err := repository.ABTestPart(n, versions, percent)
	if err != nil {
		return nil, &statusError{http.StatusBadRequest, err.Error()}
	}
	return inTest, nil
}

func (h *Handlers) CampaignJobs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	c, err := h.campaigns.GetByID(id)
	if err != nil || c == nil {
		h.error(w, r, http.StatusNotFound, "Campaign not found")
		return
	}

	// Get jobs for this campaign
	jobs, _, _ := h.jobs.List(models.JobListFilter{
		CampaignID: id,
		Limit:      50,
	})

	data := map[string]any{
		"Title":    c.Name + " - Runs",
		"Active":   "campaigns",
		"User":     h.getUserFromContext(r),
		"Campaign": c,
		"Jobs":     h.jobsWithStats(jobs),
	}

	// Engagement over all started launches; nothing to show before the first
	stats, err := h.tracking.CampaignStats(id)
	if err != nil {
		h.logger.Error("failed to load campaign tracking stats", "error", err)
	}
	if stats.Jobs > 0 {
		data["Tracking"] = trackingCards(c, stats, err)
	}

	h.render(w, r, "campaign_jobs", data)
}

// jobRecipients returns the active recipients of a list to send a job to, in
// list order, at most limit of them (0 = all), and the recipients unsubscribed
// in the list that were passed over to get them. With a segment only the
// recipients matching it are looked at. With a dry-run limit only the
// unsubscribed recipients met before the limit is reached are returned.
func (h *Handlers) jobRecipients(listID string, seg *models.Segment, limit int) ([]models.Recipient, []models.Recipient, error) {
	return h.recipients.JobRecipients(listID, seg, limit)
}

// Server distribution strategies of the campaign send form
const (
	jobStrategyRoundRobin = repository.StrategyRoundRobin
	jobStrategyRandom     = repository.StrategyRandom
	jobStrategyWeighted   = repository.StrategyWeighted
)

// serverPicker returns a function that yields server indexes for the job
// items: plain rotation, uniformly random, or in proportion to the
// sendry.multi_send.weights of the config.
func (h *Handlers) serverPicker(strategy string, servers []string) func() int {
	return repository.ServerPicker(strategy, servers, h.cfg.Sendry.MultiSend.Weights)
}

// smoothWeightedPicker is repository.SmoothWeightedPicker.
func smoothWeightedPicker(in []int) func() int { return repository.SmoothWeightedPicker(in) }

// parseScheduledAt parses the datetime-local value of the send form, entered
// in the browser's time zone: the IANA name tz, or else offset, the minutes
// of JS getTimezoneOffset (UTC minus local time) at that date; UTC when
// neither is usable. The result is in UTC, as scheduled jobs are compared
// with the database's UTC clock.
func parseScheduledAt(value, tz, offset string) (time.Time, error) {
	loc := time.UTC
	if l, err := time.LoadLocation(tz); tz != "" && tz != "Local" && err == nil {
		loc = l
	} else if m, err := strconv.Atoi(offset); err == nil && m > -16*60 && m < 16*60 {
		loc = time.FixedZone("", -m*60)
	}
	t, err := time.ParseInLocation("2006-01-02T15:04", value, loc)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}
