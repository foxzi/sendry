package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// The campaigns UI is a step-by-step wizard; this file holds its pages and the
// JSON endpoints of create and send.

// w2MaxVersions is how many versions of the email the wizard offers;
// the page script has the same constant.
const w2MaxVersions = 2

// CampaignList lists campaigns with links to the wizard (GET /campaigns).
func (h *Handlers) CampaignList(w http.ResponseWriter, r *http.Request) {
	search := r.URL.Query().Get("search")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	limit := 20
	campaigns, total, err := h.campaigns.List(models.CampaignListFilter{Search: search, Limit: limit, Offset: (page - 1) * limit})
	if err != nil {
		h.logger.Error("failed to list campaigns", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load campaigns")
		return
	}
	h.render(w, r, "campaigns", map[string]any{
		"Title":      "Campaigns",
		"Active":     "campaigns",
		"User":       h.getUserFromContext(r),
		"Campaigns":  campaigns,
		"Total":      total,
		"Page":       page,
		"TotalPages": (total + limit - 1) / limit,
		"Search":     search,
	})
}

// CampaignNew is the wizard for a new campaign (GET /campaigns/new).
func (h *Handlers) CampaignNew(w http.ResponseWriter, r *http.Request) {
	hasOrigin := h.hasPublicOrigin()
	c := &models.Campaign{TrackOpens: hasOrigin, TrackClicks: hasOrigin}
	h.campaign2Page(w, r, "create", c)
}

// CampaignView is the wizard for an existing campaign (GET /campaigns/{id}).
func (h *Handlers) CampaignView(w http.ResponseWriter, r *http.Request) {
	c, err := h.campaigns.GetByID(r.PathValue("id"))
	if err != nil {
		h.logger.Error("failed to get campaign", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load campaign")
		return
	}
	if c == nil {
		h.error(w, r, http.StatusNotFound, "Campaign not found")
		return
	}
	h.campaign2Page(w, r, "edit", c)
}

// campaignRunState says whether the campaign has a launch in progress: the
// status of a running or paused job ("" when none), and whether a scheduled
// launch has not started yet. A job in progress keeps the campaign settings it
// froze at its first email; a scheduled one takes the edited ones.
func (h *Handlers) campaignRunState(campaignID string) (runStatus string, hasScheduled bool) {
	jobs, err := h.campaigns.UnfinishedJobs(campaignID)
	if err != nil {
		h.logger.Error("failed to list unfinished jobs", "campaign_id", campaignID, "error", err)
		return "", false
	}
	for _, j := range jobs {
		switch j.Status {
		case "scheduled":
			hasScheduled = true
		case "running":
			runStatus = "running"
		case "paused":
			if runStatus == "" {
				runStatus = "paused"
			}
		}
	}
	return runStatus, hasScheduled
}

type w2Version struct {
	TemplateID string `json:"templateId"`
	Subject    string `json:"subject"`
}

type w2Job struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	DryRun    bool   `json:"dryRun"`
	CreatedAt string `json:"createdAt"`
}

// campaign2Page renders the wizard; everything the script needs goes in one
// config object (Config), the page itself is an empty shell.
func (h *Handlers) campaign2Page(w http.ResponseWriter, r *http.Request, mode string, c *models.Campaign) {
	data, err := h.campaignFlowData(r, mode, c)
	if err != nil {
		h.logger.Error("failed to build the campaign page", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load the page")
		return
	}

	content := data["Content"].(CampaignContent)
	versions := []w2Version{}
	if content.ATemplateID != "" {
		versions = append(versions, w2Version{content.ATemplateID, content.ASubject})
	}
	if content.HasB {
		versions = append(versions, w2Version{content.BTemplateID, content.BSubject})
	}

	data["RunStatus"], data["HasScheduled"] = "", false
	if mode == "edit" {
		data["RunStatus"], data["HasScheduled"] = h.campaignRunState(c.ID)
	}

	pick := h.defaultPick()
	jobs := []w2Job{}
	var editJob map[string]any
	if mode == "edit" {
		h.pickAfterPilot(c.ID, &pick)
		// ?job=<id>: change a scheduled launch of this campaign; any other job is a 404
		if jobID := r.URL.Query().Get("job"); jobID != "" {
			job, err := h.jobs.GetByID(jobID)
			if err != nil {
				h.logger.Error("failed to get job", "error", err)
				h.error(w, r, http.StatusInternalServerError, "Failed to load launch")
				return
			}
			if job == nil || job.CampaignID != c.ID || job.Status != "scheduled" {
				h.error(w, r, http.StatusNotFound, "Scheduled launch not found")
				return
			}
			pick = h.pickFromJob(job)
			editJob = map[string]any{"id": job.ID, "scheduledAt": pick.ScheduledUTC, "dryRun": job.DryRun, "dryRunLimit": job.DryRunLimit}
		}
		list, _, err := h.jobs.List(models.JobListFilter{CampaignID: c.ID, Limit: 8})
		if err != nil {
			h.logger.Error("failed to list jobs", "campaign_id", c.ID, "error", err)
		}
		for _, j := range list {
			jobs = append(jobs, w2Job{ID: j.ID, Status: j.Status, DryRun: j.DryRun, CreatedAt: j.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")})
		}
	}

	// the winner is picked by a tracked metric: opens when they are tracked,
	// else clicks; neither means no test (as on the launch page)
	origin := h.hasPublicOrigin()
	if pick.AB.Metric == "" {
		if c.TrackOpens && origin {
			pick.AB.Metric = models.ABMetricOpens
		} else if c.TrackClicks && origin {
			pick.AB.Metric = models.ABMetricClicks
		}
	}
	serverList := make([]map[string]string, 0, len(h.cfg.Sendry.Servers))
	picked := []string{}
	for _, s := range h.cfg.Sendry.Servers {
		serverList = append(serverList, map[string]string{"name": s.Name, "env": s.Env})
		if pick.Servers[s.Name] {
			picked = append(picked, s.Name)
		}
	}

	type tpl struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Folder  string `json:"folder"`
		Subject string `json:"subject"`
		Unsub   bool   `json:"unsub"`
	}
	templates := []tpl{}
	for _, t := range data["Templates"].([]WizardTemplate) {
		templates = append(templates, tpl{t.ID, t.Name, t.Folder, t.Subject, t.HasUnsubscribe})
	}
	type listInfo struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Active int    `json:"active"`
		Total  int    `json:"total"`
	}
	lists := []listInfo{}
	for _, l := range data["RecipientLists"].([]models.RecipientList) {
		lists = append(lists, listInfo{l.ID, l.Name, l.ActiveCount, l.TotalCount})
	}
	vars := []map[string]string{}
	for _, v := range data["Variables"].([]VarPair) {
		vars = append(vars, map[string]string{"k": v.Key, "v": v.Value})
	}

	strategy := pick.Strategy
	if strategy == "" {
		strategy = jobStrategyRoundRobin
	}
	data["Config"] = map[string]any{
		"job":         editJob,
		"mode":        mode,
		"campaignId":  c.ID,
		"noPublicURL": !origin,
		"isAdmin":     middleware.GetUserRole(r) == "admin",
		"userEmail":   data["UserEmail"],
		"domains":     data["SenderDomains"],
		"maxVersions": w2MaxVersions,
		"campaign": map[string]any{
			"name": c.Name, "description": c.Description,
			"fromName": c.FromName, "fromEmail": c.FromEmail, "replyTo": c.ReplyTo,
			"trackOpens": c.TrackOpens, "trackClicks": c.TrackClicks, "addUTM": c.AddUTM,
			"vars": vars,
		},
		"versions":  versions,
		"templates": templates,
		"folders":   data["Folders"],
		"lists":     lists,
		"servers":   serverList,
		"jobs":      jobs,
		"pick": map[string]any{
			"listId": pick.ListID, "segment": pick.Segment, "servers": picked, "strategy": strategy,
			"dryRunLimit": pick.DryRunLimit,
			"ab": map[string]any{
				"on": pick.AB.On, "percent": pick.AB.Percent, "metric": pick.AB.Metric,
				"manual": pick.AB.Manual, "days": pick.AB.Days, "hours": pick.AB.Hours,
			},
		},
	}
	if mode == "create" {
		data["Title"] = "New campaign"
	}
	data["Active"] = "campaigns"
	h.render(w, r, "campaign_wizard", data)
}

// CampaignCreate creates a campaign and answers with JSON: {"id": "..."} or
// {"error": "..."} (POST /campaigns).
func (h *Handlers) CampaignCreate(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, msg string) {
		h.logger.Warn("campaign not created", "status", status, "message", msg)
		h.json(w, status, map[string]string{"error": msg})
	}
	if err := r.ParseForm(); err != nil {
		fail(http.StatusBadRequest, "Invalid form data")
		return
	}
	c := &models.Campaign{
		Name:        strings.TrimSpace(r.FormValue("name")),
		Description: r.FormValue("description"),
		FromEmail:   strings.TrimSpace(r.FormValue("from_email")),
		FromName:    r.FormValue("from_name"),
		ReplyTo:     strings.TrimSpace(r.FormValue("reply_to")),
		Variables:   strings.TrimSpace(r.FormValue("variables")),
		TrackOpens:  r.FormValue("track_opens") != "",
		TrackClicks: r.FormValue("track_clicks") != "",
		AddUTM:      r.FormValue("add_utm") != "",
	}
	if !h.hasPublicOrigin() {
		c.TrackOpens, c.TrackClicks = false, false
	}
	if c.Name == "" {
		fail(http.StatusBadRequest, "Name is required")
		return
	}
	if serr := validateSender(c.FromEmail, c.ReplyTo); serr != nil {
		fail(serr.status, serr.message)
		return
	}
	if c.Variables != "" {
		var vars map[string]string
		if err := json.Unmarshal([]byte(c.Variables), &vars); err != nil {
			fail(http.StatusBadRequest, "Campaign variables must be a JSON object of strings: "+err.Error())
			return
		}
	}
	variants, serr := h.wizardVariants(r)
	if serr != nil {
		fail(serr.status, serr.message)
		return
	}
	err := h.campaigns.InTx(func(repo *repository.CampaignRepository) error {
		if err := repo.Create(c); err != nil {
			return err
		}
		for _, wv := range variants {
			v := &models.CampaignVariant{CampaignID: c.ID, Name: wv.Name, TemplateID: wv.TemplateID, SubjectOverride: wv.Subject, Weight: wv.Weight}
			if err := repo.AddVariant(v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		h.logger.Error("failed to create campaign", "error", err)
		fail(http.StatusInternalServerError, "Failed to create campaign")
		return
	}
	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r),
		"create", "campaign", c.ID, auditJSON(map[string]any{"name": c.Name, "ui": "wizard"}))
	h.json(w, http.StatusOK, map[string]string{"id": c.ID, "name": c.Name})
}

// CampaignSend starts a run and answers with JSON: {"job_id": "...",
// "redirect": "/jobs/..."} or {"error": "..."} (POST /campaigns/{id}/send).
func (h *Handlers) CampaignSend(w http.ResponseWriter, r *http.Request) {
	fail := func(serr *statusError) {
		h.logger.Warn("campaign not sent", "status", serr.status, "message", serr.message)
		h.json(w, serr.status, map[string]string{"error": serr.message})
	}
	if err := r.ParseForm(); err != nil {
		fail(&statusError{http.StatusBadRequest, "Invalid form data"})
		return
	}
	c, err := h.campaigns.GetByID(r.PathValue("id"))
	if err != nil || c == nil {
		fail(&statusError{http.StatusNotFound, "Campaign not found"})
		return
	}
	params, serr := parseJobParams(r)
	if serr != nil {
		fail(serr)
		return
	}
	variants, err := h.campaigns.GetVariants(c.ID)
	variants = activeVariants(variants)
	if err != nil || len(variants) == 0 {
		fail(&statusError{http.StatusBadRequest, "Campaign has no variants configured"})
		return
	}
	if params.AB.On && !params.DryRun {
		if serr := h.checkABTest(c, variants, params.AB); serr != nil {
			fail(serr)
			return
		}
	}
	job, serr := h.startJob(r, c, variants, params)
	if serr != nil {
		fail(serr)
		return
	}
	h.json(w, http.StatusOK, map[string]string{"job_id": job.ID, "redirect": "/jobs/" + job.ID})
}
