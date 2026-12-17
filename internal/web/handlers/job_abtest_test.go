package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func postABWinner(h *Handlers, jobID, variantID string) *httptest.ResponseRecorder {
	form := url.Values{"variant_id": {variantID}}
	req := httptest.NewRequest(http.MethodPost, "/jobs/"+jobID+"/ab-winner", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", jobID)
	rec := httptest.NewRecorder()
	h.JobABWinner(rec, req)
	return rec
}

// A launch with a manual A/B test: the run page shows the card and the
// buttons; a person sends a version to the final part once.
func TestJobABWinner_Manual(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	if _, err := d.Exec(`UPDATE campaigns SET track_opens = 1`); err != nil {
		t.Fatal(err)
	}
	rec := postCampaignSend(h, abForm(url.Values{"ab_decide": {"manual"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("send: %d %s", rec.Code, rec.Body.String())
	}
	var jobID string
	d.QueryRow(`SELECT id FROM send_jobs`).Scan(&jobID)
	// the test part has been sent
	if _, err := d.Exec(`UPDATE send_job_items SET status = 'sent' WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/jobs/"+jobID, nil)
	req.SetPathValue("id", jobID)
	h.JobView(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("job view: %d %s", rec.Code, body)
	}
	for _, want := range []string{"ab-card", "waits for your choice", "/jobs/" + jobID + "/ab-winner", "Send to the rest", "dl-held"} {
		if !strings.Contains(body, want) {
			t.Errorf("job view lacks %q", want)
		}
	}

	if rec := postABWinner(h, jobID, "nope"); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown version: %d, want 400", rec.Code)
	}
	rec = postABWinner(h, jobID, "v2")
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "ab_sent=1") {
		t.Fatalf("pick: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	var released int
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'pending' AND variant_id = 'v2' AND ab_final = 1`).Scan(&released)
	if released != 1 {
		t.Errorf("released %d, want 1", released)
	}
	if rec := postABWinner(h, jobID, "v1"); rec.Code != http.StatusConflict {
		t.Errorf("second pick: %d, want 409", rec.Code)
	}

	// decided: the card names the winner and offers no buttons
	rec = httptest.NewRecorder()
	h.JobView(rec, req)
	body = rec.Body.String()
	if !strings.Contains(body, "winner sent") || strings.Contains(body, "Send to the rest") {
		t.Errorf("decided card is wrong")
	}
}

// Without a test the versions are split evenly, in a pilot too, whatever
// weights the campaign has (3:1 in the fixture).
func TestCampaignSend_PilotSplitsEvenly(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"},
		"dry_run": {"on"}, "dry_run_limit": {"3"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var v1, v2 int
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE variant_id = 'v1' AND status = 'pending'`).Scan(&v1)
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE variant_id = 'v2' AND status = 'pending'`).Scan(&v2)
	if v1+v2 < 2 || v1-v2 > 1 || v2-v1 > 1 {
		t.Errorf("v1=%d v2=%d, want an even split", v1, v2)
	}
}
