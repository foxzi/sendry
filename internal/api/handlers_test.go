package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/config"
	"github.com/foxzi/sendry/internal/queue"
)

// mockQueue implements queue.Queue for testing
type mockQueue struct {
	messages map[string]*queue.Message
}

func newMockQueue() *mockQueue {
	return &mockQueue{messages: make(map[string]*queue.Message)}
}

func (m *mockQueue) Enqueue(ctx context.Context, msg *queue.Message) error {
	m.messages[msg.ID] = msg
	return nil
}

func (m *mockQueue) Dequeue(ctx context.Context) (*queue.Message, error) {
	return nil, nil
}

func (m *mockQueue) Update(ctx context.Context, msg *queue.Message) error {
	m.messages[msg.ID] = msg
	return nil
}

func (m *mockQueue) Get(ctx context.Context, id string) (*queue.Message, error) {
	return m.messages[id], nil
}

func (m *mockQueue) List(ctx context.Context, filter queue.ListFilter) ([]*queue.Message, error) {
	var result []*queue.Message
	for _, msg := range m.messages {
		if filter.Status != "" && msg.Status != filter.Status {
			continue
		}
		if filter.Waiting && !msg.Status.Waiting() {
			continue
		}
		result = append(result, msg)
		if filter.Limit > 0 && len(result) >= filter.Limit {
			break
		}
	}
	return result, nil
}

func (m *mockQueue) Delete(ctx context.Context, id string) error {
	delete(m.messages, id)
	return nil
}

func (m *mockQueue) Stats(ctx context.Context) (*queue.QueueStats, error) {
	stats := &queue.QueueStats{Total: int64(len(m.messages))}
	for _, msg := range m.messages {
		switch msg.Status {
		case queue.StatusPending:
			stats.Pending++
		case queue.StatusSending:
			stats.Sending++
		case queue.StatusDelivered:
			stats.Delivered++
		case queue.StatusFailed:
			stats.Failed++
		case queue.StatusDeferred:
			stats.Deferred++
		}
	}
	return stats, nil
}

func (m *mockQueue) Close() error {
	return nil
}

func setupTestServer(apiKey string) (*Server, *mockQueue) {
	q := newMockQueue()
	cfg := &config.APIConfig{
		ListenAddr: ":8080",
		APIKey:     apiKey,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := NewServerWithOptions(ServerOptions{
		Queue:  q,
		Config: cfg,
		Logger: logger,
	})
	return server, q
}

func TestHealthEndpoint(t *testing.T) {
	server, _ := setupTestServer("")

	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp HealthResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if resp.Status != "ok" {
		t.Errorf("Status = %q, want %q", resp.Status, "ok")
	}
}

func TestSendEndpoint(t *testing.T) {
	server, q := setupTestServer("test-api-key")

	body := `{
		"from": "sender@example.com",
		"to": ["recipient@example.com"],
		"subject": "Test",
		"body": "Hello"
	}`

	req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-api-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Errorf("Status = %d, want %d. Body: %s", w.Code, http.StatusAccepted, w.Body.String())
	}

	var resp SendResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if resp.ID == "" {
		t.Error("Response ID should not be empty")
	}
	if resp.Status != "pending" {
		t.Errorf("Status = %q, want %q", resp.Status, "pending")
	}

	// Verify message was queued
	if len(q.messages) != 1 {
		t.Errorf("Queue has %d messages, want 1", len(q.messages))
	}
}

