package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// Limits of the admin test email form
const (
	testEmailMaxSubject   = 998
	testEmailMaxHTML      = 1 << 20
	testEmailMaxText      = 256 << 10
	testEmailMaxVariables = 256 << 10
	testEmailMaxRequest   = 2 << 20
)

// One-time send tokens: they stop a browser refresh (which re-submits the
// POST) from sending the same test email twice.
const (
	sendTokenTTL = 2 * time.Hour
	sendTokenMax = 1000
)

// sendTokens keeps issued one-time tokens in memory. The panel runs as a single
// process, so memory is enough; after a restart an old page just gets a notice
// and a new token. The zero value is ready to use.
type sendTokens struct {
	mu     sync.Mutex
	tokens map[string]time.Time // token -> expiry
}

// issue creates a new token, dropping expired ones and, when the store is
// full, the one that expires first.
func (s *sendTokens) issue() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokens == nil {
		s.tokens = map[string]time.Time{}
	}
	for k, exp := range s.tokens {
		if now.After(exp) {
			delete(s.tokens, k)
		}
	}
	for len(s.tokens) >= sendTokenMax {
		oldest, first := "", true
		var oldestExp time.Time
		for k, exp := range s.tokens {
			if first || exp.Before(oldestExp) {
				oldest, oldestExp, first = k, exp, false
			}
		}
		delete(s.tokens, oldest)
	}
	s.tokens[tok] = now.Add(sendTokenTTL)
	return tok
}

// consume reports whether the token is valid and removes it, so only the
// first call with a token succeeds.
func (s *sendTokens) consume(tok string) bool {
	if tok == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.tokens[tok]
	if !ok {
		return false
	}
	delete(s.tokens, tok)
	return time.Now().Before(exp)
}

// SettingsTestEmail is the admin page that sends a test email through any MTA
// server. The content is either a saved template (rendered with the entered
// variables) or an HTML written on the page.
func (h *Handlers) SettingsTestEmail(w http.ResponseWriter, r *http.Request) {
	form := map[string]string{"Source": "template"}
	data := map[string]any{
		"Title":  "Test email",
		"Active": "test_email",
		"User":   h.getUserFromContext(r),
		"Form":   form,
	}
	h.fillTestEmailLists(data)
	// the page carries a one-time token: never serve it from the cache (Back)
	w.Header().Set("Cache-Control", "no-store")

	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, testEmailMaxRequest)
		if err := r.ParseForm(); err != nil {
			data["Error"] = "Invalid form data or the request is too large"
			data["SendToken"] = h.testEmailTokens.issue()
			h.render(w, r, "settings_test_email", data)
			return
		}
		for _, k := range []string{"server", "from", "to", "source", "template", "subject", "variables", "html", "text"} {
			form[strings.ToUpper(k[:1])+k[1:]] = r.FormValue(k)
		}
		if form["Source"] != "html" {
			form["Source"] = "template"
		}

		if !h.testEmailTokens.consume(r.FormValue("send_token")) {
			// the token is unknown or used (a refresh, a double click, an old
			// page): show the form again and send nothing
			data["Replayed"] = true
			data["SendToken"] = h.testEmailTokens.issue()
			h.render(w, r, "settings_test_email", data)
			return
		}

		sent, errMsg := h.sendTestEmailForm(r, form)
		if errMsg != "" {
			data["Error"] = errMsg
		} else {
			data["SentID"] = sent.ID
			data["SentServer"] = form["Server"]
		}
	}

	data["SendToken"] = h.testEmailTokens.issue()
	h.render(w, r, "settings_test_email", data)
}

// fillTestEmailLists adds the servers and templates to choose from
func (h *Handlers) fillTestEmailLists(data map[string]any) {
	data["Servers"] = h.getServersStatus()
	templates, err := h.templates.ListSummaries()
	if err != nil {
		h.logger.Error("list templates for test email", "error", err)
	}
	data["Templates"] = templates
}

