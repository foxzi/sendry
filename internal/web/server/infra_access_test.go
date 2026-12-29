package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
)

// The Infrastructure section is for admins only: the menu does not show it to
// a user and every route of it answers 403, whatever the method.
func TestInfrastructureIsAdminOnly(t *testing.T) {
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(t.TempDir(), "test.db")
	cfg.Auth.SessionSecret = "0123456789abcdef0123456789abcdef"
	s, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	for _, role := range []string{"user", "admin"} {
		if _, err := s.db.Exec(`INSERT INTO users (id, email, name, role, password_hash) VALUES (?, ?, '', ?, 'x')`, role, role+"@example.com", role); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO sessions (id, user_id, expires_at) VALUES (?, ?, ?)`, "s-"+role, role, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	do := func(role, method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Accept", "text/html")
		r.AddCookie(&http.Cookie{Name: "session", Value: "s-" + role})
		w := httptest.NewRecorder()
		s.http.Handler.ServeHTTP(w, r)
		return w
	}

	// Every route of the section, taken from the source so that a new one
	// registered without the check is noticed.
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`"(GET|POST|PUT|DELETE) (/(?:servers|queue|domains|dkim|delivery-rules|monitoring|nav-stats)(?:/[^"]*)?)"`).FindAllStringSubmatch(string(src), -1)
	if len(routes) < 40 {
		t.Fatalf("found only %d routes", len(routes))
	}
	param := regexp.MustCompile(`\{[^}]+\}`)
	for _, m := range routes {
		if w := do("user", m[1], param.ReplaceAllString(m[2], "x")); w.Code != http.StatusForbidden {
			t.Errorf("user %s %s: %d", m[1], m[2], w.Code)
		}
	}

	infra := []string{`href="/servers`, `href="/queue"`, `href="/domains"`, `href="/dkim"`, `href="/monitoring"`, `/nav-stats`}
	for _, path := range []string{"/", "/campaigns", "/templates", "/recipients", "/sends"} {
		w := do("user", "GET", path)
		if w.Code != http.StatusOK {
			t.Errorf("user %s: %d", path, w.Code)
		}
		for _, link := range infra {
			if strings.Contains(w.Body.String(), link) {
				t.Errorf("user %s shows %s", path, link)
			}
		}
	}

	home := do("admin", "GET", "/").Body.String()
	for _, link := range infra {
		if !strings.Contains(home, link) {
			t.Errorf("admin menu has no %s", link)
		}
	}
	for _, path := range []string{"/servers", "/queue", "/domains", "/dkim", "/monitoring", "/nav-stats"} {
		if w := do("admin", "GET", path); w.Code != http.StatusOK {
			t.Errorf("admin %s: %d", path, w.Code)
		}
	}
}
