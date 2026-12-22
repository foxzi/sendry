package handlers

import (
	"context"
	"encoding/json"
	"io"
	"sync"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/sendry"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func postTestEmail(h *Handlers, form url.Values) *httptest.ResponseRecorder {
	if _, ok := form["send_token"]; !ok {
		cp := url.Values{}
		for k, v := range form {
			cp[k] = v
		}
		cp.Set("send_token", h.testEmailTokens.issue())
		form = cp
	}
	w := httptest.NewRecorder()
	h.SettingsTestEmail(w, mcpRequest(http.MethodPost, "/settings/test-email", form, "a1", "admin"))
	return w
}

func addTestEmailTemplates(t *testing.T, h *Handlers) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO templates (id, name, description, subject, html, text, variables, folder) VALUES ('tok', 'Welcome', '', 'Hi {{Name}}', '<p>Hello {{Name}}</p>', '', '[]', 'Onboarding')`,
		`INSERT INTO templates (id, name, description, subject, html, text, variables, folder) VALUES ('tbad', 'Broken', '', 's', '<p>{{.X | nosuchfunc}}</p>', '', '[]', '')`,
	} {
		if _, err := h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSettingsTestEmail_PageHasChoiceOfSource(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	w := httptest.NewRecorder()
	h.SettingsTestEmail(w, mcpRequest(http.MethodGet, "/settings/test-email", nil, "a1", "admin"))
	body := w.Body.String()
	for _, want := range []string{`name="source" value="template" checked`, `name="source" value="html"`, `<option value="tok">Onboarding / Welcome</option>`, `name="variables"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page has no %q", want)
		}
	}
}

func TestSettingsTestEmail_ValidationKeepsForm(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)

	base := func() url.Values {
		return url.Values{"server": {"mx1"}, "from": {"a@example.com"}, "to": {"b@example.org"}, "source": {"template"}, "template": {"tok"}, "variables": {`{"Name":"Ann"}`}}
	}
	cases := []struct {
		name   string
		mutate func(url.Values)
		want   string
	}{
		{"no server", func(v url.Values) { v.Set("server", "") }, "Server is required"},
		{"bad to", func(v url.Values) { v.Set("to", "nope") }, "To: invalid email address"},
		{"bad from", func(v url.Values) { v.Set("from", "Name <a@example.com>") }, "From: "},
		{"no template", func(v url.Values) { v.Set("template", "") }, "Choose a template"},
		{"unknown template", func(v url.Values) { v.Set("template", "zzz") }, "Template not found"},
		{"bad json", func(v url.Values) { v.Set("variables", "{oops") }, "Invalid JSON in variables"},
		{"render error", func(v url.Values) { v.Set("template", "tbad") }, "Template render error"},
		{"html no subject", func(v url.Values) { v.Set("source", "html"); v.Set("html", "<p>x</p>") }, "Subject is required"},
		{"html no body", func(v url.Values) { v.Set("source", "html"); v.Set("subject", "s") }, "HTML body is required"},
		{"html too big", func(v url.Values) {
			v.Set("source", "html")
			v.Set("subject", "s")
			v.Set("html", strings.Repeat("a", testEmailMaxHTML+1))
		}, "Body is too large"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := base()
			c.mutate(v)
			w := postTestEmail(h, v)
			body := w.Body.String()
			if !strings.Contains(body, c.want) {
				t.Fatalf("no %q in page", c.want)
			}
			if strings.Contains(body, "Queued on") {
				t.Error("success shown")
			}
			// entered values survive the error
			if v.Get("source") == "template" && !strings.Contains(body, `value="b@example.org"`) && v.Get("to") == "b@example.org" {
				t.Error("To is not kept")
			}
			if !strings.Contains(body, `value="a@example.com"`) && v.Get("from") == "a@example.com" {
				t.Error("From is not kept")
			}
		})
	}
}

func TestSettingsTestEmail_KeepsHTMLSource(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	w := postTestEmail(h, url.Values{"server": {"mx1"}, "from": {"a@example.com"}, "to": {"b@example.org"}, "source": {"html"}, "subject": {"Hi"}, "html": {"<b>keep me</b>"}})
	body := w.Body.String()
	if !strings.Contains(body, `name="source" value="html" checked`) || !strings.Contains(body, "&lt;b&gt;keep me&lt;/b&gt;") {
		t.Error("own HTML form is not kept")
	}
}

