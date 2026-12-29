package worker

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

func TestRetryThroughAnotherServer(t *testing.T) {
	const spam = "550 spam message rejected"
	results := map[string]string{} // server: its delivery error, "" delivers, "down" takes no mail
	var took []string
	var mu sync.Mutex // an aborted request does not wait for its handler
	var servers []config.SendryServer
	for _, name := range []string{"mx1", "mx2", "mx3"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			result := results[name]
			if r.Method == http.MethodPost {
				if result == "down" {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				var req sendry.SendRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.HTML != "<b>&hi</b>" {
					t.Errorf("message %+v, %v", req, err)
				}
				took = append(took, name)
				if result == "lost" { // takes the email, the answer does not arrive
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"id":"at-` + name + `","status":"pending"}`))
				return
			}
			if !strings.HasSuffix(r.URL.Path, "/at-"+name) {
				t.Errorf("%s is asked for %s", name, r.URL.Path)
			}
			status := "failed"
			if result == "" {
				status = "delivered"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": status, "last_error": result})
		}))
		defer srv.Close()
		servers = append(servers, config.SendryServer{Name: name, BaseURL: srv.URL})
	}

	for _, tt := range []struct {
		name     string
		rule     models.DeliveryRule
		mode     string
		noKept   bool
		results  map[string]string
		took     []string
		status   string
		server   string
		attempts int
	}{
		{name: "delivered by the next one", rule: models.DeliveryRule{RetryOn: []string{"spam"}},
			results: map[string]string{"mx1": spam}, took: []string{"mx2"}, status: "sent", server: "mx2", attempts: 1},
		{name: "chosen server", rule: models.DeliveryRule{RetryOn: []string{"spam"}, Servers: []string{"mx3"}},
			results: map[string]string{"mx1": spam}, took: []string{"mx3"}, status: "sent", server: "mx3", attempts: 1},
		{name: "every server once", rule: models.DeliveryRule{RetryOn: []string{"spam"}},
			results: map[string]string{"mx1": spam, "mx2": spam, "mx3": spam}, took: []string{"mx2", "mx3"}, status: "failed", server: "mx3", attempts: 2},
		{name: "the next one is down", rule: models.DeliveryRule{RetryOn: []string{"spam"}},
			results: map[string]string{"mx1": spam, "mx2": "down"}, took: []string{"mx3"}, status: "sent", server: "mx3", attempts: 2},
		{name: "all others are down", rule: models.DeliveryRule{RetryOn: []string{"spam"}},
			results: map[string]string{"mx1": spam, "mx2": "down", "mx3": "down"}, status: "failed", server: "mx3", attempts: 2},
		{name: "the answer of the next one is lost", rule: models.DeliveryRule{RetryOn: []string{"spam"}},
			results: map[string]string{"mx1": spam, "mx2": "lost"}, took: []string{"mx2"}, status: "failed", server: "mx2", attempts: 1},
		{name: "another error", rule: models.DeliveryRule{RetryOn: []string{"blocked"}},
			results: map[string]string{"mx1": spam}, status: "failed", server: "mx1"},
		{name: "another sender", rule: models.DeliveryRule{FromDomain: "other.example", RetryOn: []string{"spam"}},
			results: map[string]string{"mx1": spam}, status: "failed", server: "mx1"},
		{name: "copies to other addresses", rule: models.DeliveryRule{RetryOn: []string{"spam"}}, mode: "bcc",
			results: map[string]string{"mx1": spam}, status: "failed", server: "mx1"},
		{name: "message not kept", rule: models.DeliveryRule{RetryOn: []string{"spam"}}, noKept: true,
			results: map[string]string{"mx1": spam}, status: "failed", server: "mx1"},
		{name: "delivered at once", rule: models.DeliveryRule{RetryOn: []string{"spam"}}, status: "sent", server: "mx1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mu.Lock()
			clear(results)
			for k, v := range tt.results {
				results[k] = v
			}
			took = nil
			mu.Unlock()
			d, err := db.New(filepath.Join(t.TempDir(), "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if err := d.Migrate(); err != nil {
				t.Fatal(err)
			}
			domains := repository.NewDomainRepository(d.DB)
			domain := &models.Domain{Domain: "example.com", Mode: "production"}
			if tt.mode != "" {
				domain.Mode = tt.mode
			}
			if err := domains.Create(domain); err != nil {
				t.Fatal(err)
			}
			for _, s := range servers {
				if err := domains.CreateDeployment(domain.ID, s.Name, "deployed", "", ""); err != nil {
					t.Fatal(err)
				}
			}
			if err := repository.NewDeliveryRuleRepository(d.DB).Save(&tt.rule); err != nil {
				t.Fatal(err)
			}
			sends := repository.NewSendRepository(d.DB)
			send := &models.Send{FromAddress: "a@example.com", ToAddresses: `["b@mail.ru"]`, SenderDomain: "example.com",
				ServerName: "mx1", ServerMsgID: "at-mx1", Status: "queued"}
			if err := sends.Create(send); err != nil {
				t.Fatal(err)
			}
			if !tt.noKept {
				if err := sends.SaveMessage(send.ID, repository.ToJSON(sendry.SendRequest{From: "a@example.com", To: []string{"b@mail.ru"}, HTML: "<b>&hi</b>"})); err != nil {
					t.Fatal(err)
				}
			}

			cfg := &config.Config{}
			cfg.Sendry.Servers = servers
			w := New(cfg, d.DB, slog.New(slog.DiscardHandler), DefaultConfig())
			for range 5 { // more polls than servers: nothing is sent twice
				w.trackQueuedSends()
			}

			got, err := sends.GetByID(send.ID)
			if err != nil || got.Status != tt.status || got.ServerName != tt.server || (got.ErrorMessage == "") != (tt.status == "sent") {
				t.Errorf("send %+v, %v", got, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(took, tt.took) {
				t.Errorf("sent again through %v, want %v", took, tt.took)
			}
			attempts, err := sends.Attempts(send.ID)
			if err != nil || len(attempts) != tt.attempts || (tt.attempts > 0 && (attempts[0].ServerName != "mx1" || attempts[0].ErrorMessage != spam)) {
				t.Errorf("attempts %+v, %v", attempts, err)
			}
			if message, err := sends.Message(send.ID); err != nil || message != "" {
				t.Errorf("the message is left after the delivery is over: %q, %v", message, err)
			}
		})
	}
}

// A retry that did not begin is left for the next poll or start, one cut in
// the middle is closed and never sent again.
func TestRetryInterrupted(t *testing.T) {
	posts, stop := 0, func() {}
	mta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			stop()
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"m2","status":"pending"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"failed","last_error":"550 spam"}`))
	}))
	defer mta.Close()
	d, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	domains, sends := repository.NewDomainRepository(d.DB), repository.NewSendRepository(d.DB)
	domain := &models.Domain{Domain: "example.com", Mode: "production"}
	if err := domains.Create(domain); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	for _, name := range []string{"mx1", "mx2"} {
		cfg.Sendry.Servers = append(cfg.Sendry.Servers, config.SendryServer{Name: name, BaseURL: mta.URL})
		if err := domains.CreateDeployment(domain.ID, name, "deployed", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := repository.NewDeliveryRuleRepository(d.DB).Save(&models.DeliveryRule{RetryOn: []string{"spam"}}); err != nil {
		t.Fatal(err)
	}
	send := &models.Send{FromAddress: "a@example.com", ToAddresses: `["b@mail.ru"]`, SenderDomain: "example.com",
		ServerName: "mx1", ServerMsgID: "m1", Status: "queued"}
	if err := sends.Create(send); err != nil {
		t.Fatal(err)
	}
	if err := sends.SaveMessage(send.ID, repository.ToJSON(sendry.SendRequest{From: "a@example.com", To: []string{"b@mail.ru"}})); err != nil {
		t.Fatal(err)
	}
	w := New(cfg, d.DB, slog.New(slog.DiscardHandler), DefaultConfig())
	check := func(step, status string, kept bool, wantPosts int) {
		t.Helper()
		got, err := sends.GetByID(send.ID)
		if err != nil || got.Status != status {
			t.Errorf("%s: send %+v, %v, want %s", step, got, err, status)
		}
		if message, _ := sends.Message(send.ID); (message != "") != kept {
			t.Errorf("%s: kept message %q", step, message)
		}
		if posts != wantPosts {
			t.Errorf("%s: sent %d times, want %d", step, posts, wantPosts)
		}
	}

	// the database refuses the hand-over
	if _, err := d.Exec(`CREATE TRIGGER busy BEFORE INSERT ON send_attempts BEGIN SELECT RAISE(ABORT, 'busy'); END`); err != nil {
		t.Fatal(err)
	}
	w.trackQueuedSends()
	check("hand-over refused", "queued", true, 0)
	if _, err := d.Exec(`DROP TRIGGER busy`); err != nil {
		t.Fatal(err)
	}

	// the worker is stopping
	w.cancel()
	if retried, err := w.retryElsewhere(send.ID, "550 spam"); retried || err == nil {
		t.Errorf("stopping: %v, %v", retried, err)
	}
	check("stopping", "queued", true, 0)

	// the worker is stopped while the next server takes the email
	w = New(cfg, d.DB, slog.New(slog.DiscardHandler), DefaultConfig())
	stop = w.cancel
	w.trackQueuedSends()
	check("stopped during the send", "queued", true, 1)
	if got, _ := sends.GetByID(send.ID); got.ServerName != "mx2" || got.ServerMsgID != "m2" {
		t.Errorf("stopped during the send: %+v", got)
	}

	// the panel died right after the hand-over
	if moved, err := sends.HandOver(send.ID, models.SendAttempt{ServerName: "mx2", ServerMsgID: "m2", ErrorMessage: "550 spam"}, "mx1"); err != nil || !moved {
		t.Fatal(moved, err)
	}
	w = New(cfg, d.DB, slog.New(slog.DiscardHandler), DefaultConfig())
	w.trackQueuedSends()
	w.cleanUpRetries()
	check("died after the hand-over", "failed", false, 1)
}
