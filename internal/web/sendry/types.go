package sendry

import (
	"encoding/json"
	"time"
)

// ErrorResponse represents an API error
type ErrorResponse struct {
	Error string `json:"error"`
}

// HealthResponse represents health check response
type HealthResponse struct {
	Status  string      `json:"status"`
	Version string      `json:"version"`
	Uptime  string      `json:"uptime"`
	Queue   *QueueStats `json:"queue,omitempty"`
}

// ServerInfoResponse is the response of GET /api/v1/server: the MTA's
// hostname and the source addresses its outgoing mail leaves from
type ServerInfoResponse struct {
	Hostname string `json:"hostname"`
	IPv4     string `json:"ipv4,omitempty"`
	IPv6     string `json:"ipv6,omitempty"`
}

// QueueStats represents queue statistics; fields mirror queue.QueueStats on the MTA.
type QueueStats struct {
	Pending   int `json:"pending"`
	Sending   int `json:"sending"`
	Delivered int `json:"delivered"`
	Failed    int `json:"failed"`
	Deferred  int `json:"deferred"`
	Total     int `json:"total"`
}

// Waiting is the number of messages still to be delivered: new, being sent
// and waiting for a retry. Delivered and failed ones are history.
func (s *QueueStats) Waiting() int {
	if s == nil {
		return 0
	}
	return s.Pending + s.Sending + s.Deferred
}

