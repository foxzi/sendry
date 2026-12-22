package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func postJobAction(h *Handlers, action func(http.ResponseWriter, *http.Request), id string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/jobs/"+id+"/action", nil)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	action(rec, req)
	return rec
}

func jobStatusOf(t *testing.T, h *Handlers, id string) string {
	t.Helper()
	j, err := h.jobs.GetByID(id)
	if err != nil || j == nil {
		t.Fatalf("job: %v %v", j, err)
	}
	return j.Status
}

func TestJobPauseCancelResume_Paths(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	id := scheduleTestJob(t, h, d) // scheduled

	// wrong status: 400 with the old message, nothing changes
	if rec := postJobAction(h, h.JobPause, id); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Can only pause running jobs") {
		t.Errorf("pause scheduled: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJobAction(h, h.JobResume, id); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Can only resume paused jobs") {
		t.Errorf("resume scheduled: %d %s", rec.Code, rec.Body.String())
	}
	// not found: 404
	for name, f := range map[string]func(http.ResponseWriter, *http.Request){"pause": h.JobPause, "resume": h.JobResume, "cancel": h.JobCancel} {
		if rec := postJobAction(h, f, "nope"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Job not found") {
			t.Errorf("%s missing: %d %s", name, rec.Code, rec.Body.String())
		}
	}

	// running -> paused -> running, redirects to the job
	mustExec(t, d, `UPDATE send_jobs SET status = 'running'`)
	if rec := postJobAction(h, h.JobPause, id); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/jobs/"+id {
		t.Fatalf("pause: %d", rec.Code)
	}
	if got := jobStatusOf(t, h, id); got != "paused" {
		t.Errorf("status %s", got)
	}
	if rec := postJobAction(h, h.JobResume, id); rec.Code != http.StatusSeeOther || jobStatusOf(t, h, id) != "running" {
		t.Errorf("resume: %d %s", rec.Code, jobStatusOf(t, h, id))
	}

	// cancel, then nothing brings it back
	if rec := postJobAction(h, h.JobCancel, id); rec.Code != http.StatusSeeOther {
		t.Fatalf("cancel: %d", rec.Code)
	}
	if rec := postJobAction(h, h.JobCancel, id); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Cannot cancel job in status: cancelled") {
		t.Errorf("cancel again: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJobAction(h, h.JobResume, id); rec.Code != http.StatusBadRequest {
		t.Errorf("resume cancelled: %d", rec.Code)
	}
	if rec := postJobAction(h, h.JobPause, id); rec.Code != http.StatusBadRequest {
		t.Errorf("pause cancelled: %d", rec.Code)
	}
	if got := jobStatusOf(t, h, id); got != "cancelled" {
		t.Errorf("status %s", got)
	}
}
