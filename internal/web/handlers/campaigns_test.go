package handlers

import (
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/views"
)

// newCampaignTestHandlers returns handlers on a fresh database with list l1
// (recipients in list order: a active, b unsubscribed, c active, d active),
// template t1 and campaign c1 with variants v1 (weight 3) and v2 (weight 1).
func newCampaignTestHandlers(t *testing.T, publicURL string) (*Handlers, *sql.DB) {
	t.Helper()
	d, err := db.New(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	v, err := views.New()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Server.PublicURL = publicURL

	for _, q := range []string{
		`INSERT INTO recipient_lists (id, name, description, source_type) VALUES ('l1', 'list', '', 'manual')`,
		// list order is created_at DESC
		`INSERT INTO recipients (id, list_id, email, name, variables, tags, status, created_at) VALUES ('ra', 'l1', 'a@example.org', '', '', '', 'active', '2026-01-04')`,
		`INSERT INTO recipients (id, list_id, email, name, variables, tags, status, created_at) VALUES ('rb', 'l1', 'b@example.org', '', '', '', 'unsubscribed', '2026-01-03')`,
		`INSERT INTO recipients (id, list_id, email, name, variables, tags, status, created_at) VALUES ('rc', 'l1', 'c@example.org', '', '', '', 'active', '2026-01-02')`,
		`INSERT INTO recipients (id, list_id, email, name, variables, tags, status, created_at) VALUES ('rd', 'l1', 'd@example.org', '', '', '', 'active', '2026-01-01')`,
		`INSERT INTO templates (id, name, description, subject, html, text, variables, folder) VALUES ('t1', 'tpl', '', 's', '<a href="{{ unsubscribe_url }}">u</a>', '', '[]', '')`,
		`INSERT INTO campaigns (id, name, description, from_email, from_name, reply_to, variables, tags) VALUES ('c1', 'camp', '', 'news@example.com', '', '', '', '')`,
		`INSERT INTO campaign_variants (id, campaign_id, name, template_id, subject_override, weight, created_at) VALUES ('v1', 'c1', 'A', 't1', '', 3, '2026-01-01')`,
		`INSERT INTO campaign_variants (id, campaign_id, name, template_id, subject_override, weight, created_at) VALUES ('v2', 'c1', 'B', 't1', '', 1, '2026-01-02')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return New(cfg, d, slog.New(slog.NewTextHandler(io.Discard, nil)), v, nil), d.DB
}

func postCampaignSend(h *Handlers, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/campaigns/c1/send", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", "c1")
	rec := httptest.NewRecorder()
	h.CampaignSend(rec, req)
	return rec
}

func TestCampaignSend_WithoutPublicURL(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	if _, err := d.Exec(`UPDATE campaigns SET track_opens = 1`); err != nil {
		t.Fatal(err)
	}

	// the page data tells there is no public origin
	req := httptest.NewRequest(http.MethodGet, "/campaigns/c1", nil)
	data, err := h.campaignFlowData(req, "edit", &models.Campaign{ID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if data["NoPublicURL"] != true || data["Mode"] != "edit" {
		t.Errorf("NoPublicURL=%v Mode=%v", data["NoPublicURL"], data["Mode"])
	}

	// the job is created, and opens are not counted: there is no pixel
	rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var trackOpens bool
	if err := d.QueryRow(`SELECT track_opens FROM send_jobs`).Scan(&trackOpens); err != nil {
		t.Fatal(err)
	}
	if trackOpens {
		t.Error("job tracks opens without public URL")
	}
}

func TestCampaignSend_NoActiveRecipients(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	if _, err := d.Exec(`UPDATE recipients SET status = 'unsubscribed'`); err != nil {
		t.Fatal(err)
	}

	rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400: %s", rec.Code, rec.Body.String())
	}
	var jobs int
	if err := d.QueryRow(`SELECT COUNT(*) FROM send_jobs`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 0 {
		t.Errorf("%d jobs created for a list with nobody to send to", jobs)
	}
}

func TestCampaignCreate_TrackingDisabledWithoutPublicURL(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")

	// a crafted form cannot turn tracking on
	form := url.Values{"name": {"c2"}, "from_email": {"a@example.com"}, "template_id": {"t1"}, "track_opens": {"on"}, "track_clicks": {"on"}}
	rec := postCampaignCreate(h, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var opens, clicks bool
	if err := d.QueryRow(`SELECT track_opens, track_clicks FROM campaigns WHERE name = 'c2'`).Scan(&opens, &clicks); err != nil {
		t.Fatal(err)
	}
	if opens || clicks {
		t.Errorf("tracking saved without public URL: opens=%v clicks=%v", opens, clicks)
	}
}

func TestCampaignSend_ItemsWeightsAndSkipped(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")

	rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}

	rows, err := d.Query(`SELECT i.recipient_id, i.variant_id FROM send_job_items i JOIN recipients r ON r.id = i.recipient_id
		WHERE i.status = 'pending' ORDER BY r.created_at DESC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var rid, vid string
		rows.Scan(&rid, &vid)
		got = append(got, rid+":"+vid)
	}
	// versions are split evenly whatever their weights (3:1 here); the
	// unsubscribed recipient is not among them
	if want := "ra:v1 rc:v2 rd:v1"; strings.Join(got, " ") != want {
		t.Errorf("items %v, want %s", got, want)
	}
	var skippedItems int
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'skipped' AND error = ?`, models.SkipReasonUnsubscribed).Scan(&skippedItems)
	if skippedItems != 1 {
		t.Errorf("skipped items = %d, want 1", skippedItems)
	}
	var skipped int
	d.QueryRow(`SELECT skipped_unsubscribed FROM send_jobs`).Scan(&skipped)
	if skipped != 1 {
		t.Errorf("skipped_unsubscribed = %d, want 1", skipped)
	}
}

func TestJobRecipients_DryRunSkipped(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "https://panel.example.com")
	cases := []struct{ limit, recipients, skipped int }{
		{1, 1, 0}, // only "a" is within the limit
		{2, 2, 1}, // "b" was passed over to reach "c"
		{0, 3, 1},
	}
	for _, c := range cases {
		recs, skipped, err := h.jobRecipients("l1", nil, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(recs) != c.recipients || len(skipped) != c.skipped {
			t.Errorf("limit %d: %d recipients, %d skipped; want %d, %d", c.limit, len(recs), len(skipped), c.recipients, c.skipped)
		}
	}
}

func TestSmoothWeightedPicker(t *testing.T) {
	seq := func(weights ...int) string {
		next := smoothWeightedPicker(weights)
		var b strings.Builder
		for i := 0; i < 8; i++ {
			b.WriteByte(byte('0' + next()))
		}
		return b.String()
	}
	cases := []struct {
		weights []int
		want    string
	}{
		{[]int{100}, "00000000"},
		{[]int{100, 100}, "01010101"},
		{[]int{50, 50, 50}, "01201201"},
		{[]int{3, 1}, "00100010"},
		{[]int{0, 1}, "11111111"},
		{[]int{0, 0}, "01010101"},    // no positive weight: plain rotation
		{[]int{0, 0, 0}, "01201201"}, // how versions are split
	}
	for _, c := range cases {
		if got := seq(c.weights...); got != c.want {
			t.Errorf("weights %v: got %s, want %s", c.weights, got, c.want)
		}
	}

	// shares follow the weights over a long run
	next := smoothWeightedPicker([]int{70, 20, 10})
	counts := make([]int, 3)
	for i := 0; i < 1000; i++ {
		counts[next()]++
	}
	if counts[0] != 700 || counts[1] != 200 || counts[2] != 100 {
		t.Errorf("counts %v, want 700/200/100", counts)
	}
}

func TestParseScheduledAt(t *testing.T) {
	cases := []struct{ tz, offset, want string }{
		{"Europe/Moscow", "", "2026-03-10T06:00:00Z"},
		{"America/New_York", "-180", "2026-03-10T13:00:00Z"}, // EDT since 2026-03-08; the IANA name wins
		{"Bad/Zone", "-180", "2026-03-10T06:00:00Z"},
		{"", "300", "2026-03-10T14:00:00Z"},
		{"", "", "2026-03-10T09:00:00Z"},
		{"Local", "x", "2026-03-10T09:00:00Z"},
	}
	for _, c := range cases {
		got, err := parseScheduledAt("2026-03-10T09:00", c.tz, c.offset)
		if err != nil {
			t.Fatal(err)
		}
		if got.Format(time.RFC3339) != c.want {
			t.Errorf("tz %q offset %q: got %s, want %s", c.tz, c.offset, got.Format(time.RFC3339), c.want)
		}
	}
	if _, err := parseScheduledAt("tomorrow", "", ""); err == nil {
		t.Error("bad value accepted")
	}
}

func TestCampaignSend_Scheduled(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"},
		"scheduled_at": {"2026-03-10T09:00"}, "tz": {"Europe/Moscow"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var status string
	var at time.Time
	if err := d.QueryRow(`SELECT status, scheduled_at FROM send_jobs`).Scan(&status, &at); err != nil {
		t.Fatal(err)
	}
	if status != "scheduled" || !at.Equal(time.Date(2026, 3, 10, 6, 0, 0, 0, time.UTC)) {
		t.Errorf("job %s at %s", status, at)
	}
}

func TestServerPicker(t *testing.T) {
	cfg := &config.Config{}
	cfg.Sendry.MultiSend.Weights = map[string]int{"a": 3, "b": 1}
	h := &Handlers{cfg: cfg}
	servers := []string{"a", "b"}
	seq := func(strategy string) string {
		next := h.serverPicker(strategy, servers)
		var b strings.Builder
		for i := 0; i < 8; i++ {
			b.WriteString(servers[next()])
		}
		return b.String()
	}
	if got := seq(jobStrategyRoundRobin); got != "abababab" {
		t.Errorf("round-robin: %s", got)
	}
	if got := seq(jobStrategyWeighted); got != "aabaaaba" {
		t.Errorf("weighted: %s", got)
	}
	for _, c := range seq(jobStrategyRandom) {
		if c != 'a' && c != 'b' {
			t.Fatalf("random picked %q", c)
		}
	}
}

func TestCampaignSend_Segment(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	if _, err := d.Exec(`UPDATE recipients SET tags = '["vip"]' WHERE id IN ('ra', 'rb', 'rd')`); err != nil {
		t.Fatal(err)
	}
	segment := `{"match":"all","conditions":[{"field":"tag","op":"has","value":"vip"}]}`

	rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}, "segment": {segment}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	rows, err := d.Query(`SELECT recipient_id || ':' || status FROM send_job_items ORDER BY recipient_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		got = append(got, s)
	}
	// "c" has no tag and gets no item at all; unsubscribed "b" matches and is skipped
	if want := "ra:pending rb:skipped rd:pending"; strings.Join(got, " ") != want {
		t.Errorf("items %v, want %s", got, want)
	}
	var stored string
	d.QueryRow(`SELECT segment FROM send_jobs`).Scan(&stored)
	if stored != segment {
		t.Errorf("stored segment %q", stored)
	}
}

