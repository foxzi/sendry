package mcp

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 30, 20))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// mediaSetup runs the MCP endpoint and the upload links as the panel mounts them.
func mediaSetup(t *testing.T) (*sql.DB, *Server, *httptest.Server, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "uploads")
	var s *Server
	d, _ := setupWith(t, func(m *Server) { s = m.WithUploadPath(dir) })
	mux := http.NewServeMux()
	mux.Handle(Path, s.Handler())
	mux.Handle(UploadPattern, s.UploadHandler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return d, s, srv, dir
}

func mediaCount(t *testing.T, d *sql.DB, dir string) int {
	t.Helper()
	_, n, err := repository.NewMediaRepository(d).List(models.MediaListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if files, _ := os.ReadDir(dir); len(files) != n {
		t.Errorf("%d files on disk, %d in the library", len(files), n)
	}
	return n
}

func TestUploadMediaFromAddress(t *testing.T) {
	d, s, srv, dir := mediaSetup(t)
	img := pngBytes(t)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a/banner.jpg":
			_, _ = w.Write(img)
		case "/page":
			_, _ = io.WriteString(w, "<html></html>")
		case "/x.svg":
			_, _ = io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg"/>`)
		case "/broken.png":
			_, _ = w.Write(img[:12])
		case "/big.png":
			_, _ = w.Write(append(bytes.Clone(img), make([]byte, maxImageBytes)...))
		default:
			http.NotFound(w, r)
		}
	}))
	defer web.Close()
	cs := connect(t, srv.URL+Path, issue(t, d, models.MCPPermTemplates).Token)

	// the real client does not go to the panel's own network
	for _, u := range []string{web.URL + "/a/banner.jpg", "http://localhost/x.png", "http://169.254.169.254/latest", "http://[::1]/x.png"} {
		if msg := callErr(t, cs, "upload_media", map[string]any{"url": u}); !strings.Contains(msg, "public web server") {
			t.Errorf("%s: %s", u, msg)
		}
	}
	s.fetch = web.Client()
	for u, want := range map[string]string{
		"file:///etc/passwd":          "http or https",
		"banner.png":                  "http or https",
		"http://user:pw@example.com/": "login",
		web.URL + "/none":             "404",
		web.URL + "/page":             "not a PNG",
		web.URL + "/x.svg":            "not a PNG",
		web.URL + "/broken.png":       "damaged",
		web.URL + "/big.png":          "10 MB",
	} {
		if msg := callErr(t, cs, "upload_media", map[string]any{"url": u}); !strings.Contains(msg, want) {
			t.Errorf("%s: %s", u, msg)
		}
	}
	if n := mediaCount(t, d, dir); n != 0 {
		t.Fatalf("a refused image was saved: %d", n)
	}

	var out imageOut
	decode(t, call(t, cs, "upload_media", map[string]any{"url": web.URL + "/a/banner.jpg?sig=secret"}), &out)
	if out.Name != "banner.png" || out.MimeType != "image/png" || out.Width != 30 || out.Height != 20 || !strings.HasPrefix(out.URL, "/uploads/") {
		t.Errorf("out: %+v", out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, strings.TrimPrefix(out.URL, "/uploads/"))); !bytes.Equal(got, img) {
		t.Error("the file differs")
	}
	if n := mediaCount(t, d, dir); n != 1 {
		t.Errorf("library: %d", n)
	}
	var details string
	if err := d.QueryRow(`SELECT details FROM audit_log WHERE entity_type = 'media' AND action = 'upload'`).Scan(&details); err != nil || strings.Contains(details, "secret") || !strings.Contains(details, "/a/banner.jpg") {
		t.Errorf("audit: %s %v", details, err)
	}
}

