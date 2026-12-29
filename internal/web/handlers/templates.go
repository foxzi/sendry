package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/audit"
	"github.com/foxzi/sendry/internal/web/blocks"
	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
	smtpclient "github.com/foxzi/sendry/internal/web/smtp"
	emailtpl "github.com/foxzi/sendry/internal/web/template"
)

func (h *Handlers) TemplateList(w http.ResponseWriter, r *http.Request) {
	// Parse query params
	search := r.URL.Query().Get("search")
	folder := r.URL.Query().Get("folder")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	limit := 20
	offset := (page - 1) * limit

	filter := models.TemplateListFilter{
		Search: search,
		Folder: folder,
		Limit:  limit,
		Offset: offset,
	}

	templates, total, err := h.templates.List(filter)
	if err != nil {
		h.logger.Error("failed to list templates", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load templates")
		return
	}

	folders, err := h.templates.GetFolders()
	if err != nil {
		h.logger.Error("failed to get folders", "error", err)
	}

	totalPages := (total + limit - 1) / limit

	data := map[string]any{
		"Title":      "Templates",
		"Active":     "templates",
		"User":       h.getUserFromContext(r),
		"Templates":  templates,
		"Total":      total,
		"Page":       page,
		"TotalPages": totalPages,
		"Search":     search,
		"Folder":     folder,
		"Folders":    folders,
	}

	h.render(w, r, "templates", data)
}

func (h *Handlers) TemplateView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	t, err := h.templates.GetByID(id)
	if err != nil {
		h.logger.Error("failed to get template", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load template")
		return
	}
	if t == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}

	skeleton, _ := json.MarshalIndent(emailtpl.BuildSampleData(t.HTML+" "+t.Subject+" "+t.Preheader), "", "  ")
	data := map[string]any{
		"Title":          t.Name,
		"Active":         "templates",
		"User":           h.getUserFromContext(r),
		"Template":       t,
		"VariablesShape": string(skeleton),
	}

	h.render(w, r, "template_view", data)
}

func (h *Handlers) TemplateDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	details := map[string]any{}
	if t, err := h.templates.GetByID(id); err == nil && t != nil {
		details["name"] = t.Name
	}
	if err := h.templates.Delete(id); errors.Is(err, repository.ErrInUse) {
		h.errorKey(w, r, http.StatusConflict, "err.template_in_use", "Cannot delete the template: campaign variants use it. Remove those variants first.")
		return
	} else if err != nil {
		h.logger.Error("failed to delete template", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to delete template")
		return
	}

	user := h.getUserFromContext(r)
	h.settings.LogAction(r, middleware.GetUserID(r), user["Email"].(string),
		"delete", "template", id, auditJSON(details))
	http.Redirect(w, r, "/templates", http.StatusSeeOther)
}

// TemplateCopy makes a copy of a template and opens it in the builder
// (POST /templates/{id}/copy).
func (h *Handlers) TemplateCopy(w http.ResponseWriter, r *http.Request) {
	suffix := " (copy)"
	if ck, err := r.Cookie("lang"); err == nil && ck.Value == "ru" {
		suffix = " (копия)"
	}
	cp, err := h.templates.Copy(r.PathValue("id"), suffix, middleware.GetUserEmail(r))
	if err != nil {
		h.logger.Error("failed to copy template", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to copy template")
		return
	}
	if cp == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}
	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r),
		"copy", "template", cp.ID, auditJSON(map[string]any{"name": cp.Name, "copied_from": r.PathValue("id")}))
	http.Redirect(w, r, "/templates/"+cp.ID+"/builder", http.StatusSeeOther)
}

