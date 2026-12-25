package repository

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/google/uuid"
)

type RecipientRepository struct {
	db *sql.DB
}

func NewRecipientRepository(db *sql.DB) *RecipientRepository {
	return &RecipientRepository{db: db}
}

// CreateList creates a new recipient list
func (r *RecipientRepository) CreateList(list *models.RecipientList) error {
	return r.createList(list, "")
}

// CreateListFromMCP creates a list that is marked as made through MCP in the
// same statement (mcp_changed_at), so it needs a person's review before a pilot.
// userID, the owner of the MCP token, is recorded as the creator (mcp_created_by).
func (r *RecipientRepository) CreateListFromMCP(list *models.RecipientList, userID string) error {
	return r.createList(list, userID)
}

func (r *RecipientRepository) createList(list *models.RecipientList, mcpUser string) error {
	list.ID = uuid.New().String()
	list.CreatedAt = time.Now()
	list.UpdatedAt = list.CreatedAt

	var mcpAt any
	if mcpUser != "" {
		mcpAt = list.CreatedAt
	}
	list.MCPCreatedBy = mcpUser
	_, err := r.db.Exec(`
		INSERT INTO recipient_lists (id, name, description, source_type, total_count, active_count, created_at, updated_at, mcp_changed_at, mcp_created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		list.ID, list.Name, list.Description, list.SourceType, list.TotalCount, list.ActiveCount, list.CreatedAt, list.UpdatedAt, mcpAt, mcpUser,
	)
	if err != nil {
		return fmt.Errorf("failed to create recipient list: %w", err)
	}
	return nil
}

// GetListByID returns a recipient list by ID
func (r *RecipientRepository) GetListByID(id string) (*models.RecipientList, error) {
	list := &models.RecipientList{}
	var reviewedAt, mcpAt sql.NullTime
	err := r.db.QueryRow(`
		SELECT id, name, description, source_type, total_count, active_count, created_at, updated_at, reviewed_at, COALESCE(reviewed_by, ''), mcp_changed_at
		FROM recipient_lists WHERE id = ?`, id,
	).Scan(&list.ID, &list.Name, &list.Description, &list.SourceType, &list.TotalCount, &list.ActiveCount, &list.CreatedAt, &list.UpdatedAt, &reviewedAt, &list.ReviewedBy, &mcpAt)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if reviewedAt.Valid {
		list.ReviewedAt = &reviewedAt.Time
	}
	if mcpAt.Valid {
		list.MCPChangedAt = &mcpAt.Time
	}
	return list, nil
}

// ListLists returns all recipient lists with optional filtering
func (r *RecipientRepository) ListLists(filter models.RecipientListFilter) ([]models.RecipientList, int, error) {
	// Count total
	countQuery := "SELECT COUNT(*) FROM recipient_lists WHERE 1=1"
	args := []any{}

	if filter.Search != "" {
		countQuery += " AND (ulower(name) LIKE ? ESCAPE '\\' OR ulower(description) LIKE ? ESCAPE '\\')"
		args = append(args, searchPattern(filter.Search), searchPattern(filter.Search))
	}

	var total int
	if err := r.db.QueryRow(countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	// Get lists
	query := `
		SELECT id, name, COALESCE(description, ''), source_type, total_count, active_count, created_at, updated_at, reviewed_at, COALESCE(reviewed_by, ''), mcp_changed_at
		FROM recipient_lists WHERE 1=1`

	args = []any{}
	if filter.Search != "" {
		query += " AND (ulower(name) LIKE ? ESCAPE '\\' OR ulower(description) LIKE ? ESCAPE '\\')"
		args = append(args, searchPattern(filter.Search), searchPattern(filter.Search))
	}

	query += " ORDER BY updated_at DESC"

	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	if filter.Offset > 0 {
		query += " OFFSET ?"
		args = append(args, filter.Offset)
	}

	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	lists := []models.RecipientList{}
	for rows.Next() {
		var list models.RecipientList
		var reviewedAt, mcpAt sql.NullTime
		err := rows.Scan(&list.ID, &list.Name, &list.Description, &list.SourceType, &list.TotalCount, &list.ActiveCount, &list.CreatedAt, &list.UpdatedAt, &reviewedAt, &list.ReviewedBy, &mcpAt)
		if err != nil {
			return nil, 0, err
		}
		if reviewedAt.Valid {
			list.ReviewedAt = &reviewedAt.Time
		}
		if mcpAt.Valid {
			list.MCPChangedAt = &mcpAt.Time
		}
		lists = append(lists, list)
	}

	return lists, total, nil
}

// UpdateList updates a recipient list
func (r *RecipientRepository) UpdateList(list *models.RecipientList) error {
	list.UpdatedAt = time.Now()
	_, err := r.db.Exec(`
		UPDATE recipient_lists SET name = ?, description = ?, updated_at = ?
		WHERE id = ?`,
		list.Name, list.Description, list.UpdatedAt, list.ID,
	)
	return err
}

// DeleteList deletes a recipient list and all its recipients
// DeleteList deletes a list with its recipients. Returns ErrInUse if
// campaign jobs were sent to the list.
func (r *RecipientRepository) DeleteList(id string) error {
	_, err := r.db.Exec("DELETE FROM recipient_lists WHERE id = ?", id)
	return inUse(err)
}

// CampaignsUsingLists returns, for each of the given lists, the campaigns
// that were sent to it. Such a list cannot be deleted: its send jobs keep the
// statistics and point at it.
func (r *RecipientRepository) CampaignsUsingLists(ids []string) (map[string][]models.CampaignRef, error) {
	out := map[string][]models.CampaignRef{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := r.db.Query(`
		SELECT DISTINCT j.recipient_list_id, c.id, c.name
		FROM send_jobs j JOIN campaigns c ON c.id = j.campaign_id
		WHERE j.recipient_list_id IN (?`+strings.Repeat(",?", len(ids)-1)+`)
		ORDER BY c.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var listID string
		var c models.CampaignRef
		if err := rows.Scan(&listID, &c.ID, &c.Name); err != nil {
			return nil, err
		}
		out[listID] = append(out[listID], c)
	}
	return out, rows.Err()
}