func TestSendEndpointValidation(t *testing.T) {
	server, _ := setupTestServer("test-api-key")

	tests := []struct {
		name string
		body string
		want int
	}{
		{"missing from", `{"to":["a@b.com"],"subject":"Test"}`, http.StatusBadRequest},
		{"missing to", `{"from":"a@b.com","subject":"Test"}`, http.StatusBadRequest},
		{"empty to", `{"from":"a@b.com","to":[],"subject":"Test"}`, http.StatusBadRequest},
		{"missing content", `{"from":"a@b.com","to":["b@c.com"]}`, http.StatusBadRequest},
		{"invalid json", `{invalid}`, http.StatusBadRequest},
		{"rcpt param smuggling", `{"from":"a@b.com","to":["\"x> NOTIFY=SUCCESS\"@c.com"],"subject":"Test"}`, http.StatusBadRequest},
		{"quoted extra at", `{"from":"a@b.com","to":["\"evil@x.com>\"@c.com"],"subject":"Test"}`, http.StatusBadRequest},
		{"quoted from", `{"from":"\"a> SIZE=1\"@b.com","to":["b@c.com"],"subject":"Test"}`, http.StatusBadRequest},
		{"quoted cc", `{"from":"a@b.com","to":["b@c.com"],"cc":["\"a b\"@c.com"],"subject":"Test"}`, http.StatusBadRequest},
		{"display name allowed", `{"from":"Shop <a@b.com>","to":["\"Doe, John\" <b@c.com>"],"subject":"Test"}`, http.StatusAccepted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer test-api-key")
			w := httptest.NewRecorder()

			server.router.ServeHTTP(w, req)

			if w.Code != tt.want {
				t.Errorf("Status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

func TestAuthMiddleware(t *testing.T) {
	server, _ := setupTestServer("secret-key")

	tests := []struct {
		name   string
		header string
		want   int
	}{
		{"no auth", "", http.StatusUnauthorized},
		{"wrong key", "Bearer wrong-key", http.StatusUnauthorized},
		{"correct key", "Bearer secret-key", http.StatusAccepted},
		{"x-api-key header", "secret-key", http.StatusAccepted},
	}

	body := `{"from":"a@b.com","to":["b@c.com"],"subject":"Test","body":"Hi"}`

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")
			if tt.header != "" {
				if tt.name == "x-api-key header" {
					req.Header.Set("X-API-Key", tt.header)
				} else {
					req.Header.Set("Authorization", tt.header)
				}
			}
			w := httptest.NewRecorder()

			server.router.ServeHTTP(w, req)

			if w.Code != tt.want {
				t.Errorf("Status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}

func TestAuthMiddlewareNoKeyConfigured(t *testing.T) {
	server, _ := setupTestServer("") // No API key configured

	body := `{"from":"a@b.com","to":["b@c.com"],"subject":"Test","body":"Hi"}`
	req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	// No auth header
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	// Should allow without auth when no key configured
	if w.Code != http.StatusAccepted {
		t.Errorf("Status = %d, want %d (no auth required)", w.Code, http.StatusAccepted)
	}
}

func TestStatusEndpoint(t *testing.T) {
	server, q := setupTestServer("test-key")

	// Add a message
	q.messages["test-id"] = &queue.Message{
		ID:     "test-id",
		From:   "a@b.com",
		To:     []string{"c@d.com"},
		Status: queue.StatusDelivered,
	}

	req := httptest.NewRequest("GET", "/api/v1/status/test-id", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp StatusResponse
	json.NewDecoder(w.Body).Decode(&resp)

	if resp.ID != "test-id" {
		t.Errorf("ID = %q, want %q", resp.ID, "test-id")
	}
	if resp.Status != "delivered" {
		t.Errorf("Status = %q, want %q", resp.Status, "delivered")
	}
}

func TestStatusEndpointNotFound(t *testing.T) {
	server, _ := setupTestServer("test-key")

	req := httptest.NewRequest("GET", "/api/v1/status/nonexistent", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("Status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestQueueEndpoint(t *testing.T) {
	server, q := setupTestServer("test-key")

	// Add some messages
	q.messages["1"] = &queue.Message{ID: "1", Status: queue.StatusPending}
	q.messages["2"] = &queue.Message{ID: "2", Status: queue.StatusDelivered}

	req := httptest.NewRequest("GET", "/api/v1/queue", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Status = %d, want %d", w.Code, http.StatusOK)
	}

	var resp QueueResponse
	json.NewDecoder(w.Body).Decode(&resp)

	if resp.Stats.Total != 2 {
		t.Errorf("Stats.Total = %d, want 2", resp.Stats.Total)
	}
	if len(resp.Messages) != 1 || resp.Messages[0].ID != "1" {
		t.Errorf("Messages = %+v, want only the pending one", resp.Messages)
	}
}

func TestDeleteEndpoint(t *testing.T) {
	server, q := setupTestServer("test-key")

	q.messages["to-delete"] = &queue.Message{ID: "to-delete"}

	req := httptest.NewRequest("DELETE", "/api/v1/queue/to-delete", nil)
	req.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Errorf("Status = %d, want %d", w.Code, http.StatusNoContent)
	}

	if _, exists := q.messages["to-delete"]; exists {
		t.Error("Message should be deleted")
	}
}

func TestSendWithCCAndBCC(t *testing.T) {
	server, q := setupTestServer("test-api-key")

	body := `{
		"from": "sender@example.com",
		"to": ["to@example.com"],
		"cc": ["cc1@example.com", "cc2@example.com"],
		"bcc": ["bcc@example.com"],
		"subject": "Test CC/BCC",
		"body": "Hello"
	}`

	req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-api-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("Status = %d, want %d. Body: %s", w.Code, http.StatusAccepted, w.Body.String())
	}

	// Verify envelope contains all recipients (To + CC + BCC)
	if len(q.messages) != 1 {
		t.Fatalf("Queue has %d messages, want 1", len(q.messages))
	}
	for _, msg := range q.messages {
		if len(msg.To) != 4 {
			t.Errorf("Envelope To has %d recipients, want 4 (1 to + 2 cc + 1 bcc)", len(msg.To))
		}
		// Verify BCC is not in email headers
		data := string(msg.Data)
		if strings.Contains(data, "bcc@example.com") {
			t.Error("BCC address should not appear in email headers")
		}
		// Verify CC is in email headers
		if !strings.Contains(data, "Cc: cc1@example.com, cc2@example.com") {
			t.Error("Cc header should be present in email data")
		}
	}
}

func TestSendWithInvalidCC(t *testing.T) {
	server, _ := setupTestServer("test-api-key")

	body := `{
		"from": "sender@example.com",
		"to": ["to@example.com"],
		"cc": ["not-an-email"],
		"subject": "Test",
		"body": "Hello"
	}`

	req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-api-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("Status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestSendWithInvalidBCC(t *testing.T) {
	server, _ := setupTestServer("test-api-key")

	body := `{
		"from": "sender@example.com",
		"to": ["to@example.com"],
		"bcc": ["not-an-email"],
		"subject": "Test",
		"body": "Hello"
	}`

	req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-api-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("Status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestSendWithOnlyCCNoBCC(t *testing.T) {
	server, q := setupTestServer("test-api-key")

	body := `{
		"from": "sender@example.com",
		"to": ["to@example.com"],
		"cc": ["cc@example.com"],
		"subject": "Test CC only",
		"body": "Hello"
	}`

	req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-api-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("Status = %d, want %d. Body: %s", w.Code, http.StatusAccepted, w.Body.String())
	}

	for _, msg := range q.messages {
		if len(msg.To) != 2 {
			t.Errorf("Envelope To has %d recipients, want 2 (1 to + 1 cc)", len(msg.To))
		}
		data := string(msg.Data)
		if !strings.Contains(data, "Cc: cc@example.com") {
			t.Error("Cc header should be present")
		}
	}
}

func TestSendWithDisplayName(t *testing.T) {
	server, q := setupTestServer("test-api-key")

	body := `{
		"from": "Семяныч семена <shop@semyanich.im>",
		"to": ["Получатель <to@example.com>"],
		"cc": ["cc@example.com"],
		"subject": "Новая коллекция",
		"body": "Hello"
	}`

	req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-api-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("Status = %d, want %d. Body: %s", w.Code, http.StatusAccepted, w.Body.String())
	}

	for _, msg := range q.messages {
		// Envelope must carry bare addresses only (MAIL FROM / RCPT TO)
		if msg.From != "shop@semyanich.im" {
			t.Errorf("Envelope From = %q, want %q", msg.From, "shop@semyanich.im")
		}
		wantTo := []string{"to@example.com", "cc@example.com"}
		if strings.Join(msg.To, ",") != strings.Join(wantTo, ",") {
			t.Errorf("Envelope To = %v, want %v", msg.To, wantTo)
		}

		// Headers must be ASCII with the display name and subject MIME-encoded
		data := string(msg.Data)
		headers := data[:strings.Index(data, "\r\n\r\n")]
		for _, r := range headers {
			if r > 127 {
				t.Fatalf("Headers contain non-ASCII characters:\n%s", headers)
			}
		}
		if !strings.Contains(headers, "From: =?utf-8?q?") || !strings.Contains(headers, "<shop@semyanich.im>") {
			t.Errorf("From header not encoded as expected:\n%s", headers)
		}
		if !strings.Contains(headers, "Subject: =?utf-8?q?") {
			t.Errorf("Subject header not encoded as expected:\n%s", headers)
		}
		if !strings.Contains(headers, "@semyanich.im>\r\n") {
			t.Errorf("Message-ID should use sender domain:\n%s", headers)
		}
	}
}

func TestSendPlainFromUnchanged(t *testing.T) {
	server, q := setupTestServer("test-api-key")

	body := `{"from": "sender@example.com", "to": ["to@example.com"], "subject": "Plain", "body": "Hello"}`

	req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-api-key")
	w := httptest.NewRecorder()

	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("Status = %d, want %d. Body: %s", w.Code, http.StatusAccepted, w.Body.String())
	}
	for _, msg := range q.messages {
		data := string(msg.Data)
		if !strings.Contains(data, "From: sender@example.com\r\n") {
			t.Error("Plain From header should stay unchanged")
		}
		if !strings.Contains(data, "Subject: Plain\r\n") {
			t.Error("ASCII Subject header should stay unchanged")
		}
	}
}

// fromNameCases are shared by /send and /send/template: both set the sender
// display name through applyFromName.
var fromNameCases = []struct {
	name     string
	from     string
	fromName string
	wantRaw  string // prefix of the raw From header line
	wantName string // display name a mail client decodes from the header
}{
	{"ascii", "shop@example.com", "Shop", `From: "Shop" <shop@example.com>`, "Shop"},
	{"specials", "shop@example.com", "Shop, Inc. (EU) @ home", `From: "Shop, Inc. (EU) @ home" <shop@example.com>`, "Shop, Inc. (EU) @ home"},
	{"quotes and backslash", "shop@example.com", `He said "hi" \ back`, `From: "He said \"hi\" \\ back" <shop@example.com>`, `He said "hi" \ back`},
	{"non-ascii", "shop@example.com", "Семянычъ", "From: =?utf-8?q?", "Семянычъ"},
	{"non-ascii with specials", "shop@example.com", `Иванов, Иван "ИП"`, "From: =?utf-8?b?", `Иванов, Иван "ИП"`},
	{"overrides name in from", "Old <shop@example.com>", "New", `From: "New" <shop@example.com>`, "New"},
	{"empty keeps name in from", "Old <shop@example.com>", "", `From: "Old" <shop@example.com>`, "Old"},
	{"whitespace keeps name in from", "Old <shop@example.com>", "   ", `From: "Old" <shop@example.com>`, "Old"},
	{"only crlf keeps name in from", "Old <shop@example.com>", "\r\n", `From: "Old" <shop@example.com>`, "Old"},
	{"empty without name in from", "shop@example.com", "", "From: shop@example.com", ""},
	{"header injection", "shop@example.com", "Shop\r\nBcc: evil@example.com", `From: "ShopBcc: evil@example.com" <shop@example.com>`, "ShopBcc: evil@example.com"},
	{"lone cr", "shop@example.com", "A\rB", `From: "AB" <shop@example.com>`, "AB"},
	{"lone lf", "shop@example.com", "A\nB", `From: "AB" <shop@example.com>`, "AB"},
	{"looks like another address", "shop@example.com", "Evil <evil@example.org>", `From: "Evil <evil@example.org>" <shop@example.com>`, "Evil <evil@example.org>"},
}

// checkFromHeaders verifies the sender of a queued message: bare envelope
// address, the expected From header, no injected headers and a Message-ID in
// the sender domain.
func checkFromHeaders(t *testing.T, msg *queue.Message, wantRaw, wantName string) {
	t.Helper()
	if msg.From != "shop@example.com" {
		t.Errorf("Envelope From = %q, want bare address", msg.From)
	}
	data := string(msg.Data)
	headers := data[:strings.Index(data, "\r\n\r\n")]
	var fromLines, messageIDs []string
	for _, l := range strings.Split(headers, "\r\n") {
		switch {
		case strings.HasPrefix(l, "From: "):
			fromLines = append(fromLines, l)
		case strings.HasPrefix(l, "Message-ID: "):
			messageIDs = append(messageIDs, l)
		case strings.HasPrefix(l, "Bcc:"):
			t.Errorf("injected header present:\n%s", headers)
		}
		for _, r := range l {
			if r > 127 {
				t.Errorf("header line contains non-ASCII characters: %q", l)
				break
			}
		}
	}
	if len(fromLines) != 1 {
		t.Fatalf("got %d From headers, want 1:\n%s", len(fromLines), headers)
	}
	if !strings.HasPrefix(fromLines[0], wantRaw) || !strings.HasSuffix(fromLines[0], "shop@example.com>") && fromLines[0] != "From: shop@example.com" {
		t.Errorf("From header = %q, want prefix %q", fromLines[0], wantRaw)
	}
	if len(messageIDs) != 1 || !strings.HasSuffix(messageIDs[0], "@example.com>") {
		t.Errorf("Message-ID should use the sender domain, got %q", messageIDs)
	}

	// What a mail client sees after decoding the header.
	parsed, err := mail.ReadMessage(strings.NewReader(data))
	if err != nil {
		t.Fatalf("message does not parse: %v", err)
	}
	addrs, err := parsed.Header.AddressList("From")
	if err != nil {
		t.Fatalf("From header does not parse: %v", err)
	}
	if len(addrs) != 1 || addrs[0].Address != "shop@example.com" || addrs[0].Name != wantName {
		t.Errorf("parsed From = %+v, want name %q and address shop@example.com", addrs, wantName)
	}
}

func TestSendFromName(t *testing.T) {
	for _, tc := range fromNameCases {
		t.Run(tc.name, func(t *testing.T) {
			server, q := setupTestServer("test-api-key")
			body, err := json.Marshal(SendRequest{From: tc.from, FromName: tc.fromName, To: []string{"to@example.com"}, Subject: "s", Body: "b"})
			if err != nil {
				t.Fatal(err)
			}

			req := httptest.NewRequest("POST", "/api/v1/send", bytes.NewBuffer(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer test-api-key")
			w := httptest.NewRecorder()
			server.router.ServeHTTP(w, req)

			if w.Code != http.StatusAccepted {
				t.Fatalf("Status = %d, want %d. Body: %s", w.Code, http.StatusAccepted, w.Body.String())
			}
			if len(q.messages) != 1 {
				t.Fatalf("queued %d messages, want 1", len(q.messages))
			}
			for _, msg := range q.messages {
				checkFromHeaders(t, msg, tc.wantRaw, tc.wantName)
			}
		})
	}
}

// from_name of each batch item is applied to that item only.
func TestSendBatchFromName(t *testing.T) {
	server, q := setupTestServer("test-api-key")
	body, err := json.Marshal(map[string]any{"messages": []SendRequest{
		{From: "shop@example.com", FromName: "First", To: []string{"a@example.com"}, Subject: "s", Body: "b"},
		{From: "Old <shop@example.com>", To: []string{"b@example.com"}, Subject: "s", Body: "b"},
	}})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("POST", "/api/v1/send/batch", bytes.NewBuffer(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-api-key")
	w := httptest.NewRecorder()
	server.router.ServeHTTP(w, req)

	if w.Code != http.StatusAccepted {
		t.Fatalf("Status = %d, want %d. Body: %s", w.Code, http.StatusAccepted, w.Body.String())
	}
	if len(q.messages) != 2 {
		t.Fatalf("queued %d messages, want 2", len(q.messages))
	}
	for _, msg := range q.messages {
		switch msg.To[0] {
		case "a@example.com":
			checkFromHeaders(t, msg, `From: "First" <shop@example.com>`, "First")
		case "b@example.com":
			checkFromHeaders(t, msg, `From: "Old" <shop@example.com>`, "Old")
		default:
			t.Errorf("unexpected recipient %v", msg.To)
		}
	}
}

func TestParseAddress(t *testing.T) {
	ok := []string{"user@example.com", "first.last+tag@sub.example.com", "Name <user@example.com>", "\"Doe, John\" <j@example.com>"}
	bad := []string{
		`"x> NOTIFY=SUCCESS ORCPT=rfc822;a@evil.com"@site.com`,
		`"attacker@evil.com>"@company.com`,
		`"a b"@example.com`,
		`user@[127.0.0.1]`,
		"a@x.com, b@y.com",
	}
	for _, s := range ok {
		if _, err := parseAddress(s); err != nil {
			t.Errorf("parseAddress(%q) unexpected error: %v", s, err)
		}
	}
	for _, s := range bad {
		if _, err := parseAddress(s); err == nil {
			t.Errorf("parseAddress(%q) expected error", s)
		}
	}
}

func TestMessageSubject(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{"plain", "From: a@example.com\r\nSubject: Hello\r\n\r\nbody", "Hello"},
		{"encoded", "Subject: =?utf-8?q?=D0=9F=D1=80=D0=B8=D0=B2=D0=B5=D1=82?=\r\n\r\nbody", "Привет"},
		{"missing", "From: a@example.com\r\n\r\nbody", ""},
		{"garbage", "not an email", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := messageSubject([]byte(tc.data)); got != tc.want {
				t.Errorf("messageSubject() = %q, want %q", got, tc.want)
			}
		})
	}
}