// TemplateVersionRestore returns the content of a template to an earlier
// version, as a new version (POST /templates/{id}/versions/{version}/restore).
func (h *Handlers) TemplateVersionRestore(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	number, _ := strconv.Atoi(r.PathValue("version"))
	t, err := h.templates.GetByID(id)
	if err != nil || t == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}
	v, err := h.templates.GetVersion(id, number)
	if err != nil || v == nil {
		h.error(w, r, http.StatusNotFound, "Version not found")
		return
	}
	old := *t
	if err := blocks.Restore(t, v, h.cfg.Server.PublicURL, h.cfg.Server.PublicUploadURL); errors.Is(err, blocks.ErrNoVersionBlocks) {
		h.errorKey(w, r, http.StatusConflict, "err.version_no_blocks", "This version was saved before versions kept the blocks of the email, it cannot be restored.")
		return
	} else if err != nil {
		h.error(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.templates.UpdateRead(t, fmt.Sprintf("Restored version %d", number), middleware.GetUserEmail(r)); errors.Is(err, repository.ErrTemplateConflict) {
		h.errorKey(w, r, http.StatusConflict, "err.template_changed", "The template was changed meanwhile. Open the version history again.")
		return
	} else if err != nil {
		h.logger.Error("failed to restore template version", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to save template")
		return
	}
	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r), "restore", "template", id, auditJSON(map[string]any{
		"name": t.Name, "restored_version": number, "changes": audit.Template(&old, t), "content_changed": old.HTML != t.HTML,
		"from_version": old.CurrentVersion, "version": t.CurrentVersion,
	}))
	http.Redirect(w, r, "/templates/"+id+"/versions", http.StatusSeeOther)
}

func (h *Handlers) TemplateVersions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	t, err := h.templates.GetByID(id)
	if err != nil || t == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}

	versions, err := h.templates.GetVersions(id)
	if err != nil {
		h.logger.Error("failed to get versions", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load versions")
		return
	}

	data := map[string]any{
		"Title":    t.Name + " - Versions",
		"Active":   "templates",
		"User":     h.getUserFromContext(r),
		"Template": t,
		"Versions": versions,
	}

	h.render(w, r, "template_versions", data)
}

func (h *Handlers) TemplateDiff(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v1Str := r.URL.Query().Get("v1")
	v2Str := r.URL.Query().Get("v2")

	t, err := h.templates.GetByID(id)
	if err != nil || t == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}

	versions, err := h.templates.GetVersions(id)
	if err != nil {
		h.logger.Error("failed to get versions", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load versions")
		return
	}

	// If no versions selected, show version selector
	if v1Str == "" || v2Str == "" {
		data := map[string]any{
			"Title":    t.Name + " - Compare Versions",
			"Active":   "templates",
			"User":     h.getUserFromContext(r),
			"Template": t,
			"Versions": versions,
		}
		h.render(w, r, "template_diff", data)
		return
	}

	v1, _ := strconv.Atoi(v1Str)
	v2, _ := strconv.Atoi(v2Str)

	// Get version 1 content
	ver1, err := h.templates.GetVersion(id, v1)
	if err != nil {
		h.logger.Error("failed to get version", "version", v1, "error", err)
		h.error(w, r, http.StatusNotFound, "Version not found")
		return
	}

	// Get version 2 content
	ver2, err := h.templates.GetVersion(id, v2)
	if err != nil {
		h.logger.Error("failed to get version", "version", v2, "error", err)
		h.error(w, r, http.StatusNotFound, "Version not found")
		return
	}

	data := map[string]any{
		"Title":    t.Name + " - Compare v" + v1Str + " vs v" + v2Str,
		"Active":   "templates",
		"User":     h.getUserFromContext(r),
		"Template": t,
		"Versions": versions,
		"V1":       v1,
		"V2":       v2,
		"Version1": ver1,
		"Version2": ver2,
	}

	h.render(w, r, "template_diff", data)
}

