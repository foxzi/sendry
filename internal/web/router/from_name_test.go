package router

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"path/filepath"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// The sender name of an API request must reach the MTA, for plain and template mail.
func TestSendFromName(t *testing.T) {
	var got sendry.SendRequest
	mta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = sendry.SendRequest{}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode MTA request: %v", err)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"m1","status":"pending"}`))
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
	domains := repository.NewDomainRepository(d.DB)
	templates := repository.NewTemplateRepository(d.DB)
	domain := &models.Domain{Domain: "example.com", Mode: "production"}
	if err := domains.Create(domain); err != nil {
		t.Fatal(err)
	}
	if err := domains.CreateDeployment(domain.ID, "mx1", "deployed", "", ""); err != nil {
		t.Fatal(err)
	}
	tmpl := &models.Template{Name: "order", Subject: "Order", HTML: "<p>Hi</p>"}
	if err := templates.Create(tmpl, "test"); err != nil {
		t.Fatal(err)
	}
	r := NewEmailRouter(RouterConfig{
		Domains:   domains,
		Templates: templates,
		Sends:     repository.NewSendRepository(d.DB),
		Settings:  repository.NewSettingsRepository(d.DB),
		Sendry:    sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: mta.URL}}),
		Logger:    slog.New(slog.DiscardHandler),
	})

	content := map[string]string{
		"plain":    `"subject":"s","body":"b"`,
		"template": `"template_id":"` + tmpl.ID + `"`,
	}
	tests := []struct{ name, sender, wantName string }{
		{"cyrillic", `"from":"shop@example.com","from_name":"Магазин семена"`, "Магазин семена"},
		{"special characters", `"from":"shop@example.com","from_name":"Shop, \"Best\" <Inc>"`, `Shop, "Best" <Inc>`},
		{"line breaks", `"from":"shop@example.com","from_name":"Shop\r\n"`, "Shop"},
		{"empty", `"from":"shop@example.com","from_name":""`, ""},
	}
	for kind, body := range content {
		for _, tt := range tests {
			t.Run(kind+"/"+tt.name, func(t *testing.T) {
				var req APISendRequest
				if err := json.Unmarshal([]byte(`{`+tt.sender+`,"to":["a@example.org"],`+body+`}`), &req); err != nil {
					t.Fatal(err)
				}
				if _, err := r.Send(context.Background(), &req, nil, ""); err != nil {
					t.Fatal(err)
				}
				addr, err := mail.ParseAddress(got.From)
				if err != nil {
					t.Fatalf("MTA cannot parse from %q: %v", got.From, err)
				}
				if addr.Name != tt.wantName || addr.Address != "shop@example.com" {
					t.Errorf("from = %q, want name %q", got.From, tt.wantName)
				}
			})
		}
	}

	_, err = r.Send(context.Background(), &APISendRequest{
		From: "bad address@example.com", FromName: "Shop", To: []string{"a@example.org"}, Subject: "s",
	}, nil, "")
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("invalid from: err = %v, want ErrInvalidRequest", err)
	}
}
