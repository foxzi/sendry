package repository

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

// JobRecipients returns the active recipients of a list to send a job to, in
// list order, at most limit of them (0 = all), and the recipients unsubscribed
// in the list that were passed over to get them. With a segment only the
// recipients matching it are looked at. With a limit only the unsubscribed
// recipients met before the limit is reached are returned.
func (r *RecipientRepository) JobRecipients(listID string, seg *models.Segment, limit int) ([]models.Recipient, []models.Recipient, error) {
	rows, err := r.StreamSegment(listID, seg)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	recipients := []models.Recipient{}
	var unsubscribed []models.Recipient
	for rows.Next() {
		if limit > 0 && len(recipients) >= limit {
			break
		}
		rec, err := r.ScanRecipient(rows)
		if err != nil {
			return nil, nil, err
		}
		switch models.SkipReason(rec.Status) {
		case "":
			recipients = append(recipients, *rec)
		case models.SkipReasonUnsubscribed:
			unsubscribed = append(unsubscribed, *rec)
		}
	}
	return recipients, unsubscribed, rows.Err()
}

// JobItemPlan says how the items of a launch are built.
type JobItemPlan struct {
	Variants []models.CampaignVariant // the active versions, at least one
	Servers  []string                 // at least one
	// Rules narrow Servers to those preferred for mail from From to the recipient
	From  string
	Rules models.DeliveryRules
	// ServerPicker makes the function that yields the index of the next
	// item's server; each set of preferred servers has its own rotation
	ServerPicker func(servers []string) func() int
	// NextVariant yields the index in Variants of the next test item's
	// version; versions are split evenly
	NextVariant func() int
	// InTest marks the recipients of the test part of an A/B test; nil means
	// everybody is in it. The others become held items of the final part.
	InTest []bool
}

// BuildJobItems builds the items of a launch: one per active recipient with
// the version and server assigned, and skipped items for the unsubscribed
// recipients passed over, so skips are counted per recipient like everything
// else. The items have no JobID yet.
func BuildJobItems(recipients, unsubscribed []models.Recipient, p JobItemPlan) []models.SendJobItem {
	items := make([]models.SendJobItem, len(recipients), len(recipients)+len(unsubscribed))
	pickers := map[string]func() int{}
	for i, recipient := range recipients {
		servers := p.Rules.Prefer(p.Servers, p.From, recipient.Email)
		key := strings.Join(servers, "\n")
		if pickers[key] == nil {
			pickers[key] = p.ServerPicker(servers)
		}
		items[i] = models.SendJobItem{
			RecipientID: recipient.ID,
			ServerName:  servers[pickers[key]()],
		}
		if p.InTest == nil || p.InTest[i] {
			items[i].VariantID = p.Variants[p.NextVariant()].ID
		} else {
			items[i].Status = models.JobItemStatusHeld
			items[i].ABFinal = true
		}
	}
	for _, recipient := range unsubscribed {
		items = append(items, models.SendJobItem{
			RecipientID: recipient.ID,
			VariantID:   p.Variants[0].ID,
			ServerName:  p.Servers[0],
			Status:      models.JobItemStatusSkipped,
			Error:       models.SkipReasonUnsubscribed,
		})
	}
	return items
}

// RotateIndex returns a function that yields 0..n-1 in turn.
func RotateIndex(n int) func() int {
	i := -1
	return func() int {
		i = (i + 1) % n
		return i
	}
}

// Why a guarded launch was refused.
type LaunchReason int

const (
	LaunchUnfinished      LaunchReason = iota + 1 // the campaign has a launch that is scheduled, running or paused
	LaunchListFromMCP                             // the list was created or changed through MCP
	LaunchListRecentPilot                         // the list had a pilot lately
	LaunchPilotQuota                              // the user started too many pilots through MCP lately
)

// LaunchRefused is the error of a guarded launch that must not start.
type LaunchRefused struct {
	Reason     LaunchReason
	JobID      string        // LaunchUnfinished: the job in the way
	Status     string        // and its status
	RetryAfter time.Duration // LaunchListRecentPilot, LaunchPilotQuota
}

func (e *LaunchRefused) Error() string { return fmt.Sprintf("launch refused (reason %d)", e.Reason) }

// LaunchGuard holds the rules checked inside the transaction that starts a
// job, so two concurrent launches cannot both pass them.
type LaunchGuard struct {
	// OneAtATime refuses a launch while the campaign has another that is
	// scheduled, running or paused.
	OneAtATime bool
	// ListNotFromMCP refuses a list that was created or changed through MCP
	// (an audit entry of the list with source mcp) after the last review of
	// a person (recipient_lists.reviewed_at).
	ListNotFromMCP bool
	// PilotListCooldown refuses a pilot to a list that had one (from the panel
	// or MCP) within this time; 0 = no rule.
	PilotListCooldown time.Duration
	// MCPPilotsPerUser refuses a pilot when the user (job.MCPUserID) started
	// this many through MCP within MCPPilotWindow; 0 = no rule.
	MCPPilotsPerUser int
	MCPPilotWindow   time.Duration
}

