package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// The upload link of MCP goes through all the middleware of the panel and the
// image is served afterwards.
func TestMCPUploadLinkThroughThePanel(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{}
	cfg.Database.Path = filepath.Join(dir, "test.db")
	cfg.Server.UploadPath = filepath.Join(dir, "uploads")
	cfg.Auth.SessionSecret = "0123456789abcdef0123456789abcdef"
	s, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	if _, err := s.db.Exec(`INSERT INTO users (id, email, name, role, password_hash) VALUES ('u1', 'u1@example.com', '', 'user', 'x')`); err != nil {
		t.Fatal(err)
	}
	tok, err := repository.NewMCPTokenRepository(s.db.DB).Create(repository.MCPTokenCreateOptions{UserID: "u1", Name: "t", Permissions: []string{models.MCPPermTemplates}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.http.Handler)
	defer srv.Close()
	do := func(method, url string, body []byte, header map[string]string) []byte {
		t.Helper()
		req, _ := http.NewRequest(method, url, bytes.NewReader(body))
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, url, resp.StatusCode, b)
		}
		return b
	}

	var rpc struct {
		Result struct {
			StructuredContent struct{ URL string }
		}
	}
	raw := do("POST", srv.URL+"/mcp", []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_upload_link","arguments":{"name":"a.png"}}}`),
		map[string]string{"Authorization": "Bearer " + tok.Token, "Content-Type": "application/json", "Accept": "application/json, text/event-stream"})
	if err := json.Unmarshal(raw, &rpc); err != nil || rpc.Result.StructuredContent.URL == "" {
		t.Fatalf("no link: %s %v", raw, err)
	}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	var out struct{ URL string }
	if err := json.Unmarshal(do("PUT", rpc.Result.StructuredContent.URL, img.Bytes(), nil), &out); err != nil {
		t.Fatal(err)
	}
	if got := do("GET", srv.URL+out.URL, nil, nil); !bytes.Equal(got, img.Bytes()) {
		t.Error("the served image differs")
	}
}
