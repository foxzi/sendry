package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/foxzi/sendry/internal/buildinfo"
	"github.com/foxzi/sendry/internal/email"
	"github.com/foxzi/sendry/internal/queue"
)

// SendRequest is the request body for POST /send
type SendRequest struct {
	From string `json:"from"`
	// FromName is the sender display name shown next to the address. It
	// overrides a name given inside From.
	FromName string            `json:"from_name,omitempty"`
	To       []string          `json:"to"`
	CC       []string          `json:"cc,omitempty"`
	BCC      []string          `json:"bcc,omitempty"`
	Subject  string            `json:"subject"`
	Body     string            `json:"body"`
	HTML     string            `json:"html,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
}

// SendResponse is the response for POST /send
type SendResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// StatusResponse is the response for GET /status/{id}
type StatusResponse struct {
	ID         string    `json:"id"`
	Status     string    `json:"status"`
	From       string    `json:"from"`
	To         []string  `json:"to"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	RetryCount int       `json:"retry_count"`
	LastError  string    `json:"last_error,omitempty"`
}

// QueueResponse is the response for GET /queue
type QueueResponse struct {
	Stats    *queue.QueueStats `json:"stats"`
	Messages []*MessageSummary `json:"messages,omitempty"`
}

// MessageSummary is a summary of a message
type MessageSummary struct {
	ID        string    `json:"id"`
	From      string    `json:"from"`
	To        []string  `json:"to"`
	Subject   string    `json:"subject,omitempty"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// messageSubject reads the decoded Subject header from raw message data.
// A message without readable headers gets an empty subject.
func messageSubject(data []byte) string {
	msg, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	raw := msg.Header.Get("Subject")
	subject, err := new(mime.WordDecoder).DecodeHeader(raw)
	if err != nil {
		return raw
	}
	return subject
}

// HealthResponse is the response for GET /health
type HealthResponse struct {
	Status  string            `json:"status"`
	Version string            `json:"version"`
	Uptime  string            `json:"uptime"`
	Queue   *queue.QueueStats `json:"queue"`
}

// ErrorResponse is the error response
type ErrorResponse struct {
	Error string `json:"error"`
}

// handleSend handles POST /api/v1/send
func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	var req SendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.sendError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	msg, status, errMsg := s.buildMessageFromRequest(&req, r.RemoteAddr)
	if msg == nil {
		s.sendError(w, status, errMsg)
		return
	}

	// Enqueue
	if err := s.queue.Enqueue(r.Context(), msg); err != nil {
		s.logger.Error("failed to enqueue message", "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to queue message")
		return
	}

	s.logger.Info("message queued via API",
		"id", msg.ID,
		"from", msg.From,
		"to", msg.To,
	)

	s.sendJSON(w, http.StatusAccepted, SendResponse{
		ID:     msg.ID,
		Status: string(msg.Status),
	})
}

// BatchSendRequest is the request body for POST /send/batch
type BatchSendRequest struct {
	Messages []SendRequest `json:"messages"`
}

// BatchSendResultItem represents the result for a single message in a batch.
type BatchSendResultItem struct {
	Index  int    `json:"index"`
	ID     string `json:"id,omitempty"`
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

// BatchSendResponse is the response for POST /send/batch
type BatchSendResponse struct {
	Accepted int                   `json:"accepted"`
	Rejected int                   `json:"rejected"`
	Results  []BatchSendResultItem `json:"results"`
}

// maxBatchSize limits how many messages a single batch request may contain.
const maxBatchSize = 1000

// handleSendBatch handles POST /api/v1/send/batch.
// Accepts an array of messages, validates each one, and enqueues all valid
// messages in a single BoltDB transaction. Invalid messages are reported in
// the response without blocking the rest of the batch.
func (s *Server) handleSendBatch(w http.ResponseWriter, r *http.Request) {
	var req BatchSendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.sendError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if len(req.Messages) == 0 {
		s.sendError(w, http.StatusBadRequest, "messages is required")
		return
	}
	if len(req.Messages) > maxBatchSize {
		s.sendError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("batch too large: %d messages (max %d)", len(req.Messages), maxBatchSize))
		return
	}

	results := make([]BatchSendResultItem, len(req.Messages))
	toEnqueue := make([]*queue.Message, 0, len(req.Messages))
	accepted := 0
	rejected := 0

	for i := range req.Messages {
		msg, status, errMsg := s.buildMessageFromRequest(&req.Messages[i], r.RemoteAddr)
		if msg == nil {
			results[i] = BatchSendResultItem{Index: i, Error: errMsg}
			rejected++
			_ = status
			continue
		}
		results[i] = BatchSendResultItem{
			Index:  i,
			ID:     msg.ID,
			Status: string(msg.Status),
		}
		toEnqueue = append(toEnqueue, msg)
		accepted++
	}

	if len(toEnqueue) > 0 {
		if bs, ok := s.queue.(*queue.BoltStorage); ok {
			if err := bs.EnqueueBatch(r.Context(), toEnqueue); err != nil {
				s.logger.Error("failed to enqueue batch", "error", err, "size", len(toEnqueue))
				s.sendError(w, http.StatusInternalServerError, "Failed to queue batch")
				return
			}
		} else {
			for _, msg := range toEnqueue {
				if err := s.queue.Enqueue(r.Context(), msg); err != nil {
					s.logger.Error("failed to enqueue message in batch", "id", msg.ID, "error", err)
					// Mark the specific result as failed; continue with others.
					for i := range results {
						if results[i].ID == msg.ID {
							results[i].Error = "Failed to queue message"
							results[i].ID = ""
							results[i].Status = ""
							accepted--
							rejected++
							break
						}
					}
				}
			}
		}
	}

	s.logger.Info("batch queued via API", "accepted", accepted, "rejected", rejected)

	s.sendJSON(w, http.StatusAccepted, BatchSendResponse{
		Accepted: accepted,
		Rejected: rejected,
		Results:  results,
	})
}

// buildMessageFromRequest validates a SendRequest and builds a queue.Message.
// On validation failure returns (nil, httpStatus, errorMessage).
func (s *Server) buildMessageFromRequest(req *SendRequest, remoteAddr string) (*queue.Message, int, string) {
	if req.From == "" {
		return nil, http.StatusBadRequest, "from is required"
	}
	from, err := parseAddress(req.From)
	if err != nil {
		return nil, http.StatusBadRequest, "invalid from address"
	}
	applyFromName(from, req.FromName)
	if len(req.To) == 0 {
		return nil, http.StatusBadRequest, "to is required"
	}
	for _, to := range req.To {
		if _, err := parseAddress(to); err != nil {
			return nil, http.StatusBadRequest, fmt.Sprintf("invalid to address: %s", to)
		}
	}
	for _, cc := range req.CC {
		if _, err := parseAddress(cc); err != nil {
			return nil, http.StatusBadRequest, fmt.Sprintf("invalid cc address: %s", cc)
		}
	}
	for _, bcc := range req.BCC {
		if _, err := parseAddress(bcc); err != nil {
			return nil, http.StatusBadRequest, fmt.Sprintf("invalid bcc address: %s", bcc)
		}
	}
	if req.Subject == "" && req.Body == "" && req.HTML == "" {
		return nil, http.StatusBadRequest, "subject, body or html is required"
	}

	maxEmailSize := 10 * 1024 * 1024
	if s.fullConfig != nil && s.fullConfig.SMTP.MaxMessageBytes > 0 {
		maxEmailSize = s.fullConfig.SMTP.MaxMessageBytes
	}
	totalSize := len(req.Body) + len(req.HTML) + len(req.Subject)
	if totalSize > maxEmailSize {
		return nil, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("email content too large (max %d bytes)", maxEmailSize)
	}

	data := s.buildEmailData(req, from)

	now := time.Now()
	msg := &queue.Message{
		ID:        uuid.New().String(),
		From:      from.Address,
		To:        envelopeAddresses(req.To, req.CC, req.BCC),
		Data:      data,
		Status:    queue.StatusPending,
		CreatedAt: now,
		UpdatedAt: now,
		ClientIP:  remoteAddr,
	}
	return msg, http.StatusAccepted, ""
}

// handleStatus handles GET /api/v1/status/{id}
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		s.sendError(w, http.StatusBadRequest, "id is required")
		return
	}

	msg, err := s.queue.Get(r.Context(), id)
	if err != nil {
		s.logger.Error("failed to get message", "id", id, "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to get message")
		return
	}

	if msg == nil {
		s.sendError(w, http.StatusNotFound, "Message not found")
		return
	}

	s.sendJSON(w, http.StatusOK, StatusResponse{
		ID:         msg.ID,
		Status:     string(msg.Status),
		From:       msg.From,
		To:         msg.To,
		CreatedAt:  msg.CreatedAt,
		UpdatedAt:  msg.UpdatedAt,
		RetryCount: msg.RetryCount,
		LastError:  msg.LastError,
	})
}

// handleQueue handles GET /api/v1/queue
func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request) {
	stats, err := s.queue.Stats(r.Context())
	if err != nil {
		s.logger.Error("failed to get queue stats", "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to get queue stats")
		return
	}

	// Get recent messages
	messages, err := s.queue.List(r.Context(), queue.ListFilter{Limit: 100})
	if err != nil {
		s.logger.Error("failed to list messages", "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to list messages")
		return
	}

	summaries := make([]*MessageSummary, len(messages))
	for i, msg := range messages {
		summaries[i] = &MessageSummary{
			ID:        msg.ID,
			From:      msg.From,
			To:        msg.To,
			Subject:   messageSubject(msg.Data),
			Status:    string(msg.Status),
			CreatedAt: msg.CreatedAt,
		}
	}

	s.sendJSON(w, http.StatusOK, QueueResponse{
		Stats:    stats,
		Messages: summaries,
	})
}

// handleDeleteMessage handles DELETE /api/v1/queue/{id}
func (s *Server) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		s.sendError(w, http.StatusBadRequest, "id is required")
		return
	}

	if err := s.queue.Delete(r.Context(), id); err != nil {
		s.logger.Error("failed to delete message", "id", id, "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to delete message")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleHealth handles GET /health
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	stats, err := s.queue.Stats(r.Context())
	if err != nil {
		s.logger.Warn("failed to get queue stats for health check", "error", err)
	}

	s.sendJSON(w, http.StatusOK, HealthResponse{
		Status:  "ok",
		Version: buildinfo.Version,
		Uptime:  time.Since(s.startTime).String(),
		Queue:   stats,
	})
}

// buildEmailData constructs RFC 5322 email data
func (s *Server) buildEmailData(req *SendRequest, from *mail.Address) []byte {
	var buf bytes.Buffer

	// Headers
	buf.WriteString(fmt.Sprintf("From: %s\r\n", headerAddress(from)))
	buf.WriteString(fmt.Sprintf("To: %s\r\n", headerAddressList(req.To)))
	if len(req.CC) > 0 {
		buf.WriteString(fmt.Sprintf("Cc: %s\r\n", headerAddressList(req.CC)))
	}
	buf.WriteString(fmt.Sprintf("Subject: %s\r\n", encodeHeader(req.Subject)))
	buf.WriteString(fmt.Sprintf("Date: %s\r\n", time.Now().Format(time.RFC1123Z)))
	buf.WriteString(fmt.Sprintf("Message-ID: <%s@%s>\r\n", uuid.New().String(), email.ExtractDomainOrDefault(from.Address, "localhost")))

	// Custom headers (sanitize to prevent header injection)
	for k, v := range req.Headers {
		// Remove any CRLF characters to prevent header injection
		k = sanitizeHeaderValue(k)
		v = sanitizeHeaderValue(v)
		if k != "" {
			buf.WriteString(fmt.Sprintf("%s: %s\r\n", k, v))
		}
	}

	// MIME headers
	if req.HTML != "" {
		boundary := uuid.New().String()
		buf.WriteString("MIME-Version: 1.0\r\n")
		buf.WriteString(fmt.Sprintf("Content-Type: multipart/alternative; boundary=\"%s\"\r\n", boundary))
		buf.WriteString("\r\n")

		// Plain text part
		if req.Body != "" {
			buf.WriteString(fmt.Sprintf("--%s\r\n", boundary))
			buf.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
			buf.WriteString("\r\n")
			buf.WriteString(req.Body)
			buf.WriteString("\r\n")
		}

		// HTML part
		buf.WriteString(fmt.Sprintf("--%s\r\n", boundary))
		buf.WriteString("Content-Type: text/html; charset=utf-8\r\n")
		buf.WriteString("\r\n")
		buf.WriteString(req.HTML)
		buf.WriteString("\r\n")

		buf.WriteString(fmt.Sprintf("--%s--\r\n", boundary))
	} else {
		buf.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
		buf.WriteString("\r\n")
		buf.WriteString(req.Body)
	}

	return buf.Bytes()
}

// sendJSON sends a JSON response
func (s *Server) sendJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.logger.Error("failed to encode JSON response", "error", err)
	}
}

// sanitizeHeaderValue removes CRLF characters to prevent header injection
// envelopeAddresses returns bare addresses for the SMTP envelope (MAIL FROM / RCPT TO).
// Inputs are already validated, so "Name <addr>" forms are reduced to addr.
func envelopeAddresses(lists ...[]string) []string {
	var result []string
	for _, list := range lists {
		for _, s := range list {
			if addr, err := mail.ParseAddress(s); err == nil {
				result = append(result, addr.Address)
			} else {
				result = append(result, s)
			}
		}
	}
	return result
}

// headerAddress formats an address for a message header,
// MIME-encoding a non-ASCII display name (RFC 2047).
func headerAddress(addr *mail.Address) string {
	if addr.Name == "" {
		return addr.Address
	}
	return addr.String()
}

// applyFromName sets the display name of the sender from the from_name
// request field. An empty value keeps the name parsed from the address.
func applyFromName(from *mail.Address, name string) {
	if name = sanitizeHeaderValue(name); name != "" {
		from.Name = name
	}
}

// headerAddressList formats a list of validated addresses for a To/Cc header.
func headerAddressList(list []string) string {
	formatted := make([]string, 0, len(list))
	for _, s := range list {
		if addr, err := mail.ParseAddress(s); err == nil {
			formatted = append(formatted, headerAddress(addr))
		} else {
			formatted = append(formatted, s)
		}
	}
	return strings.Join(formatted, ", ")
}

// encodeHeader MIME-encodes a header value if it contains non-ASCII characters.
func encodeHeader(s string) string {
	return mime.QEncoding.Encode("utf-8", s)
}

func sanitizeHeaderValue(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return strings.TrimSpace(s)
}

// sanitizeFilename removes dangerous characters from filename for Content-Disposition header.
// Prevents HTTP header injection via CRLF and quote characters.
func sanitizeFilename(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.ReplaceAll(s, "\"", "")
	s = strings.ReplaceAll(s, "\\", "")
	s = strings.ReplaceAll(s, "/", "")
	return strings.TrimSpace(s)
}

// sendError sends an error response
func (s *Server) sendError(w http.ResponseWriter, status int, message string) {
	s.sendJSON(w, status, ErrorResponse{Error: message})
}

// Dead Letter Queue handlers

// DLQResponse is the response for GET /api/v1/dlq
type DLQResponse struct {
	Stats    *queue.DLQStats   `json:"stats"`
	Messages []*MessageSummary `json:"messages,omitempty"`
}

// handleDLQ handles GET /api/v1/dlq
func (s *Server) handleDLQ(w http.ResponseWriter, r *http.Request) {
	if s.boltStorage == nil {
		s.sendError(w, http.StatusNotImplemented, "DLQ not supported with this storage backend")
		return
	}
	storage := s.boltStorage

	stats, err := storage.DLQStats(r.Context())
	if err != nil {
		s.logger.Error("failed to get DLQ stats", "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to get DLQ stats")
		return
	}

	messages, err := storage.ListDLQ(r.Context(), 100, 0)
	if err != nil {
		s.logger.Error("failed to list DLQ messages", "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to list DLQ messages")
		return
	}

	summaries := make([]*MessageSummary, len(messages))
	for i, msg := range messages {
		summaries[i] = &MessageSummary{
			ID:        msg.ID,
			From:      msg.From,
			To:        msg.To,
			Subject:   messageSubject(msg.Data),
			Status:    string(msg.Status),
			CreatedAt: msg.CreatedAt,
		}
	}

	s.sendJSON(w, http.StatusOK, DLQResponse{
		Stats:    stats,
		Messages: summaries,
	})
}

// handleDLQGet handles GET /api/v1/dlq/{id}
func (s *Server) handleDLQGet(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		s.sendError(w, http.StatusBadRequest, "id is required")
		return
	}

	if s.boltStorage == nil {
		s.sendError(w, http.StatusNotImplemented, "DLQ not supported with this storage backend")
		return
	}
	storage := s.boltStorage

	msg, err := storage.GetFromDLQ(r.Context(), id)
	if err != nil {
		s.logger.Error("failed to get DLQ message", "id", id, "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to get DLQ message")
		return
	}

	if msg == nil {
		s.sendError(w, http.StatusNotFound, "Message not found in DLQ")
		return
	}

	s.sendJSON(w, http.StatusOK, StatusResponse{
		ID:         msg.ID,
		Status:     string(msg.Status),
		From:       msg.From,
		To:         msg.To,
		CreatedAt:  msg.CreatedAt,
		UpdatedAt:  msg.UpdatedAt,
		RetryCount: msg.RetryCount,
		LastError:  msg.LastError,
	})
}

// handleDLQRetry handles POST /api/v1/dlq/{id}/retry
func (s *Server) handleDLQRetry(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		s.sendError(w, http.StatusBadRequest, "id is required")
		return
	}

	if s.boltStorage == nil {
		s.sendError(w, http.StatusNotImplemented, "DLQ not supported with this storage backend")
		return
	}
	storage := s.boltStorage

	if err := storage.RetryFromDLQ(r.Context(), id); err != nil {
		s.logger.Error("failed to retry DLQ message", "id", id, "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to retry message")
		return
	}

	s.logger.Info("message retried from DLQ", "id", id)
	s.sendJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "Message moved to pending queue",
	})
}

// handleDLQDelete handles DELETE /api/v1/dlq/{id}
func (s *Server) handleDLQDelete(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "" {
		s.sendError(w, http.StatusBadRequest, "id is required")
		return
	}

	if s.boltStorage == nil {
		s.sendError(w, http.StatusNotImplemented, "DLQ not supported with this storage backend")
		return
	}
	storage := s.boltStorage

	if err := storage.DeleteFromDLQ(r.Context(), id); err != nil {
		s.logger.Error("failed to delete DLQ message", "id", id, "error", err)
		s.sendError(w, http.StatusInternalServerError, "Failed to delete message")
		return
	}

	s.logger.Info("message deleted from DLQ", "id", id)
	w.WriteHeader(http.StatusNoContent)
}

// parseAddress parses a single address and rejects ones that are valid by
// RFC 5322 but unsafe on the SMTP envelope. net/mail unquotes the local part,
// so `"x> NOTIFY=SUCCESS"@example.com` would become `x> NOTIFY=SUCCESS@example.com`
// and smuggle parameters into MAIL FROM / RCPT TO.
func parseAddress(s string) (*mail.Address, error) {
	addr, err := mail.ParseAddress(s)
	if err != nil {
		return nil, err
	}
	if strings.Count(addr.Address, "@") != 1 {
		return nil, fmt.Errorf("address must contain exactly one @")
	}
	for _, r := range addr.Address {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`<>"\()[],;:`, r) {
			return nil, fmt.Errorf("address contains forbidden character %q", r)
		}
	}
	return addr, nil
}
