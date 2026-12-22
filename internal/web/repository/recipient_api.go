package repository

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/google/uuid"
)

// ErrRecipientUnsubscribed is returned when an operation would touch an
// unsubscribed address in a way that could lose the suppression.
var ErrRecipientUnsubscribed = errors.New("recipient is unsubscribed")

// ListCounts are live per-status recipient counts of a list.
type ListCounts struct {
	Total        int
	Active       int
	Unsubscribed int
}

// ListCountsByList returns live counts for every list that has recipients,
// keyed by list ID, in one query.
func (r *RecipientRepository) ListCountsByList() (map[string]ListCounts, error) {
	rows, err := r.db.Query(`
		SELECT list_id, COUNT(*),
			COALESCE(SUM(status = 'active'), 0),
			COALESCE(SUM(status = 'unsubscribed'), 0)
		FROM recipients GROUP BY list_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ListCounts{}
	for rows.Next() {
		var id string
		var c ListCounts
		if err := rows.Scan(&id, &c.Total, &c.Active, &c.Unsubscribed); err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, rows.Err()
}

// MaxRecipientsPerCall is how many addresses one add-recipients call (HTTP
// API or MCP) may carry.
const MaxRecipientsPerCall = 1000

// MaxEmailLen is the longest address accepted (RFC 5321).
const MaxEmailLen = 254

// ValidateEmail checks an already normalised address (NormalizeEmail): a bare
// addr-spec with a domain, no display name, no spaces. It returns "" when the
// address is fine, otherwise the reason.
func ValidateEmail(email string) string {
	if email == "" {
		return "email is empty"
	}
	if len(email) > MaxEmailLen {
		return "email is too long"
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || addr.Name != "" {
		return "invalid email address"
	}
	at := strings.LastIndexByte(email, '@')
	if at < 1 || !strings.Contains(email[at+1:], ".") {
		return "invalid email address"
	}
	return ""
}

// Limits of the personal fields of a recipient, shared by the recipient card,
// the MCP tools and the strict CSV import.
const (
	MaxNameLen     = 200
	MaxVarNameLen  = 64
	MaxVarValueLen = 2000
	MaxVars        = 50
	MaxTags        = 30
	MaxTagLen      = 50
)

// VarNameRe is a variable name the template engine can read: {{Name}}.
var VarNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CleanRecipientName drops control characters and checks the length.
func CleanRecipientName(n string) (string, error) {
	n = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) {
			return -1
		}
		return r
	}, n))
	if utf8.RuneCountInString(n) > MaxNameLen {
		return "", fmt.Errorf("name is longer than %d characters", MaxNameLen)
	}
	return n, nil
}

// CheckVariables applies the recipient card's rules to variables that come
// from outside: names the template engine can read, plain scalar values, at
// most MaxVarValueLen characters, at most MaxVars of them.
func CheckVariables(v map[string]any) error {
	if len(v) > MaxVars {
		return fmt.Errorf("more than %d variables", MaxVars)
	}
	for k, val := range v {
		if len(k) > MaxVarNameLen || !VarNameRe.MatchString(k) {
			return fmt.Errorf("a variable name is not valid (letters, digits and _, not starting with a digit, up to %d characters)", MaxVarNameLen)
		}
		switch x := val.(type) {
		case string:
			if utf8.RuneCountInString(x) > MaxVarValueLen {
				return fmt.Errorf("a variable value is longer than %d characters", MaxVarValueLen)
			}
		case nil, bool, float64, json.Number:
		default:
			return errors.New("a variable value must be text, a number or true/false")
		}
	}
	return nil
}

func checkImportVars(v map[string]string) error {
	m := make(map[string]any, len(v))
	for k, val := range v {
		m[k] = val
	}
	return CheckVariables(m)
}

// checkImportTags checks the JSON array importTags made; "" when fine.
func checkImportTags(tags string) string {
	if tags == "" {
		return ""
	}
	var l []string
	if json.Unmarshal([]byte(tags), &l) != nil {
		return "tags are not valid"
	}
	if len(l) > MaxTags {
		return fmt.Sprintf("more than %d tags", MaxTags)
	}
	for _, t := range l {
		if utf8.RuneCountInString(t) > MaxTagLen {
			return fmt.Sprintf("a tag is longer than %d characters", MaxTagLen)
		}
	}
	return ""
}

func capRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// RecipientUpsert is one address to put into a list by UpsertRecipients.
// Email must already be normalised (NormalizeEmail) and validated.
type RecipientUpsert struct {
	Email     string
	Name      string
	Variables map[string]any
}

// UpsertResult counts the outcome of UpsertRecipients.
type UpsertResult struct {
	Added        int
	Updated      int
	Existing     int
	Unsubscribed int
	// TooManyVars counts addresses not updated because the merged variables
	// would pass the cap of UpsertRecipientsWith.
	TooManyVars int
}

// UpsertRecipients adds addresses to a list in one transaction.
//   - new address: inserted as active;
//   - existing active address: with updateExisting its name (when non-empty)
//     is replaced and its variables are merged key by key (given keys win);
//     without it the address is only counted as existing;
//   - existing unsubscribed (or any non-active) address is never touched and
//     never reactivated: it is counted as Unsubscribed.
//
// Callers dedupe the input; the list counters are refreshed after commit.
func (r *RecipientRepository) UpsertRecipients(listID string, items []RecipientUpsert, updateExisting bool) (*UpsertResult, error) {
	return r.UpsertRecipientsWith(listID, items, updateExisting, 0)
}

// UpsertRecipientsWith is UpsertRecipients with a cap on the variables of an
// updated address: when the merged set would hold more than maxVars (0: no
// cap) the address is left as it is and counted in TooManyVars.
func (r *RecipientRepository) UpsertRecipientsWith(listID string, items []RecipientUpsert, updateExisting bool, maxVars int) (*UpsertResult, error) {
	return r.UpsertRecipientsMarked(listID, items, updateExisting, maxVars, false)
}

// UpsertRecipientsMarked is UpsertRecipientsWith that, with markMCP, also
// records in the same transaction that the list was changed through MCP
// (recipient_lists.mcp_changed_at), so the change cannot be saved without the
// mark.
func (r *RecipientRepository) UpsertRecipientsMarked(listID string, items []RecipientUpsert, updateExisting bool, maxVars int, markMCP bool) (*UpsertResult, error) {
	tx, err := r.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var startSeq int64
	if markMCP {
		if startSeq, err = changeSeq(tx, "recipient_lists", listID); err != nil {
			return nil, err
		}
		if err := markMCPChanged(tx, listID); err != nil {
			return nil, err
		}
	}

	res := &UpsertResult{}
	now := time.Now()
	for _, it := range items {
		var id, status string
		var name, vars sql.NullString
		err := tx.QueryRow(
			`SELECT id, COALESCE(NULLIF(status, ''), 'active'), name, variables FROM recipients WHERE list_id = ? AND lower(email) = ? LIMIT 1`,
			listID, it.Email,
		).Scan(&id, &status, &name, &vars)

		switch {
		case err == sql.ErrNoRows:
			varsJSON := ""
			if len(it.Variables) > 0 {
				b, merr := json.Marshal(it.Variables)
				if merr != nil {
					return nil, merr
				}
				varsJSON = string(b)
			}
			if _, err := tx.Exec(`
				INSERT INTO recipients (id, list_id, email, name, variables, tags, status, created_at)
				VALUES (?, ?, ?, ?, ?, '', 'active', ?)`,
				uuid.New().String(), listID, it.Email, it.Name, varsJSON, now,
			); err != nil {
				return nil, fmt.Errorf("failed to add a recipient: %w", err)
			}
			res.Added++
		case err != nil:
			return nil, err
		case status != "active":
			res.Unsubscribed++
		case !updateExisting:
			res.Existing++
		default:
			newName := name.String
			if it.Name != "" {
				newName = it.Name
			}
			merged := map[string]any{}
			if vars.String != "" {
				// an unparsable stored value is left to be overwritten
				_ = json.Unmarshal([]byte(vars.String), &merged)
				if merged == nil {
					merged = map[string]any{}
				}
			}
			for k, v := range it.Variables {
				merged[k] = v
			}
			if maxVars > 0 && len(merged) > maxVars {
				res.TooManyVars++
				continue
			}
			varsJSON := vars.String
			if len(merged) > 0 {
				b, merr := json.Marshal(merged)
				if merr != nil {
					return nil, merr
				}
				varsJSON = string(b)
			}
			if _, err := tx.Exec(`UPDATE recipients SET name = ?, variables = ? WHERE id = ?`, newName, varsJSON, id); err != nil {
				return nil, fmt.Errorf("failed to update a recipient: %w", err)
			}
			res.Updated++
		}
	}
	if markMCP {
		if err := addMCPSeen(tx, "recipient_lists", listID, startSeq); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// the rows are saved; a counter that is not refreshed now is corrected by
	// the next change, and must not make the caller think nothing was written
	if err := r.UpdateListCounts(listID); err != nil {
		slog.Error("recipient list counts not updated", "list", listID, "error", err)
	}
	return res, nil
}

// RecipientStatusByEmail returns the status of an address in a list,
// ErrRecipientNotInList if it is not there.
func (r *RecipientRepository) RecipientStatusByEmail(listID, email string) (string, error) {
	var status string
	err := r.db.QueryRow(
		`SELECT COALESCE(status, '') FROM recipients WHERE list_id = ? AND lower(email) = ? ORDER BY created_at LIMIT 1`,
		listID, NormalizeEmail(email),
	).Scan(&status)
	if err == sql.ErrNoRows {
		return "", ErrRecipientNotInList
	}
	return status, err
}

// DeleteRecipientByEmail removes an address from a list.
// ErrRecipientNotInList if it is not there; ErrRecipientUnsubscribed if it is
// not active (deleting it would let it be added back as active, losing the
// suppression); ErrInUse if campaigns were sent to it (same as the UI).
func (r *RecipientRepository) DeleteRecipientByEmail(listID, email string) error {
	var id, status string
	err := r.db.QueryRow(
		`SELECT id, COALESCE(status, '') FROM recipients WHERE list_id = ? AND lower(email) = ? LIMIT 1`,
		listID, NormalizeEmail(email),
	).Scan(&id, &status)
	if err == sql.ErrNoRows {
		return ErrRecipientNotInList
	}
	if err != nil {
		return err
	}
	if status != "" && status != models.RecipientStatusActive {
		return ErrRecipientUnsubscribed
	}
	return r.DeleteRecipient(id, listID)
}
