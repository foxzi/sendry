package repository

import (
	"errors"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

func TestTemplateRepository_Create(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	tmpl := &models.Template{
		Name:        "Test Template",
		Description: "Test description",
		Subject:     "Test Subject",
		HTML:        "<h1>Hello {{name}}</h1>",
		Text:        "Hello {{name}}",
	}

	err := repo.Create(tmpl, "test@example.com")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if tmpl.ID == "" {
		t.Error("Create() did not set ID")
	}

	if tmpl.CurrentVersion != 1 {
		t.Errorf("Create() CurrentVersion = %d, want 1", tmpl.CurrentVersion)
	}
}

func TestTemplateRepository_GetByID(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	// Create template
	tmpl := &models.Template{
		Name:        "Test Template",
		Description: "Test description",
		Subject:     "Test Subject",
		HTML:        "<h1>Hello</h1>",
	}
	if err := repo.Create(tmpl, "test@example.com"); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Get by ID
	got, err := repo.GetByID(tmpl.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}

	if got == nil {
		t.Fatal("GetByID() returned nil")
	}

	if got.Name != tmpl.Name {
		t.Errorf("GetByID() Name = %v, want %v", got.Name, tmpl.Name)
	}

	if got.Subject != tmpl.Subject {
		t.Errorf("GetByID() Subject = %v, want %v", got.Subject, tmpl.Subject)
	}

	// Test not found
	got, err = repo.GetByID("non-existent")
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if got != nil {
		t.Error("GetByID() should return nil for non-existent ID")
	}
}

func TestTemplateRepository_List(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	// Create multiple templates
	for i := 0; i < 5; i++ {
		tmpl := &models.Template{
			Name:    "Template " + string(rune('A'+i)),
			Subject: "Subject",
		}
		if err := repo.Create(tmpl, "test@example.com"); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
	}

	// List all
	templates, total, err := repo.List(models.TemplateListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	if len(templates) != 5 {
		t.Errorf("List() returned %d templates, want 5", len(templates))
	}

	if total != 5 {
		t.Errorf("List() total = %d, want 5", total)
	}

	// Test pagination
	templates, _, err = repo.List(models.TemplateListFilter{Limit: 2})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	if len(templates) != 2 {
		t.Errorf("List() with limit=2 returned %d templates, want 2", len(templates))
	}

	// Test search
	templates, _, err = repo.List(models.TemplateListFilter{Search: "Template A", Limit: 10})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	if len(templates) != 1 {
		t.Errorf("List() with search returned %d templates, want 1", len(templates))
	}
}

func TestTemplateRepository_Update(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	tmpl := &models.Template{
		Name:    "Original Name",
		Subject: "Original Subject",
	}
	if err := repo.Create(tmpl, "test@example.com"); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Update
	tmpl.Name = "Updated Name"
	tmpl.Subject = "Updated Subject"

	if err := repo.Update(tmpl, "Updated content", "test@example.com"); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	// Verify update
	got, err := repo.GetByID(tmpl.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}

	if got.Name != "Updated Name" {
		t.Errorf("Update() Name = %v, want %v", got.Name, "Updated Name")
	}

	if got.Subject != "Updated Subject" {
		t.Errorf("Update() Subject = %v, want %v", got.Subject, "Updated Subject")
	}

	// Check version incremented
	if got.CurrentVersion != 2 {
		t.Errorf("Update() CurrentVersion = %d, want 2", got.CurrentVersion)
	}
}

func TestTemplateRepository_Delete(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	tmpl := &models.Template{
		Name:    "To Delete",
		Subject: "Subject",
	}
	if err := repo.Create(tmpl, "test@example.com"); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Delete
	if err := repo.Delete(tmpl.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}

	// Verify deletion
	got, err := repo.GetByID(tmpl.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if got != nil {
		t.Error("GetByID() should return nil after deletion")
	}
}

func TestTemplateRepository_Versions(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	tmpl := &models.Template{
		Name:    "Versioned Template",
		Subject: "Subject v1",
		HTML:    "<h1>v1</h1>",
	}
	if err := repo.Create(tmpl, "test@example.com"); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// Update to create v2
	tmpl.Subject = "Subject v2"
	tmpl.HTML = "<h1>v2</h1>"
	if err := repo.Update(tmpl, "Updated to v2", "test@example.com"); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	// List versions
	versions, err := repo.GetVersions(tmpl.ID)
	if err != nil {
		t.Fatalf("GetVersions() error = %v", err)
	}

	if len(versions) != 2 {
		t.Errorf("GetVersions() returned %d versions, want 2", len(versions))
	}

	// Get specific version
	v1, err := repo.GetVersion(tmpl.ID, 1)
	if err != nil {
		t.Fatalf("GetVersion() error = %v", err)
	}
	if v1 == nil {
		t.Fatal("GetVersion() returned nil for v1")
	}
	if v1.Subject != "Subject v1" {
		t.Errorf("GetVersion() v1.Subject = %v, want %v", v1.Subject, "Subject v1")
	}
}

func TestTemplateRepository_Folders(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	// Create templates with folders
	folders := []string{"newsletters", "transactional", "marketing"}
	for i, folder := range folders {
		tmpl := &models.Template{
			Name:    "Template " + string(rune('A'+i)),
			Subject: "Subject",
			Folder:  folder,
		}
		if err := repo.Create(tmpl, "test@example.com"); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
	}

	// Get folders
	got, err := repo.GetFolders()
	if err != nil {
		t.Fatalf("GetFolders() error = %v", err)
	}

	if len(got) != 3 {
		t.Errorf("GetFolders() returned %d folders, want 3", len(got))
	}
}

func TestTemplateRepository_Preheader(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	tmpl := &models.Template{Name: "Pre", Subject: "S", Preheader: "Hi {{name}}", HTML: "<p>x</p>"}
	if err := repo.Create(tmpl, "test@example.com"); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	byID, err := repo.GetByID(tmpl.ID)
	if err != nil || byID == nil || byID.Preheader != "Hi {{name}}" {
		t.Fatalf("GetByID() = %+v, %v", byID, err)
	}
	byName, err := repo.GetByName("Pre")
	if err != nil || byName == nil || byName.Preheader != "Hi {{name}}" {
		t.Fatalf("GetByName() = %+v, %v", byName, err)
	}

	tmpl.Preheader = "Changed"
	if err := repo.Update(tmpl, "v2", "test@example.com"); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	byID, _ = repo.GetByID(tmpl.ID)
	if byID.Preheader != "Changed" {
		t.Errorf("after Update Preheader = %q", byID.Preheader)
	}

	list, _, err := repo.List(models.TemplateListFilter{})
	if err != nil || len(list) != 1 || list[0].Preheader != "Changed" {
		t.Errorf("List() = %+v, %v", list, err)
	}

	for ver, want := range map[int]string{1: "Hi {{name}}", 2: "Changed"} {
		v, err := repo.GetVersion(tmpl.ID, ver)
		if err != nil || v == nil || v.Preheader != want {
			t.Errorf("GetVersion(%d) = %+v, %v; want preheader %q", ver, v, err, want)
		}
	}
	versions, err := repo.GetVersions(tmpl.ID)
	if err != nil || len(versions) != 2 || versions[0].Preheader != "Changed" || versions[1].Preheader != "Hi {{name}}" {
		t.Errorf("GetVersions() = %+v, %v", versions, err)
	}

	// a template saved without a preheader reads back empty
	plain := &models.Template{Name: "Plain", Subject: "S"}
	if err := repo.Create(plain, "test@example.com"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.GetByID(plain.ID); got.Preheader != "" {
		t.Errorf("Preheader = %q, want empty", got.Preheader)
	}
}

func TestTemplateRepository_Copy(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)

	src := &models.Template{Name: "Promo", Subject: "S", HTML: "<p>x</p>", Folder: "news", UseBlocks: true, ContainerWidth: 640, Sections: `[{"name":"a"}]`}
	if err := repo.Create(src, "a@example.com"); err != nil {
		t.Fatal(err)
	}
	src.HTML = "<p>v2</p>"
	if err := repo.Update(src, "edit", "a@example.com"); err != nil {
		t.Fatal(err)
	}

	cp, err := repo.Copy(src.ID, " (copy)", "b@example.com")
	if err != nil || cp == nil {
		t.Fatalf("Copy: %v %v", cp, err)
	}
	if cp.ID == src.ID || cp.Name != "Promo (copy)" || cp.CurrentVersion != 1 {
		t.Errorf("copy id %s name %q version %d", cp.ID, cp.Name, cp.CurrentVersion)
	}
	got, _ := repo.GetByID(cp.ID)
	if got.HTML != "<p>v2</p>" || got.Folder != "news" || !got.UseBlocks || got.ContainerWidth != 640 || got.Sections != `[{"name":"a"}]` {
		t.Errorf("copy content differs: %+v", got)
	}

	for _, want := range []string{"Promo (copy) 2", "Promo (copy) 3"} {
		c, err := repo.Copy(src.ID, " (copy)", "b@example.com")
		if err != nil || c.Name != want {
			t.Errorf("name %q, want %q (%v)", c.Name, want, err)
		}
	}

	if c, err := repo.Copy("nope", " (copy)", ""); c != nil || err != nil {
		t.Errorf("missing template: %v %v", c, err)
	}
}

func TestUpdatePlainGuardsAgainstConcurrentChange(t *testing.T) {
	db := setupTestDB(t)
	repo := NewTemplateRepository(db)
	tpl := &models.Template{Name: "T", Subject: "s", HTML: "<p>a</p>"}
	if err := repo.Create(tpl, "u"); err != nil {
		t.Fatal(err)
	}

	// Read, then a builder save lands before the write.
	stale, _ := repo.GetByID(tpl.ID)
	builder, _ := repo.GetByID(tpl.ID)
	builder.UseBlocks, builder.Sections, builder.HTML = true, `[{"name":"a","html":"<p>b</p>"}]`, "<p>b</p>"
	if err := repo.Update(builder, "builder", "u"); err != nil {
		t.Fatal(err)
	}
	stale.HTML = "<p>stale</p>"
	if err := repo.UpdatePlain(stale, "mcp", "u"); !errors.Is(err, ErrTemplateConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	got, _ := repo.GetByID(tpl.ID)
	if !got.UseBlocks || got.Sections == "" || got.HTML != "<p>b</p>" || got.CurrentVersion != 2 {
		t.Errorf("builder save was reverted: %+v", got)
	}
	if vs, _ := repo.GetVersions(tpl.ID); len(vs) != 2 {
		t.Errorf("versions: %d", len(vs))
	}

	// Plain template: succeeds once, then the stale copy conflicts.
	p := &models.Template{Name: "P", Subject: "s", HTML: "<p>a</p>"}
	if err := repo.Create(p, "u"); err != nil {
		t.Fatal(err)
	}
	a, _ := repo.GetByID(p.ID)
	b, _ := repo.GetByID(p.ID)
	a.HTML = "<p>1</p>"
	if err := repo.UpdatePlain(a, "n", "u"); err != nil || a.CurrentVersion != 2 {
		t.Fatalf("first: %v %d", err, a.CurrentVersion)
	}
	b.HTML = "<p>2</p>"
	if err := repo.UpdatePlain(b, "n", "u"); !errors.Is(err, ErrTemplateConflict) {
		t.Fatalf("second: %v", err)
	}
	// Taking another template's name is reported as such.
	a.Name = "T"
	if err := repo.UpdatePlain(a, "n", "u"); !errors.Is(err, ErrTemplateNameTaken) {
		t.Fatalf("name: %v", err)
	}
}