func (h *Handlers) TemplatePreview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	versionStr := r.URL.Query().Get("version")

	t, err := h.templates.GetByID(id)
	if err != nil || t == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}

	html := t.HTML
	subject := t.Subject
	preheader := t.Preheader

	// If version specified, get that version
	if versionStr != "" {
		version, _ := strconv.Atoi(versionStr)
		if version > 0 && version != t.CurrentVersion {
			v, err := h.templates.GetVersion(id, version)
			if err == nil && v != nil {
				html = v.HTML
				subject = v.Subject
				preheader = v.Preheader
			}
		}
	}

	html = emailtpl.StripDarkModeCSS(html)
	html = emailtpl.InsertPreheader(html, preheader)

	data := map[string]any{
		"Title":     "Preview: " + t.Name,
		"Active":    "templates",
		"User":      h.getUserFromContext(r),
		"Template":  t,
		"HTML":      html,
		"Subject":   subject,
		"Preheader": preheader,
	}

	h.render(w, r, "template_preview", data)
}

// TemplateExportData represents template data for export/import
type TemplateExportData struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Subject     string `json:"subject"`
	Preheader   string `json:"preheader"` // missing in older exports: empty
	HTML        string `json:"html"`
	Text        string `json:"text"`
	Variables   string `json:"variables"`
	Folder      string `json:"folder"`
	ExportedAt  string `json:"exported_at"`
	Version     int    `json:"version"`
}

func (h *Handlers) TemplateExport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	t, err := h.templates.GetByID(id)
	if err != nil || t == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}

	export := TemplateExportData{
		Name:        t.Name,
		Description: t.Description,
		Subject:     t.Subject,
		Preheader:   t.Preheader,
		HTML:        t.HTML,
		Text:        t.Text,
		Variables:   t.Variables,
		Folder:      t.Folder,
		ExportedAt:  time.Now().UTC().Format(time.RFC3339),
		Version:     t.CurrentVersion,
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+sanitizeFilename(t.Name)+".json\"")

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(export); err != nil {
		h.logger.Error("failed to encode template export", "error", err)
	}
}

func (h *Handlers) TemplateImportPage(w http.ResponseWriter, r *http.Request) {
	folders, _ := h.templates.GetFolders()

	data := map[string]any{
		"Title":   "Import Template",
		"Active":  "templates",
		"User":    h.getUserFromContext(r),
		"Folders": folders,
	}

	h.render(w, r, "template_import", data)
}

func (h *Handlers) TemplateImport(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(10 << 20); err != nil { // 10MB max
		// Try regular form parse
		if err := r.ParseForm(); err != nil {
			h.error(w, r, http.StatusBadRequest, "Invalid form data")
			return
		}
	}

	var importData TemplateExportData

	// Check for file upload
	file, _, err := r.FormFile("file")
	if err == nil {
		defer file.Close()
		if err := json.NewDecoder(file).Decode(&importData); err != nil {
			h.error(w, r, http.StatusBadRequest, "Invalid JSON file: "+err.Error())
			return
		}
	} else {
		// Try JSON text input
		jsonText := r.FormValue("json")
		if jsonText == "" {
			h.error(w, r, http.StatusBadRequest, "No file or JSON provided")
			return
		}
		if err := json.Unmarshal([]byte(jsonText), &importData); err != nil {
			h.error(w, r, http.StatusBadRequest, "Invalid JSON: "+err.Error())
			return
		}
	}

	// Override folder if specified in form
	if folder := r.FormValue("folder"); folder != "" {
		importData.Folder = folder
	}

	// Override name if specified in form
	if name := r.FormValue("name"); name != "" {
		importData.Name = name
	}

	// Validate required fields
	if importData.Name == "" || importData.Subject == "" {
		h.error(w, r, http.StatusBadRequest, "Name and subject are required")
		return
	}

	// Create template
	t := &models.Template{
		Name:        importData.Name,
		Description: importData.Description,
		Subject:     importData.Subject,
		Preheader:   importData.Preheader,
		HTML:        importData.HTML,
		Text:        importData.Text,
		Variables:   importData.Variables,
		Folder:      importData.Folder,
	}

	user := h.getUserFromContext(r)
	if err := h.templates.Create(t, user["Email"].(string)); err != nil {
		h.logger.Error("failed to import template", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to import template")
		return
	}

	h.logger.Info("template imported", "id", t.ID, "name", t.Name, "user", user["Email"].(string))
	h.settings.LogAction(r, middleware.GetUserID(r), user["Email"].(string),
		"create", "template", t.ID, auditJSON(map[string]any{"name": t.Name, "source": "import"}))
	http.Redirect(w, r, "/templates/"+t.ID, http.StatusSeeOther)
}

func (h *Handlers) TemplateTestPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	t, err := h.templates.GetByID(id)
	if err != nil || t == nil {
		h.error(w, r, http.StatusNotFound, "Template not found")
		return
	}

	// Get available servers from config
	servers := make([]map[string]any, 0)
	for _, s := range h.cfg.Sendry.Servers {
		servers = append(servers, map[string]any{
			"Name": s.Name,
			"Env":  s.Env,
		})
	}

	userSMTP, err := h.userSMTP.ListByUser(middleware.GetUserID(r))
	if err != nil {
		h.logger.Error("list user smtp", "error", err)
	}

	sampleJSON := templateSampleJSON(t)

	data := map[string]any{
		"Title":      "Send Test Email - " + t.Name,
		"Active":     "templates",
		"User":       h.getUserFromContext(r),
		"Template":   t,
		"Servers":    servers,
		"UserSMTP":   userSMTP,
		"SampleJSON": sampleJSON,
	}

	h.render(w, r, "template_test", data)
}

