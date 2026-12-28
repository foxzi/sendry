package db

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestMigrate_NormalizesRecipientEmails(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.SetMaxOpenConns(1)
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}

	// a database from before the normalization: mixed-case duplicates
	for _, q := range []string{
		`DROP INDEX idx_recipients_list_email`,
		`INSERT INTO recipient_lists (id, name, source_type, total_count, active_count) VALUES ('l1', 'one', 'manual', 4, 3)`,
		`INSERT INTO recipient_lists (id, name, source_type) VALUES ('l2', 'two', 'manual')`,
		`INSERT INTO recipients (id, list_id, email, status, created_at) VALUES ('a1', 'l1', 'User@Example.org', 'active', '2026-01-01')`,
		`INSERT INTO recipients (id, list_id, email, status, created_at) VALUES ('a2', 'l1', 'user@example.org', 'unsubscribed', '2026-01-02')`,
		`INSERT INTO recipients (id, list_id, email, status, created_at) VALUES ('a3', 'l1', ' USER@example.org', 'active', '2026-01-03')`,
		`INSERT INTO recipients (id, list_id, email, status, created_at) VALUES ('b1', 'l1', 'Other@Example.org', 'active', '2026-01-01')`,
		`INSERT INTO recipients (id, list_id, email, status, created_at) VALUES ('c1', 'l2', 'USER@example.org', 'active', '2026-01-01')`,
		`INSERT INTO campaigns (id, name, from_email) VALUES ('c', 'c', 'a@example.com')`,
		`INSERT INTO send_jobs (id, campaign_id, recipient_list_id) VALUES ('j', 'c', 'l1')`,
		`INSERT INTO send_job_items (id, job_id, recipient_id) VALUES ('i1', 'j', 'a1')`,
		`INSERT INTO send_job_items (id, job_id, recipient_id) VALUES ('i3', 'j', 'a3')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}

	rows, err := d.Query(`SELECT id, list_id, email, status FROM recipients ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id, list, email, status string
		rows.Scan(&id, &list, &email, &status)
		got = append(got, id+" "+list+" "+email+" "+status)
	}
	rows.Close()
	want := []string{
		"a2 l1 user@example.org unsubscribed", // the unsubscribed duplicate wins
		"b1 l1 other@example.org active",
		"c1 l2 user@example.org active", // another list is not touched
	}
	if len(got) != len(want) {
		t.Fatalf("recipients = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("recipient %d = %q, want %q", i, got[i], want[i])
		}
	}

	var moved int
	d.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE recipient_id = 'a2'`).Scan(&moved)
	if moved != 2 {
		t.Errorf("job items moved to the kept recipient: %d, want 2", moved)
	}
	var total, active int
	d.QueryRow(`SELECT total_count, active_count FROM recipient_lists WHERE id = 'l1'`).Scan(&total, &active)
	if total != 2 || active != 1 {
		t.Errorf("list counts = %d/%d, want 2/1", total, active)
	}

	if _, err := d.Exec(`INSERT INTO recipients (id, list_id, email) VALUES ('x', 'l1', 'OTHER@example.org')`); err == nil {
		t.Error("case-insensitive duplicate inserted")
	}
}

func TestMigrate_Indexes(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	// an old database still has the dropped indexes
	if _, err := d.Exec(`CREATE INDEX idx_email_events_email ON email_events(email)`); err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}

	exists := func(name string) bool {
		var n int
		d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&n)
		return n > 0
	}
	for _, name := range []string{"idx_email_events_email", "idx_email_events_created", "idx_unsubscribes_campaign", "idx_unsubscribes_created"} {
		if exists(name) {
			t.Errorf("index %s not dropped", name)
		}
	}
	for _, name := range []string{"idx_email_events_job_stats", "idx_email_events_dedup", "idx_recipients_list_email"} {
		if !exists(name) {
			t.Errorf("index %s missing", name)
		}
	}

	// tracking is off for campaigns that existed before the columns were added
	var dflt string
	d.QueryRow(`SELECT dflt_value FROM pragma_table_info('campaigns') WHERE name = 'track_opens'`).Scan(&dflt)
	if dflt != "0" {
		t.Errorf("track_opens default = %q, want 0", dflt)
	}
}

func TestMigrate_DropsTrackingDefaults(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	// a database from v0.6.0 has per-key and global tracking defaults
	for _, q := range []string{
		`ALTER TABLE api_keys ADD COLUMN track_opens INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE api_keys ADD COLUMN track_clicks INTEGER NOT NULL DEFAULT 0`,
		`INSERT INTO settings (key, value) VALUES ('tracking.opens_default', '1'), ('tracking.clicks_default', '0'), ('tracking.base_url', 'https://lnk.example.com')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}

	for _, col := range []string{"track_opens", "track_clicks"} {
		if d.columnExists("api_keys", col) {
			t.Errorf("api_keys.%s not dropped", col)
		}
	}
	var keys []string
	rows, err := d.Query(`SELECT key FROM settings WHERE key LIKE 'tracking.%' ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		rows.Scan(&k)
		keys = append(keys, k)
	}
	rows.Close()
	if len(keys) != 1 || keys[0] != "tracking.base_url" {
		t.Errorf("tracking settings = %v, want only tracking.base_url", keys)
	}
}

// A database from before the freeze has no job_campaign_settings: Migrate
// adds the table and keeps the running job as it is.
func TestMigrate_AddsJobCampaignSettings(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`,
		`INSERT INTO campaigns (id, name, from_email) VALUES ('c1', 'camp', 'a@example.com')`,
		`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status) VALUES ('j1', 'c1', 'l1', 'running')`,
		`DROP TABLE job_campaign_settings`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil { // and again: idempotent
		t.Fatal(err)
	}

	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM job_campaign_settings`).Scan(&n); err != nil || n != 1 { // the running job is backfilled
		t.Fatalf("settings rows: %d %v", n, err)
	}
	var status string
	if err := d.QueryRow(`SELECT status FROM send_jobs WHERE id = 'j1'`).Scan(&status); err != nil || status != "running" {
		t.Errorf("job: %q %v", status, err)
	}
	// deleting the job removes its frozen settings
	if _, err := d.Exec(`DELETE FROM send_jobs WHERE id = 'j1'`); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM job_campaign_settings`).Scan(&n); err != nil || n != 0 {
		t.Errorf("settings of a deleted job kept: %d %v", n, err)
	}
}

