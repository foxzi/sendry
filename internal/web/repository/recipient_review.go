package repository

import (
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

// A list changed through MCP carries recipient_lists.mcp_changed_at, written
// in the same transaction as the change itself (CreateListFromMCP,
// UpsertRecipientsMarked, ImportOptions.MarkMCP). The audit log is only the
// journal: it is written after the data and may fail, so it is not the guard.
//
// Only MCP marks a list. Changes made with an API key (the HTTP API, handlers/
// api_lists.go) deliberately do not: API keys are admin-issued integrations,
// not the AI assistant the review rule is about.

var (
	// ErrListChangedSinceOpened: the list was changed through MCP after the
	// page that asks for the review was rendered.
	ErrListChangedSinceOpened = errors.New("the list was changed through MCP after the page was opened")
	// ErrListNotFound: no such recipient list.
	ErrListNotFound = errors.New("recipient list not found")
)

// markMCPChanged sets mcp_changed_at of the list to now.
func markMCPChanged(q execer, listID string) error {
	_, err := q.Exec(`UPDATE recipient_lists SET mcp_changed_at = ? WHERE id = ?`, time.Now(), listID)
	return err
}

// changeSeq reads the change counter of a list (bumped by triggers on every
// write to the list or its recipients, from any path).
func changeSeq(q execer, table, id string) (int64, error) {
	var n int64
	err := q.QueryRow("SELECT change_seq FROM "+table+" WHERE id = ?", id).Scan(&n)
	return n, err
}

// addMCPSeen counts the changes made since start (a changeSeq taken at the
// beginning of the same transaction) as MCP's own. Changes that were already
// there before start, made by the panel or an API key, stay uncounted, so the
// object still shows as changed outside MCP.
func addMCPSeen(q execer, table, id string, start int64) error {
	_, err := q.Exec("UPDATE "+table+" SET mcp_seen_seq = mcp_seen_seq + (change_seq - ?) WHERE id = ?", start, id)
	return err
}

// mcpChangesUnreviewed reports whether the list was changed through MCP after
// the last review of a person, or at all when it was never reviewed. The
// times are compared in Go on the values the driver parses back, not as text.
func mcpChangesUnreviewed(q execer, listID string) (bool, error) {
	var changed, reviewed sql.NullTime
	err := q.QueryRow(`SELECT mcp_changed_at, reviewed_at FROM recipient_lists WHERE id = ?`, listID).Scan(&changed, &reviewed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return needsReview(changed, reviewed), nil
}

func needsReview(changed, reviewed sql.NullTime) bool {
	if !changed.Valid {
		return false
	}
	return !reviewed.Valid || changed.Time.After(reviewed.Time)
}

// NeedsReview reports whether MCP changes of the list are not covered by a
// review of a person (MCP pilots to the list are refused meanwhile).
func (r *RecipientRepository) NeedsReview(listID string) (bool, error) {
	return mcpChangesUnreviewed(r.db, listID)
}

// NeedsReviewOf is NeedsReview for a list already loaded.
func NeedsReviewOf(l *models.RecipientList) bool {
	var c, v sql.NullTime
	if l.MCPChangedAt != nil {
		c = sql.NullTime{Time: *l.MCPChangedAt, Valid: true}
	}
	if l.ReviewedAt != nil {
		v = sql.NullTime{Time: *l.ReviewedAt, Valid: true}
	}
	return needsReview(c, v)
}

// ReviewToken names the MCP state of a list the page showed: it goes into the
// review form and must still be current when the button is pressed.
func ReviewToken(l *models.RecipientList) string {
	if l == nil || l.MCPChangedAt == nil {
		return "0"
	}
	return strconv.FormatInt(l.MCPChangedAt.UnixNano(), 10)
}

// MarkReviewed records that a person (reviewedBy, an email) checked the
// recipients of the list now. token is ReviewToken of the list as the person
// saw it: when MCP changed the list since, nothing is recorded and
// ErrListChangedSinceOpened is returned.
func (r *RecipientRepository) MarkReviewed(listID, reviewedBy, token string) error {
	tx, err := r.db.Begin() // takes the write lock (_txlock=immediate)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var changed sql.NullTime
	if err := tx.QueryRow(`SELECT mcp_changed_at FROM recipient_lists WHERE id = ?`, listID).Scan(&changed); errors.Is(err, sql.ErrNoRows) {
		return ErrListNotFound
	} else if err != nil {
		return err
	}
	cur := "0"
	if changed.Valid {
		cur = strconv.FormatInt(changed.Time.UnixNano(), 10)
	}
	if cur != token {
		return ErrListChangedSinceOpened
	}
	if _, err := tx.Exec(`UPDATE recipient_lists SET reviewed_at = ?, reviewed_by = ? WHERE id = ?`, time.Now().UTC(), reviewedBy, listID); err != nil {
		return err
	}
	return tx.Commit()
}
