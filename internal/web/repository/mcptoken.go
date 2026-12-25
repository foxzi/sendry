package repository

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/google/uuid"
)

// ErrMCPTokenInvalid is returned for an unknown, revoked or expired token, and
// for a token whose user is gone.
var ErrMCPTokenInvalid = errors.New("invalid MCP token")

// ErrMCPTokenLimit is returned by Create when the user already holds
// models.MaxActiveMCPTokensPerUser active tokens.
var ErrMCPTokenLimit = errors.New("too many active MCP tokens")

type MCPTokenRepository struct {
	db *sql.DB
}

func NewMCPTokenRepository(db *sql.DB) *MCPTokenRepository {
	return &MCPTokenRepository{db: db}
}

// MCPTokenCreateOptions are the options for a new token.
type MCPTokenCreateOptions struct {
	UserID      string
	Name        string
	Permissions []string   // "read" is added; roles are checked by the caller
	ExpiresAt   *time.Time // nil: the token never expires
}

// Create makes a token and returns it with the raw value (shown only once).
func (r *MCPTokenRepository) Create(opts MCPTokenCreateOptions) (*models.MCPTokenCreateResult, error) {
	if opts.UserID == "" {
		return nil, errors.New("user is required")
	}
	perms, err := models.NormalizeMCPPermissions(opts.Permissions)
	if err != nil {
		return nil, err
	}
	permJSON, err := json.Marshal(perms)
	if err != nil {
		return nil, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("failed to generate token: %w", err)
	}
	raw := models.MCPTokenPrefix + hex.EncodeToString(b)

	t := models.MCPToken{
		ID:          uuid.New().String(),
		UserID:      opts.UserID,
		Name:        opts.Name,
		Hash:        HashKey(raw),
		Prefix:      raw[:len(models.MCPTokenPrefix)+8],
		Permissions: perms,
		CreatedAt:   time.Now(),
		ExpiresAt:   opts.ExpiresAt,
	}
	// Count and insert in one transaction (the DSN takes the write lock at
	// BEGIN), so parallel requests cannot go over the limit.
	tx, err := r.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("failed to create MCP token: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	active, err := countActiveMCPTokens(tx, opts.UserID, t.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("failed to create MCP token: %w", err)
	}
	if active >= models.MaxActiveMCPTokensPerUser {
		return nil, ErrMCPTokenLimit
	}
	_, err = tx.Exec(`
		INSERT INTO mcp_tokens (id, user_id, name, token_hash, token_prefix, permissions, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.UserID, t.Name, t.Hash, t.Prefix, string(permJSON), t.CreatedAt, t.ExpiresAt)
	if err != nil {
		return nil, fmt.Errorf("failed to create MCP token: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to create MCP token: %w", err)
	}
	return &models.MCPTokenCreateResult{MCPToken: t, Token: raw}, nil
}

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// countActiveMCPTokens counts in Go: expires_at is stored as text and its
// time zone suffix makes comparing it in SQL unreliable.
func countActiveMCPTokens(q queryer, userID string, now time.Time) (int, error) {
	rows, err := q.Query(`SELECT expires_at FROM mcp_tokens WHERE user_id = ? AND revoked_at IS NULL`, userID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var exp sql.NullTime
		if err := rows.Scan(&exp); err != nil {
			return 0, err
		}
		if !exp.Valid || now.Before(exp.Time) {
			n++
		}
	}
	return n, rows.Err()
}

// CountActive returns the number of active (not revoked, not expired) tokens of the user.
func (r *MCPTokenRepository) CountActive(userID string) (int, error) {
	return countActiveMCPTokens(r.db, userID, time.Now())
}

// CountAll returns how many tokens the user has, revoked and expired included.
func (r *MCPTokenRepository) CountAll(userID string) (int, error) {
	var n int
	err := r.db.QueryRow(`SELECT COUNT(*) FROM mcp_tokens WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

const mcpTokenColumns = `id, user_id, name, token_hash, token_prefix, permissions, created_at, expires_at, last_used_at, revoked_at`

type rowScanner interface{ Scan(dest ...any) error }

// parseMCPPermissions reads the stored permissions; keys of groups that were
// split later become the current ones, the row itself is not rewritten.
func parseMCPPermissions(stored string) []string {
	var perms []string
	_ = json.Unmarshal([]byte(stored), &perms)
	return models.ExpandMCPPermissions(perms)
}

func scanMCPToken(s rowScanner) (*models.MCPToken, error) {
	t := &models.MCPToken{}
	var perms string
	var expires, lastUsed, revoked sql.NullTime
	if err := s.Scan(&t.ID, &t.UserID, &t.Name, &t.Hash, &t.Prefix, &perms, &t.CreatedAt, &expires, &lastUsed, &revoked); err != nil {
		return nil, err
	}
	if expires.Valid {
		t.ExpiresAt = &expires.Time
	}
	t.Permissions = parseMCPPermissions(perms)
	if lastUsed.Valid {
		t.LastUsedAt = &lastUsed.Time
	}
	if revoked.Valid {
		t.RevokedAt = &revoked.Time
	}
	return t, nil
}

// ListByUser returns the tokens of one user, newest first. Other users' tokens are never returned.
func (r *MCPTokenRepository) ListByUser(userID string) ([]*models.MCPToken, error) {
	rows, err := r.db.Query(`SELECT `+mcpTokenColumns+` FROM mcp_tokens WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.MCPToken
	for rows.Next() {
		t, err := scanMCPToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListAll returns the tokens of all users with their owners, newest first, for
// the admin page. Revoked tokens are left out unless includeRevoked is set. A
// non-empty search matches the owner's email or name or the token name.
func (r *MCPTokenRepository) ListAll(search string, includeRevoked bool) ([]*models.MCPTokenWithOwner, error) {
	q := `SELECT t.id, t.user_id, t.name, t.token_hash, t.token_prefix, t.permissions, t.created_at,
			t.expires_at, t.last_used_at, t.revoked_at, u.email, COALESCE(u.name, '')
		FROM mcp_tokens t JOIN users u ON u.id = t.user_id WHERE 1=1`
	var args []any
	if !includeRevoked {
		q += ` AND t.revoked_at IS NULL`
	}
	if search = strings.TrimSpace(search); search != "" {
		like := "%" + escapeLike(search) + "%"
		q += ` AND (u.email LIKE ? ESCAPE '\' OR u.name LIKE ? ESCAPE '\' OR t.name LIKE ? ESCAPE '\')`
		args = append(args, like, like, like)
	}
	rows, err := r.db.Query(q+` ORDER BY t.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.MCPTokenWithOwner
	for rows.Next() {
		var o models.MCPTokenWithOwner
		var perms string
		var expires, lastUsed, revoked sql.NullTime
		if err := rows.Scan(&o.ID, &o.UserID, &o.Name, &o.Hash, &o.Prefix, &perms, &o.CreatedAt,
			&expires, &lastUsed, &revoked, &o.OwnerEmail, &o.OwnerName); err != nil {
			return nil, err
		}
		o.Permissions = parseMCPPermissions(perms)
		if expires.Valid {
			o.ExpiresAt = &expires.Time
		}
		if lastUsed.Valid {
			o.LastUsedAt = &lastUsed.Time
		}
		if revoked.Valid {
			o.RevokedAt = &revoked.Time
		}
		out = append(out, &o)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// RevokeAny revokes a token of any user (admin action). It reports false when
// the token does not exist or is already revoked.
func (r *MCPTokenRepository) RevokeAny(id string) (bool, error) {
	res, err := r.db.Exec(`UPDATE mcp_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, time.Now(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// GetByID returns a token by ID, or nil.
func (r *MCPTokenRepository) GetByID(id string) (*models.MCPToken, error) {
	t, err := scanMCPToken(r.db.QueryRow(`SELECT `+mcpTokenColumns+` FROM mcp_tokens WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return t, err
}

// Revoke revokes the token of the user. It reports false when the user has no
// such active token, so nobody can revoke someone else's token.
func (r *MCPTokenRepository) Revoke(id, userID string) (bool, error) {
	res, err := r.db.Exec(`UPDATE mcp_tokens SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`,
		time.Now(), id, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Authenticate checks a raw token: it must exist, not be revoked or expired,
// and its user must still exist. The effective permissions are the token's
// permissions narrowed to the user's current role. last_used_at is updated.
func (r *MCPTokenRepository) Authenticate(raw string) (*models.MCPAuth, error) {
	auth, err := r.Verify(raw)
	if err != nil {
		return nil, err
	}
	if err := r.TouchLastUsed(auth); err != nil {
		return nil, err
	}
	return auth, nil
}

// TouchLastUsed records a use of the token authenticated by Verify.
func (r *MCPTokenRepository) TouchLastUsed(auth *models.MCPAuth) error {
	now := time.Now()
	if _, err := r.db.Exec(`UPDATE mcp_tokens SET last_used_at = ? WHERE id = ?`, now, auth.Token.ID); err != nil {
		return err
	}
	auth.Token.LastUsedAt = &now
	return nil
}

// Verify is Authenticate without the last_used_at write, so a caller can
// rate-limit before touching the database again.
func (r *MCPTokenRepository) Verify(raw string) (*models.MCPAuth, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, models.MCPTokenPrefix) {
		return nil, ErrMCPTokenInvalid
	}
	t, err := scanMCPToken(r.db.QueryRow(`SELECT `+mcpTokenColumns+` FROM mcp_tokens WHERE token_hash = ?`, HashKey(raw)))
	if err == sql.ErrNoRows {
		return nil, ErrMCPTokenInvalid
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if !t.Active(now) {
		return nil, ErrMCPTokenInvalid
	}

	u := &models.User{}
	err = r.db.QueryRow(`
		SELECT id, email, COALESCE(name, ''), COALESCE(role, 'user'), created_at, updated_at
		FROM users WHERE id = ?`, t.UserID,
	).Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.CreatedAt, &u.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, ErrMCPTokenInvalid
	}
	if err != nil {
		return nil, err
	}

	return &models.MCPAuth{
		Token:       t,
		User:        u,
		Permissions: models.MCPPermissionsAllowedForRole(t.Permissions, u.Role),
	}, nil
}
