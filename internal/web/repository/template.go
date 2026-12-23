package repository

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/google/uuid"
	"github.com/mattn/go-sqlite3"
)

// ErrTemplateNameTaken is returned by Create and Update when another template
// already has the name.
var ErrTemplateNameTaken = errors.New("template name already taken")

// ErrTemplateConflict is returned by UpdatePlain and UpdateRead when the
// template is no longer the version that was read: it was saved by someone else
// meanwhile (for UpdatePlain also: turned into a builder template).
var ErrTemplateConflict = errors.New("template changed since it was read")

// nameTaken maps a unique violation of the template name to ErrTemplateNameTaken.
func nameTaken(err error) error {
	var se sqlite3.Error
	if errors.As(err, &se) && se.ExtendedCode == sqlite3.ErrConstraintUnique && strings.Contains(se.Error(), "templates.name") {
		return fmt.Errorf("%w: %v", ErrTemplateNameTaken, err)
	}
	return err
}

type TemplateRepository struct {
	db *sql.DB
}

func NewTemplateRepository(db *sql.DB) *TemplateRepository {
	return &TemplateRepository{db: db}
}

// Create creates a new template and its first version
func (r *TemplateRepository) Create(t *models.Template, createdBy string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	t.ID = uuid.New().String()
	t.CurrentVersion = 1
	t.CreatedAt = time.Now()
	t.UpdatedAt = t.CreatedAt
	if t.ContainerWidth <= 0 {
		t.ContainerWidth = 600
	}

	// Insert template
	_, err = tx.Exec(`
		INSERT INTO templates (id, name, description, subject, preheader, html, text, variables, folder, current_version, use_blocks, container_radius, container_transparent, container_width, container_padding_v, container_padding_h, page_background, container_radius_top, container_radius_bottom, sections, created_at, updated_at, mcp_created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.Description, t.Subject, t.Preheader, t.HTML, t.Text, t.Variables, t.Folder, t.CurrentVersion, t.UseBlocks, t.ContainerRadius, t.ContainerTransparent, t.ContainerWidth, t.ContainerPaddingV, t.ContainerPaddingH, t.PageBackground, t.ContainerRadiusTop, t.ContainerRadiusBottom, t.Sections, t.CreatedAt, t.UpdatedAt, t.MCPCreatedBy,
	)
	if err != nil {
		return fmt.Errorf("failed to create template: %w", nameTaken(err))
	}

	// Insert first version
	if err := insertVersion(tx, t, 1, "Initial version", createdBy, t.CreatedAt); err != nil {
		return err
	}

	return tx.Commit()
}

// insertVersion records the content of t as a version of it, with the blocks
// of a builder template, which a restore needs.
func insertVersion(tx *sql.Tx, t *models.Template, version int, note, by string, at time.Time) error {
	sections, container := "", ""
	if t.HasSections() {
		raw, err := json.Marshal(t.Container())
		if err != nil {
			return err
		}
		sections, container = t.Sections, string(raw)
	}
	if _, err := tx.Exec(`
		INSERT INTO template_versions (template_id, version, subject, preheader, html, text, variables, change_note, created_by, created_at, sections, container)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, version, t.Subject, t.Preheader, t.HTML, t.Text, t.Variables, note, by, at, sections, container,
	); err != nil {
		return fmt.Errorf("failed to create template version: %w", err)
	}
	return nil
}

