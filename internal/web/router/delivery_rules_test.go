package router

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

func TestSendFollowsDeliveryRules(t *testing.T) {
	down := map[string]bool{}
	var servers []config.SendryServer
	for _, name := range []string{"mx1", "mx2", "mx3"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if down[name] {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"id":"m","status":"pending"}`))
		}))
		defer srv.Close()
		servers = append(servers, config.SendryServer{Name: name, BaseURL: srv.URL})
	}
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
	if err := domains.Create(domain); err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		if err := domains.CreateDeployment(domain.ID, s.Name, "deployed", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	rules := repository.NewDeliveryRuleRepository(d.DB)
	if err := rules.Save(&models.DeliveryRule{Domains: []string{"icloud.com"}, Servers: []string{"mx2", "mx3"}}); err != nil {
		t.Fatal(err)
	}

	sends := repository.NewSendRepository(d.DB)
	if err := rules.Save(&models.DeliveryRule{FromDomain: "example.com", Domains: []string{"mail.ru"}, RetryOn: []string{"spam"}}); err != nil {
		t.Fatal(err)
	}

	for _, strategy := range []string{config.StrategyRoundRobin, config.StrategyWeighted, config.StrategyFirstHealthy} {
		clear(down)
		r := NewEmailRouter(RouterConfig{
			Domains: domains, Sends: repository.NewSendRepository(d.DB), Settings: repository.NewSettingsRepository(d.DB), Rules: rules,
			Sendry:    sendry.NewManager(servers),
			MultiSend: &config.MultiSendConfig{Strategy: strategy, Failover: config.FailoverConfig{Enabled: true, MaxRetries: 2}},
			Logger:    slog.New(slog.DiscardHandler),
		})
		send := func(to, prefer string) string {
			t.Helper()
			resp, err := r.Send(context.Background(), &APISendRequest{From: "a@example.com", To: []string{to}, Subject: "s", Body: "b", PreferServer: prefer}, nil, "")
			if err != nil {
				t.Fatalf("%s: %v", strategy, err)
			}
			if s, err := sends.GetByID(resp.ID); err != nil || s.ServerName != resp.ServerName {
				t.Errorf("%s: recorded server %+v, %v, want %s", strategy, s, err, resp.ServerName)
			}
			return resp.ServerName
		}
		// mixed with other mail, so that the rotations of both sets are mid-way
		for range 7 {
			send("a@gmail.com", "")
			if got := send("a@icloud.com", ""); got == "mx1" {
				t.Errorf("%s: iCloud mail went through mx1", strategy)
			}
		}
		if got := send("a@icloud.com", "mx1"); got != "mx1" {
			t.Errorf("%s: prefer_server is not followed: %s", strategy, got)
		}
		// only mail a rule may send again is kept
		for _, tt := range []struct {
			to   []string
			kept bool
		}{{[]string{"a@mail.ru"}, true}, {[]string{"a@gmail.com"}, false}, {[]string{"a@mail.ru", "b@mail.ru"}, false}} {
			resp, err := r.Send(context.Background(), &APISendRequest{From: "a@example.com", To: tt.to, Subject: "s", Body: "b"}, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if message, err := sends.Message(resp.ID); err != nil || (message != "") != tt.kept {
				t.Errorf("%s: to %v kept %q, %v", strategy, tt.to, message, err)
			}
		}
		down["mx2"] = true
		if got := send("a@icloud.com", ""); got != "mx3" {
			t.Errorf("%s: failover went to %s, not to the other preferred server", strategy, got)
		}
		down["mx3"] = true
		if got := send("a@icloud.com", ""); got != "mx1" {
			t.Errorf("%s: with the preferred servers down mail went to %s", strategy, got)
		}
	}
}