// SendRequest represents email send request
type SendRequest struct {
	From    string            `json:"from"`
	To      []string          `json:"to"`
	CC      []string          `json:"cc,omitempty"`
	BCC     []string          `json:"bcc,omitempty"`
	Subject string            `json:"subject"`
	Body    string            `json:"body,omitempty"`
	HTML    string            `json:"html,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// SendResponse represents send response
type SendResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// StatusResponse represents message status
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

// QueueResponse represents queue response
type QueueResponse struct {
	Stats    *QueueStats       `json:"stats"`
	Messages []*MessageSummary `json:"messages"`
}

// Waiting returns the messages still to be delivered. An MTA older than the
// panel also lists the delivered and failed ones it keeps as history.
func (q *QueueResponse) Waiting() []*MessageSummary {
	out := make([]*MessageSummary, 0, len(q.Messages))
	for _, m := range q.Messages {
		if m != nil && m.Status != "delivered" && m.Status != "failed" {
			out = append(out, m)
		}
	}
	return out
}

// MessageSummary represents a message summary
type MessageSummary struct {
	ID        string    `json:"id"`
	From      string    `json:"from"`
	To        []string  `json:"to"`
	Subject   string    `json:"subject,omitempty"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// DLQResponse represents DLQ response
type DLQResponse struct {
	Stats    *DLQStats         `json:"stats"`
	Messages []*MessageSummary `json:"messages"`
}

// DLQStats represents DLQ statistics
type DLQStats struct {
	Total int `json:"total"`
}

// DomainsListResponse represents domains list
type DomainsListResponse struct {
	Domains []*Domain `json:"domains"`
}

// Domain represents a domain configuration
type Domain struct {
	Domain      string        `json:"domain"`
	DKIM        *DKIMConfig   `json:"dkim,omitempty"`
	TLS         *TLSConfig    `json:"tls,omitempty"`
	RateLimit   *RateLimitCfg `json:"rate_limit,omitempty"`
	Mode        string        `json:"mode"`
	DefaultFrom string        `json:"default_from,omitempty"`
	RedirectTo  []string      `json:"redirect_to,omitempty"`
	BCCTo       []string      `json:"bcc_to,omitempty"`
}

// DKIMConfig represents DKIM configuration
type DKIMConfig struct {
	Enabled  bool   `json:"Enabled"`
	Selector string `json:"Selector"`
	KeyFile  string `json:"KeyFile,omitempty"`
}

// TLSConfig represents TLS configuration
type TLSConfig struct {
	Required bool `json:"required"`
}

// RateLimitCfg represents a domain's rate limits.
//
// MTAs up to 0.4.x read and write these fields as MessagesPerHour etc. (no
// JSON names on their config struct) and ignore messages_per_hour, so domain
// limits deployed from the panel never reached them. Later MTAs use the
// documented snake_case names. Until every server is upgraded the panel
// writes both spellings and reads either.
type RateLimitCfg struct {
	MessagesPerHour      int `json:"messages_per_hour"`
	MessagesPerDay       int `json:"messages_per_day"`
	RecipientsPerMessage int `json:"recipients_per_message"`
}

type rateLimitWire struct {
	MessagesPerHour      *int `json:"messages_per_hour,omitempty"`
	MessagesPerDay       *int `json:"messages_per_day,omitempty"`
	RecipientsPerMessage *int `json:"recipients_per_message,omitempty"`
	LegacyHour           *int `json:"MessagesPerHour,omitempty"`
	LegacyDay            *int `json:"MessagesPerDay,omitempty"`
	LegacyRecipients     *int `json:"RecipientsPerMessage,omitempty"`
}

// MarshalJSON writes both the documented and the legacy field names.
func (c RateLimitCfg) MarshalJSON() ([]byte, error) {
	return json.Marshal(rateLimitWire{
		MessagesPerHour: &c.MessagesPerHour, MessagesPerDay: &c.MessagesPerDay, RecipientsPerMessage: &c.RecipientsPerMessage,
		LegacyHour: &c.MessagesPerHour, LegacyDay: &c.MessagesPerDay, LegacyRecipients: &c.RecipientsPerMessage,
	})
}

// UnmarshalJSON reads the documented names, falling back to the legacy ones.
func (c *RateLimitCfg) UnmarshalJSON(data []byte) error {
	var w rateLimitWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	pick := func(v, legacy *int) int {
		if v != nil {
			return *v
		}
		if legacy != nil {
			return *legacy
		}
		return 0
	}
	*c = RateLimitCfg{
		MessagesPerHour:      pick(w.MessagesPerHour, w.LegacyHour),
		MessagesPerDay:       pick(w.MessagesPerDay, w.LegacyDay),
		RecipientsPerMessage: pick(w.RecipientsPerMessage, w.LegacyRecipients),
	}
	return nil
}

// DomainCreateRequest represents domain create/update request
type DomainCreateRequest struct {
	Domain      string        `json:"domain,omitempty"`
	DKIM        *DKIMConfig   `json:"dkim,omitempty"`
	TLS         *TLSConfig    `json:"tls,omitempty"`
	RateLimit   *RateLimitCfg `json:"rate_limit,omitempty"`
	Mode        string        `json:"mode,omitempty"`
	DefaultFrom string        `json:"default_from,omitempty"`
	RedirectTo  []string      `json:"redirect_to,omitempty"`
	BCCTo       []string      `json:"bcc_to,omitempty"`
}

// DomainUpdateRequest is alias for DomainCreateRequest
type DomainUpdateRequest = DomainCreateRequest

// DKIMUploadRequest represents DKIM upload request
type DKIMUploadRequest struct {
	Domain     string `json:"domain"`
	Selector   string `json:"selector"`
	PrivateKey string `json:"private_key"`
}

// DKIMResponse represents DKIM generation/upload response
type DKIMResponse struct {
	Domain    string `json:"domain"`
	Selector  string `json:"selector"`
	DNSName   string `json:"dns_name"`
	DNSRecord string `json:"dns_record"`
	KeyFile   string `json:"key_file"`
}

// IPCheckResult represents IP DNSBL check result
type IPCheckResult struct {
	IP      string         `json:"ip"`
	Results []DNSBLResult  `json:"results"`
	Summary IPCheckSummary `json:"summary"`
}

// DNSBLResult represents a single DNSBL check result
type DNSBLResult struct {
	DNSBL       DNSBLInfo `json:"dnsbl"`
	Listed      bool      `json:"listed"`
	ReturnCodes []string  `json:"return_codes,omitempty"`
	Error       string    `json:"error,omitempty"`
}

// DNSBLInfo represents DNSBL service info
type DNSBLInfo struct {
	Name        string `json:"name"`
	Zone        string `json:"zone"`
	Description string `json:"description"`
}

// IPCheckSummary represents IP check summary
type IPCheckSummary struct {
	Clean  int `json:"clean"`
	Listed int `json:"listed"`
	Errors int `json:"errors"`
}

// SandboxMessage is a message captured by a server for a domain that is not
// in production mode
type SandboxMessage struct {
	ID           string    `json:"id"`
	From         string    `json:"from"`
	To           []string  `json:"to"`
	OriginalTo   []string  `json:"original_to,omitempty"`
	Subject      string    `json:"subject"`
	Domain       string    `json:"domain"`
	Mode         string    `json:"mode"`
	CapturedAt   time.Time `json:"captured_at"`
	SimulatedErr string    `json:"simulated_error,omitempty"`
}
