package handlers

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/foxzi/sendry/internal/web/blocks"
	"github.com/foxzi/sendry/internal/web/models"
)

// sectionsFromBlockRefs copies the current content of the linked library
// blocks into sections. Links to deleted blocks are skipped.
func (h *Handlers) sectionsFromBlockRefs(refs []models.TemplateBlockRef) ([]models.TemplateSection, error) {
	out := make([]models.TemplateSection, 0, len(refs))
	for _, ref := range refs {
		b, err := h.blocks.GetByID(ref.BlockID)
		if err != nil {
			return nil, fmt.Errorf("load block %s: %w", ref.BlockID, err)
		}
		if b == nil {
			continue
		}
		out = append(out, models.TemplateSection{
			Name:          b.Name,
			SourceBlockID: b.ID,
			HTML:          b.HTML,
			BorderRadius:  b.BorderRadius,
			PaddingV:      b.PaddingV,
			PaddingH:      b.PaddingH,
			Background:    b.Background,
			GapHeight:     ref.GapHeight,
			GapColor:      ref.GapColor,
			Condition:     ref.Condition,
		})
	}
	return out, nil
}

// MigrateBlockRefsToSections turns the legacy block links of every template
// into its own sections, so later block edits no longer reach the template.
// The template HTML is left as it is and no version is created. Returns the
// number of migrated templates.
func (h *Handlers) MigrateBlockRefsToSections() (int, error) {
	ids, err := h.templates.TemplateIDsWithBlockRefs()
	if err != nil {
		return 0, fmt.Errorf("list templates: %w", err)
	}
	migrated := 0
	for _, id := range ids {
		t, err := h.templates.GetByID(id)
		if err != nil {
			return migrated, fmt.Errorf("load template %s: %w", id, err)
		}
		if t != nil && strings.TrimSpace(t.Sections) == "" {
			refs, err := h.templates.GetBlockRefs(id)
			if err != nil {
				return migrated, fmt.Errorf("load refs %s: %w", id, err)
			}
			sections, err := h.sectionsFromBlockRefs(refs)
			if err != nil {
				return migrated, err
			}
			raw, _ := json.Marshal(sections)
			if err := h.templates.SetSections(id, string(raw)); err != nil {
				return migrated, fmt.Errorf("save sections %s: %w", id, err)
			}
			migrated++
		}
		if err := h.templates.ClearBlockRefs(id); err != nil {
			return migrated, fmt.Errorf("clear refs %s: %w", id, err)
		}
	}
	return migrated, nil
}

// RebuildAllBuilderTemplates reassembles the HTML of every builder template
// from its sections, e.g. after the email wrapper changed.
func (h *Handlers) RebuildAllBuilderTemplates(actorEmail string) (rebuilt, skipped, failed int, err error) {
	all, _, lerr := h.templates.List(models.TemplateListFilter{Limit: 100000})
	if lerr != nil {
		return 0, 0, 0, fmt.Errorf("list templates: %w", lerr)
	}
	for i := range all {
		t := &all[i]
		sections, perr := blocks.ParseSections(t.Sections)
		if perr != nil {
			h.logger.Error("rebuild-all: parse sections", "template_id", t.ID, "error", perr)
			failed++
			continue
		}
		if len(sections) == 0 {
			skipped++
			continue
		}
		if herr := blocks.Build(t, sections, h.cfg.Server.PublicURL, h.cfg.Server.PublicUploadURL); herr != nil {
			h.logger.Error("rebuild-all: assemble html", "template_id", t.ID, "error", herr)
			failed++
			continue
		}
		if uerr := h.templates.Update(t, "Auto-rebuild: wrapper update", actorEmail); uerr != nil {
			h.logger.Error("rebuild-all: update template", "template_id", t.ID, "error", uerr)
			failed++
			continue
		}
		rebuilt++
	}
	return rebuilt, skipped, failed, nil
}
