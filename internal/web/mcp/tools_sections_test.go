package mcp

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/blocks"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

const payBlock = "<style>\r\n .p{color:red}\r\n</style>\r\n<tr>\r\n  <td>{{if eq .PaymentState \"paid\"}}Paid{{else if eq .PaymentState \"phone\"}}Call{{else}}Pay {{.Total}}{{end}}</td>\r\n</tr>"

// builderTpl saves a builder template of three sections, as the panel does.
func builderTpl(t *testing.T, d *sql.DB, name string) *models.Template {
	t.Helper()
	tpl := &models.Template{Name: name, Subject: "Order {{OrderNumber}}"}
	tpl.SetContainer(models.TemplateContainer{Width: 600, Radius: 12, PaddingV: 20, PageBackground: "#f5f5f5"})
	if err := blocks.Build(tpl, []models.TemplateSection{
		{Name: "Header", HTML: `<tr><td>Hello {{.Name}}</td></tr>`, GapHeight: 6, GapColor: "#f5f5f5"},
		{Name: "Payment", SourceBlockID: "b1", HTML: payBlock},
		{Name: "Footer", HTML: `<tr><td>Bye, bye</td></tr>`},
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := repository.NewTemplateRepository(d).Create(tpl, "person@example.com"); err != nil {
		t.Fatal(err)
	}
	return tpl
}

func stored(t *testing.T, d *sql.DB, id string) (*models.Template, []models.TemplateSection) {
	t.Helper()
	tpl, err := repository.NewTemplateRepository(d).GetByID(id)
	if err != nil {
		t.Fatal(err)
	}
	sections, err := blocks.ParseSections(tpl.Sections)
	if err != nil {
		t.Fatal(err)
	}
	return tpl, sections
}

func sectionSetup(t *testing.T) (*sql.DB, *sdk.ClientSession, *models.Template) {
	t.Helper()
	d, srv := setup(t)
	return d, connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token), builderTpl(t, d, "Order")
}

func TestGetTemplateSections(t *testing.T) {
	_, cs, tpl := sectionSetup(t)
	var out getSectionsOut
	decode(t, call(t, cs, "get_template_sections", map[string]any{"id": tpl.ID, "sections": []int{2}}), &out)
	if len(out.Sections) != 3 || out.Version != 1 || out.Container.Radius != 12 || out.Container.PageBackground != "#f5f5f5" {
		t.Fatalf("out: %+v", out)
	}
	h, p := out.Sections[0], out.Sections[1]
	if h.HTML != "" || h.Number != 1 || h.Text != "Hello {{.Name}}" || h.Settings.GapHeight != 6 || h.HTMLBytes == 0 {
		t.Errorf("outline: %+v", h)
	}
	if p.HTML != payBlock || p.BlockID != "b1" || !slices.Equal(p.Variables, []string{"PaymentState", "Total"}) || !slices.Equal(p.Values["PaymentState"], []string{"paid", "phone"}) {
		t.Errorf("section 2: %+v", p)
	}
	if msg := callErr(t, cs, "get_template_sections", map[string]any{"id": tpl.ID, "sections": []int{4}}); !strings.Contains(msg, "sections 1 to 3") {
		t.Errorf("no such section: %s", msg)
	}
	plain := createTpl(t, cs, "Plain")
	if msg := callErr(t, cs, "get_template_sections", map[string]any{"id": plain.ID}); !strings.Contains(msg, "plain HTML") {
		t.Errorf("plain: %s", msg)
	}
	var full getTemplateOut
	decode(t, call(t, cs, "get_template", map[string]any{"id": tpl.ID}), &full)
	if !slices.Contains(full.Variables, "PaymentState") || len(full.Values["PaymentState"]) != 2 {
		t.Errorf("get_template variables: %v %v", full.Variables, full.Values)
	}
}

func TestUpdateTemplateSection(t *testing.T) {
	d, cs, tpl := sectionSetup(t)
	edit := func(section int, more map[string]any) map[string]any {
		args := map[string]any{"id": tpl.ID, "expected_version": 1, "change_note": "n", "section": section}
		for k, v := range more {
			args[k] = v
		}
		return args
	}
	rep := func(old, repl string) map[string]any {
		return map[string]any{"replace": []map[string]any{{"old": old, "new": repl}}}
	}
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{edit(3, rep("nope", "x")), "not in the section"},
		{edit(3, rep("ye", "x")), "occurs 2 times"},
		{edit(1, rep("<tr>", "<div>")), "table rows"},
		{edit(1, rep("Hello", "<script>x</script>")), "<script>"},
		{edit(1, rep("{{.Name}}", "{{if .Name}}")), "not a valid template"},
		{edit(1, map[string]any{"background": `red;"><b`}), "not a CSS colour"},
		{edit(1, map[string]any{"condition": "a b"}), "one variable"},
		{edit(1, map[string]any{"gap_height": 500}), "from 0 to 200"},
		{edit(1, rep("Hello", "Hello")), "nothing to change"},
	} {
		if msg := callErr(t, cs, "update_template_section", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%v: %s", c.args, msg)
		}
	}
	if got, _ := stored(t, d, tpl.ID); got.CurrentVersion != 1 {
		t.Fatalf("a refused edit was saved: v%d", got.CurrentVersion)
	}

	// The fragment comes back with \n, the block keeps \r\n.
	var out builderSavedOut
	decode(t, call(t, cs, "update_template_section", edit(2, rep("<tr>\n  <td>", "<tr>\n  <td align=\"left\">Note. "))), &out)
	got, sections := stored(t, d, tpl.ID)
	if out.ID != tpl.ID || out.Version != 2 || out.Sections != 3 || len(out.Added)+len(out.Removed) != 0 {
		t.Errorf("out: %+v", out)
	}
	if want := strings.Replace(payBlock, "<td>", `<td align="left">Note. `, 1); sections[1].HTML != want {
		t.Errorf("section: %q", sections[1].HTML)
	}
	if sections[0].HTML != `<tr><td>Hello {{.Name}}</td></tr>` || sections[0].GapHeight != 6 || !strings.Contains(got.HTML, "Note. ") || !strings.Contains(got.Text, "Note. ") || got.Name != "Order" {
		t.Errorf("template: %+v", got)
	}
	if msg := callErr(t, cs, "update_template_section", edit(1, rep("Hello", "Hi"))); !strings.Contains(msg, "at version 2, not 1") {
		t.Errorf("stale version: %s", msg)
	}
	args := edit(1, rep("{{.Name}}", "{{.Nick}}"))
	args["expected_version"] = 2
	decode(t, call(t, cs, "update_template_section", args), &out)
	if !slices.Equal(out.Added, []string{"Nick"}) || !slices.Equal(out.Removed, []string{"Name"}) {
		t.Errorf("variables: %+v", out)
	}
	if rows := auditRows(t, d); rows[0].Action != "update" || rows[0].EntityID != tpl.ID || !strings.Contains(rows[0].Details, `"section_name":"Header"`) {
		t.Errorf("audit: %+v", rows[0])
	}
}

