package handlers

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/foxzi/sendry/internal/web/blocks"
	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	emailtpl "github.com/foxzi/sendry/internal/web/template"
)

func (h *Handlers) BuilderPage(w http.ResponseWriter, r *http.Request) {
	folders, _ := h.templates.GetFolders()

	wrapper, err := blocks.GetWrapper()
	if err != nil {
		h.logger.Error("failed to load wrapper", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load email wrapper")
		return
	}

	categories, err := h.blocks.ListGroupedByCategory()
	if err != nil {
		h.logger.Error("failed to load blocks", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load blocks")
		return
	}

	data := map[string]any{
		"Title":      "Email Builder",
		"Active":     "templates",
		"User":       h.getUserFromContext(r),
		"Folders":    folders,
		"Wrapper":    wrapper,
		"Categories": categories,
	}

	if id := r.PathValue("id"); id != "" {
		t, err := h.templates.GetByID(id)
		if err != nil || t == nil {
			h.error(w, r, http.StatusNotFound, "Template not found")
			return
		}
		sections, err := ParseSections(t.Sections)
		if err != nil {
			h.logger.Error("bad template sections", "template_id", id, "error", err)
		}
		recovered := false
		if len(sections) == 0 && t.HTML != "" {
			if found := h.detectBlocksInHTML(t.HTML); len(found) > 0 {
				sections = found
				recovered = true
			}
		}
		if sections == nil {
			sections = []models.TemplateSection{}
		}
		data["Title"] = "Edit: " + t.Name
		data["Template"] = t
		data["InitialSections"] = sections
		data["LegacyRecovered"] = recovered
		data["LegacyEmpty"] = len(sections) == 0 && t.HTML != ""
	}

	h.render(w, "template_builder", data)
}

// builderForm is the template content posted by the builder
type builderForm struct {
	Name, Subject, Preheader, Description, Folder, Variables string
	Sections                                                 []models.TemplateSection
	Container                                                containerForm
}

func parseBuilderForm(r *http.Request) (*builderForm, error) {
	f := &builderForm{
		Name:        strings.TrimSpace(r.FormValue("name")),
		Subject:     r.FormValue("subject"),
		Preheader:   r.FormValue("preheader"),
		Description: r.FormValue("description"),
		Folder:      r.FormValue("folder"),
		Variables:   r.FormValue("variables"),
		Container:   parseContainerSettings(r),
	}
	if f.Name == "" || strings.TrimSpace(f.Subject) == "" {
		return nil, fmt.Errorf("Name and subject are required")
	}
	sections, err := ParseSections(r.FormValue("sections"))
	if err != nil {
		return nil, fmt.Errorf("Invalid sections: %v", err)
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("Please add at least one block to the email")
	}
	f.Sections = sections
	return f, nil
}

// apply copies the form into t and assembles its HTML from the sections
func (f *builderForm) apply(t *models.Template, publicURL, publicUploadURL string) error {
	t.Name = f.Name
	t.Description = f.Description
	t.Subject = f.Subject
	t.Preheader = f.Preheader
	t.Variables = f.Variables
	t.Folder = f.Folder
	t.ContainerRadius = f.Container.Radius
	t.ContainerRadiusTop = f.Container.RadiusTop
	t.ContainerRadiusBottom = f.Container.RadiusBottom
	t.ContainerTransparent = f.Container.Transparent
	t.ContainerWidth = f.Container.Width
	t.ContainerPaddingV = f.Container.PaddingV
	t.ContainerPaddingH = f.Container.PaddingH
	t.PageBackground = f.Container.PageBG

	html, err := finalSectionsHTML(f.Sections, t, publicURL, publicUploadURL)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(f.Sections)
	t.Sections = string(raw)
	t.UseBlocks = true
	t.HTML = html
	t.Text = stripHTMLTags(html)
	return nil
}

func (h *Handlers) BuilderUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	t, err := h.templates.GetByID(id)
	if err != nil || t == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}

	f, err := parseBuilderForm(r)
	if err != nil {
		h.error(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if err := f.apply(t, h.cfg.Server.PublicURL, h.cfg.Server.PublicUploadURL); err != nil {
		h.error(w, r, http.StatusBadRequest, err.Error())
		return
	}

	user := h.getUserFromContext(r)
	if err := h.templates.Update(t, "Edited via builder", user["Email"].(string)); err != nil {
		h.logger.Error("failed to update template via builder", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to save template")
		return
	}

	h.settings.LogAction(r, middleware.GetUserID(r), user["Email"].(string),
		"update", "template", t.ID, auditJSON(map[string]any{"name": t.Name, "source": "builder"}))
	http.Redirect(w, r, "/templates/"+t.ID, http.StatusSeeOther)
}

func (h *Handlers) BuilderCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	f, err := parseBuilderForm(r)
	if err != nil {
		h.error(w, r, http.StatusBadRequest, err.Error())
		return
	}
	t := &models.Template{}
	if err := f.apply(t, h.cfg.Server.PublicURL, h.cfg.Server.PublicUploadURL); err != nil {
		h.error(w, r, http.StatusBadRequest, err.Error())
		return
	}

	user := h.getUserFromContext(r)
	if err := h.templates.Create(t, user["Email"].(string)); err != nil {
		h.logger.Error("failed to create template from builder", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to create template")
		return
	}

	h.settings.LogAction(r, middleware.GetUserID(r), user["Email"].(string),
		"create", "template", t.ID, auditJSON(map[string]any{"name": t.Name, "source": "builder"}))
	http.Redirect(w, r, "/templates/"+t.ID, http.StatusSeeOther)
}

// finalSectionsHTML assembles the email HTML of a builder template from its
// sections the way it is stored and sent: wrapped, validated and with upload
// and static addresses made absolute. Saving from the builder and rebuilding
// after a wrapper change both go through it.
func finalSectionsHTML(sections []models.TemplateSection, t *models.Template, publicURL, publicUploadURL string) (string, error) {
	html, err := AssembleSections(sections, wrapperOptsOf(t))
	if err != nil {
		return "", err
	}
	if err := emailtpl.ValidateHTML("builder", html); err != nil {
		return "", fmt.Errorf("The email HTML is not a valid template: %v", err)
	}
	return makeAbsoluteURLs(html, publicURL, publicUploadURL), nil
}

func makeAbsoluteURLs(html, publicURL, publicUploadURL string) string {
	if publicURL == "" && publicUploadURL == "" {
		return html
	}
	uploadsBase := strings.TrimRight(publicUploadURL, "/")
	if uploadsBase == "" {
		uploadsBase = strings.TrimRight(publicURL, "/")
	}
	if uploadsBase != "" {
		html = strings.ReplaceAll(html, `src="/uploads/`, `src="`+uploadsBase+`/uploads/`)
	}
	staticBase := strings.TrimRight(publicURL, "/")
	if staticBase != "" {
		html = strings.ReplaceAll(html, `src="/static/`, `src="`+staticBase+`/static/`)
	}
	return html
}

func stripHTMLTags(s string) string {
	s = removeTagBlock(s, "script")
	s = removeTagBlock(s, "style")

	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
		case !inTag:
			b.WriteRune(r)
		}
	}
	result := html.UnescapeString(b.String())
	result = strings.ReplaceAll(result, " ", " ")

	lines := strings.Split(result, "\n")
	var cleaned []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	return strings.Join(cleaned, "\n")
}

func removeTagBlock(s, tagName string) string {
	lower := strings.ToLower(s)
	openTag := "<" + tagName
	closeTag := "</" + tagName

	for {
		start := strings.Index(lower, openTag)
		if start == -1 {
			break
		}
		afterOpen := start + len(openTag)
		if afterOpen < len(lower) && lower[afterOpen] != ' ' && lower[afterOpen] != '>' && lower[afterOpen] != '\t' && lower[afterOpen] != '\n' {
			lower = lower[:start] + strings.Repeat("x", len(openTag)) + lower[afterOpen:]
			continue
		}
		end := strings.Index(lower[start:], closeTag)
		if end == -1 {
			s = s[:start]
			break
		}
		endAbs := start + end
		closeEnd := strings.Index(lower[endAbs:], ">")
		if closeEnd == -1 {
			s = s[:start]
			break
		}
		cutEnd := endAbs + closeEnd + 1
		s = s[:start] + s[cutEnd:]
		lower = strings.ToLower(s)
	}
	return s
}

type containerForm struct {
	Radius       int
	RadiusTop    int
	RadiusBottom int
	Transparent  bool
	Width        int
	PaddingV     int
	PaddingH     int
	PageBG       string
}

func parseContainerSettings(r *http.Request) containerForm {
	out := containerForm{Radius: 8, Width: 600, PaddingV: 20, PaddingH: 0}
	if raw := r.FormValue("container_radius"); raw != "" {
		var parsed int
		if _, err := fmt.Sscanf(raw, "%d", &parsed); err == nil && parsed >= 0 && parsed <= 64 {
			out.Radius = parsed
		}
	}
	if raw := r.FormValue("container_radius_top"); raw != "" {
		var parsed int
		if _, err := fmt.Sscanf(raw, "%d", &parsed); err == nil && parsed >= 0 && parsed <= 64 {
			out.RadiusTop = parsed
		}
	}
	if raw := r.FormValue("container_radius_bottom"); raw != "" {
		var parsed int
		if _, err := fmt.Sscanf(raw, "%d", &parsed); err == nil && parsed >= 0 && parsed <= 64 {
			out.RadiusBottom = parsed
		}
	}
	out.Transparent = r.FormValue("container_transparent") == "on" || r.FormValue("container_transparent") == "true" || r.FormValue("container_transparent") == "1"
	if raw := r.FormValue("container_width"); raw != "" {
		var parsed int
		if _, err := fmt.Sscanf(raw, "%d", &parsed); err == nil && parsed >= 320 && parsed <= 1200 {
			out.Width = parsed
		}
	}
	if raw := r.FormValue("container_padding_v"); raw != "" {
		var parsed int
		if _, err := fmt.Sscanf(raw, "%d", &parsed); err == nil && parsed >= 0 && parsed <= 200 {
			out.PaddingV = parsed
		}
	}
	if raw := r.FormValue("container_padding_h"); raw != "" {
		var parsed int
		if _, err := fmt.Sscanf(raw, "%d", &parsed); err == nil && parsed >= 0 && parsed <= 200 {
			out.PaddingH = parsed
		}
	}
	if bg := strings.TrimSpace(r.FormValue("page_background")); bg != "" {
		out.PageBG = bg
	}

	if v := r.FormValue("page_background_transparent"); v == "on" || v == "true" || v == "1" {
		out.PageBG = "transparent"
	}
	return out
}

func (h *Handlers) BuilderRenderPreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		HTML      string         `json:"html"`
		Preheader string         `json:"preheader"`
		Data      map[string]any `json:"data"`
	}
	raw, _ := io.ReadAll(r.Body)
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			http.Error(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.Data == nil {
		body.Data = map[string]any{}
	}
	out, err := emailtpl.RenderHTML("builder-preview", body.HTML, body.Data)
	if err != nil {
		http.Error(w, "Render error: "+err.Error(), http.StatusBadRequest)
		return
	}
	// Same as the send: the preheader is rendered with the preview variables
	if strings.TrimSpace(body.Preheader) != "" {
		pre, err := emailtpl.RenderText("builder-preheader", body.Preheader, body.Data)
		if err != nil {
			http.Error(w, "Render preheader: "+err.Error(), http.StatusBadRequest)
			return
		}
		out = emailtpl.InsertPreheader(out, pre)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(out))
}

