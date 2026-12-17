package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

func postSection(h *Handlers, id, row string, form url.Values) (*httptest.ResponseRecorder, string) {
	req := httptest.NewRequest(http.MethodPost, "/campaigns/"+id+"/section/"+row, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", id)
	req.SetPathValue("row", row)
	rec := httptest.NewRecorder()
	h.CampaignSection(rec, req)
	var body struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body.Error
}

func TestCampaignSection_Simple(t *testing.T) {
	tests := []struct {
		name    string
		id, row string
		form    url.Values
		status  int
		check   string // SQL returning "1" when the write is right
	}{
		{"from ok", "c1", "from", url.Values{"from_email": {"x@example.com"}, "from_name": {"X"}, "reply_to": {"r@example.com"}}, 200,
			`SELECT from_email = 'x@example.com' AND from_name = 'X' AND reply_to = 'r@example.com' FROM campaigns WHERE id = 'c1'`},
		{"from no email", "c1", "from", url.Values{"from_name": {"X"}}, 400, ""},
		{"from bad email", "c1", "from", url.Values{"from_email": {"x"}}, 400, ""},
		{"from bad reply-to", "c1", "from", url.Values{"from_email": {"x@example.com"}, "reply_to": {"r"}}, 400, ""},
		{"vars ok", "c1", "vars", url.Values{"variables": {`{"a":"b"}`}}, 200, `SELECT variables = '{"a":"b"}' FROM campaigns WHERE id = 'c1'`},
		{"vars empty", "c1", "vars", url.Values{"variables": {" "}}, 200, `SELECT variables = '' FROM campaigns WHERE id = 'c1'`},
		{"vars not json", "c1", "vars", url.Values{"variables": {"{x"}}, 400, ""},
		{"vars not strings", "c1", "vars", url.Values{"variables": {`{"a":1}`}}, 400, ""},
		{"track ok", "c1", "track", url.Values{"track_opens": {"on"}, "add_utm": {"on"}}, 200,
			`SELECT track_opens = 1 AND track_clicks = 0 AND add_utm = 1 FROM campaigns WHERE id = 'c1'`},
		{"about ok", "c1", "about", url.Values{"name": {" New name "}, "description": {"d"}}, 200,
			`SELECT name = 'New name' AND description = 'd' FROM campaigns WHERE id = 'c1'`},
		{"about no name", "c1", "about", url.Values{"name": {"  "}}, 400, ""},
		{"unknown row", "c1", "nope", url.Values{}, 404, ""},
		{"unknown campaign", "zz", "from", url.Values{"from_email": {"x@example.com"}}, 404, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, d := newCampaignTestHandlers(t, "https://panel.example.com")
			rec, msg := postSection(h, tt.id, tt.row, tt.form)
			if rec.Code != tt.status {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if tt.status != 200 && msg == "" {
				t.Errorf("no error message: %s", rec.Body.String())
			}
			if tt.check != "" {
				var ok bool
				if err := d.QueryRow(tt.check).Scan(&ok); err != nil || !ok {
					t.Errorf("wrong data written (%v)", err)
				}
			}
		})
	}
}

func TestCampaignSection_TrackWithoutPublicURL(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	rec, _ := postSection(h, "c1", "track", url.Values{"track_opens": {"on"}, "track_clicks": {"on"}, "add_utm": {"on"}})
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	var ok bool
	d.QueryRow(`SELECT track_opens = 0 AND track_clicks = 0 AND add_utm = 1 FROM campaigns WHERE id = 'c1'`).Scan(&ok)
	if !ok {
		t.Error("tracking saved without public URL")
	}
}

type variantRow struct {
	id, name, tpl, subject string
	weight                 int
}

func variantRows(t *testing.T, h *Handlers) []variantRow {
	t.Helper()
	vs, err := h.campaigns.GetVariants("c1")
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]variantRow, len(vs))
	for i, v := range vs {
		rows[i] = variantRow{v.ID, v.Name, v.TemplateID, v.SubjectOverride, v.Weight}
	}
	return rows
}

func activeNames(rows []variantRow) string {
	var b strings.Builder
	for _, r := range rows {
		if r.weight > 0 {
			b.WriteString(r.name)
			b.WriteString(":")
			b.WriteString(strconv.Itoa(r.weight))
			b.WriteString(" ")
		}
	}
	return strings.TrimSpace(b.String())
}

