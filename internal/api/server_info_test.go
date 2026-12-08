package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/foxzi/sendry/internal/config"
)

func TestServerInfoEndpoint(t *testing.T) {
	orig := outboundIP
	t.Cleanup(func() { outboundIP = orig })
	outboundIP = func(network, probe string) string {
		if network == "udp4" {
			return "203.0.113.10"
		}
		return "" // no IPv6 route
	}

	server, _ := setupTestServer("secret")
	server.fullConfig = &config.Config{Server: config.ServerConfig{Hostname: "mx1.example.com"}}

	req := httptest.NewRequest("GET", "/api/v1/server", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Status = %d, want %d", w.Code, http.StatusOK)
	}
	var resp map[string]any
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["hostname"] != "mx1.example.com" || resp["ipv4"] != "203.0.113.10" {
		t.Errorf("resp = %v", resp)
	}
	if _, ok := resp["ipv6"]; ok {
		t.Errorf("ipv6 should be omitted without a route, got %v", resp["ipv6"])
	}
}

func TestServerInfoRequiresAuth(t *testing.T) {
	server, _ := setupTestServer("secret")
	req := httptest.NewRequest("GET", "/api/v1/server", nil)
	w := httptest.NewRecorder()
	server.router.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("Status = %d, want %d", w.Code, http.StatusUnauthorized)
	}
}
