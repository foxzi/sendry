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