// GetByID returns a template by ID
func (r *TemplateRepository) GetByID(id string) (*models.Template, error) {
	t := &models.Template{}
	err := r.db.QueryRow(`
		SELECT id, name, description, subject, preheader, html, text, variables, folder, current_version, use_blocks, container_radius, container_transparent, container_width, container_padding_v, container_padding_h, page_background, container_radius_top, container_radius_bottom, sections, created_at, updated_at
		FROM templates WHERE id = ?`, id,
	).Scan(&t.ID, &t.Name, &t.Description, &t.Subject, &t.Preheader, &t.HTML, &t.Text, &t.Variables, &t.Folder, &t.CurrentVersion, &t.UseBlocks, &t.ContainerRadius, &t.ContainerTransparent, &t.ContainerWidth, &t.ContainerPaddingV, &t.ContainerPaddingH, &t.PageBackground, &t.ContainerRadiusTop, &t.ContainerRadiusBottom, &t.Sections, &t.CreatedAt, &t.UpdatedAt)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// Copy creates a new template with the content and settings of template id;
// versions are not copied, the copy starts at v1. Names are unique, so the
// copy is named "<name><suffix>", then "<name><suffix> 2", "… 3" and so on.
// Returns nil, nil when the template does not exist.
func (r *TemplateRepository) Copy(id, suffix, createdBy string) (*models.Template, error) {
	src, err := r.GetByID(id)
	if err != nil || src == nil {
		return nil, err
	}
	cp := *src
	cp.MCPCreatedBy = "" // a copy is made by a person in the panel
	base := src.Name + suffix
	cp.Name = base
	for n := 2; ; n++ {
		var exists int
		if err := r.db.QueryRow("SELECT COUNT(*) FROM templates WHERE name = ?", cp.Name).Scan(&exists); err != nil {
			return nil, err
		}
		if exists == 0 {
			break
		}
		cp.Name = fmt.Sprintf("%s %d", base, n)
	}
	if err := r.Create(&cp, createdBy); err != nil {
		return nil, err
	}
	return &cp, nil
}

// GetByName returns a template by name
func (r *TemplateRepository) GetByName(name string) (*models.Template, error) {
	t := &models.Template{}
	err := r.db.QueryRow(`
		SELECT id, name, description, subject, preheader, html, text, variables, folder, current_version, created_at, updated_at
		FROM templates WHERE name = ?`, name,
	).Scan(&t.ID, &t.Name, &t.Description, &t.Subject, &t.Preheader, &t.HTML, &t.Text, &t.Variables, &t.Folder, &t.CurrentVersion, &t.CreatedAt, &t.UpdatedAt)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// List returns templates with optional filtering
func (r *TemplateRepository) List(filter models.TemplateListFilter) ([]models.Template, int, error) {
	// Count total
	countQuery := "SELECT COUNT(*) FROM templates WHERE 1=1"
	args := []any{}

	if filter.Search != "" {
		countQuery += " AND (ulower(name) LIKE ? ESCAPE '\\' OR ulower(description) LIKE ? ESCAPE '\\')"
		args = append(args, searchPattern(filter.Search), searchPattern(filter.Search))
	}
	if filter.Folder != "" {
		countQuery += " AND folder = ?"
		args = append(args, filter.Folder)
	}

	var total int
	if err := r.db.QueryRow(countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	// Get templates
	query := `
		SELECT t.id, t.name, t.description, t.subject, t.preheader, t.html, t.text, t.variables, t.folder, t.current_version, t.use_blocks, t.container_radius, t.container_transparent, t.container_width, t.container_padding_v, t.container_padding_h, t.page_background, t.container_radius_top, t.container_radius_bottom, t.sections, t.created_at, t.updated_at
		FROM templates t
		WHERE 1=1`

	args = []any{}
	if filter.Search != "" {
		query += " AND (ulower(t.name) LIKE ? ESCAPE '\\' OR ulower(t.description) LIKE ? ESCAPE '\\')"
		args = append(args, searchPattern(filter.Search), searchPattern(filter.Search))
	}
	if filter.Folder != "" {
		query += " AND t.folder = ?"
		args = append(args, filter.Folder)
	}

	query += " ORDER BY t.updated_at DESC"

	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	if filter.Offset > 0 {
		query += " OFFSET ?"
		args = append(args, filter.Offset)
	}

	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	templates := []models.Template{}
	for rows.Next() {
		var t models.Template
		err := rows.Scan(
			&t.ID, &t.Name, &t.Description, &t.Subject, &t.Preheader, &t.HTML, &t.Text,
			&t.Variables, &t.Folder, &t.CurrentVersion, &t.UseBlocks, &t.ContainerRadius, &t.ContainerTransparent, &t.ContainerWidth, &t.ContainerPaddingV, &t.ContainerPaddingH, &t.PageBackground, &t.ContainerRadiusTop, &t.ContainerRadiusBottom, &t.Sections, &t.CreatedAt, &t.UpdatedAt,
		)
		if err != nil {
			return nil, 0, err
		}

		templates = append(templates, t)
	}

	return templates, total, nil
}

// Update updates a template and creates a new version
func (r *TemplateRepository) Update(t *models.Template, changeNote, updatedBy string) error {
	return r.update(t, 0, changeNote, updatedBy)
}

// UpdateRead is Update of a template that must still be at the version it was
// read at (t.CurrentVersion); otherwise it saves nothing and returns
// ErrTemplateConflict.
func (r *TemplateRepository) UpdateRead(t *models.Template, changeNote, updatedBy string) error {
	return r.update(t, t.CurrentVersion, changeNote, updatedBy)
}

// update saves t as a new version; guard, when not 0, is the version the
// stored row must have.
func (r *TemplateRepository) update(t *models.Template, guard int, changeNote, updatedBy string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Get current version
	var currentVersion int
	err = tx.QueryRow("SELECT current_version FROM templates WHERE id = ?", t.ID).Scan(&currentVersion)
	if err != nil {
		return fmt.Errorf("template not found: %w", err)
	}
	if guard != 0 && currentVersion != guard {
		return ErrTemplateConflict
	}

	newVersion := currentVersion + 1
	t.CurrentVersion = newVersion
	t.UpdatedAt = time.Now()

	// Update template
	_, err = tx.Exec(`
		UPDATE templates SET name = ?, description = ?, subject = ?, preheader = ?, html = ?, text = ?, variables = ?, folder = ?, current_version = ?, use_blocks = ?, container_radius = ?, container_transparent = ?, container_width = ?, container_padding_v = ?, container_padding_h = ?, page_background = ?, container_radius_top = ?, container_radius_bottom = ?, sections = ?, updated_at = ?
		WHERE id = ?`,
		t.Name, t.Description, t.Subject, t.Preheader, t.HTML, t.Text, t.Variables, t.Folder, t.CurrentVersion, t.UseBlocks, t.ContainerRadius, t.ContainerTransparent, t.ContainerWidth, t.ContainerPaddingV, t.ContainerPaddingH, t.PageBackground, t.ContainerRadiusTop, t.ContainerRadiusBottom, t.Sections, t.UpdatedAt, t.ID,
	)
	if err != nil {
		return fmt.Errorf("failed to update template: %w", nameTaken(err))
	}

	// Insert new version
	if err := insertVersion(tx, t, newVersion, changeNote, updatedBy, t.UpdatedAt); err != nil {
		return err
	}

	return tx.Commit()
}

// UpdatePlain saves the content columns of a plain-HTML template and a new
// version, in one transaction, only if the stored row still is version
// t.CurrentVersion and has no builder data (use_blocks, sections, block links).
// Builder columns are never written, so a concurrent builder save cannot be
// reverted. Returns ErrTemplateConflict when the guard does not match.
func (r *TemplateRepository) UpdatePlain(t *models.Template, changeNote, updatedBy string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	guard := t.CurrentVersion
	newVersion := guard + 1
	now := time.Now()
	res, err := tx.Exec(`
		UPDATE templates SET name = ?, description = ?, subject = ?, preheader = ?, html = ?, text = ?, folder = ?, current_version = ?, updated_at = ?
		WHERE id = ? AND current_version = ? AND use_blocks = 0 AND COALESCE(sections, '') IN ('', '[]', 'null')
		AND NOT EXISTS (SELECT 1 FROM template_block_refs WHERE template_id = templates.id)`,
		t.Name, t.Description, t.Subject, t.Preheader, t.HTML, t.Text, t.Folder, newVersion, now, t.ID, guard,
	)
	if err != nil {
		return fmt.Errorf("failed to update template: %w", nameTaken(err))
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrTemplateConflict
	}
	if err := insertVersion(tx, t, newVersion, changeNote, updatedBy, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	t.CurrentVersion, t.UpdatedAt = newVersion, now
	return nil
}

// Delete deletes a template
func (r *TemplateRepository) Delete(id string) error {
	_, err := r.db.Exec("DELETE FROM templates WHERE id = ?", id)
	return inUse(err)
}

// GetVersions returns all versions of a template
func (r *TemplateRepository) GetVersions(templateID string) ([]models.TemplateVersion, error) {
	rows, err := r.db.Query(`
		SELECT id, template_id, version, subject, preheader, html, text, variables, change_note, created_by, created_at, sections != ''
		FROM template_versions WHERE template_id = ? ORDER BY version DESC`, templateID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	versions := []models.TemplateVersion{}
	for rows.Next() {
		var v models.TemplateVersion
		err := rows.Scan(&v.ID, &v.TemplateID, &v.Version, &v.Subject, &v.Preheader, &v.HTML, &v.Text, &v.Variables, &v.ChangeNote, &v.CreatedBy, &v.CreatedAt, &v.HasBlocks)
		if err != nil {
			return nil, err
		}
		versions = append(versions, v)
	}
	return versions, nil
}

// GetVersion returns a specific version
func (r *TemplateRepository) GetVersion(templateID string, version int) (*models.TemplateVersion, error) {
	v := &models.TemplateVersion{}
	err := r.db.QueryRow(`
		SELECT id, template_id, version, subject, preheader, html, text, variables, change_note, created_by, created_at, sections, container, sections != ''
		FROM template_versions WHERE template_id = ? AND version = ?`, templateID, version,
	).Scan(&v.ID, &v.TemplateID, &v.Version, &v.Subject, &v.Preheader, &v.HTML, &v.Text, &v.Variables, &v.ChangeNote, &v.CreatedBy, &v.CreatedAt, &v.Sections, &v.Container, &v.HasBlocks)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return v, nil
}

// SetSections stores the sections of a template without creating a version:
// used by the migration from block links, which does not change the HTML.
func (r *TemplateRepository) SetSections(templateID, sections string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE templates SET sections = ?, use_blocks = ? WHERE id = ?",
		sections, sections != "" && sections != "[]", templateID); err != nil {
		return err
	}
	if _, err := tx.Exec(db.VersionBlocksBackfill+" AND template_id = ?", templateID); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearBlockRefs drops the legacy block links of a template
func (r *TemplateRepository) ClearBlockRefs(templateID string) error {
	_, err := r.db.Exec("DELETE FROM template_block_refs WHERE template_id = ?", templateID)
	return err
}

// TemplateIDsWithBlockRefs lists templates that still have legacy block links
func (r *TemplateRepository) TemplateIDsWithBlockRefs() ([]string, error) {
	rows, err := r.db.Query("SELECT DISTINCT template_id FROM template_block_refs")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *TemplateRepository) GetBlockRefs(templateID string) ([]models.TemplateBlockRef, error) {
	rows, err := r.db.Query(`
		SELECT id, template_id, block_id, position, gap_height, gap_color, condition, created_at
		FROM template_block_refs
		WHERE template_id = ?
		ORDER BY position`,
		templateID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	refs := []models.TemplateBlockRef{}
	for rows.Next() {
		var ref models.TemplateBlockRef
		if err := rows.Scan(&ref.ID, &ref.TemplateID, &ref.BlockID, &ref.Position, &ref.GapHeight, &ref.GapColor, &ref.Condition, &ref.CreatedAt); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// GetFolders returns distinct folder names
func (r *TemplateRepository) GetFolders() ([]string, error) {
	rows, err := r.db.Query("SELECT DISTINCT folder FROM templates WHERE folder != '' ORDER BY folder")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	folders := []string{}
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, nil
}

// BlockUsage counts, by block id, the templates that have a section copied from
// the block.
func (r *TemplateRepository) BlockUsage() (map[string]int, error) {
	rows, err := r.db.Query(`
		SELECT json_extract(s.value, '$.source_block_id') AS block_id, COUNT(DISTINCT t.id)
		FROM templates t, json_each(CASE WHEN json_valid(t.sections) THEN t.sections ELSE '[]' END) s
		WHERE s.type = 'object' AND COALESCE(json_extract(s.value, '$.source_block_id'), '') != ''
		GROUP BY block_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// TemplateSummary is a template without its body, for pickers
type TemplateSummary struct {
	ID      string
	Name    string
	Folder  string
	Subject string
	// HasUnsubscribe: the HTML or text has "unsubscribe_url" between "{{"
	// and "}}"; checked in SQL so the bodies are not loaded
	HasUnsubscribe bool
}

// ListSummaries returns all templates without their bodies, recently updated first
func (r *TemplateRepository) ListSummaries() ([]TemplateSummary, error) {
	rows, err := r.db.Query(`
		SELECT id, name, COALESCE(folder, ''), COALESCE(subject, ''),
			COALESCE(html, '') LIKE '%{{%unsubscribe\_url%}}%' ESCAPE '\' OR COALESCE(text, '') LIKE '%{{%unsubscribe\_url%}}%' ESCAPE '\'
		FROM templates
		ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := []TemplateSummary{}
	for rows.Next() {
		var t TemplateSummary
		if err := rows.Scan(&t.ID, &t.Name, &t.Folder, &t.Subject, &t.HasUnsubscribe); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}