func TestMigrate_BackfillsMCPChangedAt(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.SetMaxOpenConns(1)
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	// a database from before the column: lists and audit entries only
	for _, q := range []string{
		`ALTER TABLE recipient_lists DROP COLUMN mcp_changed_at`,
		`INSERT INTO recipient_lists (id, name, source_type) VALUES ('mcp', 'm', 'manual')`,
		`INSERT INTO recipient_lists (id, name, source_type) VALUES ('panel', 'p', 'manual')`,
		`INSERT INTO audit_log (action, entity_type, entity_id, details, created_at) VALUES ('create', 'recipient_list', 'mcp', '{"source":"mcp"}', '2026-01-01 10:00:00')`,
		`INSERT INTO audit_log (action, entity_type, entity_id, details, created_at) VALUES ('recipients_add', 'recipient_list', 'mcp', '{"source":"mcp"}', '2026-01-02 10:00:00')`,
		`INSERT INTO audit_log (action, entity_type, entity_id, details, created_at) VALUES ('review', 'recipient_list', 'mcp', '{"source":"panel"}', '2026-01-03 10:00:00')`,
		`INSERT INTO audit_log (action, entity_type, entity_id, details, created_at) VALUES ('x', 'recipient_list', 'panel', '{"source":"panel"}', '2026-01-03 10:00:00')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	var mcp, panel *time.Time
	if err := d.QueryRow(`SELECT (SELECT mcp_changed_at FROM recipient_lists WHERE id = 'mcp'), (SELECT mcp_changed_at FROM recipient_lists WHERE id = 'panel')`).Scan(&mcp, &panel); err != nil {
		t.Fatal(err)
	}
	if mcp == nil || mcp.Format("2006-01-02 15:04") != "2026-01-02 10:00" || panel != nil {
		t.Errorf("mcp_changed_at: mcp=%v panel=%v", mcp, panel)
	}
	// a second start keeps it
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrate_BackfillsMCPCreatedBy(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.SetMaxOpenConns(1)
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	// a database from before the columns
	for _, q := range []string{
		`ALTER TABLE templates DROP COLUMN mcp_created_by`,
		`ALTER TABLE recipient_lists DROP COLUMN mcp_created_by`,
		`ALTER TABLE campaigns DROP COLUMN mcp_created_by`,
		`INSERT INTO templates (id, name, subject) VALUES ('t-mcp', 'a', 's'), ('t-panel', 'b', 's'), ('t-upd', 'c', 's')`,
		`INSERT INTO recipient_lists (id, name, source_type) VALUES ('l-mcp', 'm', 'manual'), ('l-panel', 'p', 'manual')`,
		`INSERT INTO campaigns (id, name, from_email) VALUES ('c-mcp', 'm', 'a@example.com'), ('c-panel', 'p', 'a@example.com')`,
		`INSERT INTO audit_log (user_id, action, entity_type, entity_id, details) VALUES ('u1', 'create', 'template', 't-mcp', '{"source":"mcp","token_id":"tk"}')`,
		`INSERT INTO audit_log (user_id, action, entity_type, entity_id, details) VALUES ('u2', 'create', 'template', 't-panel', '{"name":"x"}')`,
		`INSERT INTO audit_log (user_id, action, entity_type, entity_id, details) VALUES ('u2', 'update', 'template', 't-upd', '{"source":"mcp","token_id":"tk"}')`,
		`INSERT INTO audit_log (user_id, action, entity_type, entity_id, details) VALUES ('u1', 'create', 'recipient_list', 'l-mcp', '{"source":"mcp","token_id":"tk"}')`,
		`INSERT INTO audit_log (user_id, action, entity_type, entity_id, details) VALUES ('u3', 'create', 'campaign', 'c-mcp', '{"source":"mcp","token_id":"tk"}')`,
		`INSERT INTO audit_log (user_id, action, entity_type, entity_id, details) VALUES ('u3', 'create', 'campaign', 'c-panel', 'not json')`,
		// a row that only says source=mcp, without the token an MCP row carries, does not count
		`INSERT INTO audit_log (user_id, action, entity_type, entity_id, details) VALUES ('u9', 'create', 'recipient_list', 'l-panel', '{"source":"mcp"}')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	owner := func(table, id string) string {
		var u string
		if err := d.QueryRow(`SELECT mcp_created_by FROM `+table+` WHERE id = ?`, id).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	for _, c := range []struct{ table, id, want string }{
		{"templates", "t-mcp", "u1"}, {"templates", "t-panel", ""}, {"templates", "t-upd", ""},
		{"recipient_lists", "l-mcp", "u1"}, {"recipient_lists", "l-panel", ""},
		{"campaigns", "c-mcp", "u3"}, {"campaigns", "c-panel", ""},
	} {
		if got := owner(c.table, c.id); got != c.want {
			t.Errorf("%s %s: mcp_created_by=%q, want %q", c.table, c.id, got, c.want)
		}
	}
	// a second start changes nothing, even when the audit log changes
	if _, err := d.Exec(`UPDATE audit_log SET user_id = 'zzz'`); err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	if got := owner("templates", "t-mcp"); got != "u1" {
		t.Errorf("second start: %q", got)
	}
}

// Running and paused jobs that started before the freeze get their settings
// from the current campaign when the database is migrated.
func TestMigrate_BackfillsJobCampaignSettings(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`,
		`INSERT INTO templates (id, name, subject) VALUES ('t1', 'tpl', 's')`,
		`INSERT INTO campaigns (id, name, from_email, from_name, reply_to, variables, track_opens, track_clicks, add_utm)
			VALUES ('c1', 'camp', 'a@example.com', 'Ann', 'r@example.com', '{"A":"1"}', 1, 0, 1)`,
		`INSERT INTO campaign_variants (id, campaign_id, name, template_id, subject_override) VALUES ('v1', 'c1', 'A', 't1', 'Over')`,
		`INSERT INTO global_variables (key, value) VALUES ('Brand', 'B')`,
		`INSERT INTO send_jobs (id, campaign_id, recipient_list_id, status) VALUES ('running', 'c1', 'l1', 'running'), ('paused', 'c1', 'l1', 'paused'),
			('scheduled', 'c1', 'l1', 'scheduled'), ('done', 'c1', 'l1', 'completed')`,
		`DELETE FROM job_campaign_settings`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Query(`SELECT job_id FROM job_campaign_settings ORDER BY job_id`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 2 || ids[0] != "paused" || ids[1] != "running" {
		t.Fatalf("backfilled jobs: %v", ids)
	}

	var data string
	if err := d.QueryRow(`SELECT settings FROM job_campaign_settings WHERE job_id = 'running'`).Scan(&data); err != nil {
		t.Fatal(err)
	}
	// the keys are the JSON names of models.JobCampaignSettings
	var raw map[string]any
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
	so, _ := raw["subject_overrides"].(map[string]any)
	gv, _ := raw["global_variables"].(map[string]any)
	if raw["from_name"] != "Ann" || raw["reply_to"] != "r@example.com" || raw["variables"] != `{"A":"1"}` || raw["name"] != "camp" ||
		raw["track_opens"] != true || raw["track_clicks"] != false || raw["add_utm"] != true || so["v1"] != "Over" || gv["Brand"] != "B" || gv["current_year"] == nil {
		t.Errorf("settings: %s", data)
	}

	// a second migration keeps the stored rows
	if _, err := d.Exec(`UPDATE campaigns SET from_name = 'Changed'`); err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	var data2 string
	d.QueryRow(`SELECT settings FROM job_campaign_settings WHERE job_id = 'running'`).Scan(&data2)
	if data2 != data {
		t.Errorf("a stored row was replaced:\n%s\n%s", data, data2)
	}
}

// The first user becomes an administrator only while there is none.
func TestMigrate_FirstAdmin(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.SetMaxOpenConns(1)
	role := func() (r string) {
		t.Helper()
		if err := d.Migrate(); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRow(`SELECT role FROM users WHERE id = 'first'`).Scan(&r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	exec := func(q string) {
		t.Helper()
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO users (id, email, password_hash, role, created_at) VALUES ('first', 'a@example.com', 'x', 'user', '2026-01-01'), ('second', 'b@example.com', 'x', 'user', '2026-01-02')`)
	if r := role(); r != "admin" {
		t.Errorf("no administrator: the first user is %q", r)
	}
	exec(`UPDATE users SET role = CASE id WHEN 'first' THEN 'user' ELSE 'admin' END`)
	if r := role(); r != "user" {
		t.Errorf("a demoted first user became %q again", r)
	}
}