func TestSettingsTestEmailPreview(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	call := func(form url.Values) (int, map[string]any) {
		w := httptest.NewRecorder()
		h.SettingsTestEmailPreview(w, mcpRequest(http.MethodPost, "/settings/test-email/preview", form, "a1", "admin"))
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	code, out := call(url.Values{"template": {"tok"}})
	if code != 200 || !strings.Contains(out["variables"].(string), `"Name"`) || out["html"] == nil {
		t.Fatalf("auto sample: %d %v", code, out)
	}

	_, out = call(url.Values{"template": {"tok"}, "variables": {`{"Name":"Zed"}`}})
	if out["subject"] != "Hi Zed" || !strings.Contains(out["html"].(string), "Hello Zed") || out["variables"] != nil {
		t.Errorf("explicit variables: %v", out)
	}

	_, out = call(url.Values{"template": {"tok"}, "variables": {"{x"}})
	if out["error"] == nil {
		t.Error("invalid JSON is not reported")
	}
	_, out = call(url.Values{"template": {"tbad"}, "variables": {"{}"}})
	if out["error"] == nil {
		t.Error("render error is not reported")
	}
	if code, _ := call(url.Values{"template": {"zzz"}}); code != http.StatusNotFound {
		t.Errorf("unknown template: %d", code)
	}
}

// withFakeMTA points the handlers at a fake MTA and returns the messages it accepted
func withFakeMTA(t *testing.T, h *Handlers) func() []map[string]any {
	t.Helper()
	var mu sync.Mutex
	var got []map[string]any
	mta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"msg-42","status":"queued"}`))
	}))
	t.Cleanup(mta.Close)
	h.cfg.Sendry.Servers = []config.SendryServer{{Name: "mx1", BaseURL: mta.URL}}
	h.sendry = sendry.NewManager(h.cfg.Sendry.Servers)
	return func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), got...)
	}
}

func testEmailForm(extra url.Values) url.Values {
	v := url.Values{"server": {"mx1"}, "from": {"a@example.com"}, "to": {"b@example.org"}, "source": {"template"}, "template": {"tok"}, "variables": {`{"Name":"Ann"}`}}
	for k, vals := range extra {
		v[k] = vals
	}
	return v
}

func TestSettingsTestEmail_SendsTemplate(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	sent := withFakeMTA(t, h)

	w := postTestEmail(h, testEmailForm(url.Values{"text": {"own text"}}))
	body := w.Body.String()
	if !strings.Contains(body, "msg-42") || !strings.Contains(body, "Queued on") {
		t.Fatalf("no success message: %s", body)
	}
	msgs := sent()
	if len(msgs) != 1 {
		t.Fatalf("messages: %d", len(msgs))
	}
	if msgs[0]["subject"] != "[TEST] Hi Ann" || !strings.Contains(msgs[0]["html"].(string), "Hello Ann") {
		t.Errorf("message: %v", msgs[0])
	}
	var tplID, kind, status string
	if err := d.QueryRow(`SELECT template_id, kind, status FROM sends`).Scan(&tplID, &kind, &status); err != nil {
		t.Fatal(err)
	}
	if tplID != "tok" || kind != "test" || status != "queued" {
		t.Errorf("send record: %q %q %q", tplID, kind, status)
	}
	// everything entered survives a successful send
	for _, want := range []string{`<option value="tok" selected>`, `value="b@example.org"`, "own text", "&#34;Name&#34;: &#34;Ann&#34;", `<option value="mx1" selected>`} {
		if !strings.Contains(body, want) && !strings.Contains(body, strings.ReplaceAll(want, "&#34;Name&#34;: &#34;Ann&#34;", "&#34;Name&#34;:&#34;Ann&#34;")) {
			t.Errorf("not kept: %q", want)
		}
	}
}

func TestSettingsTestEmail_SubjectOverride(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	sent := withFakeMTA(t, h)

	body := postTestEmail(h, testEmailForm(url.Values{"subject": {"My own subject"}})).Body.String()
	msgs := sent()
	if len(msgs) != 1 || msgs[0]["subject"] != "My own subject" {
		t.Fatalf("messages: %v", msgs)
	}
	if !strings.Contains(body, `value="My own subject"`) {
		t.Error("subject is not kept")
	}
}

func TestSettingsTestEmail_SendsOwnHTML(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	sent := withFakeMTA(t, h)

	w := postTestEmail(h, url.Values{"server": {"mx1"}, "from": {"a@example.com"}, "to": {"b@example.org"}, "source": {"html"}, "subject": {"Hello"}, "html": {"<b>hi</b>"}, "text": {"hi"}})
	if !strings.Contains(w.Body.String(), "msg-42") {
		t.Fatalf("no success: %s", w.Body.String())
	}
	msgs := sent()
	if len(msgs) != 1 || msgs[0]["subject"] != "Hello" || msgs[0]["html"] != "<b>hi</b>" || msgs[0]["body"] != "hi" {
		t.Fatalf("message: %v", msgs)
	}
	var tplID string
	d.QueryRow(`SELECT COALESCE(template_id, '') FROM sends`).Scan(&tplID)
	if tplID != "" {
		t.Errorf("template id of own HTML: %q", tplID)
	}
}

func TestSettingsTestEmail_UnknownServerAndLimits(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	sent := withFakeMTA(t, h)

	for name, c := range map[string]struct {
		extra url.Values
		want  string
	}{
		"unknown server":  {url.Values{"server": {"nope"}}, "Server not found: nope"},
		"variables large": {url.Values{"variables": {"{\"a\":\"" + strings.Repeat("x", testEmailMaxVariables) + "\"}"}}, "variables are too large"},
		"subject long":    {url.Values{"subject": {strings.Repeat("s", testEmailMaxSubject+1)}}, "Subject is too long"},
		"text large":      {url.Values{"text": {strings.Repeat("t", testEmailMaxText+1)}}, "Body is too large"},
	} {
		t.Run(name, func(t *testing.T) {
			if body := postTestEmail(h, testEmailForm(c.extra)).Body.String(); !strings.Contains(body, c.want) {
				t.Errorf("no %q in page", c.want)
			}
		})
	}
	if n := len(sent()); n != 0 {
		t.Errorf("%d messages sent despite errors", n)
	}
}

func TestSettingsTestEmail_TextKeptOnError(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	body := postTestEmail(h, url.Values{"server": {"mx1"}, "from": {"a@example.com"}, "to": {"bad"}, "source": {"html"}, "subject": {"S"}, "html": {"<p>x</p>"}, "text": {"plain version"}}).Body.String()
	if !strings.Contains(body, "plain version") {
		t.Error("plain-text version is not kept")
	}
}

var sendTokenRe = regexp.MustCompile(`name="send_token" value="([0-9a-f]+)"`)

func pageToken(t *testing.T, body string) string {
	t.Helper()
	m := sendTokenRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no send_token in page")
	}
	return m[1]
}

const replayedMsg = "The form is out of date or was already submitted"

func TestSettingsTestEmail_RepeatedSubmitSendsOnce(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	sent := withFakeMTA(t, h)

	// the GET page carries a token
	w := httptest.NewRecorder()
	h.SettingsTestEmail(w, mcpRequest(http.MethodGet, "/settings/test-email", nil, "a1", "admin"))
	tok := pageToken(t, w.Body.String())

	form := testEmailForm(url.Values{"text": {"own text"}, "send_token": {tok}})
	body := postTestEmail(h, form).Body.String()
	if !strings.Contains(body, "Queued on") || strings.Contains(body, replayedMsg) || len(sent()) != 1 {
		t.Fatalf("first send failed, sent=%d", len(sent()))
	}
	tok2 := pageToken(t, body)
	if tok2 == tok {
		t.Fatal("token is not renewed after a send")
	}

	// browser refresh: the same POST again
	body = postTestEmail(h, form).Body.String()
	if len(sent()) != 1 {
		t.Fatalf("replay sent a second email: %d", len(sent()))
	}
	if !strings.Contains(body, replayedMsg) || strings.Contains(body, "Queued on") {
		t.Error("replay notice is not shown")
	}
	for _, want := range []string{`value="b@example.org"`, "own text", `<option value="tok" selected>`} {
		if !strings.Contains(body, want) {
			t.Errorf("form is not kept on replay: %q", want)
		}
	}
	tok3 := pageToken(t, body)

	// a deliberate next send with the renewed token works; the token of the
	// page rendered after the first send is a different, still unused one
	if tok2 == tok3 {
		t.Fatal("token is not renewed after a replay")
	}
	body = postTestEmail(h, testEmailForm(url.Values{"send_token": {tok3}})).Body.String()
	if !strings.Contains(body, "Queued on") || len(sent()) != 2 {
		t.Fatalf("next send failed, sent=%d", len(sent()))
	}
	// tok2 (from the page after the first send) was never used and still works
	body = postTestEmail(h, testEmailForm(url.Values{"send_token": {tok2}})).Body.String()
	if !strings.Contains(body, "Queued on") || len(sent()) != 3 {
		t.Fatalf("unused token rejected, sent=%d", len(sent()))
	}
}

func TestSettingsTestEmail_ConcurrentSameTokenSendsOnce(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	sent := withFakeMTA(t, h)
	tok := h.testEmailTokens.issue()

	const n = 20
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			postTestEmail(h, testEmailForm(url.Values{"send_token": {tok}}))
		}()
	}
	close(start)
	wg.Wait()
	if got := len(sent()); got != 1 {
		t.Fatalf("%d emails sent for one token, want 1", got)
	}
}

func TestSettingsTestEmail_CancelledRequestStillSends(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	sent := withFakeMTA(t, h)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the browser already dropped the connection
	form := testEmailForm(url.Values{"send_token": {h.testEmailTokens.issue()}})
	req := mcpRequest(http.MethodPost, "/settings/test-email", form, "a1", "admin").WithContext(ctx)
	h.SettingsTestEmail(httptest.NewRecorder(), req)
	if got := len(sent()); got != 1 {
		t.Fatalf("%d emails sent with a cancelled request context, want 1", got)
	}
}

func TestSettingsTestEmail_NoStoreAndTokenOnBadForm(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	w := httptest.NewRecorder()
	h.SettingsTestEmail(w, mcpRequest(http.MethodGet, "/settings/test-email", nil, "a1", "admin"))
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("page is cacheable")
	}
	// an oversized body fails ParseForm: the page still gets a token
	big := url.Values{"html": {strings.Repeat("a", testEmailMaxRequest+10)}}
	w = postTestEmail(h, big)
	body := w.Body.String()
	if !strings.Contains(body, "Invalid form data") {
		t.Fatal("no parse error shown")
	}
	pageToken(t, body)
}

func TestSettingsTestEmail_MissingOrUnknownTokenDoesNotSend(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	sent := withFakeMTA(t, h)

	for name, form := range map[string]url.Values{
		"missing": testEmailForm(nil),
		"unknown": testEmailForm(url.Values{"send_token": {"deadbeef"}}),
	} {
		w := httptest.NewRecorder()
		h.SettingsTestEmail(w, mcpRequest(http.MethodPost, "/settings/test-email", form, "a1", "admin"))
		body := w.Body.String()
		if !strings.Contains(body, replayedMsg) || strings.Contains(body, "Queued on") {
			t.Errorf("%s: no notice", name)
		}
		if !strings.Contains(body, `value="b@example.org"`) {
			t.Errorf("%s: form is not kept", name)
		}
		pageToken(t, body)
	}
	if n := len(sent()); n != 0 {
		t.Fatalf("%d messages sent without a valid token", n)
	}
}

func TestSettingsTestEmail_ValidationErrorKeepsResend(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	addTestEmailTemplates(t, h)
	sent := withFakeMTA(t, h)

	body := postTestEmail(h, testEmailForm(url.Values{"to": {"nope"}})).Body.String()
	if !strings.Contains(body, "To: ") || len(sent()) != 0 {
		t.Fatal("validation error expected")
	}
	// fixed form with the token from the error page
	body = postTestEmail(h, testEmailForm(url.Values{"send_token": {pageToken(t, body)}})).Body.String()
	if !strings.Contains(body, "Queued on") || len(sent()) != 1 {
		t.Fatalf("resend after fixing failed, sent=%d", len(sent()))
	}
}

func TestSendTokens_ExpiryAndBound(t *testing.T) {
	var s sendTokens
	tok := s.issue()
	s.mu.Lock()
	s.tokens[tok] = time.Now().Add(-time.Minute)
	s.mu.Unlock()
	if s.consume(tok) {
		t.Error("expired token accepted")
	}
	// issue purges expired entries
	s.mu.Lock()
	_, stale := s.tokens[tok]
	s.mu.Unlock()
	if stale {
		fresh := s.issue()
		s.mu.Lock()
		_, still := s.tokens[tok]
		s.mu.Unlock()
		if still {
			t.Error("expired token not purged by issue")
		}
		_ = fresh
	}
	var first string
	for i := 0; i < sendTokenMax+50; i++ {
		tk := s.issue()
		if i == 0 {
			first = tk
		}
		if i == sendTokenMax+49 {
			defer func() {
				if !s.consume(tk) {
					t.Error("newest token was evicted")
				}
			}()
		}
	}
	s.mu.Lock()
	n := len(s.tokens)
	s.mu.Unlock()
	if n > sendTokenMax {
		t.Errorf("store grew to %d", n)
	}
	if s.consume(first) {
		t.Error("oldest token survived eviction")
	}
}