func (h *Handlers) TemplateTest(w http.ResponseWriter, r *http.Request) {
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

	transport := r.FormValue("transport")
	if transport == "" {
		transport = "sendry"
	}
	to := strings.TrimSpace(r.FormValue("to"))
	if to == "" {
		h.error(w, r, http.StatusBadRequest, "Recipient (to) is required")
		return
	}

	sampleData := map[string]any{}
	if varsJSON := strings.TrimSpace(r.FormValue("variables")); varsJSON != "" {
		if err := json.Unmarshal([]byte(varsJSON), &sampleData); err != nil {
			h.error(w, r, http.StatusBadRequest, "Invalid JSON in 'Sample data': "+err.Error())
			return
		}
	}

	if transport == "smtp" {
		h.testSendViaSMTP(w, r, t, to, sampleData)
		return
	}

	serverName := r.FormValue("server")
	from := strings.TrimSpace(r.FormValue("from"))
	if serverName == "" || from == "" {
		h.error(w, r, http.StatusBadRequest, "Server and from are required for Sendry transport")
		return
	}
	client, err := h.sendry.GetClient(serverName)
	if err != nil {
		h.error(w, r, http.StatusBadRequest, "Server not found: "+serverName)
		return
	}

	subject, html, text, err := h.renderTemplateEmail(t, sampleData)
	if err != nil {
		h.error(w, r, http.StatusBadRequest, err.Error())
		return
	}

	req := &sendry.SendRequest{
		From:    from,
		To:      []string{to},
		Subject: "[TEST] " + subject,
		HTML:    html,
		Body:    text,
	}
	resp, err := h.sendTest(r, client, serverName, t.ID, req)
	if err != nil {
		h.logger.Error("failed to send test email", "error", err, "template_id", id, "server", serverName)
		h.error(w, r, http.StatusInternalServerError, "Failed to send test email: "+err.Error())
		return
	}
	user := h.getUserFromContext(r)
	h.logger.Info("test email sent", "template_id", id, "server", serverName, "to", to, "message_id", resp.ID, "user", user["Email"].(string))
	http.Redirect(w, r, "/templates/"+id+"?test_sent=1", http.StatusSeeOther)
}

