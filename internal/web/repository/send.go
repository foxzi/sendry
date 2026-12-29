package repository

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/stats"
	"github.com/google/uuid"
)

type SendRepository struct {
	db *sql.DB
}

// TemplateSentByAPI reports whether an API integration has ever sent the
// template.
func (r *SendRepository) TemplateSentByAPI(templateID string) (bool, error) {
	var sent bool
	err := r.db.QueryRow("SELECT EXISTS (SELECT 1 FROM sends WHERE template_id = ? AND kind = 'api')", templateID).Scan(&sent)
	return sent, err
}

func NewSendRepository(db *sql.DB) *SendRepository {
	return &SendRepository{db: db}
}

// Create creates a new send record
func (r *SendRepository) Create(s *models.Send) error {
	s.ID = uuid.New().String()
	s.CreatedAt = time.Now()
	if s.Kind == "" {
		s.Kind = models.SendKindAPI
	}

	_, err := r.db.Exec(`
		INSERT INTO sends (id, api_key_id, from_address, to_addresses, cc_addresses, bcc_addresses,
			subject, template_id, sender_domain, server_name, server_msg_id, status, error_message,
			created_at, sent_at, client_ip, kind)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, nullString(s.APIKeyID), s.FromAddress, s.ToAddresses, nullString(s.CCAddresses), nullString(s.BCCAddresses),
		s.Subject, nullString(s.TemplateID), s.SenderDomain, s.ServerName, nullString(s.ServerMsgID),
		s.Status, nullString(s.ErrorMessage), s.CreatedAt, s.SentAt, nullString(s.ClientIP), s.Kind,
	)
	if err != nil {
		return fmt.Errorf("failed to create send: %w", err)
	}
	return nil
}

// GetByID returns a send by ID
func (r *SendRepository) GetByID(id string) (*models.Send, error) {
	s := &models.Send{}
	var apiKeyID, ccAddr, bccAddr, templateID, serverMsgID, errorMsg, clientIP sql.NullString
	var sentAt, openedAt, clickedAt sql.NullTime

	err := r.db.QueryRow(`
		SELECT id, api_key_id, from_address, to_addresses, cc_addresses, bcc_addresses,
			subject, template_id, sender_domain, server_name, server_msg_id, status, error_message,
			created_at, sent_at, client_ip,
			opened_at, COALESCE(open_count, 0), clicked_at, COALESCE(click_count, 0), kind
		FROM sends WHERE id = ?`, id,
	).Scan(&s.ID, &apiKeyID, &s.FromAddress, &s.ToAddresses, &ccAddr, &bccAddr,
		&s.Subject, &templateID, &s.SenderDomain, &s.ServerName, &serverMsgID,
		&s.Status, &errorMsg, &s.CreatedAt, &sentAt, &clientIP,
		&openedAt, &s.OpenCount, &clickedAt, &s.ClickCount, &s.Kind)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	s.APIKeyID = apiKeyID.String
	s.CCAddresses = ccAddr.String
	s.BCCAddresses = bccAddr.String
	s.TemplateID = templateID.String
	s.ServerMsgID = serverMsgID.String
	s.ErrorMessage = errorMsg.String
	s.ClientIP = clientIP.String
	if sentAt.Valid {
		s.SentAt = &sentAt.Time
	}
	if openedAt.Valid {
		s.OpenedAt = &openedAt.Time
	}
	if clickedAt.Valid {
		s.ClickedAt = &clickedAt.Time
	}

	return s, nil
}

// sendWhere is the condition of a filter; prefix is the alias of the sends
// table with a dot, if any. With ErrorType set it only picks the sends that
// have an error: the type is not stored. Times are stored with the offset of
// the server, so they are compared through datetime().
func sendWhere(f models.SendFilter, prefix string) (string, []any) {
	cond, args := "", []any{}
	eq := func(col, v string) {
		if v != "" {
			cond += " AND " + prefix + col + " = ?"
			args = append(args, v)
		}
	}
	eq("api_key_id", f.APIKeyID)
	eq("status", f.Status)
	eq("sender_domain", f.SenderDomain)
	eq("server_name", f.ServerName)
	eq("template_id", f.TemplateID)
	eq("kind", f.Kind)
	if f.FromDate != nil {
		cond += " AND datetime(" + prefix + "created_at) >= datetime(?)"
		args = append(args, f.FromDate.UTC())
	}
	if f.ToDate != nil {
		cond += " AND datetime(" + prefix + "created_at) < datetime(?)"
		args = append(args, f.ToDate.UTC())
	}
	if f.Search != "" {
		cols := []string{"subject", "from_address", "to_addresses"}
		if f.SearchSubject {
			cols = cols[:1]
		}
		for i, c := range cols {
			cols[i] = "ulower(" + prefix + c + ") LIKE ? ESCAPE '\\'"
			args = append(args, searchPattern(f.Search))
		}
		cond += " AND (" + strings.Join(cols, " OR ") + ")"
	}
	if f.ErrorType != "" {
		cond += " AND COALESCE(" + prefix + "error_message, '') != ''"
	}
	for _, e := range []struct{ col, v string }{{"opened_at", f.Opened}, {"clicked_at", f.Clicked}} {
		switch e.v {
		case "yes":
			cond += " AND " + prefix + e.col + " IS NOT NULL"
		case "no":
			cond += " AND " + prefix + e.col + " IS NULL"
		}
	}
	return cond, args
}

// List returns sends with optional filtering.
// Error type is not stored, so with ErrorType set the sends with an error are classified and paged in Go.
func (r *SendRepository) List(filter models.SendFilter) ([]models.SendWithDetails, int, error) {
	// Count total
	cond, args := sendWhere(filter, "")
	countQuery := "SELECT COUNT(*) FROM sends WHERE 1=1" + cond

	var total int
	if err := r.db.QueryRow(countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	// Get sends with details
	query := `
		SELECT s.id, s.api_key_id, s.from_address, s.to_addresses, s.cc_addresses, s.bcc_addresses,
			s.subject, s.template_id, s.sender_domain, s.server_name, s.server_msg_id, s.status,
			s.error_message, s.created_at, s.sent_at, s.client_ip,
			s.opened_at, COALESCE(s.open_count, 0), s.clicked_at, COALESCE(s.click_count, 0), s.kind,
			COALESCE(k.name, '') as api_key_name,
			COALESCE(t.name, '') as template_name
		FROM sends s
		LEFT JOIN api_keys k ON s.api_key_id = k.id
		LEFT JOIN templates t ON s.template_id = t.id
		WHERE 1=1`

	cond, queryArgs := sendWhere(filter, "s.")
	query += cond
	query += " ORDER BY s.created_at DESC"

	if filter.Limit > 0 && filter.ErrorType == "" {
		query += fmt.Sprintf(" LIMIT %d", filter.Limit)
		if filter.Offset > 0 {
			query += fmt.Sprintf(" OFFSET %d", filter.Offset)
		}
	}

	rows, err := r.db.Query(query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var sends []models.SendWithDetails
	for rows.Next() {
		var s models.SendWithDetails
		var apiKeyID, ccAddr, bccAddr, templateID, serverMsgID, errorMsg, clientIP sql.NullString
		var sentAt, openedAt, clickedAt sql.NullTime

		if err := rows.Scan(&s.ID, &apiKeyID, &s.FromAddress, &s.ToAddresses, &ccAddr, &bccAddr,
			&s.Subject, &templateID, &s.SenderDomain, &s.ServerName, &serverMsgID,
			&s.Status, &errorMsg, &s.CreatedAt, &sentAt, &clientIP,
			&openedAt, &s.OpenCount, &clickedAt, &s.ClickCount, &s.Kind,
			&s.APIKeyName, &s.TemplateName); err != nil {
			return nil, 0, err
		}

		s.APIKeyID = apiKeyID.String
		s.CCAddresses = ccAddr.String
		s.BCCAddresses = bccAddr.String
		s.TemplateID = templateID.String
		s.ServerMsgID = serverMsgID.String
		s.ErrorMessage = errorMsg.String
		s.ClientIP = clientIP.String
		if sentAt.Valid {
			s.SentAt = &sentAt.Time
		}
		if openedAt.Valid {
			s.OpenedAt = &openedAt.Time
		}
		if clickedAt.Valid {
			s.ClickedAt = &clickedAt.Time
		}

		if filter.ErrorType != "" && stats.ClassifyError(s.ErrorMessage) != filter.ErrorType {
			continue
		}

		sends = append(sends, s)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	if filter.ErrorType != "" {
		total = len(sends)
		sends = sends[min(filter.Offset, total):]
		if filter.Limit > 0 && len(sends) > filter.Limit {
			sends = sends[:filter.Limit]
		}
	}

	return sends, total, nil
}

// UpdateStatus updates the status of a send
func (r *SendRepository) UpdateStatus(id, status, errorMsg, serverMsgID string, sentAt *time.Time) error {
	_, err := r.db.Exec(`
		UPDATE sends SET status = ?, error_message = ?, server_msg_id = ?, sent_at = ?
		WHERE id = ?`,
		status, nullString(errorMsg), nullString(serverMsgID), sentAt, id,
	)
	return err
}

// GetStats returns aggregated statistics
func (r *SendRepository) GetStats(filter models.SendFilter) (*models.SendStats, error) {
	cond, args := sendWhere(filter, "")
	st := &models.SendStats{}
	err := r.db.QueryRow(`
		SELECT
			COUNT(*),
			COUNT(CASE WHEN status = 'pending' THEN 1 END),
			COUNT(CASE WHEN status = 'queued' THEN 1 END),
			COUNT(CASE WHEN status = 'sent' THEN 1 END),
			COUNT(CASE WHEN status = 'failed' THEN 1 END),
			COUNT(opened_at),
			COUNT(clicked_at)
		FROM sends WHERE 1=1`+cond, args...,
	).Scan(&st.Total, &st.Pending, &st.Queued, &st.Sent, &st.Failed, &st.Opened, &st.Clicked)
	if err != nil {
		return nil, err
	}
	return st, nil
}

// ErrorCounts returns the number of sends per distinct error text and status
func (r *SendRepository) ErrorCounts(filter models.SendFilter) ([]models.ErrorCount, error) {
	cond, args := sendWhere(filter, "")
	rows, err := r.db.Query(`
		SELECT error_message, status, COUNT(*)
		FROM sends
		WHERE COALESCE(error_message, '') != ''`+cond+`
		GROUP BY error_message, status`, args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	counts := []models.ErrorCount{}
	for rows.Next() {
		var c models.ErrorCount
		if err := rows.Scan(&c.Error, &c.Status, &c.Count); err != nil {
			return nil, err
		}
		counts = append(counts, c)
	}

	return counts, rows.Err()
}

// DeleteOlderThan deletes up to limit sends created before cutoff, with their
// opens and clicks (email_events has no foreign keys), and returns their number.
func (r *SendRepository) DeleteOlderThan(cutoff time.Time, limit int) (int, error) {
	tx, err := r.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// Dates are stored in several forms, see sendWhere
	rows, err := tx.Query(`SELECT id FROM sends WHERE datetime(created_at) < datetime(?) LIMIT ?`, cutoff.UTC(), limit)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var ids []any
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}

	in := ` IN (?` + strings.Repeat(`, ?`, len(ids)-1) + `)`
	if _, err := tx.Exec(`DELETE FROM email_events WHERE source_type = ? AND source_id`+in,
		append([]any{models.SourceSend}, ids...)...); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM sends WHERE id`+in, ids...); err != nil {
		return 0, err
	}
	return len(ids), tx.Commit()
}

