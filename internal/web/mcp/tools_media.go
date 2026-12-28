package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // sizes of the images
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
)

// Uploading images. An assistant cannot pass a file in a tool call: it would
// have to spell it out in base64. So the panel either downloads the image from
// a public address, or gives a one-time link the assistant's shell sends the
// file to.

const (
	// UploadPattern is where the one-time upload links are mounted. PUT, as
	// curl -T sends it: the panel reads the body of a POST as a form.
	UploadPattern = "PUT " + Path + "/upload/{key}"

	maxImageBytes  = 10 << 20 // as in the panel
	uploadLinkTTL  = 10 * time.Minute
	UploadsPerHour = 60 // images and links, per user
)

// imageTypes are the accepted images by detected type. The panel also takes
// SVG; here it is refused: mail programs do not show it.
var imageTypes = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}

type imageOut struct {
	mediaOut
	Width  int `json:"width,omitempty" jsonschema:"px, when known"`
	Height int `json:"height,omitempty" jsonschema:"px, when known"`
}

// saveImage checks the image and adds it to the media library.
func (s *Server) saveImage(ctx context.Context, auth *models.MCPAuth, name string, data []byte, details map[string]any) (imageOut, error) {
	if s.uploadDir == "" {
		return imageOut{}, errors.New("the upload folder is not set in the panel config")
	}
	mime := http.DetectContentType(data)
	ext, ok := imageTypes[mime]
	if !ok {
		return imageOut{}, errors.New("this is not a PNG, JPEG, GIF or WebP image (SVG is not accepted: mail programs do not show it)")
	}
	out := imageOut{}
	if mime != "image/webp" { // the standard library cannot read WebP
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return imageOut{}, errors.New("the image is damaged")
		}
		out.Width, out.Height = cfg.Width, cfg.Height
	}

	if err := os.MkdirAll(s.uploadDir, 0755); err != nil {
		return imageOut{}, s.internal("create upload dir", err)
	}
	m := &models.MediaFile{Name: uuid.New().String() + ext, OrigName: imageName(name, ext), MimeType: mime, Size: int64(len(data))}
	m.URL = "/uploads/" + m.Name
	file := filepath.Join(s.uploadDir, m.Name)
	err := os.WriteFile(file, data, 0644)
	if err == nil {
		err = s.media.Create(m)
	}
	if err != nil {
		_ = os.Remove(file)
		return imageOut{}, s.internal("save image", err)
	}
	details["name"], details["size"] = m.OrigName, m.Size
	s.auditEntity(ctx, auth, "media", "upload", m.ID, details)
	out.mediaOut = mediaOut{Name: m.OrigName, URL: m.URL, MimeType: m.MimeType, Size: m.Size}
	return out, nil
}

