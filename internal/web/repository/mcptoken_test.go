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

func TestMCPToken_ListAllAndRevokeAny(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "user")
	addMCPTestUser(t, db, "u2", "user")
	repo := NewMCPTokenRepository(db)
	a := newMCPToken(t, repo, "u1", nil, time.Hour)
	b := newMCPToken(t, repo, "u2", nil, 0)

	all, err := repo.ListAll("", false)
	if err != nil || len(all) != 2 {
		t.Fatalf("list all: %v %v", all, err)
	}
	if all[0].OwnerEmail == "" {
		t.Error("owner is not joined")
	}
	if got, _ := repo.ListAll("u2@", false); len(got) != 1 || got[0].ID != b.ID {
		t.Errorf("search by owner: %v", got)
	}
	if got, _ := repo.ListAll("100%", false); len(got) != 0 {
		t.Errorf("LIKE wildcard must be escaped: %v", got)
	}

	ok, err := repo.RevokeAny(a.ID)
	if err != nil || !ok {
		t.Fatalf("revoke any: %v %v", ok, err)
	}
	if ok, _ := repo.RevokeAny(a.ID); ok {
		t.Error("second revoke reported success")
	}
	if ok, _ := repo.RevokeAny("nope"); ok {
		t.Error("unknown token revoked")
	}
	if _, err := repo.Authenticate(a.Token); !errors.Is(err, ErrMCPTokenInvalid) {
		t.Errorf("revoked by admin: %v", err)
	}
	if got, _ := repo.ListAll("", false); len(got) != 1 {
		t.Errorf("revoked must be hidden by default: %d", len(got))
	}
	if got, _ := repo.ListAll("", true); len(got) != 2 {
		t.Errorf("show revoked: %d", len(got))
	}
}

func TestMCPToken_ActiveLimit(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "user")
	addMCPTestUser(t, db, "u2", "user")
	repo := NewMCPTokenRepository(db)

	var first *models.MCPTokenCreateResult
	for i := 0; i < models.MaxActiveMCPTokensPerUser; i++ {
		r := newMCPToken(t, repo, "u1", nil, time.Hour)
		if first == nil {
			first = r
		}
	}
	if n, _ := countActiveMCPTokens(db, "u1", time.Now()); n != models.MaxActiveMCPTokensPerUser {
		t.Fatalf("active: %d", n)
	}
	if _, err := repo.Create(MCPTokenCreateOptions{UserID: "u1", Name: "x"}); !errors.Is(err, ErrMCPTokenLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	// the limit is per user
	newMCPToken(t, repo, "u2", nil, time.Hour)
	// a revoked token frees a slot
	if ok, _ := repo.Revoke(first.ID, "u1"); !ok {
		t.Fatal("revoke")
	}
	newMCPToken(t, repo, "u1", nil, time.Hour)
	// an expired token does not count
	if _, err := db.Exec(`UPDATE mcp_tokens SET expires_at = ? WHERE user_id = 'u1' AND revoked_at IS NULL AND id != (SELECT id FROM mcp_tokens WHERE user_id = 'u1' AND revoked_at IS NULL LIMIT 1)`, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n, _ := countActiveMCPTokens(db, "u1", time.Now()); n != 1 {
		t.Errorf("active after expiry: %d", n)
	}
	newMCPToken(t, repo, "u1", nil, time.Hour)
}

// Deleting a user through the real delete path removes the tokens with it.
func TestMCPToken_DeletedUserTokensStop(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "user")
	repo := NewMCPTokenRepository(db)
	tok := newMCPToken(t, repo, "u1", nil, time.Hour)
	if _, err := repo.Authenticate(tok.Token); err != nil {
		t.Fatal(err)
	}
	if err := NewSettingsRepository(db).DeleteUser("u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Authenticate(tok.Token); !errors.Is(err, ErrMCPTokenInvalid) {
		t.Errorf("token of a deleted user: %v", err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM mcp_tokens WHERE user_id = 'u1'`).Scan(&n)
	if n != 0 {
		t.Errorf("tokens left after user delete: %d", n)
	}
}

// A token issued before the groups were split keeps exactly the rights it had.
func TestMCPToken_OldPermissionKeys(t *testing.T) {
	db := setupTestDB(t)
	addMCPTestUser(t, db, "u1", "admin")
	repo := NewMCPTokenRepository(db)
	res := newMCPToken(t, repo, "u1", nil, time.Hour)
	for stored, want := range map[string][]string{
		`["read","templates","send_test"]`:     {"read", "pilot", "templates", "test_email"},
		`["read","send_test","send_test_any"]`: {"read", "pilot", "test_email", "send_test_any"},
		`["read","delete"]`:                    {"read", "delete_campaigns", "delete_templates", "delete_lists"},
		`["read","admin_read"]`:                {"read", "audit_log", "global_variables"},
		`["read","test_email"]`:                {"read", "test_email"},
	} {
		if _, err := db.Exec(`UPDATE mcp_tokens SET permissions = ? WHERE id = ?`, stored, res.ID); err != nil {
			t.Fatal(err)
		}
		auth, err := repo.Authenticate(res.Token)
		if err != nil || !slices.Equal(auth.Permissions, want) {
			t.Errorf("%s: %v %v", stored, auth, err)
		}
		all, err := repo.ListAll("", false)
		if err != nil || len(all) != 1 || len(all[0].Permissions) != len(want) {
			t.Errorf("%s: admin list %v %v", stored, all, err)
		}
	}
	// the role still narrows them
	if _, err := db.Exec(`UPDATE mcp_tokens SET permissions = '["read","admin_read"]'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET role = 'user' WHERE id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	if auth, err := repo.Authenticate(res.Token); err != nil || !slices.Equal(auth.Permissions, []string{"read"}) {
		t.Errorf("as user: %v %v", auth, err)
	}
}