func TestSetSectionsAndCreateFromSample(t *testing.T) {
	d, cs, tpl := sectionSetup(t)
	b := &models.EmailBlock{Name: "Banner", Category: "promo", HTML: `<tr><td><img src="/uploads/a.png" alt=""></td></tr>`, PaddingV: 10}
	if err := repository.NewBlockRepository(d).Create(b); err != nil {
		t.Fatal(err)
	}
	call(t, cs, "set_template_sections", map[string]any{"id": tpl.ID, "expected_version": 1, "change_note": "n",
		"container": map[string]any{"width": 640},
		"sections":  []map[string]any{{"from_section": 3}, {"from_block": b.ID, "gap_height": 6}, {"from_section": 1, "name": "Top"}}})
	got, sections := stored(t, d, tpl.ID)
	if len(sections) != 3 || sections[0].Name != "Footer" || sections[1].SourceBlockID != b.ID || sections[1].PaddingV != 10 || sections[1].GapHeight != 6 || sections[2].Name != "Top" || got.ContainerWidth != 640 || got.ContainerRadius != 12 {
		t.Errorf("sections: %+v", sections)
	}

	draft := []map[string]any{
		{"from_template": tpl.ID, "from_section": 3, "replace": []map[string]any{{"old": "Hello", "new": "Welcome"}}},
		{"html": `<tr><td>Own</td></tr>`, "name": "Own", "condition": "Show"},
	}
	var pre previewTemplateOut
	decode(t, call(t, cs, "preview_template", map[string]any{"subject": "S", "sections": draft, "data": map[string]any{"Name": "Ann"}}), &pre)
	if !pre.OK || !strings.Contains(pre.HTML, "Welcome Ann") || !strings.Contains(pre.HTML, "Own") || !slices.Contains(pre.SampleVars, "Show") || slices.Contains(pre.SampleVars, "Name") {
		t.Errorf("preview: ok=%v sample=%v", pre.OK, pre.SampleVars)
	}
	var made builderSavedOut
	decode(t, call(t, cs, "create_builder_template", map[string]any{"name": "New", "subject": "S", "sections": draft}), &made)
	nt, ns := stored(t, d, made.ID)
	if !nt.UseBlocks || nt.ContainerWidth != 640 || len(ns) != 2 || ns[1].Condition != "Show" || !strings.Contains(nt.HTML, "{{if .Show}}") || made.ID == tpl.ID {
		t.Errorf("created: %+v", nt)
	}
	for _, c := range []struct {
		sec  map[string]any
		want string
	}{
		{map[string]any{"from_section": 1}, "needs from_template"},
		{map[string]any{"from_block": b.ID, "html": "<tr></tr>"}, "exactly one source"},
		{map[string]any{"name": "x"}, "exactly one source"},
		{map[string]any{"from_block": "zzz"}, "not found"},
		{map[string]any{"html": "<div>x</div>"}, "table rows"},
	} {
		if msg := callErr(t, cs, "create_builder_template", map[string]any{"name": "Bad", "subject": "S", "sections": []any{c.sec}}); !strings.Contains(msg, c.want) {
			t.Errorf("%v: %s", c.sec, msg)
		}
	}

	var list listBlocksOut
	decode(t, call(t, cs, "list_blocks", map[string]any{"category": "promo"}), &list)
	if list.Total != 1 || list.Blocks[0].UsedIn != 1 || !slices.Equal(list.Categories, []string{"promo"}) {
		t.Errorf("blocks: %+v", list)
	}
	var one getBlockOut
	decode(t, call(t, cs, "get_block", map[string]any{"id": b.ID}), &one)
	if one.HTML != b.HTML || one.Name != "Banner" || one.Settings.PaddingV != 10 {
		t.Errorf("block: %+v", one)
	}
	if err := repository.NewMediaRepository(d).Create(&models.MediaFile{Name: "a.png", OrigName: "Шапка.png", MimeType: "image/png", Size: 5, URL: "/uploads/a.png"}); err != nil {
		t.Fatal(err)
	}
	var media listMediaOut
	decode(t, call(t, cs, "list_media", map[string]any{"search": "шапка"}), &media)
	if media.Total != 1 || media.Files[0].URL != "/uploads/a.png" {
		t.Errorf("media: %+v", media)
	}
}

