package handlers

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"

	"github.com/foxzi/sendry/internal/web/blocks"
	"github.com/foxzi/sendry/internal/web/models"
)

// AssembleSections builds the template HTML from its sections: each section
// in its shell, gaps between them, {{if}} around conditional ones, all inside
// the email wrapper.
func AssembleSections(sections []models.TemplateSection, opts WrapperOpts) (string, error) {
	if len(sections) == 0 {
		return "", nil
	}
	var sb strings.Builder
	for i, sec := range sections {
		cond := strings.TrimSpace(sec.Condition)
		if cond != "" {
			sb.WriteString(fmt.Sprintf("{{if .%s}}\n", cond))
		}
		sb.WriteString(WrapBlockShell(sec.HTML, sec.BorderRadius, sec.PaddingV, sec.PaddingH, sec.Background))
		sb.WriteString("\n")
		if i < len(sections)-1 && sec.GapHeight > 0 {
			sb.WriteString(spacerRow(sec.GapHeight, sec.GapColor))
			sb.WriteString("\n")
		}
		if cond != "" {
			sb.WriteString("{{end}}\n")
		}
	}
	return ApplyWrapper(sb.String(), opts)
}

// ParseSections decodes the sections JSON of a template and normalises the
// values the same way the builder form limits them. Sections with empty HTML
// are dropped.
func ParseSections(raw string) ([]models.TemplateSection, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var in []models.TemplateSection
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, err
	}
	out := make([]models.TemplateSection, 0, len(in))
	for _, sec := range in {
		if strings.TrimSpace(sec.HTML) == "" {
			continue
		}
		sec.Name = strings.TrimSpace(sec.Name)
		sec.BorderRadius = clampInt(sec.BorderRadius, 0, 64)
		sec.PaddingV = clampInt(sec.PaddingV, 0, 200)
		sec.PaddingH = clampInt(sec.PaddingH, 0, 200)
		sec.GapHeight = clampInt(sec.GapHeight, 0, 200)
		sec.Background = strings.TrimSpace(sec.Background)
		sec.GapColor = strings.TrimSpace(sec.GapColor)
		sec.Condition = sanitizeIdentifier(sec.Condition)
		out = append(out, sec)
	}
	return out, nil
}

