package repository

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

// Changes of recipients made one address at a time through MCP. Like
// UpsertRecipientsMarked they count as MCP's own (addMCPSeen), and an edit of
// a card marks the list for a person's review. Removing and unsubscribing do
// not: they only make the reviewed audience smaller.

var (
	// ErrTooManyVariables: the recipient would hold more than MaxVars variables.
	ErrTooManyVariables = fmt.Errorf("the recipient would have more than %d variables", MaxVars)
	// ErrTooManyTags: the recipient would hold more than MaxTags tags.
	ErrTooManyTags = fmt.Errorf("the recipient would have more than %d tags", MaxTags)
)

// mcpListTx runs fn in a transaction. When fn reports a write, the changes of
// the list are counted as MCP's own and, with mark, the list needs a review.
func (r *RecipientRepository) mcpListTx(listID string, mark bool, fn func(tx *sql.Tx) (wrote bool, err error)) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	start, err := changeSeq(tx, "recipient_lists", listID)
	if err != nil {
		return err
	}
	wrote, err := fn(tx)
	if err != nil || !wrote {
		return err
	}
	if mark {
		if err := markMCPChanged(tx, listID); err != nil {
			return err
		}
	}
	if err := addMCPSeen(tx, "recipient_lists", listID, start); err != nil {
		return err
	}
	return tx.Commit()
}

// refreshCounts updates the cached counters after a commit. The rows are
// saved by then, so a failure is only logged.
func (r *RecipientRepository) refreshCounts(listID string) {
	if err := r.UpdateListCounts(listID); err != nil {
		slog.Error("recipient list counts not updated", "list", listID, "error", err)
	}
}

// UpdateListFromMCP is UpdateList for a change made through MCP.
func (r *RecipientRepository) UpdateListFromMCP(list *models.RecipientList) error {
	list.UpdatedAt = time.Now()
	return r.mcpListTx(list.ID, false, func(tx *sql.Tx) (bool, error) {
		_, err := tx.Exec(`UPDATE recipient_lists SET name = ?, description = ?, updated_at = ? WHERE id = ?`,
			list.Name, list.Description, list.UpdatedAt, list.ID)
		return true, err
	})
}

// RecipientEdit is a change of a recipient card. Variables and tags that are
// not named stay as they are. The values must be checked by the caller
// (CleanRecipientName, CheckVariables, tag length).
type RecipientEdit struct {
	Name            *string
	SetVariables    map[string]any
	RemoveVariables []string
	AddTags         []string
	RemoveTags      []string
}

