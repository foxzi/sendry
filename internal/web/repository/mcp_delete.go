package repository

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

// Deleting through MCP is narrower than deleting in the panel: only an object
// that a user's own MCP token created (mcp_created_by) may be deleted, and only
// while nothing refers to it and no send history would go with it. The
// rules are enforced here, inside the transaction that deletes, so a caller
// cannot skip them; the MCP tools add the preview and the number checks.

// MCPDeleteKind is the kind of object MCPDeleter works on.
type MCPDeleteKind string

const (
	MCPDeleteTemplate MCPDeleteKind = "template"
	MCPDeleteList     MCPDeleteKind = "recipient_list"
	MCPDeleteCampaign MCPDeleteKind = "campaign"
)

var (
	// ErrMCPDeleteNotFound: there is no such object.
	ErrMCPDeleteNotFound = errors.New("object not found")
	// ErrMCPDeleteNotOwned: the object was not created through MCP by this user.
	ErrMCPDeleteNotOwned = errors.New("not created through MCP by this user")
	// ErrMCPDeleteBlocked: something refers to the object or send history would go with it.
	ErrMCPDeleteBlocked = errors.New("deletion is blocked")
)

// MCPDeleteFacts is what deleting an object would touch, read in one snapshot.
type MCPDeleteFacts struct {
	Kind      MCPDeleteKind
	ID        string
	Name      string
	UpdatedAt time.Time
	// Owned: mcp_created_by is the asking user.
	Owned bool
	// FromMCP: some user created it through MCP (Owned tells whether it is this one).
	FromMCP bool

	// template
	Versions        int                  // saved versions, deleted with it
	PanelVersions   int                  // versions not saved through MCP: a person edited it
	UsedByCampaigns []models.CampaignRef // campaigns with a version that uses the template
	UsedWithHistory []models.CampaignRef // the part of them whose version was used by a launch: retired, never deleted
	SendsKept       int                  // single sends (API integrations, tests) that point at it

	// recipient list
	Recipients       int // all recipients, deleted with the list
	ActiveRecipients int
	NonActive        int                  // unsubscribed, bounced, complained or blocked: suppression data
	UnsubscribeRows  int                  // rows of the unsubscribe journal of the list
	ReviewedByPerson bool                 // a person marked the list as reviewed
	CampaignsSentTo  []models.CampaignRef // campaigns that have a launch to the list

	// campaign
	Variants int // template versions of the campaign, deleted with it
	Events   int // open/click events, deleted with it

	// list and campaign: something other than MCP wrote to it since MCP last did
	ChangedOutside bool

	// list and campaign: launches that refer to it, by status
	Jobs         int
	JobStatuses  map[string]int
	UnfinishedOn int // scheduled, running or paused launches
}

// Blocked reports whether the repository would refuse the deletion.
func (f *MCPDeleteFacts) Blocked() bool {
	switch f.Kind {
	case MCPDeleteTemplate:
		return len(f.UsedByCampaigns) > 0 || f.SendsKept > 0 || f.PanelVersions > 0
	case MCPDeleteList:
		return f.Jobs > 0 || f.NonActive > 0 || f.UnsubscribeRows > 0 || f.ReviewedByPerson || f.ChangedOutside
	case MCPDeleteCampaign:
		return f.Jobs > 0 || f.ChangedOutside
	}
	return true
}

// MCPDeleter reads and performs MCP deletions.
type MCPDeleter struct {
	db *sql.DB
}

func NewMCPDeleter(db *sql.DB) *MCPDeleter { return &MCPDeleter{db: db} }

type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

// Facts reads what the deletion of the object would touch. It returns
// ErrMCPDeleteNotFound when there is no such object.
func (d *MCPDeleter) Facts(kind MCPDeleteKind, id, userID string) (*MCPDeleteFacts, error) {
	return mcpDeleteFacts(d.db, kind, id, userID)
}

