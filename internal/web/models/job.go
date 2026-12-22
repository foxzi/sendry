package models

import (
	"time"

	"github.com/foxzi/sendry/internal/web/stats"
)

// SendJob represents a campaign send job
type SendJob struct {
	ID              string     `json:"id"`
	CampaignID      string     `json:"campaign_id"`
	CampaignName    string     `json:"campaign_name,omitempty"` // joined field
	RecipientListID string     `json:"recipient_list_id"`
	ListName        string     `json:"list_name,omitempty"` // joined field
	Status          string     `json:"status"`              // draft, scheduled, running, paused, completed, failed, cancelled
	ScheduledAt     *time.Time `json:"scheduled_at,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
	Servers         string     `json:"servers"`  // JSON array of server names
	Strategy        string     `json:"strategy"` // server distribution: round-robin, random, weighted
	Stats           string     `json:"stats"`    // JSON with stats
	DryRun          bool       `json:"dry_run"`
	DryRunLimit     int        `json:"dry_run_limit"`
	// SkippedUnsubscribed is how many recipients of the job were not sent to
	// because they unsubscribed in the list (at job start or while it ran)
	SkippedUnsubscribed int `json:"skipped_unsubscribed"`
	// TrackOpens is the campaign's open tracking when the job was created, so
	// a later change of the campaign does not rewrite the job's open rate
	TrackOpens bool `json:"track_opens"`
	// Segment is the JSON of the conditions the list was narrowed with when
	// the items were built (models.Segment); "" for the whole list
	Segment string `json:"segment,omitempty"`
	// MCPUserID is the user whose MCP token launched the job; "" for a launch
	// from the panel. The MCP pilot limit counts these.
	MCPUserID string `json:"-"`
	// AB is the A/B test of the launch; AB.Enabled() false without one
	AB        ABTest    `json:"ab"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SendJobItem represents a single email in a send job
type SendJobItem struct {
	ID                 string `json:"id"`
	JobID              string `json:"job_id"`
	RecipientID        string `json:"recipient_id"`
	Email              string `json:"email,omitempty"`               // joined field
	RecipientName      string `json:"recipient_name,omitempty"`      // joined field
	RecipientVariables string `json:"recipient_variables,omitempty"` // joined field (JSON)
	VariantID          string `json:"variant_id"`
	VariantName        string `json:"variant_name,omitempty"` // joined field
	ServerName         string `json:"server_name"`
	Status             string `json:"status"` // pending, queued, sent, failed, skipped, held
	// ABFinal: the item is of the final part of an A/B test (sent the winner),
	// not of the test part
	ABFinal        bool       `json:"ab_final,omitempty"`
	SendryMsgID    string     `json:"sendry_msg_id"`
	Error          string     `json:"error"`
	QueuedAt       *time.Time `json:"queued_at,omitempty"`
	SentAt         *time.Time `json:"sent_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	OpenedAt       *time.Time `json:"opened_at,omitempty"` // first non-machine open
	OpenCount      int        `json:"open_count"`
	ClickedAt      *time.Time `json:"clicked_at,omitempty"` // first non-machine click
	ClickCount     int        `json:"click_count"`
	UnsubscribedAt *time.Time `json:"unsubscribed_at,omitempty"`
}

// Job item statuses. Skipped is terminal: the recipient is no longer active
// in the list (unsubscribed, bounced, deleted), the reason is in Error.
const (
	JobItemStatusPending = "pending"
	JobItemStatusQueued  = "queued"
	JobItemStatusSent    = "sent"
	JobItemStatusFailed  = "failed"
	JobItemStatusSkipped = "skipped"
)

// Reasons stored in the error of skipped job items
const (
	SkipReasonUnsubscribed = "recipient unsubscribed"
	SkipReasonDeleted      = "recipient deleted"
)

// SkipReason returns the reason for skipping a recipient with this status
// (recipients.status); "" means the recipient is active and is sent to.
func SkipReason(recipientStatus string) string {
	switch recipientStatus {
	case "", "active":
		return ""
	case RecipientStatusUnsubscribed:
		return SkipReasonUnsubscribed
	default:
		return "recipient " + recipientStatus
	}
}

// JobStats holds aggregated job statistics
type JobStats struct {
	Total   int `json:"total"`
	Pending int `json:"pending"`
	Queued  int `json:"queued"`
	Sent    int `json:"sent"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
	// Held items wait for the winner of an A/B test
	Held int `json:"held"`
}

// Progress returns the share of items in a final state (sent, failed, skipped), 0-100
func (s JobStats) Progress() int {
	if s.Total == 0 {
		return 0
	}
	return (s.Sent + s.Failed + s.Skipped) * 100 / s.Total
}

// JobListFilter for filtering jobs
type JobListFilter struct {
	CampaignID string
	Status     string
	Limit      int
	Offset     int
}

// JobItemFilter for filtering job items
type JobItemFilter struct {
	JobID     string
	Status    string
	ErrorType stats.ErrorType
	// Engagement filters: "", "yes", "no"
	Opened  string
	Clicked string
	// Recent orders by last activity (sent, else queued), newest first
	Recent bool
	Limit  int
	Offset int
}

// ErrorCount is the number of job items or sends with the same error text and status
type ErrorCount struct {
	Error  string
	Status string
	Count  int
}

// JobVariantTemplate is the template source of a variant frozen when the job
// sent its first message, so later edits of the template do not change the
// mail (and the data-sl link numbers) of a running job.
type JobVariantTemplate struct {
	VariantID       string
	TemplateID      string
	TemplateVersion int
	Subject         string
	Preheader       string
	HTML            string // numbered (data-sl), not rendered
	Text            string
}

// JobCampaignSettings is what a job takes from the campaign when it sends its
// first email and keeps for all its mail: edits of the campaign afterwards do
// not change a launch in progress. Written once per job.
type JobCampaignSettings struct {
	CampaignID  string `json:"campaign_id"`
	Name        string `json:"name"` // utm_campaign
	FromEmail   string `json:"from_email"`
	FromName    string `json:"from_name"`
	ReplyTo     string `json:"reply_to"`
	Variables   string `json:"variables"` // JSON object
	TrackOpens  bool   `json:"track_opens"`
	TrackClicks bool   `json:"track_clicks"`
	AddUTM      bool   `json:"add_utm"`
	// SubjectOverrides is the subject override of each variant, by variant id
	SubjectOverrides map[string]string `json:"subject_overrides"`
	// GlobalVariables are the panel's global variables (with current_year) as
	// they were at the freeze; nil in a snapshot that did not store them
	GlobalVariables map[string]string `json:"global_variables,omitempty"`
}

// NewJobCampaignSettings takes the settings of a campaign and its variants as they are now.
func NewJobCampaignSettings(c *Campaign, variants []CampaignVariant) *JobCampaignSettings {
	s := &JobCampaignSettings{
		CampaignID: c.ID, Name: c.Name, FromEmail: c.FromEmail, FromName: c.FromName, ReplyTo: c.ReplyTo,
		Variables: c.Variables, TrackOpens: c.TrackOpens, TrackClicks: c.TrackClicks, AddUTM: c.AddUTM,
		SubjectOverrides: map[string]string{},
	}
	for _, v := range variants {
		s.SubjectOverrides[v.ID] = v.SubjectOverride
	}
	return s
}

// Campaign returns the campaign as the job froze it.
func (s *JobCampaignSettings) Campaign() *Campaign {
	return &Campaign{
		ID: s.CampaignID, Name: s.Name, FromEmail: s.FromEmail, FromName: s.FromName, ReplyTo: s.ReplyTo,
		Variables: s.Variables, TrackOpens: s.TrackOpens, TrackClicks: s.TrackClicks, AddUTM: s.AddUTM,
	}
}
