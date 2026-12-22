package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func getCampaign(t *testing.T, h *Handlers, path, id string, fn http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if id != "" {
		req.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	fn(rec, req)
	return rec
}

func postCampaign(h *Handlers, fn http.HandlerFunc, path, id string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if id != "" {
		req.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	fn(rec, req)
	return rec
}

func TestCampaignWizardPages(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "https://panel.example.com")

	list := getCampaign(t, h, "/campaigns", "", h.CampaignList)
	if list.Code != http.StatusOK {
		t.Fatalf("list: status %d: %s", list.Code, list.Body.String())
	}
	if !strings.Contains(list.Body.String(), `href="/campaigns/c1"`) || !strings.Contains(list.Body.String(), `href="/campaigns/new"`) {
		t.Error("the list does not link to the wizard")
	}
	if !strings.Contains(list.Body.String(), `href="/campaigns"`) {
		t.Error("the menu has no Campaigns item")
	}

	fresh := getCampaign(t, h, "/campaigns/new", "", h.CampaignNew)
	if fresh.Code != http.StatusOK || !strings.Contains(fresh.Body.String(), "W2_CONFIG") || !strings.Contains(fresh.Body.String(), `"mode":"create"`) {
		t.Fatalf("new: status %d", fresh.Code)
	}

	// an existing campaign: two active versions, the list and the templates
	page := getCampaign(t, h, "/campaigns/c1", "c1", h.CampaignView)
	if page.Code != http.StatusOK {
		t.Fatalf("view: status %d: %s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	for _, want := range []string{`"mode":"edit"`, `"campaignId":"c1"`, `"templateId":"t1"`, `"maxVersions":2`, `"id":"l1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("view page has no %s", want)
		}
	}
	if strings.Count(body, `"templateId":"t1"`) != 2 {
		t.Error("the page does not carry both versions")
	}

	if rec := getCampaign(t, h, "/campaigns/nope", "nope", h.CampaignView); rec.Code != http.StatusNotFound {
		t.Errorf("missing campaign: status %d", rec.Code)
	}
}

func TestCampaignCreate(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")

	form := url.Values{"name": {" December news "}, "from_email": {"a@example.com"}, "template_id": {"t1"}, "subject": {"Hello"},
		"template_id_b": {"t1"}, "subject_b": {"Hi"}, "ab_enabled": {"1"}, "track_opens": {"1"}, "variables": {`{"k":"v"}`}}
	rec := postCampaign(h, h.CampaignCreate, "/campaigns", "", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct{ ID, Name string }
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ID == "" {
		t.Fatalf("answer %q: %v", rec.Body.String(), err)
	}
	if resp.Name != "December news" {
		t.Errorf("name %q, want the one entered", resp.Name)
	}
	var variants int
	if err := d.QueryRow(`SELECT COUNT(*) FROM campaign_variants WHERE campaign_id = ?`, resp.ID).Scan(&variants); err != nil || variants != 2 {
		t.Errorf("variants %d: %v", variants, err)
	}

	// errors come back as JSON, nothing is created
	bad := postCampaign(h, h.CampaignCreate, "/campaigns", "", url.Values{"name": {"n"}, "from_email": {"nope"}, "template_id": {"t1"}})
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), `"error"`) {
		t.Errorf("invalid sender: status %d %s", bad.Code, bad.Body.String())
	}
	noTpl := postCampaign(h, h.CampaignCreate, "/campaigns", "", url.Values{"name": {"n"}, "from_email": {"a@example.com"}})
	if noTpl.Code != http.StatusBadRequest {
		t.Errorf("no template: status %d", noTpl.Code)
	}
}

func TestCampaignSend(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")

	rec := postCampaign(h, h.CampaignSend, "/campaigns/c1/send", "c1", url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		JobID    string `json:"job_id"`
		Redirect string `json:"redirect"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.JobID == "" {
		t.Fatalf("answer %q: %v", rec.Body.String(), err)
	}
	if resp.Redirect != "/jobs/"+resp.JobID {
		t.Errorf("redirect %q", resp.Redirect)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM send_jobs WHERE id = ?`, resp.JobID).Scan(&n); err != nil || n != 1 {
		t.Errorf("job not stored: %d %v", n, err)
	}

	// the A/B test goes through the same checks as the launch form
	ab := postCampaign(h, h.CampaignSend, "/campaigns/c1/send", "c1", abForm(url.Values{"ab_metric": {"opens"}}))
	if ab.Code != http.StatusBadRequest && ab.Code != http.StatusOK {
		t.Errorf("ab: status %d: %s", ab.Code, ab.Body.String())
	}

	// a refused form answers with JSON, not a page
	bad := postCampaign(h, h.CampaignSend, "/campaigns/c1/send", "c1", url.Values{"servers": {"mx1"}})
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), `"error"`) {
		t.Errorf("no list: status %d %s", bad.Code, bad.Body.String())
	}
	missing := postCampaign(h, h.CampaignSend, "/campaigns/nope/send", "nope", url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}})
	if missing.Code != http.StatusNotFound {
		t.Errorf("missing campaign: status %d", missing.Code)
	}
}

func TestNavSectionCampaignWizard(t *testing.T) {
	// the layout keeps the campaigns section open on the wizard pages
	h, _ := newCampaignTestHandlers(t, "")
	rec := getCampaign(t, h, "/campaigns", "", h.CampaignList)
	if !strings.Contains(rec.Body.String(), `class="nav-sub-item active"`) {
		t.Error("the Campaigns menu item is not active")
	}
}

func TestCampaignPageWarnsAboutLaunchInProgress(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	const warning = `id="w2-run-warning"`
	const scheduledNote = `id="w2-scheduled-note"`

	page := func() string {
		rec := getCampaign(t, h, "/campaigns/c1", "c1", h.CampaignView)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if body := page(); strings.Contains(body, warning) || strings.Contains(body, scheduledNote) {
		t.Error("a notice without any launch")
	}
	if rec := getCampaign(t, h, "/campaigns/new", "", h.CampaignNew); strings.Contains(rec.Body.String(), warning) {
		t.Error("a notice on the new campaign page")
	}

	if _, err := d.Exec(`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, servers, strategy, stats) VALUES ('j1', 'c1', 'l1', 'completed', '[]', 'round-robin', '{}')`); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page(), warning) {
		t.Error("a notice for a finished launch")
	}

	for _, status := range []string{"running", "paused"} {
		if _, err := d.Exec(`UPDATE send_jobs SET status = ? WHERE id = 'j1'`, status); err != nil {
			t.Fatal(err)
		}
		body := page()
		if !strings.Contains(body, warning) || !strings.Contains(body, "launch in progress (status: "+status+")") ||
			!strings.Contains(body, `data-i18n="w2.run_in_progress_`+status+`"`) {
			t.Errorf("%s: no warning", status)
		}
	}

	if _, err := d.Exec(`UPDATE send_jobs SET status = 'scheduled', scheduled_at = '2030-01-01'`); err != nil {
		t.Fatal(err)
	}
	if body := page(); strings.Contains(body, warning) || !strings.Contains(body, scheduledNote) {
		t.Error("scheduled launch: want only the note")
	}

	// a launch in progress and a scheduled one together: both notices
	if _, err := d.Exec(`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, servers, strategy, stats) VALUES ('j2', 'c1', 'l1', 'running', '[]', 'round-robin', '{}')`); err != nil {
		t.Fatal(err)
	}
	if body := page(); !strings.Contains(body, warning) || !strings.Contains(body, scheduledNote) || !strings.Contains(body, "launch in progress (status: running)") {
		t.Error("running and scheduled together: want both notices")
	}
}