// Delete deletes the object in one transaction. check gets the facts as they
// are inside the transaction and may refuse by returning an error (the digest
// and count checks of the tools); nil check skips it. The ownership and
// "nothing refers to it" rules are checked here whatever check says.
// It returns the facts of what was deleted.
//
// audit builds the audit entry of the deletion; it is written in the same
// transaction, so a delete never commits without its audit row.
func (d *MCPDeleter) Delete(kind MCPDeleteKind, id, userID string, check func(*MCPDeleteFacts) error, audit func(*MCPDeleteFacts) *models.AuditLogEntry) (*MCPDeleteFacts, error) {
	tx, err := d.db.Begin() // takes the write lock (_txlock=immediate)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	f, err := mcpDeleteFacts(tx, kind, id, userID)
	if err != nil {
		return nil, err
	}
	if !f.Owned {
		return nil, ErrMCPDeleteNotOwned
	}
	if f.Blocked() {
		return nil, ErrMCPDeleteBlocked
	}
	if check != nil {
		if err := check(f); err != nil {
			return nil, err
		}
	}

	var res sql.Result
	switch kind {
	case MCPDeleteTemplate:
		res, err = tx.Exec("DELETE FROM templates WHERE id = ? AND mcp_created_by = ?", id, userID)
	case MCPDeleteList:
		res, err = tx.Exec("DELETE FROM recipient_lists WHERE id = ? AND mcp_created_by = ?", id, userID)
	case MCPDeleteCampaign:
		// email_events has no foreign key to campaigns; the panel deletes them too
		if _, err = tx.Exec("DELETE FROM email_events WHERE campaign_id = ?", id); err != nil {
			return nil, err
		}
		res, err = tx.Exec("DELETE FROM campaigns WHERE id = ? AND mcp_created_by = ?", id, userID)
	default:
		return nil, fmt.Errorf("unknown kind %q", kind)
	}
	if err != nil {
		if e := inUse(err); errors.Is(e, ErrInUse) {
			return nil, ErrMCPDeleteBlocked
		}
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrMCPDeleteNotFound
	}
	if audit != nil {
		if e := audit(f); e != nil {
			if _, err := tx.Exec(`
				INSERT INTO audit_log (user_id, user_email, action, entity_type, entity_id, details, ip_address, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				e.UserID, e.UserEmail, e.Action, e.EntityType, e.EntityID, e.Details, e.IPAddress, time.Now()); err != nil {
				return nil, fmt.Errorf("audit: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return f, nil
}

func mcpDeleteFacts(q rowQuerier, kind MCPDeleteKind, id, userID string) (*MCPDeleteFacts, error) {
	var table string
	switch kind {
	case MCPDeleteTemplate:
		table = "templates"
	case MCPDeleteList:
		table = "recipient_lists"
	case MCPDeleteCampaign:
		table = "campaigns"
	default:
		return nil, fmt.Errorf("unknown kind %q", kind)
	}
	f := &MCPDeleteFacts{Kind: kind, ID: id, JobStatuses: map[string]int{}}
	var creator string
	var updated sql.NullTime
	err := q.QueryRow("SELECT name, updated_at, mcp_created_by FROM "+table+" WHERE id = ?", id).Scan(&f.Name, &updated, &creator)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMCPDeleteNotFound
	}
	if err != nil {
		return nil, err
	}
	f.UpdatedAt = updated.Time
	f.FromMCP = creator != ""
	f.Owned = creator != "" && creator == userID

	count := func(query string, dst *int) error {
		return q.QueryRow(query, id).Scan(dst)
	}
	switch kind {
	case MCPDeleteTemplate:
		if err := count("SELECT COUNT(*) FROM template_versions WHERE template_id = ?", &f.Versions); err != nil {
			return nil, err
		}
		if err := count("SELECT COUNT(*) FROM sends WHERE template_id = ?", &f.SendsKept); err != nil {
			return nil, err
		}
		if err := count("SELECT COUNT(*) FROM template_versions WHERE template_id = ? AND COALESCE(created_by, '') NOT LIKE '% (MCP: %'", &f.PanelVersions); err != nil {
			return nil, err
		}
		if f.UsedByCampaigns, err = campaignRefs(q, `SELECT DISTINCT c.id, c.name FROM campaign_variants v
			JOIN campaigns c ON c.id = v.campaign_id WHERE v.template_id = ? ORDER BY c.name, c.id`, id); err != nil {
			return nil, err
		}
		if f.UsedWithHistory, err = campaignRefs(q, `SELECT DISTINCT c.id, c.name FROM campaign_variants v
			JOIN campaigns c ON c.id = v.campaign_id WHERE v.template_id = ?
			AND EXISTS (SELECT 1 FROM send_job_items i WHERE i.variant_id = v.id) ORDER BY c.name, c.id`, id); err != nil {
			return nil, err
		}
	case MCPDeleteList:
		if err := count("SELECT COUNT(*) FROM recipients WHERE list_id = ?", &f.Recipients); err != nil {
			return nil, err
		}
		if err := count("SELECT COUNT(*) FROM recipients WHERE list_id = ? AND COALESCE(status, 'active') = 'active'", &f.ActiveRecipients); err != nil {
			return nil, err
		}
		if err := count("SELECT COUNT(*) FROM recipients WHERE list_id = ? AND COALESCE(NULLIF(status, ''), 'active') != 'active'", &f.NonActive); err != nil {
			return nil, err
		}
		if err := count("SELECT COUNT(*) FROM unsubscribes WHERE list_id = ?", &f.UnsubscribeRows); err != nil {
			return nil, err
		}
		if err := q.QueryRow("SELECT reviewed_at IS NOT NULL, change_seq != mcp_seen_seq FROM recipient_lists WHERE id = ?", id).Scan(&f.ReviewedByPerson, &f.ChangedOutside); err != nil {
			return nil, err
		}
		if f.CampaignsSentTo, err = campaignRefs(q, `SELECT DISTINCT c.id, c.name FROM send_jobs j
			JOIN campaigns c ON c.id = j.campaign_id WHERE j.recipient_list_id = ? ORDER BY c.name, c.id`, id); err != nil {
			return nil, err
		}
		if err := jobStatuses(q, "recipient_list_id", id, f); err != nil {
			return nil, err
		}
	case MCPDeleteCampaign:
		if err := count("SELECT COUNT(*) FROM campaign_variants WHERE campaign_id = ?", &f.Variants); err != nil {
			return nil, err
		}
		if err := q.QueryRow("SELECT change_seq != mcp_seen_seq FROM campaigns WHERE id = ?", id).Scan(&f.ChangedOutside); err != nil {
			return nil, err
		}
		if err := count("SELECT COUNT(*) FROM email_events WHERE campaign_id = ?", &f.Events); err != nil {
			return nil, err
		}
		if err := jobStatuses(q, "campaign_id", id, f); err != nil {
			return nil, err
		}
	}
	return f, nil
}

func campaignRefs(q rowQuerier, query, id string) ([]models.CampaignRef, error) {
	rows, err := q.Query(query, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.CampaignRef
	for rows.Next() {
		var c models.CampaignRef
		if err := rows.Scan(&c.ID, &c.Name); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func jobStatuses(q rowQuerier, column, id string, f *MCPDeleteFacts) error {
	rows, err := q.Query("SELECT COALESCE(status, ''), COUNT(*) FROM send_jobs WHERE "+column+" = ? GROUP BY status", id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return err
		}
		f.JobStatuses[st] = n
		f.Jobs += n
		switch st {
		case "scheduled", "running", "paused":
			f.UnfinishedOn += n
		}
	}
	return rows.Err()
}