func TestUpdateTemplateFieldsOfBuilderTemplate(t *testing.T) {
	d, cs, tpl := sectionSetup(t)
	msg := callErr(t, cs, "update_template", map[string]any{"id": tpl.ID, "html": "<p>y</p>", "change_note": "n"})
	if !strings.Contains(msg, "update_template_section") || strings.Contains(msg, "create a new") {
		t.Errorf("refusal: %s", msg)
	}
	call(t, cs, "update_template", map[string]any{"id": tpl.ID, "folder": "F", "subject": "New {{OrderNumber}}", "change_note": "n"})
	got, sections := stored(t, d, tpl.ID)
	if got.Folder != "F" || got.Subject != "New {{OrderNumber}}" || got.HTML != tpl.HTML || len(sections) != 3 || !got.UseBlocks || got.CurrentVersion != 2 {
		t.Errorf("template: %+v", got)
	}
}

func TestRestoreTemplateVersion(t *testing.T) {
	d, cs, tpl := sectionSetup(t)
	call(t, cs, "set_template_sections", map[string]any{"id": tpl.ID, "expected_version": 1, "change_note": "n",
		"container": map[string]any{"width": 700}, "sections": []map[string]any{{"from_section": 1}}})
	var full getTemplateOut
	decode(t, call(t, cs, "get_template", map[string]any{"id": tpl.ID}), &full)
	if full.Versions[0].Restorable || !full.Versions[1].Restorable {
		t.Errorf("restorable: %+v", full.Versions)
	}
	call(t, cs, "restore_template_version", map[string]any{"id": tpl.ID, "version": 1, "expected_version": 2})
	got, _ := stored(t, d, tpl.ID)
	if got.CurrentVersion != 3 || got.HTML != tpl.HTML || got.Sections != tpl.Sections || got.Container() != tpl.Container() || got.Text != tpl.Text {
		t.Errorf("restored: %+v", got)
	}
	// a version of before the blocks were kept
	if _, err := d.Exec(`UPDATE template_versions SET sections = '', container = '' WHERE version = 1`); err != nil {
		t.Fatal(err)
	}
	if msg := callErr(t, cs, "restore_template_version", map[string]any{"id": tpl.ID, "version": 1, "expected_version": 3}); !strings.Contains(msg, "cannot be restored") {
		t.Errorf("old version: %s", msg)
	}
}

