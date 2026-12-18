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
	_, err = r.db.Exec(`
		INSERT INTO mcp_tokens (id, user_id, name, token_hash, token_prefix, permissions, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.UserID, t.Name, t.Hash, t.Prefix, string(permJSON), t.CreatedAt, t.ExpiresAt)
	if err != nil {
		return nil, fmt.Errorf("failed to create MCP token: %w", err)
	}
	return &models.MCPTokenCreateResult{MCPToken: t, Token: raw}, nil
}

const mcpTokenColumns = `id, user_id, name, token_hash, token_prefix, permissions, created_at, expires_at, last_used_at, revoked_at`

type rowScanner interface{ Scan(dest ...any) error }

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
	_ = json.Unmarshal([]byte(perms), &t.Permissions)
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

	if _, err := r.db.Exec(`UPDATE mcp_tokens SET last_used_at = ? WHERE id = ?`, now, t.ID); err != nil {
		return nil, err
	}
	t.LastUsedAt = &now
	return &models.MCPAuth{
		Token:       t,
		User:        u,
		Permissions: models.MCPPermissionsAllowedForRole(t.Permissions, u.Role),
	}, nil
}