func clampInt(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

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

func wrapperOptsOf(t *models.Template) WrapperOpts {
	return WrapperOpts{
		Radius:       t.ContainerRadius,
		RadiusTop:    t.ContainerRadiusTop,
		RadiusBottom: t.ContainerRadiusBottom,
		Transparent:  t.ContainerTransparent,
		Width:        t.ContainerWidth,
		PaddingV:     t.ContainerPaddingV,
		PaddingH:     t.ContainerPaddingH,
		PageBG:       t.PageBackground,
	}
}

func WrapBlockShell(inner string, radius, padV, padH int, background string) string {
	return WrapBlockShellCorners(inner, radius, padV, padH, background, 0, 0)
}

func WrapBlockShellCorners(inner string, radius, padV, padH int, background string, topInherit, bottomInherit int) string {
	bg := strings.TrimSpace(background)
	if bg == "" && (radius > 0 || topInherit > 0 || bottomInherit > 0) {
		bg = "#FEFFFE"
	}
	if radius <= 0 && padV <= 0 && padH <= 0 && bg == "" && topInherit <= 0 && bottomInherit <= 0 {
		return inner
	}
	if padV < 0 {
		padV = 0
	}
	if padH < 0 {
		padH = 0
	}
	tableStyles := []string{"width:100%", "border-collapse:separate"}
	if radius > 0 {
		tableStyles = append(tableStyles, fmt.Sprintf("border-radius:%dpx", radius), "overflow:hidden")
	} else if topInherit > 0 || bottomInherit > 0 {
		tl, tr, br, bl := topInherit, topInherit, bottomInherit, bottomInherit
		tableStyles = append(tableStyles, fmt.Sprintf("border-radius:%dpx %dpx %dpx %dpx", tl, tr, br, bl), "overflow:hidden")
	} else {
		tableStyles = append(tableStyles, "border-radius:0")
	}
	if bg != "" {
		tableStyles = append(tableStyles, "background-color:"+bg)
	}
	tableStyle := strings.Join(tableStyles, ";") + ";"
	contentTdStyle := fmt.Sprintf("padding:%dpx %dpx;", padV, padH)
	trimmed := strings.TrimLeft(inner, " \t\r\n")
	if strings.HasPrefix(strings.ToLower(trimmed), "<table") {
		return fmt.Sprintf(
			`<tr><td style="padding:0;"><table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="%s"><tr><td style="%s">%s</td></tr></table></td></tr>`,
			tableStyle, contentTdStyle, inner,
		)
	}
	return fmt.Sprintf(
		`<tr><td style="padding:0;"><table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="%s"><tr><td style="%s"><table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="border-collapse:collapse;width:100%%;">%s</table></td></tr></table></td></tr>`,
		tableStyle, contentTdStyle, inner,
	)
}

type WrapperOpts struct {
	Radius       int
	RadiusTop    int // overrides Radius for TL+TR when > 0
	RadiusBottom int // overrides Radius for BL+BR when > 0
	Transparent  bool
	Width        int
	PaddingV     int
	PaddingH     int
	PageBG       string
}

func ApplyWrapper(inner string, opts WrapperOpts) (string, error) {
	wrapper, err := blocks.GetWrapper()
	if err != nil {
		return "", fmt.Errorf("load wrapper: %w", err)
	}
	radius := opts.Radius
	if radius < 0 {
		radius = 0
	}
	width := opts.Width
	if width <= 0 {
		width = 600
	}
	padV := opts.PaddingV
	if padV < 0 {
		padV = 0
	}
	padH := opts.PaddingH
	if padH < 0 {
		padH = 0
	}
	pageBG := strings.TrimSpace(opts.PageBG)
	if pageBG == "" {
		pageBG = "#F5F5F5"
	}
	containerBG := "#FEFFFE"
	if opts.Transparent {
		containerBG = "transparent"
	}
	top := opts.RadiusTop
	if top <= 0 {
		top = radius
	}
	bottom := opts.RadiusBottom
	if bottom <= 0 {
		bottom = radius
	}
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_RADIUS}}", fmt.Sprintf("%dpx %dpx %dpx %dpx", top, top, bottom, bottom))
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_WIDTH}}", fmt.Sprintf("%d", width))
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_PADDING_V}}", fmt.Sprintf("%d", padV))
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_PADDING_H}}", fmt.Sprintf("%d", padH))
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_BG}}", containerBG)
	wrapper = strings.ReplaceAll(wrapper, "{{PAGE_BG}}", pageBG)
	const placeholder = "{{BLOCKS}}"
	if idx := strings.Index(wrapper, placeholder); idx != -1 {
		return wrapper[:idx] + inner + wrapper[idx+len(placeholder):], nil
	}
	return inner, nil
}

func spacerRow(height int, color string) string {
	c := strings.TrimSpace(color)
	bgAttr := ""
	bgInline := ""
	if c != "" {
		safe := html.EscapeString(c)
		bgAttr = ` bgcolor="` + safe + `"`
		bgInline = "background-color:" + safe + ";"
	}
	return fmt.Sprintf(
		`<tr><td height="%d"%s style="font-size:0;line-height:0;height:%dpx;%s">&nbsp;</td></tr>`,
		height, bgAttr, height, bgInline,
	)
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
		sections, perr := ParseSections(t.Sections)
		if perr != nil {
			h.logger.Error("rebuild-all: parse sections", "template_id", t.ID, "error", perr)
			failed++
			continue
		}
		if len(sections) == 0 {
			skipped++
			continue
		}
		newHTML, herr := finalSectionsHTML(sections, t, h.cfg.Server.PublicURL, h.cfg.Server.PublicUploadURL)
		if herr != nil {
			h.logger.Error("rebuild-all: assemble html", "template_id", t.ID, "error", herr)
			failed++
			continue
		}
		t.HTML = newHTML
		t.Text = stripHTMLTags(newHTML)
		if uerr := h.templates.Update(t, "Auto-rebuild: wrapper update", actorEmail); uerr != nil {
			h.logger.Error("rebuild-all: update template", "template_id", t.ID, "error", uerr)
			failed++
			continue
		}
		rebuilt++
	}
	return rebuilt, skipped, failed, nil
}