func TestChangeOfTemplateInUseIsConfirmed(t *testing.T) {
	d, cs, tpl := sectionSetup(t)
	if _, err := d.Exec(`INSERT INTO sends (id, template_id, status, from_address, to_addresses, subject, sender_domain, server_name, kind) VALUES ('s1', ?, 'sent', 'a@example.com', '[]', 's', 'example.com', 'mx1', 'api')`, tpl.ID); err != nil {
		t.Fatal(err)
	}
	edit := map[string]any{"id": tpl.ID, "expected_version": 1, "change_note": "n", "section": 1, "replace": []map[string]any{{"old": "Hello {{.Name}}", "new": "Hello"}}}
	args := confirmed(t, cs, "update_template_section", edit, "IN USE", "Header", "variables removed: Name")
	if got, _ := stored(t, d, tpl.ID); got.CurrentVersion != 1 {
		t.Error("saved without the code")
	}
	call(t, cs, "update_template_section", args)
	if got, _ := stored(t, d, tpl.ID); got.CurrentVersion != 2 {
		t.Error("not saved with the code")
	}
	// the folder does not reach the email, the subject does
	call(t, cs, "update_template", map[string]any{"id": tpl.ID, "folder": "F", "change_note": "n"})
	confirmed(t, cs, "update_template", map[string]any{"id": tpl.ID, "subject": "S", "change_note": "n"}, "IN USE")
}

func TestPreviewShowsBranchOfComparedVariable(t *testing.T) {
	_, cs, tpl := sectionSetup(t)
	var out previewTemplateOut
	raw := call(t, cs, "preview_template", map[string]any{"id": tpl.ID})
	decode(t, raw, &out)
	if !strings.Contains(out.HTML, "Paid") || !slices.Contains(out.SampleVars, "PaymentState") || len(out.Values["PaymentState"]) != 2 {
		t.Errorf("preview: %v %v", out.SampleVars, out.Values)
	}
	if !json.Valid([]byte(raw)) {
		t.Error("bad json")
	}
}

