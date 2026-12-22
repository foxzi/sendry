package handlers

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/middleware"
)

func reviewReq(method, path string, form url.Values) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", "l1")
	return req.WithContext(middleware.WithUser(context.Background(), "u1", "person@example.org", "user"))
}

func TestRecipientListReview(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	view := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.RecipientListView(rec, reviewReq(http.MethodGet, "/recipients/l1", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("view: %d", rec.Code)
		}
		return rec.Body.String()
	}
	review := func(token string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.RecipientListReview(rec, reviewReq(http.MethodPost, "/recipients/l1/review", url.Values{"token": {token}}))
		return rec
	}
	tokenOf := func(body string) string {
		t.Helper()
		const k = `name="token" value="`
		i := strings.Index(body, k)
		if i < 0 {
			t.Fatal("the form has no token")
		}
		rest := body[i+len(k):]
		return rest[:strings.Index(rest, `"`)]
	}
	const form = `action="/recipients/l1/review"`
	if strings.Contains(view(), form) {
		t.Error("the warning is shown for a list nobody changed through MCP")
	}

	if _, err := d.Exec(`UPDATE recipient_lists SET mcp_changed_at = ? WHERE id = 'l1'`, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	body := view()
	for _, want := range []string{form, `data-i18n="cmp.list_review_btn"`, "changed through MCP (AI assistant)", "Mark as reviewed"} {
		if !strings.Contains(body, want) {
			t.Errorf("warning: page lacks %q", want)
		}
	}
	opened := tokenOf(body)

	// MCP adds rows after the page was opened: the review is refused
	if _, err := d.Exec(`UPDATE recipient_lists SET mcp_changed_at = ? WHERE id = 'l1'`, time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := review(opened)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/recipients/l1?review=stale" {
		t.Fatalf("stale review: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM recipient_lists WHERE id = 'l1' AND reviewed_at IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Fatal("a stale review was recorded")
	}
	d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'review'`).Scan(&n)
	if n != 0 {
		t.Fatal("a refused review was journaled")
	}
	stale := httptest.NewRecorder()
	req := reviewReq(http.MethodGet, "/recipients/l1?review=stale", nil)
	h.RecipientListView(stale, req)
	if !strings.Contains(stale.Body.String(), "cmp.list_review_stale") {
		t.Error("the stale notice is not shown")
	}

	// reviewed with the token of the current page
	rec = review(tokenOf(view()))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/recipients/l1" {
		t.Fatalf("review: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	var by string
	var at *string
	if err := d.QueryRow(`SELECT reviewed_by, reviewed_at FROM recipient_lists WHERE id = 'l1'`).Scan(&by, &at); err != nil || by != "person@example.org" || at == nil {
		t.Errorf("fields: %q %v %v", by, at, err)
	}
	var action, details, email string
	if err := d.QueryRow(`SELECT action, details, user_email FROM audit_log WHERE action = 'review'`).Scan(&action, &details, &email); err != nil {
		t.Fatalf("audit entry: %v", err)
	}
	if strings.Contains(details, "mcp") || !strings.Contains(details, "panel") || email != "person@example.org" {
		t.Errorf("audit: %s %s", details, email)
	}

	body = view()
	if strings.Contains(body, form) || !strings.Contains(body, "person@example.org") {
		t.Error("after the review the warning stays or the reviewer is not shown")
	}

	rec = httptest.NewRecorder()
	req = reviewReq(http.MethodPost, "/recipients/zz/review", url.Values{"token": {"0"}})
	req.SetPathValue("id", "zz")
	h.RecipientListReview(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown list: %d", rec.Code)
	}
}

func TestRecipientAddAndImportCheckAddress(t *testing.T) {
	h, d := newCampaignTestHandlers(t, "")
	for _, bad := range []string{"ivan", "ivan@mail", "Ivan <ivan@mail.ru>"} {
		rec := httptest.NewRecorder()
		h.RecipientAdd(rec, reviewReq(http.MethodPost, "/recipients/l1/add", url.Values{"email": {bad}}))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("add %q: %d", bad, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.RecipientAdd(rec, reviewReq(http.MethodPost, "/recipients/l1/add", url.Values{"email": {"ivan"}}))
	if m := rec.Body.String(); strings.Contains(m, "nvalid email address: invalid") || !strings.Contains(m, "Cannot add") {
		t.Errorf("message: %s", m)
	}
	rec = httptest.NewRecorder()
	h.RecipientAdd(rec, reviewReq(http.MethodPost, "/recipients/l1/add", url.Values{"email": {"new@example.org"}}))
	if rec.Code != http.StatusSeeOther {
		t.Errorf("add good: %d", rec.Code)
	}

	var sb strings.Builder
	sb.WriteString("email\nivan\nfine@example.org\n")
	for i := 0; i < 120; i++ {
		sb.WriteString("bad" + strings.Repeat("x", i%5) + "\n")
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "a.csv")
	fw.Write([]byte(sb.String()))
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/recipients/l1/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.SetPathValue("id", "l1")
	rec = httptest.NewRecorder()
	h.RecipientImport(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "line 2 (ivan)") || !strings.Contains(body, "invalid email address") || !strings.Contains(body, `data-i18n="cmp.import_errors_more"`) {
		t.Fatalf("import page: %d %s", rec.Code, body)
	}
	if n := strings.Count(body, "invalid email address"); n != 100 {
		t.Errorf("%d error lines shown, want 100", n)
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM recipients WHERE list_id = 'l1' AND email IN ('ivan', 'fine@example.org')`).Scan(&n)
	if n != 1 {
		t.Errorf("saved %d of the two rows, want only the good one", n)
	}
}

// Changes with an API key do not mark a list (decision: API keys are
// admin-issued integrations, not the MCP assistant).
func TestAPIChangeDoesNotBlockPilot(t *testing.T) {
	srv, d, key := newAPIListsServer(t)
	if rec := apiDo(srv, key, "POST", "/api/v1/lists/l1/recipients", `{"recipients":[{"email":"api@example.org"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("api add: %d %s", rec.Code, rec.Body.String())
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM recipient_lists WHERE id = 'l1' AND mcp_changed_at IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Error("an API change marked the list as changed through MCP")
	}
}

// The review route sits behind SameOrigin like every panel POST.
func TestReviewRouteRejectsCrossSite(t *testing.T) {
	h, _ := newCampaignTestHandlers(t, "")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /recipients/{id}/review", h.RecipientListReview)
	srv := middleware.SameOrigin(mux)
	req := reviewReq(http.MethodPost, "/recipients/l1/review", url.Values{"token": {"0"}})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site: %d", rec.Code)
	}
}