// detectBlocksInHTML recovers the layout of a template saved without sections
// by finding library blocks in its HTML. Returns copies of the found blocks.
func (h *Handlers) detectBlocksInHTML(html string) []models.TemplateSection {
	blocks, _, err := h.blocks.List(models.BlockListFilter{Limit: 1000})
	if err != nil || len(blocks) == 0 {
		return nil
	}
	type hit struct {
		idx   int
		block models.EmailBlock
	}
	var hits []hit
	for _, b := range blocks {
		body := strings.TrimSpace(b.HTML)
		if body == "" {
			continue
		}
		if i := strings.Index(html, body); i >= 0 {
			hits = append(hits, hit{idx: i, block: b})
		}
	}
	if len(hits) == 0 {
		return nil
	}

	sort.Slice(hits, func(i, j int) bool { return hits[i].idx < hits[j].idx })
	out := make([]models.TemplateSection, 0, len(hits))
	for _, hh := range hits {
		b := hh.block
		out = append(out, models.TemplateSection{
			Name:          b.Name,
			SourceBlockID: b.ID,
			HTML:          b.HTML,
			BorderRadius:  b.BorderRadius,
			PaddingV:      b.PaddingV,
			PaddingH:      b.PaddingH,
			Background:    b.Background,
		})
	}
	return out
}
