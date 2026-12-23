package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	emailblocks "github.com/foxzi/sendry/internal/web/blocks"
	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/views"
)

func newSectionsTestHandlers(t *testing.T) (*Handlers, *db.DB) {
	t.Helper()
	database, err := db.New(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	v, err := views.New()
	if err != nil {
		t.Fatal(err)
	}
	return New(&config.Config{}, database, testLogger(), v, nil), database
}

// Legacy block links become the template's own sections; later block edits
// must not reach the template.
func TestMigrateBlockRefsToSections(t *testing.T) {
	h, database := newSectionsTestHandlers(t)
	blocks := repository.NewBlockRepository(database.DB)
	templates := repository.NewTemplateRepository(database.DB)

	b := &models.EmailBlock{Name: "Button", Category: "buttons", HTML: `<tr><td><a href="https://shop.example/a">Buy</a></td></tr>`, PaddingV: 10}
	if err := blocks.Create(b); err != nil {
		t.Fatal(err)
	}
	tpl := &models.Template{Name: "t", Subject: "s", HTML: "<html>old</html>", UseBlocks: true}
	if err := templates.Create(tpl, "u"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.Exec(`INSERT INTO template_block_refs (template_id, block_id, position, gap_height, gap_color, condition) VALUES (?, ?, 1, 12, '#fff', 'Show')`, tpl.ID, b.ID); err != nil {
		t.Fatal(err)
	}

	n, err := h.MigrateBlockRefsToSections()
	if err != nil || n != 1 {
		t.Fatalf("migrate: n=%d err=%v", n, err)
	}
	got, _ := templates.GetByID(tpl.ID)
	sections, err := emailblocks.ParseSections(got.Sections)
	if err != nil || len(sections) != 1 {
		t.Fatalf("sections %q: %v", got.Sections, err)
	}
	s := sections[0]
	if s.HTML != b.HTML || s.Name != "Button" || s.SourceBlockID != b.ID || s.PaddingV != 10 || s.GapHeight != 12 || s.Condition != "Show" {
		t.Errorf("section = %+v", s)
	}
	if got.HTML != "<html>old</html>" || got.CurrentVersion != tpl.CurrentVersion {
		t.Errorf("migration must not change HTML or version: %q v%d", got.HTML, got.CurrentVersion)
	}
	if ids, _ := templates.TemplateIDsWithBlockRefs(); len(ids) != 0 {
		t.Errorf("refs left: %v", ids)
	}
	// Second run is a no-op
	if n, err := h.MigrateBlockRefsToSections(); err != nil || n != 0 {
		t.Errorf("second run: n=%d err=%v", n, err)
	}
	// The block can be deleted now
	if err := blocks.Delete(b.ID); err != nil {
		t.Errorf("delete block: %v", err)
	}
}

// The builder saves the posted sections and assembles the HTML from them.
func TestBuilderCreateFromSections(t *testing.T) {
	h, database := newSectionsTestHandlers(t)

	form := url.Values{
		"name":     {"Promo"},
		"subject":  {"Hi"},
		"sections": {`[{"name":"Button","source_block_id":"b1","html":"<tr><td><a href=\"{{.ProductURL}}\">Buy</a></td></tr>","condition":"Show"},{"name":"empty","html":"  "}]`},
	}
	req := httptest.NewRequest(http.MethodPost, "/templates/builder", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.BuilderCreate(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}

	list, _, _ := repository.NewTemplateRepository(database.DB).List(models.TemplateListFilter{Limit: 10})
	if len(list) != 1 {
		t.Fatalf("templates: %d", len(list))
	}
	got := list[0]
	if !strings.Contains(got.HTML, `<a href="{{.ProductURL}}">Buy</a>`) {
		t.Errorf("html misses the section: %s", got.HTML)
	}
	if !strings.Contains(got.HTML, "{{if .Show}}") {
		t.Errorf("condition not applied: %s", got.HTML)
	}
	sections, _ := emailblocks.ParseSections(got.Sections)
	if len(sections) != 1 || sections[0].SourceBlockID != "b1" {
		t.Errorf("sections = %+v", sections)
	}

	// A broken template action is rejected
	form.Set("sections", `[{"name":"x","html":"<tr><td>{{if .A}}</td></tr>"}]`)
	form.Set("name", "Broken")
	req = httptest.NewRequest(http.MethodPost, "/templates/builder", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	h.BuilderCreate(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("broken template: %d", w.Code)
	}
}

// The builder page loads the template's own sections, not the library blocks.
func TestBuilderPageLoadsSections(t *testing.T) {
	h, database := newSectionsTestHandlers(t)
	tpl := &models.Template{Name: "t", Subject: "s", HTML: "<html></html>",
		Sections: `[{"name":"Mine","html":"<tr><td>edited copy</td></tr>"}]`}
	if err := repository.NewTemplateRepository(database.DB).Create(tpl, "u"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/templates/"+tpl.ID+"/builder", nil)
	req.SetPathValue("id", tpl.ID)
	w := httptest.NewRecorder()
	h.BuilderPage(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("page: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "edited copy") || !strings.Contains(body, `id="sections-hidden"`) || !strings.Contains(body, `data-tab="links"`) {
		t.Errorf("page misses the sections or the links tab")
	}
}

// Rebuilding after a wrapper change keeps upload addresses absolute, the same
// as saving from the builder does.
func TestRebuildKeepsAbsoluteUploadURLs(t *testing.T) {
	h, database := newSectionsTestHandlers(t)
	h.cfg.Server.PublicUploadURL = "https://cdn.example"
	templates := repository.NewTemplateRepository(database.DB)
	tpl := &models.Template{Name: "t", Subject: "s", HTML: "<html></html>", UseBlocks: true,
		Sections: `[{"name":"Image","html":"<tr><td><img src=\"/uploads/image.png\" alt=\"\"></td></tr>"}]`}
	if err := templates.Create(tpl, "u"); err != nil {
		t.Fatal(err)
	}

	rebuilt, _, failed, err := h.RebuildAllBuilderTemplates("test")
	if err != nil || rebuilt != 1 || failed != 0 {
		t.Fatalf("rebuild: rebuilt=%d failed=%d err=%v", rebuilt, failed, err)
	}
	got, _ := templates.GetByID(tpl.ID)
	if !strings.Contains(got.HTML, `src="https://cdn.example/uploads/image.png"`) {
		t.Errorf("upload address not absolute after rebuild: %s", got.HTML)
	}
	// The section source keeps the relative path for the builder
	if !strings.Contains(got.Sections, `/uploads/image.png`) || strings.Contains(got.Sections, "cdn.example") {
		t.Errorf("sections changed: %s", got.Sections)
	}
}

// A version of a builder template is restored with its blocks, as a new version.
func TestTemplateVersionRestore(t *testing.T) {
	h, database := newSectionsTestHandlers(t)
	templates := repository.NewTemplateRepository(database.DB)
	tpl := &models.Template{Name: "t", Subject: "one", ContainerWidth: 600}
	if err := emailblocks.Build(tpl, []models.TemplateSection{{Name: "a", HTML: "<tr><td>first</td></tr>"}}, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := templates.Create(tpl, "u"); err != nil {
		t.Fatal(err)
	}
	first := *tpl
	tpl.Subject = "two"
	if err := emailblocks.Build(tpl, []models.TemplateSection{{Name: "a", HTML: "<tr><td>second</td></tr>"}}, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := templates.Update(tpl, "n", "u"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/templates/"+tpl.ID+"/versions", nil)
	req.SetPathValue("id", tpl.ID)
	w := httptest.NewRecorder()
	h.TemplateVersions(w, req)
	if body := w.Body.String(); !strings.Contains(body, "/versions/1/restore") || strings.Contains(body, "/versions/2/restore") {
		t.Errorf("restore buttons: %s", body)
	}
	restore := func(version string) int {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.SetPathValue("id", tpl.ID)
		req.SetPathValue("version", version)
		w := httptest.NewRecorder()
		h.TemplateVersionRestore(w, req)
		return w.Code
	}
	if code := restore("9"); code != http.StatusNotFound {
		t.Errorf("no such version: %d", code)
	}
	if code := restore("1"); code != http.StatusSeeOther {
		t.Fatalf("restore: %d", code)
	}
	got, _ := templates.GetByID(tpl.ID)
	if got.CurrentVersion != 3 || got.Subject != "one" || got.HTML != first.HTML || got.Sections != first.Sections {
		t.Errorf("restored: v%d %q %s", got.CurrentVersion, got.Subject, got.Sections)
	}
}