// GetQueuedSends returns sends accepted by the MTA but not delivered yet, starting after the given rowid.
// It also returns the rowid of the last send, to be passed as afterRowID on the next call.
func (r *SendRepository) GetQueuedSends(afterRowID int64, limit int) ([]models.Send, int64, error) {
	rows, err := r.db.Query(`
		SELECT rowid, id, server_name, server_msg_id, status, COALESCE(error_message, '')
		FROM sends
		WHERE status = 'queued' AND COALESCE(server_msg_id, '') != '' AND rowid > ?
		ORDER BY rowid
		LIMIT ?`, afterRowID, limit,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	sends := []models.Send{}
	lastRowID := afterRowID
	for rows.Next() {
		var s models.Send
		if err := rows.Scan(&lastRowID, &s.ID, &s.ServerName, &s.ServerMsgID, &s.Status, &s.ErrorMessage); err != nil {
			return nil, 0, err
		}
		sends = append(sends, s)
	}

	return sends, lastRowID, rows.Err()
}

// GetDomains returns list of unique sender domains
func (r *SendRepository) GetDomains() ([]string, error) {
	rows, err := r.db.Query("SELECT DISTINCT sender_domain FROM sends ORDER BY sender_domain")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var domains []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		domains = append(domains, d)
	}
	return domains, rows.Err()
}