func TestPublicOnly(t *testing.T) {
	for addr, ok := range map[string]bool{
		"93.184.216.34:443": true, "93.184.216.34:80": true, "[2606:4700::1111]:443": true,
		"93.184.216.34:22": false, "127.0.0.1:80": false, "10.1.2.3:80": false, "172.17.0.1:80": false, "192.168.1.1:443": false,
		"169.254.169.254:80": false, "100.64.0.1:80": false, "0.0.0.0:80": false, "[::1]:80": false, "[::ffff:127.0.0.1]:80": false,
		"[fd00::1]:80": false, "[fe80::1%eth0]:80": false, "[64:ff9b::7f00:1]:80": false, "255.255.255.255:80": false, "junk": false,
	} {
		if err := publicOnly("tcp", addr, nil); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

func TestUploadLink(t *testing.T) {
	d, s, srv, dir := mediaSetup(t)
	tok := issue(t, d, models.MCPPermTemplates)
	cs := connect(t, srv.URL+Path, tok.Token)
	put := func(link string, body []byte) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPut, link, bytes.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	link := func() string {
		t.Helper()
		var out createUploadLinkOut
		decode(t, call(t, cs, "create_upload_link", map[string]any{"name": `C:\pics\Баннер.PNG`}), &out)
		if !strings.HasPrefix(out.URL, srv.URL+Path+"/upload/") || !strings.Contains(out.Command, out.URL) || strings.Contains(out.Command, tok.Token) {
			t.Fatalf("link: %+v", out)
		}
		return out.URL
	}

	l := link()
	if code, body := put(l, []byte("text")); code != 400 || !strings.Contains(body, "not a PNG") {
		t.Errorf("text: %d %s", code, body)
	}
	if code, _ := put(l, make([]byte, maxImageBytes+1)); code != 413 {
		t.Errorf("too large: %d", code)
	}
	code, body := put(l, pngBytes(t)) // the refused files did not use the link up
	var out imageOut
	if err := json.Unmarshal([]byte(body), &out); err != nil || code != 200 || out.Name != "Баннер.PNG" || out.Width != 30 {
		t.Errorf("upload: %d %s %v", code, body, err)
	}
	if code, _ := put(l, pngBytes(t)); code != 404 {
		t.Errorf("second use: %d", code)
	}
	if code, _ := put(srv.URL+Path+"/upload/zzz", pngBytes(t)); code != 404 {
		t.Errorf("unknown link: %d", code)
	}

	old := link()
	key := old[strings.LastIndex(old, "/")+1:]
	u := s.links.m[key]
	u.expires = time.Now().Add(-time.Second)
	s.links.m[key] = u
	if code, _ := put(old, pngBytes(t)); code != 404 {
		t.Errorf("expired link: %d", code)
	}

	l = link()
	if _, err := repository.NewMCPTokenRepository(d).RevokeAny(tok.MCPToken.ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := put(l, pngBytes(t)); code != 403 {
		t.Errorf("revoked token: %d", code)
	}
	if n := mediaCount(t, d, dir); n != 1 {
		t.Errorf("library: %d", n)
	}
}

func TestDeleteBlock(t *testing.T) {
	d, srv := setup(t)
	repo := repository.NewBlockRepository(d)
	b := &models.EmailBlock{Name: "Banner", Category: "promo", HTML: "<tr><td>Unique text</td></tr>"}
	if err := repo.Create(b); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermDeleteBlocks).Token)
	if msg := callErr(t, cs, "delete_block", map[string]any{"id": "zzz"}); !strings.Contains(msg, "not found") {
		t.Error(msg)
	}
	args := confirmed(t, cs, "delete_block", map[string]any{"id": b.ID}, "Banner", "promo", "copy of it: 0")
	// a change after the warning asks again
	changed := *b
	changed.HTML = "<tr><td>Unique text 2</td></tr>"
	if err := repo.Update(&changed); err != nil {
		t.Fatal(err)
	}
	args = confirmed(t, cs, "delete_block", args, "Banner")
	if err := repo.DeleteRead(b); err != repository.ErrBlockConflict {
		t.Errorf("stale delete: %v", err)
	}
	if got, _ := repo.GetByID(b.ID); got == nil {
		t.Fatal("deleted without the confirmation")
	}
	call(t, cs, "delete_block", args)
	if got, _ := repo.GetByID(b.ID); got != nil {
		t.Error("not deleted")
	}
	var details string
	if err := d.QueryRow(`SELECT details FROM audit_log WHERE entity_type = 'block' AND action = 'delete'`).Scan(&details); err != nil || !strings.Contains(details, "Unique text 2") {
		t.Errorf("audit: %s %v", details, err)
	}
	// the right to edit templates is not enough
	for _, name := range (&Server{}).ToolNames([]string{models.MCPPermRead, models.MCPPermTemplates, models.MCPPermDeleteTemplates}) {
		if name == "delete_block" {
			t.Error("delete_block without its right")
		}
	}
}
