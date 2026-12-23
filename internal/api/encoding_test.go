package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"
)

// A line over 998 bytes must not leave the server: relays split it, possibly
// inside a Cyrillic letter.
func TestSendLongCyrillicLines(t *testing.T) {
	text := "x" + strings.Repeat("я", 2000)
	html := "<p>x" + strings.Repeat("ж", 2000) + "</p>"

	for name, withHTML := range map[string]bool{"text only": false, "text and html": true} {
		t.Run(name, func(t *testing.T) {
			server, q := setupTestServer("test-api-key")
			payload := map[string]any{
				"from": "a@example.com", "to": []string{"b@example.com"},
				"subject": "Тест", "body": text,
				"headers": map[string]string{"content-transfer-encoding": "8bit", "X-Custom": "1"},
			}
			wantHTML := ""
			if withHTML {
				payload["html"], wantHTML = html, html
			}
			raw, _ := json.Marshal(payload)
			req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewReader(raw))
			req.Header.Set("Authorization", "Bearer test-api-key")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			server.router.ServeHTTP(w, req)
			if w.Code != http.StatusAccepted {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			for _, msg := range q.messages {
				checkEncoded(t, msg.Data, text, wantHTML)
				if !strings.Contains(string(msg.Data), "X-Custom: 1\r\n") || strings.Contains(string(msg.Data), "8bit") {
					t.Error("custom headers: X-Custom must stay, the encoding must be dropped")
				}
			}
		})
	}
}

func TestTemplateEmailLongCyrillicLines(t *testing.T) {
	html := "x" + strings.Repeat("ж", 2000)
	from := &mail.Address{Address: "a@example.com"}
	data := (&TemplateServer{}).buildEmailData(from, []string{"b@example.com"}, nil, "Тест", "текст", html, nil)
	checkEncoded(t, data, "текст", html)
}

func checkEncoded(t *testing.T, data []byte, wantText, wantHTML string) {
	t.Helper()
	for _, line := range strings.Split(string(data), "\r\n") {
		if len(line) > 998 {
			t.Errorf("line of %d bytes", len(line))
		}
	}
	headers, text, html := parseEmailData(data)
	if headers["MIME-Version"] != "1.0" {
		t.Error("no MIME-Version")
	}
	if text != wantText || html != wantHTML {
		t.Errorf("content changed: text %d/%d bytes, html %d/%d", len(text), len(wantText), len(html), len(wantHTML))
	}
}

func TestParseEmailData(t *testing.T) {
	tests := map[string]struct{ raw, text, html string }{
		"no mime headers":  {"Subject: a\r\n\r\nhello", "hello", ""},
		"plain html":       {"Content-Type: text/html\r\n\r\n<b>a</b>", "", "<b>a</b>"},
		"quoted-printable": {"Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n=D1=8F", "я", ""},
		"nested with attachment": {"Content-Type: multipart/mixed; boundary=o\r\n\r\n--o\r\nContent-Type: multipart/alternative; boundary=i\r\n\r\n" +
			"--i\r\nContent-Type: text/plain\r\n\r\nt\r\n--i\r\nContent-Type: text/html\r\n\r\nh\r\n--i--\r\n" +
			"--o\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=a.txt\r\n\r\nfile\r\n--o--\r\n", "t", "h"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, text, html := parseEmailData([]byte(tc.raw))
			if text != tc.text || html != tc.html {
				t.Errorf("got %q, %q", text, html)
			}
		})
	}
}