// GetServers returns list of unique server names
func (r *SendRepository) GetServers() ([]string, error) {
	rows, err := r.db.Query("SELECT DISTINCT server_name FROM sends ORDER BY server_name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var servers []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		servers = append(servers, s)
	}
	return servers, rows.Err()
}

// GetTimeSeries returns time series data for monitoring charts
func (r *SendRepository) GetTimeSeries(filter models.MonitoringFilter) ([]models.TimeSeriesPoint, error) {
	var interval string
	var groupBy string

	switch filter.Period {
	case "24h":
		interval = "-24 hours"
		groupBy = "%Y-%m-%d %H:00:00"
	case "7d":
		interval = "-7 days"
		groupBy = "%Y-%m-%d"
	default: // 30d
		interval = "-30 days"
		groupBy = "%Y-%m-%d"
	}

	// Hours and days are cut in the viewer's zone, by its current offset
	loc := filter.Loc
	if loc == nil {
		loc = time.UTC
	}
	_, offset := time.Now().In(loc).Zone()
	shift := fmt.Sprintf("%+d seconds", offset)

	query := `
		SELECT
			strftime(?, created_at, ?) as timestamp,
			SUM(CASE WHEN status = 'sent' THEN 1 ELSE 0 END) as sent,
			SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END) as failed,
			SUM(CASE WHEN status IN ('pending', 'queued') THEN 1 ELSE 0 END) as pending
		FROM sends
		WHERE created_at >= datetime('now', ?)`

	args := []any{groupBy, shift, interval}

	if filter.Domain != "" {
		query += " AND sender_domain = ?"
		args = append(args, filter.Domain)
	}

	query += ` GROUP BY strftime(?, created_at, ?) ORDER BY timestamp`
	args = append(args, groupBy, shift)

	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var points []models.TimeSeriesPoint
	for rows.Next() {
		var p models.TimeSeriesPoint
		var ts string
		if err := rows.Scan(&ts, &p.Sent, &p.Failed, &p.Pending); err != nil {
			return nil, err
		}
		// Parse timestamp
		if filter.Period == "24h" {
			p.Timestamp, _ = time.ParseInLocation("2006-01-02 15:04:05", ts, loc)
		} else {
			p.Timestamp, _ = time.ParseInLocation("2006-01-02", ts, loc)
		}
		points = append(points, p)
	}

	return points, rows.Err()
}

