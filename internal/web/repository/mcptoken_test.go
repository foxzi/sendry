package repository

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

func addMCPTestUser(t *testing.T, db *sql.DB, id, role string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO users (id, email, name, role, password_hash) VALUES (?, ?, '', ?, 'x')`, id, id+"@example.com", role)
	if err != nil {
		t.Fatal(err)
	}
}

func newMCPToken(t *testing.T, repo *MCPTokenRepository, userID string, perms []string, ttl time.Duration) *models.MCPTokenCreateResult {
	t.Helper()
	var exp *time.Time
	if ttl > 0 {
		e := time.Now().Add(ttl)
		exp = &e
	}
	res, err := repo.Create(MCPTokenCreateOptions{UserID: userID, Name: "t", Permissions: perms, ExpiresAt: exp})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestMCPToken_CreateStoresOnlyHash(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "user")
	repo := NewMCPTokenRepository(db)

	res := newMCPToken(t, repo, "u1", []string{"templates", "templates"}, time.Hour)
	if !strings.HasPrefix(res.Token, "smcp_") || strings.HasPrefix(res.Token, "sk_") {
		t.Errorf("token prefix: %s", res.Token)
	}
	if res.Prefix != res.Token[:13] {
		t.Errorf("prefix %q", res.Prefix)
	}
	// read is always on, no duplicates, display order
	if !slices.Equal(res.Permissions, []string{"read", "templates"}) {
		t.Errorf("permissions: %v", res.Permissions)
	}

	var hash, perms string
	if err := db.QueryRow(`SELECT token_hash, permissions FROM mcp_tokens WHERE id = ?`, res.ID).Scan(&hash, &perms); err != nil {
		t.Fatal(err)
	}
	if hash != HashKey(res.Token) || hash == res.Token {
		t.Errorf("stored hash %q", hash)
	}
	if perms != `["read","templates"]` {
		t.Errorf("stored permissions %s", perms)
	}

	if _, err := repo.Create(MCPTokenCreateOptions{UserID: "u1", Name: "x", Permissions: []string{"delete_all"}}); err == nil {
		t.Error("unknown permission accepted")
	}
}

func TestMCPToken_Authenticate(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "user")
	repo := NewMCPTokenRepository(db)
	res := newMCPToken(t, repo, "u1", []string{"pii"}, time.Hour)

	auth, err := repo.Authenticate(res.Token)
	if err != nil {
		t.Fatal(err)
	}
	if auth.User.ID != "u1" || auth.Token.ID != res.ID || !auth.Can("read") || !auth.Can("pii") || auth.Can("jobs") {
		t.Errorf("auth: user=%s perms=%v", auth.User.ID, auth.Permissions)
	}
	got, _ := repo.GetByID(res.ID)
	if got.LastUsedAt == nil {
		t.Error("last_used_at not updated")
	}

	for _, bad := range []string{"", "smcp_", "smcp_deadbeef", "sk_" + res.Token[5:], res.Token + "x"} {
		if _, err := repo.Authenticate(bad); !errors.Is(err, ErrMCPTokenInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestMCPToken_ExpiredAndRevoked(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "user")
	addMCPTestUser(t, db, "u2", "user")
	repo := NewMCPTokenRepository(db)

	expired := newMCPToken(t, repo, "u1", nil, time.Hour)
	if _, err := db.Exec(`UPDATE mcp_tokens SET expires_at = ? WHERE id = ?`, time.Now().Add(-time.Minute), expired.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Authenticate(expired.Token); !errors.Is(err, ErrMCPTokenInvalid) {
		t.Errorf("expired token: %v", err)
	}

	tok := newMCPToken(t, repo, "u1", nil, time.Hour)
	// another user cannot revoke it
	if ok, err := repo.Revoke(tok.ID, "u2"); err != nil || ok {
		t.Errorf("foreign revoke: %v %v", ok, err)
	}
	if _, err := repo.Authenticate(tok.Token); err != nil {
		t.Errorf("token broken by foreign revoke: %v", err)
	}
	if ok, err := repo.Revoke(tok.ID, "u1"); err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if _, err := repo.Authenticate(tok.Token); !errors.Is(err, ErrMCPTokenInvalid) {
		t.Errorf("revoked token: %v", err)
	}
	if ok, _ := repo.Revoke(tok.ID, "u1"); ok {
		t.Error("second revoke reported success")
	}
}

func TestMCPToken_UserGoneAndListIsPersonal(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "user")
	addMCPTestUser(t, db, "u2", "user")
	repo := NewMCPTokenRepository(db)
	a := newMCPToken(t, repo, "u1", nil, time.Hour)
	newMCPToken(t, repo, "u2", nil, time.Hour)

	list, err := repo.ListByUser("u1")
	if err != nil || len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("list: %v %v", list, err)
	}

	if _, err := db.Exec(`DELETE FROM users WHERE id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Authenticate(a.Token); !errors.Is(err, ErrMCPTokenInvalid) {
		t.Errorf("token of a deleted user: %v", err)
	}
}

func TestMCPToken_RoleChangeNarrowsPermissions(t *testing.T) {
	// pii is admin-only in this test: the role mapping decides
	old := models.MCPPermissions
	t.Cleanup(func() { models.MCPPermissions = old })
	models.MCPPermissions = slices.Clone(old)
	for i := range models.MCPPermissions {
		if models.MCPPermissions[i].Key == models.MCPPermPII {
			models.MCPPermissions[i].MinRole = models.RoleAdmin
		}
	}

	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "admin")
	repo := NewMCPTokenRepository(db)
	res := newMCPToken(t, repo, "u1", []string{"pii", "jobs"}, time.Hour)

	auth, err := repo.Authenticate(res.Token)
	if err != nil || !auth.Can("pii") || !auth.Can("jobs") {
		t.Fatalf("as admin: %v %v", auth, err)
	}

	if _, err := db.Exec(`UPDATE users SET role = 'user' WHERE id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	auth, err = repo.Authenticate(res.Token)
	if err != nil {
		t.Fatal(err)
	}
	if auth.Can("pii") || !auth.Can("jobs") || !auth.Can("read") {
		t.Errorf("after demotion: %v", auth.Permissions)
	}
	// the stored token is unchanged: promoting the user back restores the right
	if got, _ := repo.GetByID(res.ID); !got.HasPermission("pii") {
		t.Error("stored permissions were rewritten")
	}
}

func TestMCPToken_NeverExpires(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "user")
	repo := NewMCPTokenRepository(db)

	tok := newMCPToken(t, repo, "u1", nil, 0)
	if tok.ExpiresAt != nil {
		t.Fatalf("expiry set: %v", tok.ExpiresAt)
	}
	auth, err := repo.Authenticate(tok.Token)
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if auth.Token.ExpiresAt != nil || auth.Token.Expired(time.Now().AddDate(100, 0, 0)) {
		t.Error("token without expiry is reported as expiring")
	}
	if ok, err := repo.Revoke(tok.ID, "u1"); err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if _, err := repo.Authenticate(tok.Token); !errors.Is(err, ErrMCPTokenInvalid) {
		t.Errorf("revoked token without expiry: %v", err)
	}
}
