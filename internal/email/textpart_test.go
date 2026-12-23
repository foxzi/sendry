package email

import (
	"encoding/base64"
	"io"
	"net/mail"
	"strings"
	"testing"
)

func TestWriteTextPart(t *testing.T) {
	tests := map[string]struct{ body, want string }{
		"empty":              {"", ""},
		"ascii":              {"Hello", "Hello"},
		"line breaks":        {"a\nb\r\nc", "a\r\nb\r\nc"},
		"long cyrillic":      {"x" + strings.Repeat("я", 3000), "x" + strings.Repeat("я", 3000)},
		"exactly one line":   {strings.Repeat("a", 57), strings.Repeat("a", 57)},
		"one byte over":      {strings.Repeat("a", 58), strings.Repeat("a", 58)},
		"leading dot, emoji": {".\n🔥 −50%", ".\r\n🔥 −50%"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var b strings.Builder
			WriteTextPart(&b, "text/html", tc.body)

			for _, line := range strings.Split(b.String(), "\r\n") {
				if len(line) > base64LineLength {
					t.Errorf("line of %d bytes", len(line))
				}
			}
			msg, err := mail.ReadMessage(strings.NewReader(b.String()))
			if err != nil {
				t.Fatal(err)
			}
			if ct := msg.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
				t.Errorf("Content-Type = %q", ct)
			}
			got, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, msg.Body))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("decoded body differs: got %d bytes, want %d", len(got), len(tc.want))
			}
		})
	}
}