// GetDomainStats returns statistics grouped by sender domain
func (r *SendRepository) GetDomainStats(filter models.MonitoringFilter) ([]models.DomainStats, error) {
	var interval string

	switch filter.Period {
	case "24h":
		interval = "-24 hours"
	case "7d":
		interval = "-7 days"
	default: // 30d
		interval = "-30 days"
	}

	query := `
		SELECT
			sender_domain,
			SUM(CASE WHEN status = 'sent' THEN 1 ELSE 0 END) as sent,
			SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END) as failed,
			SUM(CASE WHEN status IN ('pending', 'queued') THEN 1 ELSE 0 END) as pending,
			COUNT(*) as total
		FROM sends
		WHERE created_at >= datetime('now', ?)
		GROUP BY sender_domain
		ORDER BY total DESC
		LIMIT 10`

	rows, err := r.db.Query(query, interval)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var stats []models.DomainStats
	for rows.Next() {
		var s models.DomainStats
		if err := rows.Scan(&s.Domain, &s.Sent, &s.Failed, &s.Pending, &s.Total); err != nil {
			return nil, err
		}
		stats = append(stats, s)
	}

	return stats, rows.Err()
}

// helper to convert []string to JSON string
func ToJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// helper to parse JSON array to []string
func FromJSON(s string) []string {
	var arr []string
	json.Unmarshal([]byte(s), &arr)
	return arr
}

// SenderDomain is the lowercase domain of a From address, with or without a
// display name; "" when it has none.
func SenderDomain(from string) string {
	if a, err := mail.ParseAddress(from); err == nil {
		from = a.Address
	}
	parts := strings.Split(strings.TrimSpace(from), "@")
	if len(parts) != 2 {
		return ""
	}
	return strings.ToLower(parts[1])
}

// RecordTest stores a pending test send: a test email sent from the panel
// (or through MCP) counts in the statistics like any other email from the
// server, and the worker follows its delivery status on the MTA. The caller
// decides what a failure to record means: the email may still go out.
func (r *SendRepository) RecordTest(from string, to []string, subject, templateID, serverName, clientIP string) (*models.Send, error) {
	send := &models.Send{
		Kind:         models.SendKindTest,
		FromAddress:  from,
		ToAddresses:  ToJSON(to),
		Subject:      subject,
		TemplateID:   templateID,
		SenderDomain: SenderDomain(from),
		ServerName:   serverName,
		Status:       models.SendStatusPending,
		ClientIP:     clientIP,
	}
	if err := r.Create(send); err != nil {
		return nil, err
	}
	return send, nil
}