// EditRecipientFromMCP applies the edit to an address of a list and returns
// the record as it was and as it is now; the two are equal when the edit
// changed nothing. ErrRecipientNotInList if the address is not there.
func (r *RecipientRepository) EditRecipientFromMCP(listID, email string, e RecipientEdit) (before, after *models.Recipient, err error) {
	err = r.mcpListTx(listID, true, func(tx *sql.Tx) (bool, error) {
		rec := models.Recipient{}
		err := tx.QueryRow(`SELECT `+recipientColumns+` FROM recipients r WHERE r.list_id = ? AND lower(r.email) = ? ORDER BY r.created_at LIMIT 1`,
			listID, NormalizeEmail(email),
		).Scan(&rec.ID, &rec.ListID, &rec.Email, &rec.Name, &rec.Variables, &rec.Tags, &rec.Status, &rec.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrRecipientNotInList
		}
		if err != nil {
			return false, err
		}
		now := rec
		before, after = &rec, &now
		if e.Name != nil {
			now.Name = *e.Name
		}
		if now.Variables, err = editVariables(rec.Variables, e.SetVariables, e.RemoveVariables); err != nil {
			return false, err
		}
		if now.Tags, err = editTags(rec.Tags, e.AddTags, e.RemoveTags); err != nil {
			return false, err
		}
		if now == rec {
			return false, nil
		}
		_, err = tx.Exec(`UPDATE recipients SET name = ?, variables = ?, tags = ? WHERE id = ?`, now.Name, now.Variables, now.Tags, now.ID)
		return true, err
	})
	if err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// decodeStored reads a stored JSON text; numbers keep their digits.
func decodeStored(raw string, v any) error {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(v)
}

// encodeStored writes JSON as the card does: "R&D" stays as typed.
func encodeStored(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return strings.TrimSuffix(buf.String(), "\n"), err
}

// StoredVariables decodes the variables of a recipient; nil for a text that
// is not a JSON object.
func StoredVariables(raw string) map[string]any {
	var m map[string]any
	if decodeStored(raw, &m) != nil {
		return nil
	}
	return m
}

// StoredTags decodes the tags of a recipient as text.
func StoredTags(raw string) []string {
	var items []any
	if decodeStored(raw, &items) != nil {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, v := range items {
		out = append(out, tagText(v))
	}
	return out
}

func tagText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	s, _ := encodeStored(v)
	return s
}

// editVariables returns raw itself when nothing changes.
func editVariables(raw string, set map[string]any, remove []string) (string, error) {
	vars := StoredVariables(raw)
	had := len(vars)
	if vars == nil {
		vars = map[string]any{}
	}
	changed := false
	for _, k := range remove {
		if _, ok := vars[k]; ok {
			delete(vars, k)
			changed = true
		}
	}
	for k, v := range set {
		old, ok := vars[k]
		if was, _ := encodeStored(old); ok {
			if is, _ := encodeStored(v); is == was {
				continue
			}
		}
		vars[k] = v
		changed = true
	}
	if !changed {
		return raw, nil
	}
	if len(vars) > MaxVars && len(vars) > had {
		return "", ErrTooManyVariables
	}
	return encodeStored(vars)
}

// editTags returns raw itself when nothing changes.
func editTags(raw string, add, remove []string) (string, error) {
	var tags []any
	if decodeStored(raw, &tags) != nil {
		tags = nil
	}
	had := len(tags)
	is := func(t string) func(any) bool { return func(v any) bool { return tagText(v) == t } }
	tags = slices.DeleteFunc(tags, func(v any) bool { return slices.Contains(remove, tagText(v)) })
	changed := len(tags) != had
	for _, t := range add {
		if !slices.ContainsFunc(tags, is(t)) {
			tags = append(tags, t)
			changed = true
		}
	}
	if !changed {
		return raw, nil
	}
	if len(tags) > MaxTags && len(tags) > had {
		return "", ErrTooManyTags
	}
	if tags == nil {
		tags = []any{}
	}
	return encodeStored(tags)
}

// RecipientOutcome is what happened to one address of a bulk call.
type RecipientOutcome string

const (
	RecipientDone          RecipientOutcome = "done"
	RecipientNotInList     RecipientOutcome = "not_in_list"
	RecipientNotActive     RecipientOutcome = "not_active"     // unsubscribed, bounced, complained or blocked: kept
	RecipientHasHistory    RecipientOutcome = "has_history"    // campaigns were sent to it: it cannot be removed
	RecipientAlreadyUnsubs RecipientOutcome = "already_unsubs" // it was unsubscribed before
)

// RemoveRecipientsFromMCP removes addresses from a list in one transaction, by
// the rules of DeleteRecipient: only an active address no campaign was sent
// to. The result has the outcome of each address, in order.
func (r *RecipientRepository) RemoveRecipientsFromMCP(listID string, emails []string) ([]RecipientOutcome, error) {
	out := make([]RecipientOutcome, len(emails))
	err := r.mcpListTx(listID, false, func(tx *sql.Tx) (bool, error) {
		wrote := false
		for i, email := range emails {
			id, status, err := recipientState(tx, listID, email)
			switch {
			case errors.Is(err, ErrRecipientNotInList):
				out[i] = RecipientNotInList
				continue
			case err != nil:
				return false, err
			case status != models.RecipientStatusActive:
				out[i] = RecipientNotActive
				continue
			}
			// a foreign key error undoes only this statement
			_, err = tx.Exec(`DELETE FROM recipients WHERE id = ?`, id)
			if errors.Is(inUse(err), ErrInUse) {
				out[i] = RecipientHasHistory
				continue
			}
			if err != nil {
				return false, err
			}
			out[i], wrote = RecipientDone, true
		}
		return wrote, nil
	})
	if err != nil {
		return nil, err
	}
	r.refreshCounts(listID)
	return out, nil
}

// UnsubscribeFromMCP unsubscribes active addresses of a list in one
// transaction, as the button of the recipient card does; userID is the owner
// of the token. The result has the outcome of each address, in order.
func (r *RecipientRepository) UnsubscribeFromMCP(listID string, emails []string, userID string) ([]RecipientOutcome, error) {
	out := make([]RecipientOutcome, len(emails))
	err := r.mcpListTx(listID, false, func(tx *sql.Tx) (bool, error) {
		wrote := false
		for i, email := range emails {
			_, status, err := recipientState(tx, listID, email)
			switch {
			case errors.Is(err, ErrRecipientNotInList):
				out[i] = RecipientNotInList
				continue
			case err != nil:
				return false, err
			case status == models.RecipientStatusUnsubscribed:
				out[i] = RecipientAlreadyUnsubs
				continue
			case status != models.RecipientStatusActive:
				out[i] = RecipientNotActive
				continue
			}
			if _, err := addUnsubscribe(tx, &models.Unsubscribe{
				ListID: listID, Email: email, SourceType: models.UnsubSourceManual, SourceID: userID,
			}, true); err != nil {
				return false, err
			}
			out[i], wrote = RecipientDone, true
		}
		return wrote, nil
	})
	if err != nil {
		return nil, err
	}
	r.refreshCounts(listID)
	return out, nil
}

func recipientState(q execer, listID, email string) (id, status string, err error) {
	err = q.QueryRow(`SELECT id, COALESCE(NULLIF(status, ''), 'active') FROM recipients
		WHERE list_id = ? AND lower(email) = ? ORDER BY created_at LIMIT 1`, listID, NormalizeEmail(email)).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrRecipientNotInList
	}
	return id, status, err
}
