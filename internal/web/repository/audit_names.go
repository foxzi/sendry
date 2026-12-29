package repository

import (
	"database/sql"
	"errors"
	"strings"
)

// auditNameQueries tell how the objects of the audit log are named, by entity type.
var auditNameQueries = map[string]string{
	"template":       "SELECT id, name FROM templates WHERE id IN ",
	"campaign":       "SELECT id, name FROM campaigns WHERE id IN ",
	"recipient_list": "SELECT id, name FROM recipient_lists WHERE id IN ",
	"block":          "SELECT id, name FROM email_blocks WHERE id IN ",
	"media":          "SELECT id, orig_name FROM media_files WHERE id IN ",
	"domain":         "SELECT id, domain FROM domains WHERE id IN ",
	"smtp_server":    "SELECT id, name FROM user_smtp_servers WHERE id IN ",
	"mcp_token":      "SELECT id, name FROM mcp_tokens WHERE id IN ",
	"user":           "SELECT id, email FROM users WHERE id IN ",
	"api_key":        "SELECT id, name FROM api_keys WHERE id IN ",
	"dkim_key":       "SELECT id, selector || '._domainkey.' || domain FROM dkim_keys WHERE id IN ",
	"delivery_rule":  "SELECT id, trim(from_domain || ': ' || COALESCE((SELECT group_concat(value, ', ') FROM json_each(domains)), ''), ': ') FROM delivery_rules WHERE id IN ",
	"job":            "SELECT j.id, COALESCE(c.name, '') FROM send_jobs j LEFT JOIN campaigns c ON c.id = j.campaign_id WHERE j.id IN ",
}

// AuditRef points to an object mentioned in the audit log.
type AuditRef struct{ Type, ID string }

// AuditName is the name of such an object. Exists is false for a deleted one:
// its name then comes from the earlier entries of the log.
type AuditName struct {
	Name   string
	Exists bool
}

// AuditNames resolves the objects of audit entries to their names. Objects
// whose name is not known are missing from the result.
func (r *SettingsRepository) AuditNames(refs []AuditRef) (map[AuditRef]AuditName, error) {
	out := map[AuditRef]AuditName{}
	byType := map[string][]any{}
	seen := map[AuditRef]bool{}
	for _, ref := range refs {
		if ref.ID == "" || seen[ref] || auditNameQueries[ref.Type] == "" {
			continue
		}
		seen[ref] = true
		byType[ref.Type] = append(byType[ref.Type], ref.ID)
	}

	for typ, ids := range byType {
		err := r.scanPairs(auditNameQueries[typ]+placeholders(len(ids)), ids, func(id, name string) {
			out[AuditRef{typ, id}] = AuditName{Name: name, Exists: true}
		})
		if err != nil {
			return nil, err
		}

		var gone []any
		for _, id := range ids {
			if _, ok := out[AuditRef{typ, id.(string)}]; !ok {
				gone = append(gone, id)
			}
		}
		if len(gone) == 0 {
			continue
		}
		// the latest entry with a name wins
		err = r.scanPairs(`
			SELECT entity_id, name FROM (
				SELECT id, entity_id, CASE WHEN json_valid(details)
					THEN COALESCE(json_extract(details, '$.name'), json_extract(details, '$.email'), json_extract(details, '$.domain')) END AS name
				FROM audit_log WHERE entity_type = ? AND entity_id IN `+placeholders(len(gone))+`
			) WHERE name IS NOT NULL AND name != '' ORDER BY id`,
			append([]any{typ}, gone...), func(id, name string) {
				out[AuditRef{typ, id}] = AuditName{Name: name}
			})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// JobLauncher finds in the audit log who launched a job in the panel; empty
// when the log does not tell.
func (r *SettingsRepository) JobLauncher(campaignID, jobID string) (userID, email string, err error) {
	err = r.db.QueryRow(`SELECT COALESCE(user_id, ''), COALESCE(user_email, '') FROM audit_log
		WHERE entity_type = 'campaign' AND entity_id = ? AND action = 'send'
			AND CASE WHEN json_valid(details) THEN json_extract(details, '$.job_id') END = ?
		ORDER BY id LIMIT 1`, campaignID, jobID).Scan(&userID, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return userID, email, err
}

func placeholders(n int) string {
	return "(" + strings.TrimSuffix(strings.Repeat("?,", n), ",") + ")"
}

func (r *SettingsRepository) scanPairs(query string, args []any, add func(a, b string)) error {
	rows, err := r.db.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return err
		}
		add(a, b)
	}
	return rows.Err()
}