func TestCampaignSection_Content(t *testing.T) {
	t.Run("validation", func(t *testing.T) {
		for name, form := range map[string]url.Values{
			"no template":      {},
			"unknown template": {"template_id": {"nope"}},
			"ab no template b": {"template_id": {"t1"}, "ab_enabled": {"on"}},
		} {
			h, _ := newCampaignTestHandlers(t, "https://panel.example.com")
			before := variantRows(t, h)
			rec, msg := postSection(h, "c1", "content", form)
			if rec.Code != 400 || msg == "" {
				t.Errorf("%s: status %d %s", name, rec.Code, rec.Body.String())
			}
			if len(variantRows(t, h)) != len(before) {
				t.Errorf("%s: variants changed", name)
			}
		}
	})

	t.Run("unused: weights and in-place update", func(t *testing.T) {
		h, d := newCampaignTestHandlers(t, "https://panel.example.com")
		d.Exec(`INSERT INTO templates (id, name, description, subject, html, text, variables, folder) VALUES ('t2', 'tpl2', '', 's2', 'x', '', '[]', '')`)
		// the shares are not read: weights are equal
		rec, _ := postSection(h, "c1", "content", url.Values{"template_id": {"t1"}, "ab_enabled": {"on"}, "template_id_b": {"t1"}})
		if rec.Code != 200 {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		rows := variantRows(t, h)
		if len(rows) != 2 || rows[0].id != "v1" || rows[0].weight != 1 || rows[1].id != "v2" || rows[1].weight != 1 {
			t.Errorf("rows %+v", rows)
		}
		// a new template and subject: updated in place
		rec, _ = postSection(h, "c1", "content", url.Values{"template_id": {"t2"}, "subject": {"Hi"}, "ab_enabled": {"on"}, "template_id_b": {"t1"}})
		if rec.Code != 200 {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		rows = variantRows(t, h)
		if len(rows) != 2 || rows[0].id != "v1" || rows[0].tpl != "t2" || rows[0].subject != "Hi" || rows[0].weight != 1 || rows[1].id != "v2" {
			t.Errorf("rows %+v", rows)
		}
	})

	t.Run("used by a job: replaced with weight 0", func(t *testing.T) {
		h, d := newCampaignTestHandlers(t, "https://panel.example.com")
		d.Exec(`INSERT INTO templates (id, name, description, subject, html, text, variables, folder) VALUES ('t2', 'tpl2', '', 's2', 'x', '', '[]', '')`)
		if rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}}); rec.Code != http.StatusOK {
			t.Fatalf("send: %d", rec.Code)
		}
		// make sure v2 was used too
		rec, _ := postSection(h, "c1", "content", url.Values{"template_id": {"t2"}, "ab_enabled": {"on"}, "template_id_b": {"t1"}})
		if rec.Code != 200 {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		rows := variantRows(t, h)
		// v1 off, v2 off (B is re-created after the new A), new A and B active
		if len(rows) != 4 || rows[0].id != "v1" || rows[0].weight != 0 || rows[1].id != "v2" || rows[1].weight != 0 {
			t.Fatalf("rows %+v", rows)
		}
		if rows[2].name != "A" || rows[2].tpl != "t2" || rows[2].weight != 1 || rows[3].name != "B" || rows[3].tpl != "t1" || rows[3].weight != 1 {
			t.Errorf("rows %+v", rows)
		}
		// the old variants keep their template and items
		if rows[0].tpl != "t1" {
			t.Errorf("old variant changed: %+v", rows[0])
		}
		var items int
		d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE variant_id IN ('v1', 'v2')`).Scan(&items)
		if items == 0 {
			t.Error("job items lost")
		}
	})

	t.Run("remove B", func(t *testing.T) {
		h, _ := newCampaignTestHandlers(t, "https://panel.example.com")
		rec, _ := postSection(h, "c1", "content", url.Values{"template_id": {"t1"}})
		if rec.Code != 200 {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		rows := variantRows(t, h)
		if len(rows) != 1 || rows[0].id != "v1" || rows[0].weight != 1 {
			t.Errorf("rows %+v", rows)
		}
	})

	t.Run("remove B used by a job", func(t *testing.T) {
		h, _ := newCampaignTestHandlers(t, "https://panel.example.com")
		postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}})
		postSection(h, "c1", "content", url.Values{"template_id": {"t1"}})
		rows := variantRows(t, h)
		if len(rows) != 2 || rows[0].weight != 1 || rows[1].id != "v2" || rows[1].weight != 0 {
			t.Errorf("rows %+v", rows)
		}
	})

	t.Run("split_a is ignored, all versions get the same weight", func(t *testing.T) {
		h, d := newCampaignTestHandlers(t, "https://panel.example.com")
		d.Exec(`DELETE FROM campaign_variants WHERE id = 'v2'`)
		rec, _ := postSection(h, "c1", "content", url.Values{"template_id": {"t1"}, "ab_enabled": {"on"}, "template_id_b": {"t1"}, "split_a": {"90"}})
		if rec.Code != 200 {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		if got := activeNames(variantRows(t, h)); got != "A:1 B:1" {
			t.Errorf("active %s", got)
		}
	})

	t.Run("add B", func(t *testing.T) {
		h, d := newCampaignTestHandlers(t, "https://panel.example.com")
		d.Exec(`DELETE FROM campaign_variants WHERE id = 'v2'`)
		rec, _ := postSection(h, "c1", "content", url.Values{"template_id": {"t1"}, "ab_enabled": {"on"}, "template_id_b": {"t1"}, "subject_b": {"Other"}})
		if rec.Code != 200 {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		rows := variantRows(t, h)
		if len(rows) != 2 || rows[0].id != "v1" || rows[0].weight != 1 || rows[1].name != "B" || rows[1].weight != 1 || rows[1].subject != "Other" {
			t.Errorf("rows %+v", rows)
		}
	})

	t.Run("extra active variants are switched off", func(t *testing.T) {
		h, d := newCampaignTestHandlers(t, "https://panel.example.com")
		d.Exec(`INSERT INTO campaign_variants (id, campaign_id, name, template_id, subject_override, weight, created_at) VALUES ('v3', 'c1', 'C', 't1', '', 5, '2026-01-03')`)
		rec, _ := postSection(h, "c1", "content", url.Values{"template_id": {"t1"}, "ab_enabled": {"on"}, "template_id_b": {"t1"}})
		if rec.Code != 200 {
			t.Fatalf("status %d %s", rec.Code, rec.Body.String())
		}
		rows := variantRows(t, h)
		if len(rows) != 3 || rows[2].id != "v3" || rows[2].weight != 0 || activeNames(rows) != "A:1 B:1" {
			t.Errorf("rows %+v", rows)
		}
	})
}

func TestCampaignContent(t *testing.T) {
	subjects := map[string]string{"t1": "S1", "t2": "S2"}
	v := func(tpl, subj string, w int) models.CampaignVariant {
		return models.CampaignVariant{TemplateID: tpl, SubjectOverride: subj, Weight: w}
	}
	tests := []struct {
		name string
		in   []models.CampaignVariant
		want CampaignContent
	}{
		{"none", nil, CampaignContent{}},
		{"one", []models.CampaignVariant{v("t1", "", 100)}, CampaignContent{ATemplateID: "t1", ASubject: "S1"}},
		{"two", []models.CampaignVariant{v("t1", "Own", 70), v("t2", "", 30)},
			CampaignContent{ATemplateID: "t1", ASubject: "Own", BTemplateID: "t2", BSubject: "S2", HasB: true}},
		{"inactive skipped", []models.CampaignVariant{v("t1", "", 0), v("t2", "", 100)}, CampaignContent{ATemplateID: "t2", ASubject: "S2"}},
		{"extra", []models.CampaignVariant{v("t1", "", 1), v("t2", "", 1), v("t1", "", 1), v("t1", "", 1)},
			CampaignContent{ATemplateID: "t1", ASubject: "S1", BTemplateID: "t2", BSubject: "S2", HasB: true, Extra: 2}},
	}
	for _, tt := range tests {
		if got := campaignContent(tt.in, subjects); got != tt.want {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestCampaignVarPairs(t *testing.T) {
	got, err := campaignVarPairs(`{"b":2,"a":"x","c":true}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []VarPair{{"a", "x"}, {"b", "2"}, {"c", "true"}}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("got %v", got)
	}
	if got, err := campaignVarPairs(""); err != nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
}

func TestCampaignFlowData(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "https://panel.example.com")
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	c, _ := h.campaigns.GetByID("c1")

	data, err := h.campaignFlowData(req, "edit", c)
	if err != nil {
		t.Fatal(err)
	}
	content := data["Content"].(CampaignContent)
	if !content.HasB || content.BTemplateID == "" || content.ASubject != "s" {
		t.Errorf("content %+v", content)
	}
	if data["Mode"] != "edit" || data["NoPublicURL"] != false || data["Campaign"] != c {
		t.Errorf("data %v", data)
	}

	data, err = h.campaignFlowData(req, "create", nil)
	if err != nil {
		t.Fatal(err)
	}
	if data["Campaign"] == nil {
		t.Errorf("create data %v", data)
	}
}

