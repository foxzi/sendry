package email

import (
	"encoding/base64"
	"io"
	"strings"
)

// base64LineLength is the longest encoded line RFC 2045 allows.
const base64LineLength = 76

// WriteTextPart writes the MIME headers and the body of a UTF-8 text part.
// mediaType is "text/plain" or "text/html".
//
// The body is base64 encoded. Sent as is, a line over 998 bytes is split by
// mail servers on the way, possibly inside a multi-byte character, and the
// reader's mail client then shows the whole message as garbage.
func WriteTextPart(w io.StringWriter, mediaType, body string) {
	w.WriteString("Content-Type: " + mediaType + "; charset=utf-8\r\n")
	w.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")

	// Encoded text must have CRLF line breaks
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\n", "\r\n")

	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	for len(encoded) > base64LineLength {
		w.WriteString(encoded[:base64LineLength] + "\r\n")
		encoded = encoded[base64LineLength:]
	}
	w.WriteString(encoded + "\r\n")
}

// IsMIMEHeader reports whether the header describes the body encoding and is
// therefore set by the message builder only.
func IsMIMEHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "mime-version", "content-type", "content-transfer-encoding":
		return true
	}
	return false
}