// UpdateListCounts updates the total and active counts for a list
func (r *RecipientRepository) UpdateListCounts(listID string) error {
	_, err := r.db.Exec(`
		UPDATE recipient_lists SET
			total_count = (SELECT COUNT(*) FROM recipients WHERE list_id = ?),
			active_count = (SELECT COUNT(*) FROM recipients WHERE list_id = ? AND status = 'active'),
			updated_at = ?
		WHERE id = ?`,
		listID, listID, time.Now(), listID,
	)
	return err
}

// NormalizeEmail returns the stored form of a recipient email: trimmed and
// lower-cased, so one address is one recipient per list whatever its case.
// Only ASCII letters are lowered, like SQLite lower(): the unique index on
// (list_id, lower(email)), the upgrade migration and the lookups must agree,
// or "Ä@x.com" and "ä@x.com" would be two recipients.
func NormalizeEmail(email string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, strings.TrimSpace(email))
}

// upsertRecipientSQL adds a recipient or, for an address already in the
// list, fills in the name, variables and tags given (empty keeps the old).
const upsertRecipientSQL = `
		INSERT INTO recipients (id, list_id, email, name, variables, tags, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(list_id, email) DO UPDATE SET
			name = CASE WHEN excluded.name = '' THEN name ELSE excluded.name END,
			variables = CASE WHEN excluded.variables = '' THEN variables ELSE excluded.variables END,
			tags = CASE WHEN excluded.tags = '' THEN tags ELSE excluded.tags END`

// AddRecipient adds a single recipient to a list. An address already in the
// list (in any case) gets its name, variables and tags updated; its status is
// kept. An empty field keeps what is stored: an import of a file without
// those columns must not erase what was set on the address card.
func (r *RecipientRepository) AddRecipient(recipient *models.Recipient) error {
	recipient.ID = uuid.New().String()
	recipient.Email = NormalizeEmail(recipient.Email)
	recipient.CreatedAt = time.Now()
	if recipient.Status == "" {
		recipient.Status = "active"
	}

	_, err := r.db.Exec(upsertRecipientSQL,
		recipient.ID, recipient.ListID, recipient.Email, recipient.Name, recipient.Variables, recipient.Tags, recipient.Status, recipient.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to add recipient: %w", err)
	}

	return r.UpdateListCounts(recipient.ListID)
}

