package sendry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
)

func TestManager_ServerInfoCachedAndMarked(t *testing.T) {
	var infoCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			json.NewEncoder(w).Encode(HealthResponse{Status: "ok"})
		case "/api/v1/server":
			infoCalls.Add(1)
			json.NewEncoder(w).Encode(ServerInfoResponse{Hostname: "mx1.example.com", IPv4: "203.0.113.10", IPv6: "fd00::5"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := NewManager([]config.SendryServer{{Name: "mx1", BaseURL: srv.URL, APIKey: "k"}})
	for i := 0; i < 2; i++ {
		st, err := m.GetServerStatus(context.Background(), "mx1")
		if err != nil {
			t.Fatal(err)
		}
		if st.Hostname != "mx1.example.com" || len(st.Addresses) != 2 {
			t.Fatalf("status = %+v", st)
		}
		if !st.Addresses[0].Public || st.Addresses[1].Public {
			t.Errorf("addresses = %+v, want the IPv4 public and fd00::5 private", st.Addresses)
		}
	}
	if n := infoCalls.Load(); n != 1 {
		t.Errorf("GET /api/v1/server called %d times, want 1 (cached)", n)
	}
}

func TestManager_ServerInfoMissingEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			json.NewEncoder(w).Encode(HealthResponse{Status: "ok"})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	m := NewManager([]config.SendryServer{{Name: "old", BaseURL: srv.URL}})
	st := m.GetAllStatus(context.Background())[0]
	if !st.Online || st.Hostname != "" || st.Addresses != nil {
		t.Errorf("status = %+v, want online without addresses", st)
	}
}

func TestManager_OutgoingIPs(t *testing.T) {
	serve := func(body string, calls *int) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*calls++
			if body == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	var pub, nat, old int
	m := NewManager([]config.SendryServer{
		{Name: "pub", BaseURL: serve(`{"ipv4":"203.0.113.10","ipv6":"fd00::5"}`, &pub).URL},
		{Name: "nat", BaseURL: serve(`{"ipv4":"10.0.0.1"}`, &nat).URL},
		{Name: "old", BaseURL: serve("", &old).URL},
	})
	for range 2 {
		ips, unknown := m.OutgoingIPs(context.Background())
		if len(ips) != 1 || ips[0] != "203.0.113.10" {
			t.Errorf("ips = %v", ips)
		}
		if len(unknown) != 2 || unknown[0] != "nat" || unknown[1] != "old" {
			t.Errorf("unknown = %v", unknown)
		}
	}
	if pub != 1 || nat != 1 || old != 1 {
		t.Errorf("calls = %d %d %d, want one each: answers and failures are cached", pub, nat, old)
	}
}
