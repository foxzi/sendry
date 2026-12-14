package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/sendry"
	"github.com/foxzi/sendry/internal/web/views"
)

// dnsblTestHandlers is a panel with one server "mx1" whose fake MTA
// reports ipv4 as its outgoing address; checks counts DNSBL requests.
func dnsblTestHandlers(t *testing.T, ipv4 string) (*Handlers, *atomic.Int32) {
	t.Helper()
	checks := &atomic.Int32{}
	mta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/health":
			json.NewEncoder(w).Encode(sendry.HealthResponse{Status: "ok"})
		case r.URL.Path == "/api/v1/server":
			json.NewEncoder(w).Encode(sendry.ServerInfoResponse{IPv4: ipv4})
		case strings.HasPrefix(r.URL.Path, "/api/v1/ip/check/"):
			checks.Add(1)
			json.NewEncoder(w).Encode(sendry.IPCheckResult{
				IP:      strings.TrimPrefix(r.URL.Path, "/api/v1/ip/check/"),
				Results: []sendry.DNSBLResult{{DNSBL: sendry.DNSBLInfo{Name: "Spamhaus ZEN", Zone: "zen.spamhaus.org"}, Listed: true}},
				Summary: sendry.IPCheckSummary{Listed: 1},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mta.Close)

	database, err := db.New(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	v, err := views.New()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Sendry.Servers = []config.SendryServer{{Name: "mx1", BaseURL: mta.URL}}
	return New(cfg, database, testLogger(), v, nil), checks
}

func serverPage(t *testing.T, h *Handlers) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/servers/mx1", nil)
	req.SetPathValue("name", "mx1")
	w := httptest.NewRecorder()
	h.ServerView(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func postDNSBLCheck(h *Handlers) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/servers/mx1/dnsbl", nil)
	req.SetPathValue("name", "mx1")
	w := httptest.NewRecorder()
	h.ServerDNSBLCheck(w, req)
	return w
}

func TestServerDNSBLCheckIsKept(t *testing.T) {
	h, checks := dnsblTestHandlers(t, "203.0.113.10")

	body := serverPage(t, h)
	if !strings.Contains(body, `action="/servers/mx1/dnsbl"`) {
		t.Error("no DNSBL check button for a public IPv4")
	}
	if strings.Contains(body, "zen.spamhaus.org") {
		t.Error("results shown before any check")
	}

	w := postDNSBLCheck(h)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/servers/mx1#dnsbl" {
		t.Fatalf("POST = %d to %q, want 303 to /servers/mx1#dnsbl", w.Code, w.Header().Get("Location"))
	}
	if n := checks.Load(); n != 1 {
		t.Fatalf("DNSBL checked %d times, want 1", n)
	}

	// The page shows the kept result with its time and does not check again
	body = serverPage(t, h)
	if checks.Load() != 1 {
		t.Error("opening the page ran the check again")
	}
	for _, want := range []string{"zen.spamhaus.org", `id="dnsbl"`, `data-i18n="infra.dnsbl_checked_at"`, `class="local-time"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page has no %s", want)
		}
	}
}

func TestServerDNSBLCheckPrivateIP(t *testing.T) {
	h, checks := dnsblTestHandlers(t, "10.0.0.5")
	if strings.Contains(serverPage(t, h), "/dnsbl") {
		t.Error("DNSBL check button shown for a private address")
	}
	if w := postDNSBLCheck(h); w.Code != http.StatusBadRequest {
		t.Errorf("POST for a private address = %d, want 400", w.Code)
	}
	if n := checks.Load(); n != 0 {
		t.Errorf("a private address was sent to DNSBL check %d times", n)
	}
}

func TestFormatUptime(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for raw, want := range map[string]string{
		"13.887522449s":  "less than a minute",
		"5m59.9s":        "5 min",
		"2h15m3s":        "2 h 15 min",
		"75h3m12.5s":     "3 d 3 h",
		"not-a-duration": "",
	} {
		if got := formatUptime(raw, now).Text; got != want {
			t.Errorf("formatUptime(%q) = %q, want %q", raw, got, want)
		}
	}
	if since := formatUptime("2h", now).Since; !since.Equal(now.Add(-2 * time.Hour)) {
		t.Errorf("Since = %v", since)
	}
}