func TestUpdateBlock(t *testing.T) {
	d, cs, tpl := sectionSetup(t)
	repo := repository.NewBlockRepository(d)
	b := &models.EmailBlock{Name: "Banner", Category: "promo", HTML: "<style>\r\n .a{ padding:16px; }\r\n</style>\r\n<tr><td class=\"a\">Hi {{Name}}</td></tr>", PreviewText: "hi", PaddingV: 10}
	if err := repo.Create(b); err != nil {
		t.Fatal(err)
	}
	edit := func(more map[string]any) map[string]any {
		args := map[string]any{"id": b.ID}
		for k, v := range more {
			args[k] = v
		}
		return args
	}
	rep := func(old, repl string) map[string]any {
		return map[string]any{"replace": []map[string]any{{"old": old, "new": repl}}}
	}
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"id": "zzz", "name": "x"}, "not found"},
		{edit(nil), "nothing to change"},
		{edit(rep("nope", "x")), "not in the section"},
		{edit(rep("Hi", "<script>x</script>")), "<script>"},
		{edit(rep("{{Name}}", "{{if .Name}}")), "not a valid template"},
		{edit(map[string]any{"category": " "}), "must not be empty"},
		{edit(map[string]any{"padding_h": 500}), "from 0 to 200"},
	} {
		if msg := callErr(t, cs, "update_block", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%v: %s", c.args, msg)
		}
	}
	if got, _ := repo.GetByID(b.ID); got.HTML != b.HTML || got.PaddingV != 10 {
		t.Fatalf("a refused edit was saved: %+v", got)
	}

	args := edit(rep("16px", "16px 24px"))
	args["padding_v"] = 0
	var out blockSavedOut
	decode(t, call(t, cs, "update_block", args), &out)
	got, _ := repo.GetByID(b.ID)
	if got.HTML != strings.Replace(b.HTML, "16px", "16px 24px", 1) || got.PaddingV != 0 || got.Name != "Banner" || got.PreviewText != "hi" || len(out.Added)+len(out.Removed) != 0 {
		t.Errorf("saved: %+v, out %+v", got, out)
	}
	decode(t, call(t, cs, "update_block", edit(rep("{{Name}}", "{{Total}}"))), &out)
	if !slices.Equal(out.Added, []string{"Total"}) || !slices.Equal(out.Removed, []string{"Name"}) {
		t.Errorf("variables: %+v", out)
	}

	// The block was read before the edits above.
	stale := *b
	stale.Name = "Stale"
	if err := repo.UpdateRead(b, &stale); err != repository.ErrBlockConflict {
		t.Errorf("stale update: %v", err)
	}
	if same, _ := stored(t, d, tpl.ID); same.CurrentVersion != 1 {
		t.Errorf("a template changed: v%d", same.CurrentVersion)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'block' AND entity_id = ? AND details LIKE '%16px 24px%'`, b.ID).Scan(&n); err != nil || n == 0 {
		t.Errorf("audit: %d %v", n, err)
	}
}

func TestCreateBlock(t *testing.T) {
	d, cs, tpl := sectionSetup(t)
	repo := repository.NewBlockRepository(d)
	if err := repo.Create(&models.EmailBlock{Name: "Баннер", Category: "promo", HTML: "<tr><td>Hi {{Name}}</td></tr>", Background: "#fff", PaddingV: 10}); err != nil {
		t.Fatal(err)
	}
	list, _, _ := repo.List(models.BlockListFilter{})
	banner := list[0]
	args := func(more map[string]any) map[string]any {
		a := map[string]any{"name": "New", "category": "promo"}
		for k, v := range more {
			a[k] = v
		}
		return a
	}
	row := "<tr><td>x</td></tr>"
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{args(nil), "exactly one source"},
		{args(map[string]any{"html": row, "from_block": banner.ID}), "exactly one source"},
		{args(map[string]any{"from_section": 1}), "needs from_template"},
		{args(map[string]any{"from_template": tpl.ID, "from_section": 9}), "no section 9"},
		{args(map[string]any{"from_block": "zzz"}), "not found"},
		{args(map[string]any{"html": "<div>x</div>"}), "table rows"},
		{args(map[string]any{"html": row + "<script>x</script>"}), "<script>"},
		{args(map[string]any{"html": "<tr><td>{{if .Name}}</td></tr>"}), "not a valid template"},
		{args(map[string]any{"html": row, "name": " "}), "must not be empty"},
		{args(map[string]any{"html": row, "category": ""}), "must not be empty"},
		{args(map[string]any{"html": row, "name": "бАННЕР"}), "already exists"},
		{args(map[string]any{"html": row, "padding_h": 500}), "from 0 to 200"},
	} {
		if msg := callErr(t, cs, "create_block", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%v: %s", c.args, msg)
		}
	}
	if _, n, _ := repo.List(models.BlockListFilter{}); n != 1 {
		t.Fatalf("a refused block was saved: %d blocks", n)
	}

	var out blockCreatedOut
	decode(t, call(t, cs, "create_block", args(map[string]any{"name": "Pay", "category": "Promo", "description": "payment", "from_template": tpl.ID, "from_section": 2,
		"replace": []map[string]any{{"old": "Call", "new": "Phone"}}, "padding_v": 7})), &out)
	got, _ := repo.GetByID(out.ID)
	if got == nil || got.HTML != strings.Replace(payBlock, "Call", "Phone", 1) || got.PaddingV != 7 || got.PreviewText != "payment" || got.Category != "promo" || out.NewCategory {
		t.Errorf("from a section: %+v, out %+v", got, out)
	}
	if !slices.Contains(out.Variables, "Total") {
		t.Errorf("variables: %v", out.Variables)
	}

	out = blockCreatedOut{}
	decode(t, call(t, cs, "create_block", args(map[string]any{"name": "Banner 2", "category": "news", "from_block": banner.ID})), &out)
	got, _ = repo.GetByID(out.ID)
	if got == nil || got.HTML != banner.HTML || got.Background != "#fff" || got.PaddingV != 10 || !out.NewCategory {
		t.Errorf("from a block: %+v, out %+v", got, out)
	}

	out = blockCreatedOut{}
	decode(t, call(t, cs, "create_block", args(map[string]any{"html": row})), &out)
	call(t, cs, "create_builder_template", map[string]any{"name": "Uses it", "subject": "S", "sections": []map[string]any{{"from_block": out.ID}}})

	var logged int
	if err := d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'block' AND action = 'create'`).Scan(&logged); err != nil || logged != 3 {
		t.Errorf("audit entries: %d, %v", logged, err)
	}
	if same, _ := stored(t, d, tpl.ID); same.CurrentVersion != 1 {
		t.Errorf("a template changed: v%d", same.CurrentVersion)
	}
}
