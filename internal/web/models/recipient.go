package models

import (
	"strings"
	"time"
	"unicode"
)

// RecipientList represents a list of email recipients
type RecipientList struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	SourceType  string    `json:"source_type"` // manual, csv, api
	TotalCount  int       `json:"total_count"`
	ActiveCount int       `json:"active_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`

	// ReviewedAt and ReviewedBy: a person confirmed the recipients in the
	// panel (nil: never). Changes through MCP made after it need a new review.
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`
	ReviewedBy string     `json:"reviewed_by,omitempty"`
	// MCPChangedAt is when the list or its recipients were last changed
	// through MCP (nil: never). It needs a review newer than it.
	MCPChangedAt *time.Time `json:"mcp_changed_at,omitempty"`
	// MCPCreatedBy is the user whose MCP token created the list ("" for the
	// panel). Only written on create; the queries do not read it.
	MCPCreatedBy string `json:"-"`

	// UsedBy is filled by the pages with a delete button: the campaigns sent
	// to the list, which keep it from being deleted.
	UsedBy []CampaignRef `json:"-"`
}

// CampaignRef names a campaign for a link to it.
type CampaignRef struct {
	ID   string
	Name string
}

// Recipient represents a single email recipient
type Recipient struct {
	ID        string    `json:"id"`
	ListID    string    `json:"list_id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Variables string    `json:"variables"` // JSON
	Tags      string    `json:"tags"`      // JSON array
	Status    string    `json:"status"`    // active, unsubscribed, bounced, complained, blocked
	CreatedAt time.Time `json:"created_at"`
}

// RecipientListFilter for filtering recipient lists
type RecipientListFilter struct {
	Search string
	Limit  int
	Offset int
}

// RecipientFilter for filtering recipients within a list
type RecipientFilter struct {
	ListID string
	Search string
	Status string
	Tag    string
	Limit  int
	Offset int
}

// RecipientImportResult holds the result of an import operation
type RecipientImportResult struct {
	Total    int      `json:"total"`
	Imported int      `json:"imported"`
	Skipped  int      `json:"skipped"`
	Errors   []string `json:"errors,omitempty"`
	// Statuses counts the imported rows by the status given in the file
	// (rows without a status column count as active)
	Statuses map[string]int `json:"statuses,omitempty"`
	// Variables lists the file columns saved as recipient variables
	Variables []string `json:"variables,omitempty"`
}

// ImportStatus maps a status from an imported file (an export of another
// mailing service, in English or Russian) to a recipient status. Empty is
// active; ok is false for a value it does not know, so that a row is never
// imported as active by mistake.
func ImportStatus(s string) (status string, ok bool) {
	v := strings.ToLower(strings.TrimSpace(s))
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(v, p) {
				return true
			}
		}
		return false
	}
	switch {
	case v == "":
		return RecipientStatusActive, true
	case has("unsub", "отпис", "opt-out", "optout", "opted out"):
		return RecipientStatusUnsubscribed, true
	case has("spam", "спам", "complain", "жалоб", "abuse"):
		return RecipientStatusComplained, true
	case has("block", "блок", "black", "черн", "чёрн", "ban", "suppress", "запрещ", "стоп"):
		return RecipientStatusBlocked, true
	case has("bounce", "недостав", "недоступ", "невалид", "invalid", "undeliver", "ошибк", "error",
		"не сущест", "несущест", "not exist", "возврат"):
		return RecipientStatusBounced, true
	// "inactive", "unconfirmed" and the like are not "active"
	case has("inactiv", "неактив", "nonactiv", "unconfirm", "не подтв", "неподтв", "неподпис", "unverif",
		"pending", "ожида"):
		return "", false
	// a negated status ("Not active", "Не подписан", "non-subscribed") is not "active"
	case negated(v):
		return "", false
	case has("active", "активн", "subscribed", "подписан", "confirmed", "подтвержд", "valid") ||
		v == "1" || v == "true" || v == "yes" || v == "да":
		return RecipientStatusActive, true
	}
	return "", false
}

// negated reports whether a status value has a negation word: "not", "no",
// "non", "не", "нет" as a separate word (also "non-active", "not_subscribed").
func negated(v string) bool {
	words := strings.FieldsFunc(v, func(r rune) bool { return !unicode.IsLetter(r) })
	for _, w := range words {
		switch w {
		case "not", "no", "non", "не", "нет":
			return true
		}
	}
	return false
}

// RecipientMembership is one address book (recipient list) an email address
// is in, with its status there.
type RecipientMembership struct {
	RecipientID string
	ListID      string
	ListName    string
	Email       string // filled by the search over all lists
	Name        string // same
	Status      string
	CreatedAt   time.Time
}

// RecipientMessage is one campaign message addressed to an email address
// (a send job item), with the campaign and the address book it went through.
type RecipientMessage struct {
	ItemID         string
	JobID          string
	CampaignID     string
	CampaignName   string
	ListID         string
	ListName       string
	VariantName    string
	Status         string // job item status: pending, queued, sent, failed, skipped
	Error          string
	At             time.Time // sent, else queued, else created
	OpenedAt       *time.Time
	OpenCount      int
	ClickedAt      *time.Time
	ClickCount     int
	UnsubscribedAt *time.Time
	EventTotal     int // all engagement events of the message, shown or not
}

// RecipientTotals sums the campaign messages addressed to an email address.
type RecipientTotals struct {
	Messages int        // job items in any state, skipped ones included
	Sent     int        // handed over to the recipient's server
	Opened   int        // messages opened at least once
	Clicked  int        // messages clicked at least once
	LastSent *time.Time // latest sent_at
}

// RecipientEvent is an engagement event of an email address with the name of
// the campaign it came from.
type RecipientEvent struct {
	EmailEvent
	CampaignName string
}