func TestCampaignSend_SegmentRejected(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	for name, segment := range map[string]string{
		"invalid":        `{"conditions":[{"field":"tag","op":"nope","value":"x"}]}`,
		"nobody matches": `{"conditions":[{"field":"tag","op":"has","value":"vip"}]}`,
	} {
		rec := postCampaignSend(h, url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"}, "segment": {segment}})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"error"`) {
			t.Errorf("%s: the refusal is not JSON: %s", name, rec.Body.String())
		}
	}
	var jobs int
	d.QueryRow(`SELECT COUNT(*) FROM send_jobs`).Scan(&jobs)
	if jobs != 0 {
		t.Errorf("%d jobs created", jobs)
	}
}

func TestCampaignSegmentCount(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	if _, err := d.Exec(`UPDATE recipients SET tags = '["vip"]' WHERE id IN ('ra', 'rb')`); err != nil {
		t.Fatal(err)
	}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/campaigns/segment/count", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.CampaignSegmentCount(rec, req)
		return rec
	}
	rec := post(`{"list_id":"l1","segment":{"match":"all","conditions":[{"field":"tag","op":"has","value":"vip"}]}}`)
	// unsubscribed "b" is not counted
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"count":1`) {
		t.Errorf("count: %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(`{"list_id":"l1","segment":{"conditions":[{"field":"tag","op":"has"}]}}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid segment: status %d", rec.Code)
	}
	if rec := post(`{"list_id":"nope","segment":{"conditions":[{"field":"tag","op":"has","value":"vip"}]}}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown list: status %d", rec.Code)
	}
}

func TestABTestPart(t *testing.T) {
	cases := []struct{ n, versions, percent, want int }{
		{100, 2, 50, 50},
		{100, 2, 5, 5},
		{3, 2, 5, 2},   // at least one per version
		{3, 2, 95, 2},  // at least one left for the winner
		{10, 3, 20, 3}, // three versions
	}
	for _, tc := range cases {
		inTest, perr := abTestPart(tc.n, tc.versions, tc.percent)
		if perr != nil {
			t.Fatalf("abTestPart(%d, %d, %d): %v", tc.n, tc.versions, tc.percent, perr.message)
		}
		got := 0
		for _, in := range inTest {
			if in {
				got++
			}
		}
		if len(inTest) != tc.n || got != tc.want {
			t.Errorf("abTestPart(%d, %d, %d): %d of %d in the test, want %d", tc.n, tc.versions, tc.percent, got, len(inTest), tc.want)
		}
	}
	if _, perr := abTestPart(2, 2, 50); perr == nil || perr.status != http.StatusBadRequest {
		t.Errorf("two recipients for two versions: %v, want a 400", perr)
	}
}

func abForm(extra url.Values) url.Values {
	form := url.Values{"recipient_list_id": {"l1"}, "servers": {"mx1"},
		"ab_test": {"on"}, "ab_test_percent": {"50"}, "ab_metric": {"opens"}, "ab_decide": {"auto"},
		"ab_wait_days": {"1"}, "ab_wait_hours": {"2"}}
	for k, v := range extra {
		form[k] = v
	}
	return form
}

func TestCampaignSend_ABTest(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "https://panel.example.com")
	if _, err := d.Exec(`UPDATE campaigns SET track_opens = 1, track_clicks = 0`); err != nil {
		t.Fatal(err)
	}

	rec := postCampaignSend(h, abForm(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var pctTest, wait int
	var metric string
	var manual bool
	if err := d.QueryRow(`SELECT ab_test_percent, ab_metric, ab_manual, ab_wait_minutes FROM send_jobs`).Scan(&pctTest, &metric, &manual, &wait); err != nil {
		t.Fatal(err)
	}
	if pctTest != 50 || metric != "opens" || manual || wait != 26*60 {
		t.Errorf("job A/B = %d%% %s manual=%v wait=%d", pctTest, metric, manual, wait)
	}

	// three active recipients: two in the test (one per version), one waits
	var test, held, heldWithVariant int
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'pending' AND ab_final = 0 AND variant_id IS NOT NULL`).Scan(&test)
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'held' AND ab_final = 1`).Scan(&held)
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'held' AND variant_id IS NOT NULL`).Scan(&heldWithVariant)
	if test != 2 || held != 1 || heldWithVariant != 0 {
		t.Errorf("test=%d held=%d held with a variant=%d, want 2, 1, 0", test, held, heldWithVariant)
	}
	var versions int
	d.QueryRow(`SELECT COUNT(DISTINCT variant_id) FROM send_job_items WHERE status = 'pending'`).Scan(&versions)
	if versions != 2 {
		t.Errorf("the test part has %d versions, want 2", versions)
	}

	var jobID string
	d.QueryRow(`SELECT id FROM send_jobs`).Scan(&jobID)
	job, err := h.jobs.GetByID(jobID)
	if err != nil || job == nil {
		t.Fatalf("GetByID: %v", err)
	}
	if !job.AB.Enabled() || job.AB.WaitMinutes != 26*60 || job.AB.Decided() {
		t.Errorf("job.AB = %+v", job.AB)
	}
}

