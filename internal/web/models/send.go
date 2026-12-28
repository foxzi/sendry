package models

import (
	"time"

	"github.com/foxzi/sendry/internal/web/stats"
)

// Send represents a single email send through the API
type Send struct {
	ID           string     `json:"id"`
	APIKeyID     string     `json:"api_key_id,omitempty"`
	FromAddress  string     `json:"from_address"`
	ToAddresses  string     `json:"to_addresses"`  // JSON array
	CCAddresses  string     `json:"cc_addresses"`  // JSON array
	BCCAddresses string     `json:"bcc_addresses"` // JSON array
	Subject      string     `json:"subject"`
	TemplateID   string     `json:"template_id,omitempty"`
	SenderDomain string     `json:"sender_domain"`
	ServerName   string     `json:"server_name"`
	ServerMsgID  string     `json:"server_msg_id,omitempty"`
	Status       string     `json:"status"` // pending, queued, sent, failed
	ErrorMessage string     `json:"error_message,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	SentAt       *time.Time `json:"sent_at,omitempty"`
	ClientIP     string     `json:"client_ip,omitempty"`
	Kind         string     `json:"kind"`                // api or test
	OpenedAt     *time.Time `json:"opened_at,omitempty"` // first non-machine open
	OpenCount    int        `json:"open_count"`
	ClickedAt    *time.Time `json:"clicked_at,omitempty"` // first non-machine click
	ClickCount   int        `json:"click_count"`
}

// Send kinds: how the email got to the MTA
const (
	SendKindAPI  = "api"  // through the panel API
	SendKindTest = "test" // a test email sent from the panel
)

// SendStatus constants
const (
	SendStatusPending = "pending"
	SendStatusQueued  = "queued" // accepted by the MTA, delivery not confirmed yet
	SendStatusSent    = "sent"   // delivered by the MTA
	SendStatusFailed  = "failed"
)

// SendFilter for listing sends
type SendFilter struct {
	APIKeyID      string
	Status        string
	SenderDomain  string
	ServerName    string
	TemplateID    string
	Kind          string     // "", api or test
	FromDate      *time.Time // created at or after
	ToDate        *time.Time // created before
	Search        string     // Search in from/to/subject
	SearchSubject bool       // Search looks in the subject only
	ErrorType     stats.ErrorType
	Opened        string // engagement filter: "", "yes", "no"
	Clicked       string // engagement filter: "", "yes", "no"
	Limit         int
	Offset        int
}

// SendStats aggregated statistics
type SendStats struct {
	Total   int `json:"total"`
	Pending int `json:"pending"`
	Queued  int `json:"queued"`
	Sent    int `json:"sent"`
	Failed  int `json:"failed"`
	Opened  int `json:"opened"`  // sends opened at least once, machine opens aside
	Clicked int `json:"clicked"` // the same for clicks
}

// SendWithDetails includes additional info for display
type SendWithDetails struct {
	Send
	APIKeyName   string `json:"api_key_name,omitempty"`
	TemplateName string `json:"template_name,omitempty"`
}
