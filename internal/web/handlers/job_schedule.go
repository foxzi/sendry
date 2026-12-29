package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/repository"
)

// JobSchedule changes a scheduled launch (POST /jobs/{id}/schedule): list,
// segment, servers, strategy and time, from the same form as the send. The items are
// built again, so the list is read now. An empty scheduled_at starts the
// launch right away.
func (h *Handlers) JobSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if err := r.ParseForm(); err != nil {
		h.scheduleFail(w, r, &statusError{http.StatusBadRequest, "Invalid form data"})
		return
	}

	job, err := h.jobs.GetByID(id)
	if err != nil {
		h.logger.Error("failed to get job", "error", err)
		h.scheduleFail(w, r, &statusError{http.StatusInternalServerError, "Failed to load job"})
		return
	}
	if job == nil {
		h.scheduleFail(w, r, &statusError{http.StatusNotFound, "Job not found"})
		return
	}
	if job.Status != "scheduled" {
		h.scheduleFail(w, r, &statusError{http.StatusBadRequest, "Only a scheduled job can be changed, status: " + job.Status})
		return
	}
	c, err := h.campaigns.GetByID(job.CampaignID)
	if err != nil {
		h.logger.Error("failed to get campaign", "error", err)
		h.scheduleFail(w, r, &statusError{http.StatusInternalServerError, "Failed to load campaign"})
		return
	}
	if c == nil {
		h.scheduleFail(w, r, &statusError{http.StatusNotFound, "Campaign not found"})
		return
	}

	params, perr := parseJobParams(r)
	if perr != nil {
		h.scheduleFail(w, r, perr)
		return
	}
	// the dry-run settings are fixed when the launch is created
	params.DryRun = job.DryRun
	params.DryRunLimit = job.DryRunLimit

	variants, err := h.campaigns.GetVariants(job.CampaignID)
	variants = activeVariants(variants)
	if err != nil || len(variants) == 0 {
		h.scheduleFail(w, r, &statusError{http.StatusBadRequest, "Campaign has no variants configured"})
		return
	}

	if params.AB.On && !params.DryRun {
		if perr := h.checkABTest(c, variants, params.AB); perr != nil {
			h.scheduleFail(w, r, perr)
			return
		}
	}
	ab := abTest(params, variants)
	items, recipients, unsubscribed, perr := h.buildJobItems(c.FromEmail, variants, params, ab)
	if perr != nil {
		h.scheduleFail(w, r, perr)
		return
	}
	for i := range items {
		items[i].JobID = id
	}

	serversJSON, _ := json.Marshal(params.Servers)
	trackOpens := c.TrackOpens && h.hasPublicOrigin() // no pixel without the public origin
	err = h.jobs.RescheduleJob(id, params.RecipientListID, params.Segment.JSON(), string(serversJSON), params.Strategy, params.ScheduledAt, trackOpens, ab, items, unsubscribed)
	if errors.Is(err, repository.ErrJobNotScheduled) {
		h.scheduleFail(w, r, &statusError{http.StatusBadRequest, "The launch has already started or was cancelled"})
		return
	}
	if err != nil {
		h.logger.Error("failed to reschedule job", "job_id", id, "error", err)
		h.scheduleFail(w, r, &statusError{http.StatusInternalServerError, "Failed to update job"})
		return
	}

	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r),
		"reschedule", "campaign", job.CampaignID, `{"job_id":"`+id+`","recipients":`+strconv.Itoa(recipients)+`}`)
	if wantsJSON(r) {
		h.json(w, http.StatusOK, map[string]string{"job_id": id, "redirect": "/jobs/" + id})
		return
	}
	http.Redirect(w, r, "/jobs/"+id, http.StatusSeeOther)
}

// wantsJSON reports whether the client (the wizard) asks for a JSON answer.
func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// scheduleFail answers a refused schedule change: JSON {"error": ...} for the
// wizard, a plain error page otherwise.
func (h *Handlers) scheduleFail(w http.ResponseWriter, r *http.Request, serr *statusError) {
	if wantsJSON(r) {
		h.json(w, serr.status, map[string]string{"error": serr.message})
		return
	}
	h.error(w, r, serr.status, serr.message)
}

// localReturnPath returns the form's return value when it is a path inside
// the campaigns section of the panel, otherwise fallback. Only plain local
// paths pass: no scheme, host, backslash or protocol-relative "//".
func localReturnPath(value, fallback string) string {
	if !strings.HasPrefix(value, "/campaigns/") || strings.ContainsAny(value, "\\\r\n") {
		return fallback
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/campaigns/") {
		return fallback
	}
	return value
}