// tagFilterSQL keeps the recipients that have exactly this tag. The tags
// column is a JSON array; text that is not JSON has no tags.
const tagFilterSQL = ` AND EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(tags) THEN tags ELSE '[]' END) WHERE value = ?)`

// ListRecipients returns recipients with filtering
func (r *RecipientRepository) ListRecipients(filter models.RecipientFilter) ([]models.Recipient, int, error) {
	// Count total
	countQuery := "SELECT COUNT(*) FROM recipients WHERE list_id = ?"
	args := []any{filter.ListID}

	if filter.Search != "" {
		countQuery += " AND (ulower(email) LIKE ? ESCAPE '\\' OR ulower(name) LIKE ? ESCAPE '\\')"
		args = append(args, searchPattern(filter.Search), searchPattern(filter.Search))
	}
	if filter.Status != "" {
		countQuery += " AND status = ?"
		args = append(args, filter.Status)
	}
	if filter.Tag != "" {
		countQuery += tagFilterSQL
		args = append(args, filter.Tag)
	}

	var total int
	if err := r.db.QueryRow(countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	// Get recipients
	query := `
		SELECT ` + recipientColumns + `
		FROM recipients r WHERE list_id = ?`

	args = []any{filter.ListID}
	if filter.Search != "" {
		query += " AND (ulower(email) LIKE ? ESCAPE '\\' OR ulower(name) LIKE ? ESCAPE '\\')"
		args = append(args, searchPattern(filter.Search), searchPattern(filter.Search))
	}
	if filter.Status != "" {
		query += " AND status = ?"
		args = append(args, filter.Status)
	}
	if filter.Tag != "" {
		query += tagFilterSQL
		args = append(args, filter.Tag)
	}

	query += " ORDER BY created_at DESC, id"

	if filter.Limit > 0 {
		query += " LIMIT ?"
		args = append(args, filter.Limit)
	}
	if filter.Offset > 0 {
		query += " OFFSET ?"
		args = append(args, filter.Offset)
	}

	rows, err := r.db.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	recipients := []models.Recipient{}
	for rows.Next() {
		var rec models.Recipient
		err := rows.Scan(&rec.ID, &rec.ListID, &rec.Email, &rec.Name, &rec.Variables, &rec.Tags, &rec.Status, &rec.CreatedAt)
		if err != nil {
			return nil, 0, err
		}
		recipients = append(recipients, rec)
	}

	return recipients, total, nil
}

// DeleteRecipient deletes a recipient. Only an active one: an address that
// unsubscribed, bounced, complained or was blocked is kept
// (ErrRecipientUnsubscribed), deleting it would let it be added back as
// active, losing the suppression.
func (r *RecipientRepository) DeleteRecipient(id string, listID string) error {
	// the list is part of the key: a recipient is deleted only through its own list
	res, err := r.db.Exec("DELETE FROM recipients WHERE id = ? AND list_id = ? AND COALESCE(NULLIF(status, ''), 'active') = 'active'",
		id, listID)
	if err != nil {
		return inUse(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var status sql.NullString
		err := r.db.QueryRow("SELECT status FROM recipients WHERE id = ? AND list_id = ?", id, listID).Scan(&status)
		if err == nil && status.String != "" && status.String != models.RecipientStatusActive {
			return ErrRecipientUnsubscribed
		}
		if err != nil && err != sql.ErrNoRows {
			return err
		}
	}
	return r.UpdateListCounts(listID)
}

// importBatchSize is how many rows one import transaction writes. One
// transaction per row meant a disk sync per row; one for the whole file would
// hold the database write lock for the whole import.
const importBatchSize = 1000

// importRecipientSQL is upsertRecipientSQL for an import: the variables of
// the file are merged into the stored ones, and a status from the file
// replaces only the active one. An address that unsubscribed, bounced, sent a
// complaint or was blocked stays so, whatever the file says: an old export
// must not bring it back to the mailing.
const importRecipientSQL = `
		INSERT INTO recipients (id, list_id, email, name, variables, tags, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(list_id, email) DO UPDATE SET
			name = CASE WHEN excluded.name = '' THEN name ELSE excluded.name END,
			variables = CASE
				WHEN excluded.variables = '' THEN variables
				WHEN json_valid(variables) AND json_type(variables) = 'object' THEN json_patch(variables, excluded.variables)
				ELSE excluded.variables END,
			tags = CASE WHEN excluded.tags = '' THEN tags ELSE excluded.tags END,
			status = CASE WHEN COALESCE(NULLIF(status, ''), 'active') = 'active' THEN excluded.status ELSE status END`

// importUnsubSQL writes the unsubscribe journal row of an address the file
// brought unsubscribed; an earlier row (with its campaign and source) is kept.
const importUnsubSQL = `
		INSERT INTO unsubscribes (list_id, recipient_id, email, source_type, created_at)
		SELECT list_id, id, email, ?, ? FROM recipients
		WHERE list_id = ? AND email = ? AND status = ?
		ON CONFLICT(list_id, email) DO NOTHING`

// Import column names, lower-cased; any other column becomes a variable
var (
	importEmailCols  = []string{"email", "e-mail", "email_address", "емейл", "почта", "электронная почта", "адрес"}
	importNameCols   = []string{"name", "full_name", "fullname", "имя", "фио"}
	importStatusCols = []string{"status", "state", "статус", "статус подписки", "subscription status"}
	importTagCols    = []string{"tags", "tag", "теги", "тег", "метки"}
	importAddedCols  = []string{"created_at", "date_added", "added", "added_at", "subscribed_at", "date",
		"дата добавления", "дата подписки", "добавлен", "дата"}
)

// importDateLayouts are the date formats of the "date added" column
var importDateLayouts = []string{
	time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02",
	"02.01.2006 15:04:05", "02.01.2006 15:04", "02.01.2006", "01/02/2006 15:04", "01/02/2006",
}

func parseImportDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, l := range importDateLayouts {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// importDelimiter guesses the field separator from the header line: Excel and
// Russian exports use ";", some use tabs.
func importDelimiter(header string) rune {
	best, n := ',', strings.Count(header, ",")
	for _, d := range []rune{';', '\t'} {
		if c := strings.Count(header, string(d)); c > n {
			best, n = d, c
		}
	}
	return best
}

// importTags splits a tags cell ("a, b; c") into a JSON array; "" for none.
func importTags(s string) string {
	var tags []string
	seen := map[string]bool{}
	for _, t := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '|' }) {
		if t = strings.TrimSpace(t); t != "" && !seen[t] {
			seen[t] = true
			tags = append(tags, t)
		}
	}
	if len(tags) == 0 {
		return ""
	}
	b, _ := json.Marshal(tags)
	return string(b)
}

// ImportOptions tunes ImportCSV. The zero value is not the panel's behaviour:
// the UI calls ImportCSV, which applies statuses and checks only addresses.
type ImportOptions struct {
	// Strict validates every row like AddRecipients callers do: the address
	// (ValidateEmail), the name, tags and variables (CheckVariables); a bad
	// row is skipped and reported by its number, and the report never holds
	// an address or a status value.
	Strict bool
	// MaxRows refuses a file with more data rows, before anything is written
	// (0: no limit).
	MaxRows int
	// MaxVarColumns refuses a file with more variable columns after the
	// header is read (0: no limit).
	MaxVarColumns int
	// ApplyStatuses lets the status column set the status of new addresses
	// (and journal an unsubscribe). Without it the column is ignored: new
	// rows are active and existing ones keep their status.
	ApplyStatuses bool
	// MarkMCP records in every batch transaction that the list was changed
	// through MCP (recipient_lists.mcp_changed_at), so rows are never saved
	// without the mark.
	MarkMCP bool
}

// ErrImportTooManyRows and ErrImportTooManyColumns are user-facing refusals
// of ImportOptions limits.
var (
	ErrImportTooManyRows    = errors.New("too many rows in the CSV")
	ErrImportTooManyColumns = errors.New("too many variable columns in the CSV")
	ErrImportBadColumn      = errors.New("a CSV column is not a valid variable name")
)

// newImportCSVReader makes a csv.Reader whose separator is taken from the
// header line.
func newImportCSVReader(reader io.Reader) *csv.Reader {
	br := bufio.NewReader(reader)
	if b, err := br.Peek(3); err == nil && string(b) == "\xef\xbb\xbf" {
		br.Discard(3)
	}
	first, _ := br.Peek(64 << 10)
	if i := strings.IndexByte(string(first), '\n'); i >= 0 {
		first = first[:i]
	}
	csvReader := csv.NewReader(br)
	csvReader.Comma = importDelimiter(string(first))
	csvReader.FieldsPerRecord = -1
	csvReader.LazyQuotes = true
	return csvReader
}

// ImportCSV is the panel's CSV import: statuses are applied and every address
// is checked with ValidateEmail; the other fields are not checked. See
// ImportCSVWith.
func (r *RecipientRepository) ImportCSV(listID string, reader io.Reader) (*models.RecipientImportResult, error) {
	return r.ImportCSVWith(listID, reader, ImportOptions{ApplyStatuses: true})
}

// ImportCSVWith imports recipients from CSV data. Recognized columns: email
// (required), name, status, tags and the date the address was added; every
// other column is saved as a recipient variable. The separator (",", ";" or
// a tab) is taken from the header. A row with a status that is not known is
// skipped and reported, so an inactive address never becomes active. Rows
// are written in batches of importBatchSize per transaction and the list
// counts are updated once at the end, so a file of tens of thousands of rows
// takes seconds.
//
// When a later batch fails, the result of what was saved is returned together
// with the error.
func (r *RecipientRepository) ImportCSVWith(listID string, reader io.Reader, opts ImportOptions) (*models.RecipientImportResult, error) {
	result := &models.RecipientImportResult{Statuses: map[string]int{}}

	if opts.MaxRows > 0 {
		// count the records before writing anything, so a file that is too
		// long is refused whole and not half imported
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, fmt.Errorf("failed to read CSV: %w", err)
		}
		cr := newImportCSVReader(bytes.NewReader(data))
		n := -1 // the header
		for {
			if _, err := cr.Read(); err == io.EOF {
				break
			} else if err != nil {
				var pe *csv.ParseError
				if !errors.As(err, &pe) {
					return nil, fmt.Errorf("failed to read CSV: %w", err)
				}
			}
			if n++; n > opts.MaxRows {
				return nil, fmt.Errorf("%w: at most %d rows per import", ErrImportTooManyRows, opts.MaxRows)
			}
		}
		reader = bytes.NewReader(data)
	}
	csvReader := newImportCSVReader(reader)

	header, err := csvReader.Read()
	if err != nil {
		return nil, fmt.Errorf("failed to read CSV header: %w", err)
	}

	emailIdx, nameIdx, statusIdx, tagsIdx, addedIdx := -1, -1, -1, -1, -1
	varCols := map[int]string{}
	for i, col := range header {
		col = strings.TrimSpace(col)
		low := strings.ToLower(col)
		switch {
		case emailIdx < 0 && slices.Contains(importEmailCols, low):
			emailIdx = i
		case nameIdx < 0 && slices.Contains(importNameCols, low):
			nameIdx = i
		case statusIdx < 0 && slices.Contains(importStatusCols, low):
			statusIdx = i
		case tagsIdx < 0 && slices.Contains(importTagCols, low):
			tagsIdx = i
		case addedIdx < 0 && slices.Contains(importAddedCols, low):
			addedIdx = i
		case col != "":
			varCols[i] = col
			result.Variables = append(result.Variables, col)
		}
	}

	if emailIdx == -1 {
		return nil, fmt.Errorf("email column not found in CSV")
	}
	if opts.MaxVarColumns > 0 && len(varCols) > opts.MaxVarColumns {
		return nil, fmt.Errorf("%w: %d columns are saved as variables, at most %d", ErrImportTooManyColumns, len(varCols), opts.MaxVarColumns)
	}
	if opts.Strict {
		for _, name := range varCols {
			if !VarNameRe.MatchString(name) || len(name) > MaxVarNameLen {
				return nil, fmt.Errorf("%w: %q (letters, digits and _, not starting with a digit, up to %d characters)", ErrImportBadColumn, capRunes(name, 40), MaxVarNameLen)
			}
		}
	}

	cell := func(record []string, i int) string {
		if i < 0 || i >= len(record) {
			return ""
		}
		return strings.TrimSpace(record[i])
	}
	// unknown statuses are reported once per value, not once per row
	unknown := map[string]int{}
	var unknownOrder []string
	defer func() {
		for _, v := range unknownOrder {
			if opts.Strict {
				// the value is the file's text and may be an address
				result.Errors = append(result.Errors, fmt.Sprintf("a status value that is not known: %d rows skipped", unknown[v]))
				continue
			}
			result.Errors = append(result.Errors, fmt.Sprintf("unknown status %q: %d rows skipped", v, unknown[v]))
		}
	}()

	// Batches committed before a failure stay in the list, so the counts are
	// updated on every way out, not only after a full import.
	defer r.UpdateListCounts(listID)

	var tx *sql.Tx
	var stmt, unsubStmt *sql.Stmt
	var startSeq int64
	inBatch := 0
	closeStmts := func() {
		stmt.Close()
		unsubStmt.Close()
	}
	commit := func() error {
		if tx == nil {
			return nil
		}
		closeStmts()
		if opts.MarkMCP {
			if err := addMCPSeen(tx, "recipient_lists", listID, startSeq); err != nil {
				tx.Rollback()
				tx, stmt, unsubStmt, inBatch = nil, nil, nil, 0
				return err
			}
		}
		err := tx.Commit()
		tx, stmt, unsubStmt, inBatch = nil, nil, nil, 0
		return err
	}
	defer func() {
		if tx != nil {
			closeStmts()
			tx.Rollback()
		}
	}()
	begin := func() error {
		var err error
		if tx, err = r.db.Begin(); err != nil {
			tx = nil
			return err
		}
		if opts.MarkMCP {
			if startSeq, err = changeSeq(tx, "recipient_lists", listID); err == nil {
				err = markMCPChanged(tx, listID)
			}
			if err != nil {
				tx.Rollback()
				tx = nil
				return err
			}
		}
		if stmt, err = tx.Prepare(importRecipientSQL); err == nil {
			if unsubStmt, err = tx.Prepare(importUnsubSQL); err != nil {
				stmt.Close()
			}
		}
		if err != nil {
			tx.Rollback()
			tx = nil
		}
		return err
	}

	for {
		record, err := csvReader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			// a malformed row is reported and skipped; any other error is
			// the upload itself failing and would repeat on every Read
			var pe *csv.ParseError
			if !errors.As(err, &pe) {
				return result, fmt.Errorf("failed to read CSV: %w", err)
			}
			result.Errors = append(result.Errors, fmt.Sprintf("line %d: %v", pe.StartLine, pe.Err))
			result.Total++
			continue
		}

		result.Total++
		line, _ := csvReader.FieldPos(0) // the line in the file, as an editor shows it

		if emailIdx >= len(record) {
			result.Errors = append(result.Errors, fmt.Sprintf("line %d: missing email column", line))
			result.Skipped++
			continue
		}

		email := NormalizeEmail(record[emailIdx])
		if email == "" {
			result.Skipped++
			continue
		}
		if !opts.Strict {
			// the panel keeps the other fields permissive but checks the address,
			// and the user owns the file, so the address is shown as written
			if msg := ValidateEmail(email); msg != "" {
				result.Errors = append(result.Errors, fmt.Sprintf("line %d (%s): %s", line, capRunes(strings.TrimSpace(record[emailIdx]), 100), msg))
				result.Skipped++
				continue
			}
		}
		name, tags := cell(record, nameIdx), importTags(cell(record, tagsIdx))
		if opts.Strict {
			reason := ""
			if msg := ValidateEmail(email); msg != "" {
				reason = msg
			} else if n, err := CleanRecipientName(name); err != nil {
				reason = err.Error()
			} else {
				name = n
				reason = checkImportTags(tags)
			}
			if reason != "" {
				result.Errors = append(result.Errors, fmt.Sprintf("line %d: %s", line, reason))
				result.Skipped++
				continue
			}
		}

		status, ok := models.RecipientStatusActive, true
		if opts.ApplyStatuses {
			status, ok = models.ImportStatus(cell(record, statusIdx))
		}
		if !ok {
			v := cell(record, statusIdx)
			if unknown[v] == 0 {
				unknownOrder = append(unknownOrder, v)
			}
			unknown[v]++
			result.Skipped++
			continue
		}

		variables := ""
		if len(varCols) > 0 {
			vars := map[string]string{}
			for i, name := range varCols {
				if v := cell(record, i); v != "" {
					vars[name] = v
				}
			}
			if opts.Strict {
				if err := checkImportVars(vars); err != nil {
					result.Errors = append(result.Errors, fmt.Sprintf("line %d: %v", line, err))
					result.Skipped++
					continue
				}
			}
			if len(vars) > 0 {
				b, _ := json.Marshal(vars)
				variables = string(b)
			}
		}

		now := time.Now()
		added := now
		if t, ok := parseImportDate(cell(record, addedIdx)); ok && t.Before(now) {
			added = t
		}

		if tx == nil {
			if err := begin(); err != nil {
				return result, fmt.Errorf("failed to start import: %w", err)
			}
		}

		// A failed statement does not abort an SQLite transaction: the row
		// is reported and the batch goes on.
		if _, err := stmt.Exec(uuid.New().String(), listID, email, name, variables,
			tags, status, added); err != nil {
			if opts.Strict {
				result.Errors = append(result.Errors, fmt.Sprintf("line %d: could not be saved", line))
			} else {
				result.Errors = append(result.Errors, fmt.Sprintf("line %d (%s): %v", line, email, err))
			}
			result.Skipped++
			continue
		}
		if status == models.RecipientStatusUnsubscribed {
			if _, err := unsubStmt.Exec(models.UnsubSourceImport, now.UTC(), listID, email, models.RecipientStatusUnsubscribed); err != nil {
				if opts.Strict {
					result.Errors = append(result.Errors, fmt.Sprintf("line %d: unsubscribe journal not written", line))
				} else {
					result.Errors = append(result.Errors, fmt.Sprintf("line %d (%s): unsubscribe journal: %v", line, email, err))
				}
			}
		}
		result.Imported++
		result.Statuses[status]++

		if inBatch++; inBatch >= importBatchSize {
			if err := commit(); err != nil {
				return result, fmt.Errorf("failed to save imported rows: %w", err)
			}
		}
	}
	if err := commit(); err != nil {
		return result, fmt.Errorf("failed to save imported rows: %w", err)
	}

	return result, nil
}