func TestCampaignSend_OnlyActiveVariants(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	d.Exec(`UPDATE campaign_variants SET weight = 0 WHERE id = 'v2'`)
	if rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}}); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var other int
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE variant_id != 'v1'`).Scan(&other)
	if other != 0 {
		t.Errorf("%d items use a switched off variant", other)
	}

	d.Exec(`UPDATE campaign_variants SET weight = 0`)
	rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no variants configured") {
		t.Errorf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCampaignRedirect(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	req := httptest.NewRequest(http.MethodGet, "/campaigns/c1/edit", nil)
	req.SetPathValue("id", "c1")
	rec := httptest.NewRecorder()
	h.CampaignRedirect(rec, req)
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/campaigns/c1" {
		t.Errorf("%d %s", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCampaignSendRedirect(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	req := httptest.NewRequest(http.MethodGet, "/campaigns/c1/send", nil)
	req.SetPathValue("id", "c1")
	rec := httptest.NewRecorder()
	h.CampaignSendRedirect(rec, req)
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/campaigns/c1?step=check" {
		t.Errorf("%d %s", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCampaignLaunchRedirect(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	for target, want := range map[string]string{
		"/campaigns/c1/launch":           "/campaigns/c1?step=check",
		"/campaigns/c1/launch?job=j%201": "/campaigns/c1?step=when&job=j+1",
	} {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.SetPathValue("id", "c1")
		rec := httptest.NewRecorder()
		h.CampaignLaunchRedirect(rec, req)
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != want {
			t.Errorf("%s: %d %s, want %s", target, rec.Code, rec.Header().Get("Location"), want)
		}
	}
}

// assertInOrder fails unless every part is in body, each after the previous one
func assertInOrder(t *testing.T, body string, parts ...string) {
	t.Helper()
	at := 0
	for _, p := range parts {
		i := strings.Index(body[at:], p)
		if i < 0 {
			t.Errorf("%q missing or out of order", p)
			return
		}
		at += i + len(p)
	}
}

// Switching the tracking row changes the pixel the launches not started yet
// will carry: their statistics snapshot follows the campaign.
func TestCampaignSection_TrackUpdatesScheduledJobs(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	mustExec(t, d, `UPDATE campaigns SET track_opens = 1 WHERE id = 'c1'`)
	id := scheduleTestJob(t, h, d)
	mustExec(t, d, `INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status, servers, strategy, stats, track_opens, started_at) VALUES ('done', 'c1', 'l1', 'completed', '["mx1"]', 'random', '{}', 1, CURRENT_TIMESTAMP)`)
	trackOpens := func(jobID string) int {
		return countRows(t, d, `SELECT track_opens FROM send_jobs WHERE id = ?`, jobID)
	}
	if trackOpens(id) != 1 {
		t.Fatalf("scheduled job starts with track_opens %d", trackOpens(id))
	}

	if rec, msg := postSection(h, "c1", "track", url.Values{"track_clicks": {"on"}}); rec.Code != http.StatusOK {
		t.Fatalf("track off: %d %s", rec.Code, msg)
	}
	if trackOpens(id) != 0 {
		t.Error("scheduled job keeps the pixel the campaign no longer has")
	}
	if trackOpens("done") != 1 {
		t.Error("a finished job's snapshot changed")
	}

	if rec, msg := postSection(h, "c1", "track", url.Values{"track_opens": {"on"}}); rec.Code != http.StatusOK {
		t.Fatalf("track on: %d %s", rec.Code, msg)
	}
	if trackOpens(id) != 1 {
		t.Error("scheduled job does not get the pixel back")
	}

	// changing the launch takes the snapshot again as well
	mustExec(t, d, `UPDATE campaigns SET track_opens = 0 WHERE id = 'c1'`)
	if rec := postJobSchedule(h, id, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}, "scheduled_at": {"2099-04-01T10:30"}, "tz": {"UTC"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("reschedule: %d %s", rec.Code, rec.Body.String())
	}
	if trackOpens(id) != 0 {
		t.Error("rescheduled job keeps the old snapshot")
	}
}

func TestTemplateFrame_SandboxHeaders(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "https://panel.example.com")
	req := httptest.NewRequest(http.MethodGet, "/templates/t1/frame", nil)
	req.SetPathValue("id", "t1")
	rec := httptest.NewRecorder()
	h.TemplateFrame(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	// template HTML is user content: it must not run scripts on the panel origin when opened directly
	if !strings.HasPrefix(csp, "sandbox;") || !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("CSP = %q", csp)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("no nosniff")
	}
}