// imageName is the name shown in the library, with the extension of the real type.
func imageName(name, ext string) string {
	name = path.Base(strings.ReplaceAll(cleanText(strings.TrimSpace(name), 200), `\`, "/"))
	old := path.Ext(name)
	if strings.EqualFold(old, ext) || ext == ".jpg" && strings.EqualFold(old, ".jpeg") {
		return name
	}
	switch strings.ToLower(old) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		name = strings.TrimSuffix(name, old)
	}
	if name = strings.Trim(name, "./ "); name == "" {
		name = "image"
	}
	return name + ext
}

func (s *Server) takeUpload(auth *models.MCPAuth) error {
	if ok, wait := s.uploadQuota.take(auth.User.ID, 1); !ok {
		return userErrf("at most %d image uploads an hour; try again in %s", UploadsPerHour, wait.Round(time.Minute))
	}
	return nil
}

// ---- upload_media: from an address

// notPublic are the ranges netip does not call private but that lead inside a
// network, or carry an IPv4 address that does.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
}

var errNotPublic = errors.New("the address does not lead to a public web server")

// publicOnly lets connections go only to public addresses on the web ports. It
// sees the resolved IP address, so neither a DNS name nor a redirect gets the
// panel to read from its own network.
func publicOnly(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return errNotPublic
	}
	ip := ap.Addr().Unmap().WithZone("")
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || (ap.Port() != 80 && ap.Port() != 443) {
		return errNotPublic
	}
	for _, p := range notPublic {
		if p.Contains(ip) {
			return errNotPublic
		}
	}
	return nil
}

// newFetchClient makes the client of upload_media. It uses no proxy from the
// environment: a proxy would connect on its behalf, past the check.
func newFetchClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second, Control: publicOnly}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			DisableKeepAlives:   true,
		},
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) > 3 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

func (s *Server) fetchImage(ctx context.Context, u *url.URL) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("url is not a web address")
	}
	req.Header.Set("Accept", "image/png,image/jpeg,image/gif,image/webp")
	resp, err := s.fetch.Do(req)
	if err != nil {
		if errors.Is(err, errNotPublic) {
			return nil, errNotPublic
		}
		s.logger.Warn("MCP: image download failed", "host", u.Host, "error", err)
		return nil, errors.New("the image could not be downloaded: the server did not answer properly")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the image could not be downloaded: the server answered %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, errors.New("the image could not be downloaded: the connection broke")
	}
	if len(data) > maxImageBytes {
		return nil, errors.New("the image is larger than 10 MB")
	}
	return data, nil
}

type uploadMediaIn struct {
	URL  string `json:"url" jsonschema:"public http or https address of the image itself, not of a page that shows it"`
	Name string `json:"name,omitempty" jsonschema:"file name for the library; from the address by default"`
}

const imageNote = " PNG, JPEG, GIF or WebP up to 10 MB; for an email keep it well under 1 MB, and prefer PNG or JPEG: Outlook does not show WebP. " +
	"The image becomes public: anyone with its address can open it. Upload only what the person asked for; look in list_media first, it may be there already."

func (s *Server) addUploadMedia(srv *sdk.Server, auth *models.MCPAuth) {
	a := writeTool("Upload image from address", false)
	a.OpenWorldHint = ptr(true)
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "upload_media",
		Description: "Add an image to the media library from a public web address: the panel downloads it. For a file on the person's computer use create_upload_link. The answer has the address to put into src of a section or block." + imageNote,
		Annotations: a,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in uploadMediaIn) (*sdk.CallToolResult, imageOut, error) {
		u, err := url.Parse(strings.TrimSpace(in.URL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return nil, imageOut{}, errors.New("url must be a public http or https address; for a file on the person's computer use create_upload_link")
		}
		if u.User != nil {
			return nil, imageOut{}, errors.New("url must not hold a login or password")
		}
		if err := s.takeUpload(auth); err != nil {
			return nil, imageOut{}, err
		}
		data, err := s.fetchImage(ctx, u)
		if err != nil {
			return nil, imageOut{}, err
		}
		name := in.Name
		if strings.TrimSpace(name) == "" {
			name = path.Base(u.Path)
		}
		// without the query: it may hold a signature
		out, err := s.saveImage(ctx, auth, name, data, map[string]any{"from": u.Scheme + "://" + u.Host + u.Path})
		return nil, out, err
	})
}

// ---- create_upload_link: a file from the person's computer

type uploadLink struct {
	token   string // raw MCP token, checked again when the file comes
	name    string
	expires time.Time
}

// uploadLinks keeps the links in memory: after a restart a new one is asked for.
type uploadLinks struct {
	mu sync.Mutex
	m  map[string]uploadLink
}

func (l *uploadLinks) add(key string, u uploadLink) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, v := range l.m {
		if time.Now().After(v.expires) {
			delete(l.m, k)
		}
	}
	l.m[key] = u
}

// take removes the link, so two requests cannot both use it.
func (l *uploadLinks) take(key string) (uploadLink, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	u, ok := l.m[key]
	delete(l.m, key)
	return u, ok && time.Now().Before(u.expires)
}

type createUploadLinkIn struct {
	Name string `json:"name" jsonschema:"file name for the library, like banner.png"`
}

type createUploadLinkOut struct {
	URL       string    `json:"url" jsonschema:"send the file here with PUT, once"`
	Command   string    `json:"command" jsonschema:"the command to run where the file is; put the path of the file in place of FILE"`
	ExpiresAt time.Time `json:"expires_at"`
}

type rawTokenKey struct{}
type originKey struct{}

// requestOrigin is the address the assistant reaches the panel at.
func (s *Server) requestOrigin(r *http.Request) string {
	if u, err := url.Parse(s.publicURL); err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host) {
		return u.Scheme + "://" + u.Host
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) addCreateUploadLink(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "create_upload_link",
		Description: "Get a one-time link to upload an image file from the person's computer to the media library. Then run the command from the answer in a shell with the path of the file; it prints the address to put into src. " +
			"The link works once, for 10 minutes. Without a shell ask the person to upload the file on the Media page of the panel; for an image on the web use upload_media." + imageNote,
		Annotations: writeTool("Create image upload link", false),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in createUploadLinkIn) (*sdk.CallToolResult, createUploadLinkOut, error) {
		if strings.TrimSpace(in.Name) == "" {
			return nil, createUploadLinkOut{}, errors.New("name is required")
		}
		if err := s.takeUpload(auth); err != nil {
			return nil, createUploadLinkOut{}, err
		}
		raw := make([]byte, 24)
		if _, err := rand.Read(raw); err != nil {
			return nil, createUploadLinkOut{}, s.internal("upload link", err)
		}
		key := hex.EncodeToString(raw)
		token, _ := ctx.Value(rawTokenKey{}).(string)
		origin, _ := ctx.Value(originKey{}).(string)
		expires := time.Now().Add(uploadLinkTTL)
		s.links.add(key, uploadLink{token: token, name: in.Name, expires: expires})
		link := origin + Path + "/upload/" + key
		return nil, createUploadLinkOut{URL: link, Command: "curl -sS -T 'FILE' '" + link + "'", ExpiresAt: expires}, nil
	})
}

// UploadHandler receives the file of a one-time link. The link stands for the
// token it was made with, which must still be valid and have the right.
func (s *Server) UploadHandler() http.Handler {
	answer := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(w http.ResponseWriter, status int, msg string) {
		answer(w, status, map[string]string{"error": msg})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("key")
		link, ok := s.links.take(key)
		if !ok {
			fail(w, http.StatusNotFound, "the link was used already or is out of date; ask for a new one with create_upload_link")
			return
		}
		auth, err := s.tokens.Verify(link.token)
		if err != nil || !auth.Can(models.MCPPermTemplates) {
			fail(w, http.StatusForbidden, "the MCP token of this link is no longer valid")
			return
		}
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(RequestTimeout))
		_ = rc.SetWriteDeadline(time.Now().Add(RequestTimeout + 10*time.Second))
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxImageBytes))
		if err != nil {
			s.links.add(key, link) // nothing was saved, the link can be tried again
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				fail(w, http.StatusRequestEntityTooLarge, "the image is larger than 10 MB")
				return
			}
			fail(w, http.StatusBadRequest, "the file did not arrive completely")
			return
		}
		ctx := context.WithValue(r.Context(), ipKey{}, s.settings.ClientIP(r))
		out, err := s.saveImage(ctx, auth, link.name, data, map[string]any{})
		if err != nil {
			s.links.add(key, link)
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		answer(w, http.StatusOK, out)
	})
}