// recipientColumns are the columns ScanRecipient reads, for a query over
// "recipients r". The nullable text columns come as "", and a status that was
// never set is "active" (the column default), as everywhere else.
const recipientColumns = `r.id, r.list_id, r.email, COALESCE(r.name, ''), COALESCE(r.variables, ''),
		COALESCE(r.tags, ''), COALESCE(NULLIF(r.status, ''), 'active'), r.created_at`

// StreamRecipients returns an iterator for recipients to avoid loading all into memory.
// Caller must call Close() on returned rows when done.
func (r *RecipientRepository) StreamRecipients(listID string) (*sql.Rows, error) {
	return r.db.Query(`
		SELECT `+recipientColumns+`
		FROM recipients r WHERE list_id = ?
		ORDER BY created_at DESC`, listID)
}

// ScanRecipient scans a single recipient from rows
func (r *RecipientRepository) ScanRecipient(rows *sql.Rows) (*models.Recipient, error) {
	rec := &models.Recipient{}
	if err := rows.Scan(&rec.ID, &rec.ListID, &rec.Email, &rec.Name, &rec.Variables, &rec.Tags, &rec.Status, &rec.CreatedAt); err != nil {
		return nil, err
	}
	return rec, nil
}

// GetTags returns all unique tags from a list
func (r *RecipientRepository) GetTags(listID string) ([]string, error) {
	rows, err := r.db.Query(`
		SELECT DISTINCT json_each.value
		FROM recipients, json_each(CASE WHEN json_valid(recipients.tags) THEN recipients.tags ELSE '[]' END)
		WHERE recipients.list_id = ? AND json_each.type = 'text'
		ORDER BY json_each.value`, listID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tags := []string{}
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	return tags, rows.Err()
}