// sendTestEmailForm validates the form, builds the message and sends it. The
// second result is a message for the admin when something is wrong.
func (h *Handlers) sendTestEmailForm(r *http.Request, f map[string]string) (*sendry.SendResponse, string) {
	f["From"] = strings.TrimSpace(f["From"])
	f["To"] = strings.TrimSpace(f["To"])
	f["Subject"] = strings.TrimSpace(f["Subject"])

	if f["Server"] == "" {
		return nil, "Server is required"
	}
	if msg := repository.ValidateEmail(f["From"]); msg != "" {
		return nil, "From: " + msg
	}
	if msg := repository.ValidateEmail(f["To"]); msg != "" {
		return nil, "To: " + msg
	}
	if len(f["Subject"]) > testEmailMaxSubject {
		return nil, "Subject is too long"
	}

	if len(f["Html"]) > testEmailMaxHTML || len(f["Text"]) > testEmailMaxText {
		return nil, "Body is too large"
	}

	req := &sendry.SendRequest{From: f["From"], To: []string{f["To"]}, Subject: f["Subject"]}
	templateID := ""

	if f["Source"] == "html" {
		if f["Subject"] == "" {
			return nil, "Subject is required"
		}
		if strings.TrimSpace(f["Html"]) == "" {
			return nil, "HTML body is required"
		}
		req.HTML = makeAbsoluteURLs(f["Html"], h.cfg.Server.PublicURL, h.cfg.Server.PublicUploadURL)
		req.Body = f["Text"]
	} else {
		if f["Template"] == "" {
			return nil, "Choose a template"
		}
		t, err := h.templates.GetByID(f["Template"])
		if err != nil || t == nil {
			return nil, "Template not found"
		}
		templateID = t.ID
		vars, err := parseTestVariables(f["Variables"])
		if err != nil {
			return nil, "Invalid JSON in variables: " + err.Error()
		}
		subject, html, text, err := h.renderTemplateEmail(t, vars)
		if err != nil {
			return nil, "Template render error: " + err.Error()
		}
		if f["Subject"] == "" {
			req.Subject = "[TEST] " + subject
			if len(req.Subject) > testEmailMaxSubject {
				return nil, "Template subject is too long"
			}
		}
		req.HTML = html
		req.Body = text
	}

	client, err := h.sendry.GetClient(f["Server"])
	if err != nil {
		return nil, "Server not found: " + f["Server"]
	}
	resp, err := h.sendTest(r, client, f["Server"], templateID, req)
	if err != nil {
		h.logger.Error("admin test email failed", "error", err, "server", f["Server"])
		return nil, "Send failed: " + err.Error()
	}
	return resp, ""
}

// parseTestVariables reads the JSON object of template variables; empty means none
func parseTestVariables(s string) (map[string]any, error) {
	vars := map[string]any{}
	s = strings.TrimSpace(s)
	if s == "" {
		return vars, nil
	}
	if len(s) > testEmailMaxVariables {
		return nil, errVariablesTooLarge
	}
	if err := json.Unmarshal([]byte(s), &vars); err != nil {
		return nil, err
	}
	return vars, nil
}

var errVariablesTooLarge = errors.New("variables are too large")

// SettingsTestEmailPreview renders the chosen template for the page: its
// subject and HTML with the given variables. Without variables it answers with
// auto-generated sample ones so the page can prefill the field.
func (h *Handlers) SettingsTestEmailPreview(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, testEmailMaxRequest)
	if err := r.ParseForm(); err != nil {
		h.json(w, http.StatusBadRequest, map[string]any{"error": "Invalid form data"})
		return
	}
	t, err := h.templates.GetByID(r.FormValue("template"))
	if err != nil || t == nil {
		h.json(w, http.StatusNotFound, map[string]any{"error": "Template not found"})
		return
	}
	out := map[string]any{"subject": t.Subject}
	varsText := strings.TrimSpace(r.FormValue("variables"))
	if varsText == "" {
		varsText = templateSampleJSON(t)
		out["variables"] = varsText
	}
	vars, err := parseTestVariables(varsText)
	if err != nil {
		out["error"] = "Invalid JSON in variables: " + err.Error()
		h.json(w, http.StatusOK, out)
		return
	}
	subject, html, _, err := h.renderTemplateEmail(t, vars)
	if err != nil {
		out["error"] = "Template render error: " + err.Error()
	} else {
		out["subject"] = subject
		out["html"] = html
	}
	h.json(w, http.StatusOK, out)
}