func TestCampaignSend_ABTestRejected(t *testing.T) {
	cases := []struct {
		name  string
		extra url.Values
	}{
		{"metric not tracked", url.Values{"ab_metric": {"clicks"}}},
		{"no metric", url.Values{"ab_metric": {""}}},
		{"test part too small", url.Values{"ab_test_percent": {"1"}}},
		{"no wait", url.Values{"ab_wait_days": {"0"}, "ab_wait_hours": {"0"}}},
		{"hours out of range", url.Values{"ab_wait_hours": {"24"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, d := newCampaignTestHandlers(t, "https://panel.example.com")
			if _, err := d.Exec(`UPDATE campaigns SET track_opens = 1, track_clicks = 0`); err != nil {
				t.Fatal(err)
			}
			rec := postCampaignSend(h, abForm(tc.extra))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", rec.Code)
			}
			var jobs int
			d.QueryRow(`SELECT COUNT(*) FROM send_jobs`).Scan(&jobs)
			if jobs != 0 {
				t.Errorf("%d jobs created", jobs)
			}
		})
	}
}

// A pilot, the test switched off and the manual decision
func TestCampaignSend_ABTestVariants(t *testing.T) {
	cases := []struct {
		name              string
		extra             url.Values
		wantPct, wantHeld int
		wantManual        bool
	}{
		{"pilot has no test", url.Values{"dry_run": {"on"}, "dry_run_limit": {"3"}}, 0, 0, false},
		{"switched off", url.Values{"ab_test": {"off"}}, 0, 0, false},
		{"manual", url.Values{"ab_decide": {"manual"}, "ab_wait_hours": {"0"}, "ab_wait_days": {"0"}}, 50, 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, d := newCampaignTestHandlers(t, "https://panel.example.com")
			if _, err := d.Exec(`UPDATE campaigns SET track_opens = 1`); err != nil {
				t.Fatal(err)
			}
			rec := postCampaignSend(h, abForm(tc.extra))
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			var pctTest, held int
			var manual bool
			d.QueryRow(`SELECT ab_test_percent, ab_manual FROM send_jobs`).Scan(&pctTest, &manual)
			d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE status = 'held'`).Scan(&held)
			if pctTest != tc.wantPct || held != tc.wantHeld || manual != tc.wantManual {
				t.Errorf("test %d%%, held %d, manual %v; want %d%%, %d, %v", pctTest, held, manual, tc.wantPct, tc.wantHeld, tc.wantManual)
			}
		})
	}
}
