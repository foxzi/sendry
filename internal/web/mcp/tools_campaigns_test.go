package mcp

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

const testOrigin = "https://panel.example.com"

// campaignsSetup starts a server with a public URL (tracking on by default)
// and a token with the campaigns group.
func campaignsSetup(t *testing.T, origin string) (*sql.DB, *sdk.ClientSession) {
	t.Helper()
	d, srv := setupWith(t, func(s *Server) { s.WithPublicURL(origin) })
	return d, connect(t, srv.URL, issue(t, d, models.MCPPermCampaigns).Token)
}

func newCampaign(t *testing.T, cs *sdk.ClientSession, args map[string]any) getCampaignOut {
	t.Helper()
	if _, ok := args["name"]; !ok {
		args["name"] = "Spring"
	}
	if _, ok := args["from_email"]; !ok {
		args["from_email"] = "news@example.com"
	}
	var out getCampaignOut
	decode(t, call(t, cs, "create_campaign", args), &out)
	return out
}

func newTemplate(t *testing.T, d *sql.DB, name, subject string) string {
	t.Helper()
	tpl := &models.Template{Name: name, Subject: subject, HTML: "<p>hi</p>"}
	if err := repository.NewTemplateRepository(d).Create(tpl, "test"); err != nil {
		t.Fatal(err)
	}
	return tpl.ID
}