func (h *Handlers) testSendViaSMTP(w http.ResponseWriter, r *http.Request, t *models.Template, to string, sampleData map[string]any) {
	if h.cipher == nil {
		h.error(w, r, http.StatusServiceUnavailable, "Encryption not configured. Set auth.encryption_key in web.yaml.")
		return
	}
	smtpID := r.FormValue("smtp_id")
	if smtpID == "" {
		h.error(w, r, http.StatusBadRequest, "SMTP server is required")
		return
	}
	userID := middleware.GetUserID(r)
	srv, err := h.userSMTP.GetByID(smtpID, userID)
	if err != nil || srv == nil {
		h.error(w, r, http.StatusBadRequest, "SMTP server not found")
		return
	}
	password, err := h.cipher.Decrypt(srv.PasswordEnc)
	if err != nil {
		h.logger.Error("decrypt smtp password", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to decrypt SMTP password")
		return
	}

	subject, html, _, err := emailtpl.RenderParts(t.Subject, t.Preheader, t.HTML, t.Text, sampleData)
	if err != nil {
		h.error(w, r, http.StatusBadRequest, err.Error())
		return
	}
	html = makeAbsoluteURLs(html, h.cfg.Server.PublicURL, h.cfg.Server.PublicUploadURL)

	// An external SMTP server reports no delivery status: the record is sent or failed at once
	send := h.recordTestSend(r, srv.FromAddress, []string{to}, "[TEST] "+subject, t.ID, "SMTP: "+srv.Name)
	err = smtpclient.Send(smtpclient.Server{
		Host:       srv.Host,
		Port:       srv.Port,
		Username:   srv.Username,
		Password:   password,
		Encryption: smtpclient.Encryption(srv.Encryption),
	}, smtpclient.Message{
		From:     srv.FromAddress,
		FromName: srv.FromName,
		To:       []string{to},
		Subject:  "[TEST] " + subject,
		HTML:     html,
	})
	if send != nil {
		if err != nil {
			h.updateSendStatus(send.ID, models.SendStatusFailed, err.Error(), "", nil)
		} else {
			now := time.Now()
			h.updateSendStatus(send.ID, models.SendStatusSent, "", "", &now)
		}
	}
	if err != nil {
		h.logger.Error("smtp test send", "template_id", t.ID, "smtp_id", smtpID, "error", err)
		h.error(w, r, http.StatusInternalServerError, "SMTP send failed: "+err.Error())
		return
	}
	user := h.getUserFromContext(r)
	email, _ := user["Email"].(string)
	h.logger.Info("smtp test email sent", "template_id", t.ID, "smtp_id", smtpID, "to", to, "user", email)
	h.settings.LogAction(r, userID, email, "test_send", "template", t.ID,
		auditJSON(map[string]any{"to": to, "smtp_id": smtpID}))
	http.Redirect(w, r, "/templates/"+t.ID+"?test_sent=1", http.StatusSeeOther)
}

// templateSampleJSON is the pretty JSON of sample values for every variable
// the template uses: the starting point of a test send.
func templateSampleJSON(t *models.Template) string {
	b, _ := json.MarshalIndent(emailtpl.BuildSampleData(t.HTML+" "+t.Subject+" "+t.Preheader), "", "  ")
	return string(b)
}

// renderTemplateEmail renders a template for a test send: global variables
// under sampleData, links made absolute. Used by the per-template test and
// the admin "Send test email" page.
func (h *Handlers) renderTemplateEmail(t *models.Template, sampleData map[string]any) (subject, html, text string, err error) {
	globalVars, gerr := h.settings.GetGlobalVariablesMap()
	if gerr != nil {
		h.logger.Error("failed to get global variables", "error", gerr)
	}
	data := make(map[string]any, len(globalVars)+len(sampleData))
	for k, v := range globalVars {
		data[k] = v
	}
	for k, v := range sampleData {
		data[k] = v
	}
	subject, html, text, err = emailtpl.RenderParts(t.Subject, t.Preheader, t.HTML, t.Text, data)
	if err != nil {
		return "", "", "", err
	}
	return subject, makeAbsoluteURLs(html, h.cfg.Server.PublicURL, h.cfg.Server.PublicUploadURL), text, nil
}