// LaunchJob creates a job with its items and starts it, in one transaction:
// a job is never left without items, in draft, or half-built. With a
// ScheduledAt the job is left scheduled, otherwise it is set running (the
// worker picks it up). skippedUnsubscribed is the count shown on the job. The
// guard rules, if any, are checked first inside the same transaction; a
// refusal is a *LaunchRefused and nothing is stored.
func (r *JobRepository) LaunchJob(job *models.SendJob, items []models.SendJobItem, skippedUnsubscribed int, g *LaunchGuard) error {
	return r.LaunchJobFrozen(job, items, skippedUnsubscribed, g, nil)
}

// FrozenTemplate is a template source to freeze for a version of a launch.
type FrozenTemplate struct {
	Snapshot *models.JobVariantSnapshot // JobID is set by the launch
	Source   *models.JobVariantTemplate
}

// LaunchFreeze says what a launch freezes when it is stored, scheduled ones
// too: the campaign settings and the template sources the person approved, so
// an edit before the first email does not change the mail. Both are
// write-once, so the worker and the start of a scheduled job keep them; a
// reschedule in the panel drops them.
type LaunchFreeze struct {
	Templates []FrozenTemplate
}

// LaunchJobFrozen is LaunchJob that also freezes, in the same transaction, the
// campaign settings and the given template sources (freeze may be nil).
func (r *JobRepository) LaunchJobFrozen(job *models.SendJob, items []models.SendJobItem, skippedUnsubscribed int, g *LaunchGuard, freeze *LaunchFreeze) error {
	tx, err := r.db.Begin() // takes the write lock (_txlock=immediate)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if g != nil {
		if err := checkLaunchGuard(tx, job, g); err != nil {
			return err
		}
	}
	if job.ScheduledAt != nil {
		job.Status = "scheduled"
	}
	if err := insertJob(tx, job); err != nil {
		return err
	}
	for i := range items {
		items[i].JobID = job.ID
	}
	if err := insertItems(tx, items); err != nil {
		return fmt.Errorf("failed to create job items: %w", err)
	}
	if skippedUnsubscribed > 0 {
		if _, err := tx.Exec("UPDATE send_jobs SET skipped_unsubscribed = ?, updated_at = ? WHERE id = ?",
			skippedUnsubscribed, time.Now().UTC(), job.ID); err != nil {
			return err
		}
	}
	if job.ScheduledAt == nil {
		if err := setJobStatus(tx, job.ID, "running"); err != nil {
			return err
		}
		job.Status = "running"
		// the campaign settings are frozen the moment the job starts
		if err := freezeJobSettings(tx, job.ID); err != nil {
			return err
		}
	}
	if freeze != nil {
		if err := freezeJobSettings(tx, job.ID); err != nil { // write-once
			return err
		}
		for _, t := range freeze.Templates {
			t.Snapshot.JobID = job.ID
			if err := freezeVariantTemplate(tx, t.Snapshot, t.Source, true); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func checkLaunchGuard(tx execer, job *models.SendJob, g *LaunchGuard) error {
	now := time.Now()
	if g.OneAtATime {
		var id, status string
		err := tx.QueryRow(`SELECT id, status FROM send_jobs
			WHERE campaign_id = ? AND status IN ('scheduled', 'running', 'paused') ORDER BY created_at LIMIT 1`, job.CampaignID).Scan(&id, &status)
		if err == nil {
			return &LaunchRefused{Reason: LaunchUnfinished, JobID: id, Status: status}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if g.ListNotFromMCP {
		// the mark is recipient_lists.mcp_changed_at, set with the change by
		// the MCP tools only; changes with an API key do not mark a list
		// (TestAPIChangeDoesNotBlockPilot)
		pending, err := mcpChangesUnreviewed(tx, job.RecipientListID)
		if err != nil {
			return err
		}
		if pending {
			return &LaunchRefused{Reason: LaunchListFromMCP}
		}
	}
	if g.PilotListCooldown > 0 {
		oldest, n, err := oldestPilot(tx, `recipient_list_id = ?`, g.PilotListCooldown, now, job.RecipientListID)
		if err != nil {
			return err
		}
		if n > 0 {
			return &LaunchRefused{Reason: LaunchListRecentPilot, RetryAfter: oldest.Add(g.PilotListCooldown).Sub(now)}
		}
	}
	if g.MCPPilotsPerUser > 0 {
		oldest, n, err := oldestPilot(tx, `mcp_user_id = ?`, g.MCPPilotWindow, now, job.MCPUserID)
		if err != nil {
			return err
		}
		if n >= g.MCPPilotsPerUser {
			return &LaunchRefused{Reason: LaunchPilotQuota, RetryAfter: oldest.Add(g.MCPPilotWindow).Sub(now)}
		}
	}
	return nil
}

// oldestPilot counts the pilots matching where within the window and returns
// the creation time of the oldest of them.
func oldestPilot(tx execer, where string, window time.Duration, now time.Time, arg string) (time.Time, int, error) {
	since := now.Add(-window)
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM send_jobs WHERE dry_run = 1 AND `+where+` AND created_at > ?`, arg, since).Scan(&n); err != nil {
		return time.Time{}, 0, err
	}
	if n == 0 {
		return now, 0, nil
	}
	var oldest time.Time
	if err := tx.QueryRow(`SELECT created_at FROM send_jobs WHERE dry_run = 1 AND `+where+` AND created_at > ? ORDER BY created_at LIMIT 1`, arg, since).Scan(&oldest); err != nil {
		return time.Time{}, 0, err
	}
	return oldest, n, nil
}