// useVariant makes a job use the variant, so it counts as in use.
func useVariant(t *testing.T, d *sql.DB, campaignID, variantID string) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO recipient_lists (id, name, source_type) VALUES ('rl1', 'l', 'manual')`,
		`INSERT INTO recipients (id, list_id, email) VALUES ('r1', 'rl1', 'a@example.org')`,
		`INSERT INTO send_jobs (id, campaign_id, recipient_list_id) VALUES ('j1', '` + campaignID + `', 'rl1')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if variantID != "" {
		if _, err := d.Exec(`INSERT INTO send_job_items (id, job_id, recipient_id, variant_id) VALUES ('i1', 'j1', 'r1', ?)`, variantID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCampaignToolsNeedPermissions(t *testing.T) {
	d, srv := setup(t)
	write := []string{"create_campaign", "update_campaign", "set_campaign_variants"}
	without := listToolNames(t, connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token))
	for _, n := range write {
		if slices.Contains(without, n) {
			t.Errorf("%s exposed without campaigns", n)
		}
	}
	if !slices.Contains(without, "get_campaign") {
		t.Error("get_campaign is a read tool")
	}
	with := listToolNames(t, connect(t, srv.URL, issue(t, d, models.MCPPermCampaigns).Token))
	for _, n := range write {
		if !slices.Contains(with, n) {
			t.Errorf("%s missing with campaigns", n)
		}
	}
	// nothing here sends mail
	for _, n := range with {
		if strings.HasPrefix(n, "send") || strings.Contains(n, "launch") || strings.Contains(n, "start") {
			t.Errorf("campaigns group exposes %s", n)
		}
	}
}

func TestCreateCampaignDefaultsAndFields(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	tpl := newTemplate(t, d, "T1", "Hello {{Name}}")
	out := newCampaign(t, cs, map[string]any{
		"name": "  Spring sale ", "description": "d", "from_email": " news@example.com ", "from_name": "News", "reply_to": "r@example.com",
		"variables": map[string]any{"Promo": "SPRING"},
		"variants":  []any{map[string]any{"template_id": tpl}},
	})
	c, err := repository.NewCampaignRepository(d).GetByID(out.ID)
	if err != nil || c == nil {
		t.Fatalf("campaign: %v %v", c, err)
	}
	if c.Name != "Spring sale" || c.FromEmail != "news@example.com" || c.FromName != "News" || c.ReplyTo != "r@example.com" || c.Description != "d" {
		t.Errorf("campaign: %+v", c)
	}
	if c.Variables != `{"Promo":"SPRING"}` {
		t.Errorf("variables: %s", c.Variables)
	}
	// the wizard defaults: tracking on with a public URL, UTM off
	if !c.TrackOpens || !c.TrackClicks || c.AddUTM {
		t.Errorf("tracking defaults: %+v", c)
	}
	if len(out.Variants) != 1 || out.Variants[0].Name != "A" || out.Variants[0].TemplateID != tpl || out.Variants[0].TemplateName != "T1" || out.Variants[0].SubjectOverride != "" {
		t.Errorf("variants: %+v", out.Variants)
	}
	vs, _ := repository.NewCampaignRepository(d).GetVariants(out.ID)
	if len(vs) != 1 || vs[0].Weight != 1 {
		t.Errorf("stored variants: %+v", vs)
	}
	if out.Variables["Promo"] != "SPRING" || out.JobCount != 0 {
		t.Errorf("out: %+v", out)
	}
}

func TestCreateCampaignWithoutVariantsAndExplicitFlags(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	out := newCampaign(t, cs, map[string]any{"track_opens": false, "add_utm": true})
	if len(out.Variants) != 0 {
		t.Errorf("variants: %+v", out.Variants)
	}
	c, _ := repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.TrackOpens || !c.TrackClicks || !c.AddUTM {
		t.Errorf("flags: %+v", c)
	}
	if c.Variables != "" {
		t.Errorf("variables: %q", c.Variables)
	}
}

func TestCreateCampaignTrackingOffWithoutPublicURL(t *testing.T) {
	d, cs := campaignsSetup(t, "")
	out := newCampaign(t, cs, map[string]any{})
	c, _ := repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.TrackOpens || c.TrackClicks || out.Note != "" {
		t.Errorf("defaults without URL: %+v note=%q", c, out.Note)
	}
	out = newCampaign(t, cs, map[string]any{"track_opens": true})
	c, _ = repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.TrackOpens || !strings.Contains(out.Note, "public URL") {
		t.Errorf("forced off: %+v note=%q", c, out.Note)
	}
}

func TestCreateCampaignABAndSubjectOverride(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	a := newTemplate(t, d, "A", "Subject A")
	b := newTemplate(t, d, "B", "Subject B")
	out := newCampaign(t, cs, map[string]any{"variants": []any{
		map[string]any{"template_id": a, "subject_override": " Subject A "}, // same as the template: no override
		map[string]any{"template_id": b, "subject_override": "Other {{Name}}"},
	}})
	if len(out.Variants) != 2 || out.Variants[0].Name != "A" || out.Variants[1].Name != "B" {
		t.Fatalf("variants: %+v", out.Variants)
	}
	if out.Variants[0].SubjectOverride != "" || out.Variants[1].SubjectOverride != "Other {{Name}}" {
		t.Errorf("overrides: %+v", out.Variants)
	}
}

func TestCreateCampaignValidation(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	tpl := newTemplate(t, d, "T", "S")
	base := func(over map[string]any) map[string]any {
		m := map[string]any{"name": "n", "from_email": "a@example.com"}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	manyVars := map[string]any{}
	for i := 0; i < 51; i++ {
		manyVars["v"+strings.Repeat("x", i)] = "1"
	}
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"no name", base(map[string]any{"name": "  "}), "name is required"},
		{"long name", base(map[string]any{"name": strings.Repeat("x", 201)}), "name is longer"},
		{"long description", base(map[string]any{"description": strings.Repeat("x", 2001)}), "description is longer"},
		{"long from name", base(map[string]any{"from_name": strings.Repeat("x", 201)}), "from_name is longer"},
		{"no from", base(map[string]any{"from_email": ""}), "From Email is required"},
		{"from without at", base(map[string]any{"from_email": "news"}), "not an email address"},
		{"reply without at", base(map[string]any{"reply_to": "me"}), "Reply-To is not an email address"},
		{"from with space", base(map[string]any{"from_email": "a b@example.com"}), "not a valid address"},
		{"from newline", base(map[string]any{"from_email": "a@example.com\nBcc: x@y.z"}), "control"},
		{"long reply", base(map[string]any{"reply_to": strings.Repeat("x", 250) + "@example.com"}), "reply_to is longer"},
		{"bad var name", base(map[string]any{"variables": map[string]any{"1bad": "x"}}), "variable name is not valid"},
		{"long var value", base(map[string]any{"variables": map[string]any{"ok": strings.Repeat("x", 2001)}}), "longer than 2000"},
		{"too many vars", base(map[string]any{"variables": manyVars}), "more than 50"},
		{"three variants", base(map[string]any{"variants": []any{map[string]any{"template_id": tpl}, map[string]any{"template_id": tpl}, map[string]any{"template_id": tpl}}}), "at most 2"},
		{"variant no template", base(map[string]any{"variants": []any{map[string]any{"template_id": ""}}}), "template_id is required for version A"},
		{"variant unknown template", base(map[string]any{"variants": []any{map[string]any{"template_id": tpl}, map[string]any{"template_id": "nope"}}}), `template "nope" not found for version B`},
		{"long subject", base(map[string]any{"variants": []any{map[string]any{"template_id": tpl, "subject_override": strings.Repeat("x", 501)}}}), "subject_override of version A is longer"},
	}
	for _, c := range cases {
		if msg := callErr(t, cs, "create_campaign", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q does not contain %q", c.name, msg, c.want)
		}
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM campaigns`).Scan(&n)
	if n != 0 {
		t.Errorf("%d campaigns saved by failed calls", n)
	}
}

func TestCreateCampaignIsAtomic(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	tpl := newTemplate(t, d, "T", "S")
	// the second template is gone between the check and the insert: simulate by
	// a trigger that fails the second variant insert
	if _, err := d.Exec(`CREATE TRIGGER fail_b BEFORE INSERT ON campaign_variants WHEN NEW.name = 'B' BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	msg := callErr(t, cs, "create_campaign", map[string]any{"name": "n", "from_email": "a@example.com", "variants": []any{
		map[string]any{"template_id": tpl}, map[string]any{"template_id": tpl},
	}})
	if !strings.Contains(msg, "create campaign failed") || strings.Contains(msg, "boom") {
		t.Errorf("error: %s", msg)
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM campaigns`).Scan(&n)
	if n != 0 {
		t.Errorf("campaign left behind: %d", n)
	}
}

func TestGetCampaign(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermCampaigns).Token)
	tpl := newTemplate(t, d, "T1", "S")
	created := newCampaign(t, cs, map[string]any{"variants": []any{map[string]any{"template_id": tpl}}, "variables": map[string]any{"K": "v"}})
	useVariant(t, d, created.ID, mustVariantID(t, d, created.ID, 0))

	read := connect(t, srv.URL, issue(t, d).Token) // read only
	var out getCampaignOut
	decode(t, call(t, read, "get_campaign", map[string]any{"campaign_id": created.ID}), &out)
	if out.ID != created.ID || out.Name != "Spring" || out.JobCount != 1 || len(out.Variants) != 1 || out.Variants[0].TemplateName != "T1" || out.Variables["K"] != "v" {
		t.Errorf("get_campaign: %+v", out)
	}
	if msg := callErr(t, read, "get_campaign", map[string]any{"campaign_id": "missing"}); !strings.Contains(msg, "not found") {
		t.Errorf("missing: %s", msg)
	}
	if msg := callErr(t, read, "get_campaign", map[string]any{"campaign_id": " "}); !strings.Contains(msg, "campaign_id is required") {
		t.Errorf("empty: %s", msg)
	}
}

func mustVariantID(t *testing.T, d *sql.DB, campaignID string, i int) string {
	t.Helper()
	vs, err := repository.NewCampaignRepository(d).GetVariants(campaignID)
	if err != nil || len(vs) <= i {
		t.Fatalf("variants: %v %v", vs, err)
	}
	return vs[i].ID
}

func TestUpdateCampaignPartial(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	out := newCampaign(t, cs, map[string]any{
		"description": "old", "from_name": "News", "reply_to": "r@example.com", "variables": map[string]any{"A": "1"},
	})
	var up getCampaignOut
	decode(t, call(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "name": "Renamed"}), &up)
	c, _ := repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.Name != "Renamed" || c.Description != "old" || c.FromName != "News" || c.ReplyTo != "r@example.com" || c.FromEmail != "news@example.com" || c.Variables != `{"A":"1"}` || !c.TrackOpens {
		t.Errorf("untouched fields changed: %+v", c)
	}
	if up.Name != "Renamed" {
		t.Errorf("out: %+v", up)
	}

	// false and empty values are set explicitly
	call(t, cs, "update_campaign", map[string]any{
		"campaign_id": out.ID, "description": "", "reply_to": "", "from_name": "", "track_opens": false, "track_clicks": false, "add_utm": true,
		"variables": map[string]any{},
	})
	c, _ = repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.Description != "" || c.ReplyTo != "" || c.FromName != "" || c.TrackOpens || c.TrackClicks || !c.AddUTM || c.Variables != "" {
		t.Errorf("explicit values: %+v", c)
	}

	// variables are replaced as a whole
	call(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "variables": map[string]any{"B": "2"}})
	call(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "variables": map[string]any{"C": "3"}})
	c, _ = repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.Variables != `{"C":"3"}` {
		t.Errorf("variables: %s", c.Variables)
	}
	call(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "from_email": "other@example.com"})
	c, _ = repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.FromEmail != "other@example.com" {
		t.Errorf("from: %s", c.FromEmail)
	}
}

func TestUpdateCampaignValidation(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	out := newCampaign(t, cs, map[string]any{})
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"nothing", map[string]any{"campaign_id": out.ID}, "nothing to change"},
		{"blank id", map[string]any{"campaign_id": " ", "name": "x"}, "campaign_id is required"},
		{"unknown", map[string]any{"campaign_id": "zzz", "name": "x"}, `campaign "zzz" not found`},
		{"empty name", map[string]any{"campaign_id": out.ID, "name": " "}, "name is required"},
		{"long name", map[string]any{"campaign_id": out.ID, "name": strings.Repeat("x", 201)}, "longer"},
		{"empty from", map[string]any{"campaign_id": out.ID, "from_email": ""}, "From Email is required"},
		{"bad from", map[string]any{"campaign_id": out.ID, "from_email": "nope"}, "not an email address"},
		{"bad reply", map[string]any{"campaign_id": out.ID, "reply_to": "nope"}, "Reply-To"},
		{"bad vars", map[string]any{"campaign_id": out.ID, "variables": map[string]any{"a-b": "x"}}, "variable name"},
	}
	for _, c := range cases {
		if msg := callErr(t, cs, "update_campaign", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q does not contain %q", c.name, msg, c.want)
		}
	}
	c, _ := repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.Name != "Spring" || c.FromEmail != "news@example.com" {
		t.Errorf("failed updates changed the campaign: %+v", c)
	}
}

func TestUpdateCampaignTrackingNeedsPublicURL(t *testing.T) {
	d, cs := campaignsSetup(t, "")
	out := newCampaign(t, cs, map[string]any{})
	var up getCampaignOut
	decode(t, call(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "track_clicks": true}), &up)
	c, _ := repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.TrackClicks || !strings.Contains(up.Note, "public URL") {
		t.Errorf("clicks: %+v note=%q", c, up.Note)
	}
}

func TestSetCampaignVariants(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	t1 := newTemplate(t, d, "T1", "S1")
	t2 := newTemplate(t, d, "T2", "S2")
	t3 := newTemplate(t, d, "T3", "S3")
	out := newCampaign(t, cs, map[string]any{})
	set := func(variants ...any) getCampaignOut {
		var o getCampaignOut
		decode(t, call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": variants}), &o)
		return o
	}
	o := set(map[string]any{"template_id": t1})
	if len(o.Variants) != 1 || o.Variants[0].TemplateID != t1 {
		t.Fatalf("one: %+v", o.Variants)
	}
	o = set(map[string]any{"template_id": t1}, map[string]any{"template_id": t2, "subject_override": "Custom"})
	if len(o.Variants) != 2 || o.Variants[1].Name != "B" || o.Variants[1].SubjectOverride != "Custom" {
		t.Fatalf("two: %+v", o.Variants)
	}
	// same input again changes nothing
	before, _ := repository.NewCampaignRepository(d).GetVariants(out.ID)
	set(map[string]any{"template_id": t1}, map[string]any{"template_id": t2, "subject_override": "Custom"})
	after, _ := repository.NewCampaignRepository(d).GetVariants(out.ID)
	if len(before) != len(after) || before[0].ID != after[0].ID || before[1].ID != after[1].ID {
		t.Errorf("not idempotent: %+v -> %+v", before, after)
	}
	// B removed, A replaced (nothing sent yet, so rows are reused or removed)
	o = set(map[string]any{"template_id": t3})
	if len(o.Variants) != 1 || o.Variants[0].TemplateID != t3 {
		t.Fatalf("replace: %+v", o.Variants)
	}
	all, _ := repository.NewCampaignRepository(d).GetVariants(out.ID)
	if len(all) != 1 {
		t.Errorf("unused variants kept: %+v", all)
	}
}

func TestSetCampaignVariantsKeepsVariantsUsedByJobs(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	t1 := newTemplate(t, d, "T1", "S1")
	t2 := newTemplate(t, d, "T2", "S2")
	out := newCampaign(t, cs, map[string]any{"variants": []any{map[string]any{"template_id": t1}}})
	oldID := mustVariantID(t, d, out.ID, 0)
	useVariant(t, d, out.ID, oldID)

	var o getCampaignOut
	decode(t, call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": t2}}}), &o)
	if len(o.Variants) != 1 || o.Variants[0].TemplateID != t2 {
		t.Fatalf("active: %+v", o.Variants)
	}
	all, _ := repository.NewCampaignRepository(d).GetVariants(out.ID)
	if len(all) != 2 {
		t.Fatalf("variants: %+v", all)
	}
	for _, v := range all {
		if v.ID == oldID && (v.Weight != 0 || v.TemplateID != t1) {
			t.Errorf("used variant changed: %+v", v)
		}
	}
	var item string
	d.QueryRow(`SELECT variant_id FROM send_job_items WHERE id = 'i1'`).Scan(&item)
	if item != oldID {
		t.Errorf("job item points to %s", item)
	}
}

func TestSetCampaignVariantsValidation(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	t1 := newTemplate(t, d, "T1", "S1")
	out := newCampaign(t, cs, map[string]any{"variants": []any{map[string]any{"template_id": t1}}})
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"unknown campaign", map[string]any{"campaign_id": "zzz", "variants": []any{map[string]any{"template_id": t1}}}, "not found"},
		{"no variants", map[string]any{"campaign_id": out.ID, "variants": []any{}}, "at least one version"},
		{"three", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": t1}, map[string]any{"template_id": t1}, map[string]any{"template_id": t1}}}, "at most 2"},
		{"unknown template", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": "nope"}}}, "not found for version A"},
		{"no template", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": " "}}}, "template_id is required"},
	}
	for _, c := range cases {
		if msg := callErr(t, cs, "set_campaign_variants", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q does not contain %q", c.name, msg, c.want)
		}
	}
	// a failed call leaves the versions as they were
	vs, _ := repository.NewCampaignRepository(d).GetVariants(out.ID)
	if len(vs) != 1 || vs[0].TemplateID != t1 {
		t.Errorf("variants changed: %+v", vs)
	}
}

func TestCampaignChangesAreAudited(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	tpl := newTemplate(t, d, "T1", "S")
	out := newCampaign(t, cs, map[string]any{"variants": []any{map[string]any{"template_id": tpl}}, "variables": map[string]any{"Secret": "hunter2"}})
	call(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "name": "N2", "add_utm": true, "variables": map[string]any{"Secret": "hunter3"}})
	call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": tpl, "subject_override": "x"}}})

	seen := map[string]string{}
	for _, a := range auditRows(t, d) {
		if a.EntityType == "campaign" && a.EntityID == out.ID {
			seen[a.Action] = a.Details
		}
	}
	for _, act := range []string{"create", "update", "variants_update"} {
		det, ok := seen[act]
		if !ok {
			t.Errorf("no %s audit row", act)
			continue
		}
		if !strings.Contains(det, `"source":"mcp"`) || !strings.Contains(det, `"token":"t"`) || !strings.Contains(det, `"token_id"`) {
			t.Errorf("%s details: %s", act, det)
		}
		if strings.Contains(det, "hunter") {
			t.Errorf("%s audit holds a variable value: %s", act, det)
		}
	}
	if d := seen["update"]; !strings.Contains(d, `"name"`) || !strings.Contains(d, `"add_utm"`) || !strings.Contains(d, `"variables"`) {
		t.Errorf("update fields: %s", d)
	}
	if d := seen["create"]; !strings.Contains(d, `"variants":1`) {
		t.Errorf("create details: %s", d)
	}
	if d := seen["variants_update"]; !strings.Contains(d, tpl) {
		t.Errorf("variants details: %s", d)
	}
}

func TestFailedCampaignCallsAreNotAudited(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	callErr(t, cs, "create_campaign", map[string]any{"name": "", "from_email": "a@example.com"})
	callErr(t, cs, "update_campaign", map[string]any{"campaign_id": "zzz", "name": "x"})
	for _, a := range auditRows(t, d) {
		if a.EntityType == "campaign" {
			t.Errorf("audit row for a failed call: %+v", a)
		}
	}
}

func TestToolNamesCampaignsGroup(t *testing.T) {
	s := &Server{}
	got := s.ToolNames([]string{models.MCPPermRead, models.MCPPermCampaigns})
	for _, n := range []string{"get_campaign", "create_campaign", "update_campaign", "set_campaign_variants"} {
		if !slices.Contains(got, n) {
			t.Errorf("%s missing: %v", n, got)
		}
	}
	only := s.ToolNames([]string{models.MCPPermCampaigns})
	slices.Sort(only)
	if !slices.Equal(only, []string{"create_campaign", "set_campaign_variants", "update_campaign"}) {
		t.Errorf("campaigns only: %v", only)
	}
}

func setJobStatus(t *testing.T, d *sql.DB, status string) {
	t.Helper()
	if _, err := d.Exec(`UPDATE send_jobs SET status = ? WHERE id = 'j1'`, status); err != nil {
		t.Fatal(err)
	}
}

// One that is running, paused or scheduled through MCP has its settings frozen,
// one scheduled in the panel takes the edits when it starts: such an edit needs
// the code of the warning.
func TestUpdateCampaignWhileLaunchUnfinished(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	out := newCampaign(t, cs, map[string]any{"from_name": "News", "variables": map[string]any{"A": "1"}})
	useVariant(t, d, out.ID, "")

	live := []map[string]any{
		{"from_email": "other@example.com"}, {"from_name": "Other"}, {"reply_to": "r@example.com"},
		{"variables": map[string]any{"B": "2"}}, {"track_opens": false}, {"track_clicks": false}, {"add_utm": true},
	}
	edit := func(f map[string]any) string {
		t.Helper()
		args := map[string]any{"campaign_id": out.ID}
		for k, v := range f {
			args[k] = v
		}
		var o getCampaignOut
		decode(t, call(t, cs, "update_campaign", args), &o)
		return o.Note
	}
	setJobStatus(t, d, "scheduled")
	for _, f := range live {
		args := map[string]any{"campaign_id": out.ID}
		for k, v := range f {
			args[k] = v
		}
		f = confirmed(t, cs, "update_campaign", args, "j1", "WILL CHANGE THE EMAIL", "Nothing was saved")
		if note := edit(f); !strings.Contains(note, "Scheduled job j1") || !strings.Contains(note, "will use the new sender") || strings.Contains(note, "does not affect") {
			t.Errorf("scheduled %v: note %q", f, note)
		}
	}
	c, _ := repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.FromEmail != "other@example.com" || c.FromName != "Other" || c.ReplyTo != "r@example.com" || c.TrackOpens || !c.AddUTM {
		t.Errorf("edits were not saved: %+v", c)
	}

	// what the launch does not read needs no question
	edit(map[string]any{"description": "about"})
	// a code is good for the change it was given for only
	other := confirmed(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "from_name": "One"}, "sender name")
	other["from_name"] = "Two"
	callErr(t, cs, "update_campaign", other)
	if c, _ := repository.NewCampaignRepository(d).GetByID(out.ID); c.FromName != "Other" {
		t.Errorf("a refused edit was saved: %q", c.FromName)
	}

	// scheduled with frozen settings, as launch_campaign does
	if _, err := repository.NewJobRepository(d).FreezeJobSettings("j1"); err != nil {
		t.Fatal(err)
	}
	if note := edit(map[string]any{"from_name": "Later"}); !strings.Contains(note, "job j1 (scheduled)") || !strings.Contains(note, "does not affect it") || strings.Contains(note, "will use") {
		t.Errorf("frozen: note %q", note)
	}

	for _, status := range []string{"running", "paused"} {
		setJobStatus(t, d, status)
		for _, f := range live {
			args := map[string]any{"campaign_id": out.ID}
			for k, v := range f {
				args[k] = v
			}
			var o getCampaignOut
			decode(t, call(t, cs, "update_campaign", args), &o)
			if !strings.Contains(o.Note, "job j1 ("+status+")") || !strings.Contains(o.Note, "does not affect it") || !strings.Contains(o.Note, "Reply-To") {
				t.Errorf("%s %v: note %q", status, f, o.Note)
			}
		}
	}
	c, _ = repository.NewCampaignRepository(d).GetByID(out.ID)
	if c.FromEmail != "other@example.com" || c.FromName != "Other" || c.ReplyTo != "r@example.com" || !c.AddUTM {
		t.Errorf("edits while running were not saved: %+v", c)
	}

	for _, status := range []string{"completed", "failed", "cancelled", "draft"} {
		setJobStatus(t, d, status)
		var done getCampaignOut
		decode(t, call(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "from_name": "N " + status, "name": "Name " + status}), &done)
		if done.Note != "" {
			t.Errorf("%s: unexpected note %q", status, done.Note)
		}
	}
}

func TestSetCampaignVariantsNotesLaunchInProgress(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	t1 := newTemplate(t, d, "T1", "S1")
	out := newCampaign(t, cs, map[string]any{})
	useVariant(t, d, out.ID, "")
	set := func() getCampaignOut {
		var o getCampaignOut
		decode(t, call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID,
			"variants": []any{map[string]any{"template_id": t1, "subject_override": "New subject"}}}), &o)
		return o
	}
	setJobStatus(t, d, "running")
	if o := set(); !strings.Contains(o.Note, "job j1 (running)") || !strings.Contains(o.Note, "does not affect it") {
		t.Errorf("running: note %q", o.Note)
	}
	setJobStatus(t, d, "scheduled")
	if o := set(); !strings.Contains(o.Note, "Scheduled job j1") || !strings.Contains(o.Note, "subject or the template") || strings.Contains(o.Note, "does not affect") {
		t.Errorf("scheduled: note %q", o.Note)
	}
	setJobStatus(t, d, "completed")
	if o := set(); o.Note != "" {
		t.Errorf("completed: note %q", o.Note)
	}
}

func TestUpdateCampaignChecksOnlyGivenFields(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	repo := repository.NewCampaignRepository(d)
	c := &models.Campaign{
		Name: "Old", Description: strings.Repeat("d", 25000), FromEmail: "news@example.com",
		FromName: strings.Repeat("n", 300), ReplyTo: "Support <support@example.com>", Variables: `{"1bad":"x"}`,
	}
	if err := repo.Create(c); err != nil {
		t.Fatal(err)
	}
	var out getCampaignOut
	decode(t, call(t, cs, "update_campaign", map[string]any{"campaign_id": c.ID, "name": "New"}), &out)
	got, _ := repo.GetByID(c.ID)
	if got.Name != "New" || got.ReplyTo != c.ReplyTo || got.FromName != c.FromName || len(got.Description) != 25000 || got.Variables != c.Variables {
		t.Errorf("other fields changed: %+v", got)
	}
	if !out.Truncated || out.Variables["1bad"] != "x" {
		t.Errorf("output: truncated=%v vars=%v", out.Truncated, out.Variables)
	}
	// the given field is still checked
	if msg := callErr(t, cs, "update_campaign", map[string]any{"campaign_id": c.ID, "description": strings.Repeat("d", 2001)}); !strings.Contains(msg, "longer") {
		t.Errorf("description: %s", msg)
	}
	// from stays required
	if msg := callErr(t, cs, "update_campaign", map[string]any{"campaign_id": c.ID, "from_email": " "}); !strings.Contains(msg, "required") {
		t.Errorf("from: %s", msg)
	}
}

func TestSenderAddressAndNameRules(t *testing.T) {
	_, cs := campaignsSetup(t, testOrigin)
	bad := []map[string]any{
		{"from_email": "a@b.ru>"}, {"from_email": "a@"}, {"from_email": "Name <a@b.ru>"}, {"from_email": "a@b"},
		{"reply_to": "a@"}, {"reply_to": "Support <a@b.ru"}, {"reply_to": "a@b.ru\r\nBcc: x@y.z"},
		{"from_name": "ACME, Inc."}, {"from_name": "A\"B"}, {"from_name": "A <B>"}, {"from_name": "A;B"}, {"from_name": "A:B"},
		{"from_name": "A\r\nBcc: x@y.z"}, {"from_name": "A\nB"}, {"from_name": "(A)"},
	}
	for _, f := range bad {
		args := map[string]any{"name": "n", "from_email": "ok@example.com"}
		for k, v := range f {
			args[k] = v
		}
		callErr(t, cs, "create_campaign", args)
	}
	for _, f := range []map[string]any{{"reply_to": "Support <s@example.com>"}, {"reply_to": "s@example.com"}, {"from_name": "ACME Inc"}, {"from_name": "Ёлка и Ко"}} {
		args := map[string]any{"name": "n", "from_email": "ok@example.com"}
		for k, v := range f {
			args[k] = v
		}
		call(t, cs, "create_campaign", args)
	}
	out := newCampaign(t, cs, map[string]any{})
	for _, f := range bad {
		args := map[string]any{"campaign_id": out.ID}
		for k, v := range f {
			args[k] = v
		}
		callErr(t, cs, "update_campaign", args)
	}
}

func TestSubjectOverrideIsChecked(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	tpl := newTemplate(t, d, "T", "S")
	for _, subj := range []string{"a\nb", "a\r\nBcc: x@y.z", "Hi {{Name", "Hi {{if}}"} {
		msg := callErr(t, cs, "create_campaign", map[string]any{"name": "n", "from_email": "a@example.com", "variants": []any{map[string]any{"template_id": tpl, "subject_override": subj}}})
		if !strings.Contains(msg, "subject_override of version A") {
			t.Errorf("%q: %s", subj, msg)
		}
	}
	out := newCampaign(t, cs, map[string]any{})
	callErr(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": tpl, "subject_override": "Hi {{Name"}}})
	call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": tpl, "subject_override": "Hi {{Name}}"}}})
}

func variantTemplates(t *testing.T, d *sql.DB, id string) (active []string, all []models.CampaignVariant) {
	t.Helper()
	all, err := repository.NewCampaignRepository(d).GetVariants(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range repository.ActiveVariants(all) {
		active = append(active, v.TemplateID)
	}
	return active, all
}

func TestSetCampaignVariantsUsedAAndUnusedB(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	t1, t2, t3 := newTemplate(t, d, "T1", "S1"), newTemplate(t, d, "T2", "S2"), newTemplate(t, d, "T3", "S3")
	out := newCampaign(t, cs, map[string]any{"variants": []any{map[string]any{"template_id": t1}, map[string]any{"template_id": t2}}})
	idA, idB := mustVariantID(t, d, out.ID, 0), mustVariantID(t, d, out.ID, 1)
	useVariant(t, d, out.ID, idA)

	call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": t3}, map[string]any{"template_id": t2}}})
	active, all := variantTemplates(t, d, out.ID)
	if !slices.Equal(active, []string{t3, t2}) {
		t.Fatalf("active: %v", active)
	}
	var keptA, keptB bool
	for _, v := range all {
		if v.ID == idA {
			keptA = true
			if v.Weight != 0 || v.TemplateID != t1 {
				t.Errorf("used A changed: %+v", v)
			}
		}
		if v.ID == idB {
			keptB = true
		}
	}
	if !keptA {
		t.Error("used variant A was deleted")
	}
	if keptB {
		t.Error("unused old B should have been replaced")
	}
	if len(all) != 3 {
		t.Errorf("variants: %+v", all)
	}
}

func TestSetCampaignVariantsTwoToOne(t *testing.T) {
	for _, bUsed := range []bool{true, false} {
		d, cs := campaignsSetup(t, testOrigin)
		t1, t2 := newTemplate(t, d, "T1", "S1"), newTemplate(t, d, "T2", "S2")
		out := newCampaign(t, cs, map[string]any{"variants": []any{map[string]any{"template_id": t1}, map[string]any{"template_id": t2}}})
		idA, idB := mustVariantID(t, d, out.ID, 0), mustVariantID(t, d, out.ID, 1)
		if bUsed {
			useVariant(t, d, out.ID, idB)
		}
		call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": t1}}})
		active, all := variantTemplates(t, d, out.ID)
		if !slices.Equal(active, []string{t1}) || mustVariantID(t, d, out.ID, 0) != idA {
			t.Errorf("bUsed=%v: A not kept: %v", bUsed, active)
		}
		var b *models.CampaignVariant
		for i := range all {
			if all[i].ID == idB {
				b = &all[i]
			}
		}
		switch {
		case bUsed && (b == nil || b.Weight != 0):
			t.Errorf("used B must stay switched off: %+v", b)
		case !bUsed && b != nil:
			t.Errorf("unused B must be deleted: %+v", b)
		}
	}
}

func TestSetCampaignVariantsIdenticalSetKeepsIDs(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	t1, t2 := newTemplate(t, d, "T1", "S1"), newTemplate(t, d, "T2", "S2")
	in := []any{map[string]any{"template_id": t1, "subject_override": "x"}, map[string]any{"template_id": t2}}
	out := newCampaign(t, cs, map[string]any{"variants": in})
	idA, idB := mustVariantID(t, d, out.ID, 0), mustVariantID(t, d, out.ID, 1)
	useVariant(t, d, out.ID, idA) // even with a used variant an identical set changes nothing
	call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": in})
	_, all := variantTemplates(t, d, out.ID)
	if len(all) != 2 || all[0].ID != idA || all[1].ID != idB || all[0].Weight != 1 || all[1].Weight != 1 {
		t.Errorf("variants: %+v", all)
	}
}

func TestGetCampaignHidesRetiredVariantsAndReportsBrokenVariables(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermCampaigns).Token)
	t1, t2 := newTemplate(t, d, "T1", "S1"), newTemplate(t, d, "T2", "S2")
	out := newCampaign(t, cs, map[string]any{"variants": []any{map[string]any{"template_id": t1}}})
	useVariant(t, d, out.ID, mustVariantID(t, d, out.ID, 0))
	call(t, cs, "set_campaign_variants", map[string]any{"campaign_id": out.ID, "variants": []any{map[string]any{"template_id": t2}}})
	if _, err := d.Exec(`UPDATE campaigns SET variables = '{broken' WHERE id = ?`, out.ID); err != nil {
		t.Fatal(err)
	}
	var got getCampaignOut
	decode(t, call(t, cs, "get_campaign", map[string]any{"campaign_id": out.ID}), &got)
	if len(got.Variants) != 1 || got.Variants[0].TemplateID != t2 || got.JobCount != 1 || !got.VarsBroken || len(got.Variables) != 0 {
		t.Errorf("get_campaign: %+v", got)
	}
	if msg := callErr(t, cs, "get_campaign", map[string]any{"campaign_id": "nope"}); !strings.Contains(msg, `campaign "nope" not found`) {
		t.Errorf("unknown: %s", msg)
	}
}

func TestDatabaseErrorsAreHidden(t *testing.T) {
	d, cs := campaignsSetup(t, testOrigin)
	out := newCampaign(t, cs, map[string]any{})
	if _, err := d.Exec(`CREATE TRIGGER fail_upd BEFORE UPDATE ON campaigns BEGIN SELECT RAISE(ABORT, 'boom secret'); END`); err != nil {
		t.Fatal(err)
	}
	msg := callErr(t, cs, "update_campaign", map[string]any{"campaign_id": out.ID, "name": "x"})
	if strings.Contains(msg, "boom") || !strings.Contains(msg, "update campaign failed") {
		t.Errorf("error: %s", msg)
	}
}
