package handlers

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// JobABView is the A/B test card of a run page
type JobABView struct {
	Test models.ABTest
	// Results of the versions in the test part, in variant order
	Results []JobABResult
	// Leader is the index in Results of the version that wins now (or won)
	Leader int
	// Held is how many recipients of the final part wait for the winner
	Held int
	// Final is how many recipients the final part has (held or released)
	Final int
	// Stage: "testing" (test part being sent), "waiting" (the timer runs),
	// "manual" (waits for a person), "decided", "stopped" (the run ended
	// before the winner was picked)
	Stage string
	// CanPick: a person can send a version to the final part now
	CanPick bool
	// NoSignal: the test was automatic, but when the wait was over there
	// were no opens (clicks) to pick by, so it waits for a person
	NoSignal bool
}

// JobABResult is one version of JobABView
type JobABResult struct {
	models.ABVariantResult
	Rate float64 // by the metric of the test, percent
}

// jobABView builds the A/B test card of a job; nil for a job without a test.
func (h *Handlers) jobABView(job *models.SendJob, stats models.JobStats) *JobABView {
	if !job.AB.Enabled() {
		return nil
	}
	results, err := h.tracking.ABResults(job.ID)
	if err != nil {
		h.logger.Error("failed to count A/B test results", "job_id", job.ID, "error", err)
		results = nil
	}
	final, err := h.jobs.CountABFinal(job.ID)
	if err != nil {
		h.logger.Error("failed to count the A/B test final part", "job_id", job.ID, "error", err)
	}

	v := &JobABView{Test: job.AB, Held: stats.Held, Final: final, Leader: models.ABWinner(results, job.AB.Metric)}
	if !models.ABHasSignal(results, job.AB.Metric) {
		v.Leader = -1 // all versions at 0: nobody leads
	}
	for i, r := range results {
		v.Results = append(v.Results, JobABResult{ABVariantResult: r, Rate: r.Rate(job.AB.Metric)})
		if job.AB.Decided() && r.VariantID == job.AB.WinnerID {
			v.Leader = i
		}
	}

	active := job.Status == "running" || job.Status == "paused"
	switch {
	case job.AB.Decided():
		v.Stage = "decided"
	case !active && job.Status != "scheduled":
		v.Stage = "stopped"
	case stats.Pending > 0 || job.Status == "scheduled":
		v.Stage = "testing"
	case job.AB.Manual:
		v.Stage = "manual"
	default:
		v.Stage = "waiting"
	}
	v.NoSignal = job.AB.Manual && job.AB.DecideAt != nil
	v.CanPick = active && !job.AB.Decided() && stats.Held > 0 && len(v.Results) > 0
	return v
}

// JobABWinner sends a version chosen by a person to the final part of the A/B
// test of a run (POST /jobs/{id}/ab-winner, variant_id): with the manual
// decision, or before the timer.
func (h *Handlers) JobABWinner(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	res, err := repository.PickABWinner(h.jobs, h.tracking, id, r.FormValue("variant_id"), -1)
	if err != nil {
		var se *repository.JobStatusError
		switch {
		case errors.Is(err, repository.ErrJobNotFound):
			h.error(w, r, http.StatusNotFound, "Job not found")
		case errors.Is(err, repository.ErrNoABTest):
			h.error(w, r, http.StatusBadRequest, "The run has no A/B test")
		case errors.As(err, &se):
			h.error(w, r, http.StatusBadRequest, "The winner can be sent only while the run is active, status: "+se.Status)
		case errors.Is(err, repository.ErrNotInABTest):
			h.error(w, r, http.StatusBadRequest, "The version is not part of the A/B test")
		case errors.Is(err, repository.ErrABDecided):
			h.error(w, r, http.StatusConflict, "The winner has already been sent")
		default:
			h.logger.Error("failed to send the A/B test winner", "job_id", id, "error", err)
			h.error(w, r, http.StatusInternalServerError, "Failed to send the winner")
		}
		return
	}

	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r),
		"ab_winner", "campaign", res.Job.CampaignID, auditJSON(map[string]any{
			"job_id": id, "variant": res.VariantName, "recipients": res.Released,
		}))
	http.Redirect(w, r, "/jobs/"+id+"?ab_sent="+strconv.FormatInt(res.Released, 10), http.StatusSeeOther)
}
