package repository

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/tracking"
)

func TestSettingsRepository_GlobalVariables(t *testing.T) {
	db := setupTestDB(t)
	repo := NewSettingsRepository(db)

	// Set variables
	vars := map[string]string{
		"company_name":  "Test Company",
		"support_email": "support@test.com",
		"website":       "https://test.com",
	}

	for key, value := range vars {
		if err := repo.SetVariable(key, value, "Test variable"); err != nil {
			t.Fatalf("SetVariable(%s) error = %v", key, err)
		}
	}

	// Get all variables
	got, err := repo.GetAllVariables()
	if err != nil {
		t.Fatalf("GetAllVariables() error = %v", err)
	}

	if len(got) != 3 {
		t.Errorf("GetAllVariables() returned %d variables, want 3", len(got))
	}

	// Get variables as map
	gotMap, err := repo.GetGlobalVariablesMap()
	if err != nil {
		t.Fatalf("GetGlobalVariablesMap() error = %v", err)
	}

	if gotMap["company_name"] != "Test Company" {
		t.Errorf("GetGlobalVariablesMap()[company_name] = %v, want %v", gotMap["company_name"], "Test Company")
	}

	// Update variable
	if err := repo.SetVariable("company_name", "Updated Company", "Updated"); err != nil {
		t.Fatalf("SetVariable() update error = %v", err)
	}

	gotMap, _ = repo.GetGlobalVariablesMap()
	if gotMap["company_name"] != "Updated Company" {
		t.Errorf("GetGlobalVariablesMap()[company_name] after update = %v, want %v", gotMap["company_name"], "Updated Company")
	}

	// Delete variable
	if err := repo.DeleteVariable("website"); err != nil {
		t.Fatalf("DeleteVariable() error = %v", err)
	}

	got, _ = repo.GetAllVariables()
	if len(got) != 2 {
		t.Errorf("GetAllVariables() after delete returned %d variables, want 2", len(got))
	}
}

func TestSettingsRepository_CurrentYearBuiltin(t *testing.T) {
	db := setupTestDB(t)
	repo := NewSettingsRepository(db)

	gotMap, err := repo.GetGlobalVariablesMap()
	if err != nil {
		t.Fatalf("GetGlobalVariablesMap() error = %v", err)
	}
	if want := strconv.Itoa(time.Now().Year()); gotMap["current_year"] != want {
		t.Errorf("current_year = %q, want %q", gotMap["current_year"], want)
	}

	// A global variable with the same key wins over the built-in
	if err := repo.SetVariable("current_year", "1999", ""); err != nil {
		t.Fatalf("SetVariable() error = %v", err)
	}
	gotMap, _ = repo.GetGlobalVariablesMap()
	if gotMap["current_year"] != "1999" {
		t.Errorf("current_year with override = %q, want %q", gotMap["current_year"], "1999")
	}
}

func TestSettingsRepository_Settings(t *testing.T) {
	db := setupTestDB(t)
	repo := NewSettingsRepository(db)

	// Set setting
	if err := repo.SetSetting("test_key", "test_value"); err != nil {
		t.Fatalf("SetSetting() error = %v", err)
	}

	// Get setting
	got, err := repo.GetSetting("test_key")
	if err != nil {
		t.Fatalf("GetSetting() error = %v", err)
	}

	if got != "test_value" {
		t.Errorf("GetSetting() = %v, want %v", got, "test_value")
	}

	// Update setting
	if err := repo.SetSetting("test_key", "updated_value"); err != nil {
		t.Fatalf("SetSetting() update error = %v", err)
	}

	got, _ = repo.GetSetting("test_key")
	if got != "updated_value" {
		t.Errorf("GetSetting() after update = %v, want %v", got, "updated_value")
	}

	// Get non-existent setting
	got, err = repo.GetSetting("non_existent")
	if err != nil {
		t.Fatalf("GetSetting() error = %v", err)
	}
	if got != "" {
		t.Errorf("GetSetting() for non-existent = %v, want empty string", got)
	}
}

func TestSettingsRepository_AuditLog(t *testing.T) {
	db := setupTestDB(t)
	repo := NewSettingsRepository(db)

	// Add audit log entry
	entry := &models.AuditLogEntry{
		UserID:     "user-123",
		UserEmail:  "test@example.com",
		Action:     "create",
		EntityType: "template",
		EntityID:   "tmpl-123",
		Details:    `{"name": "Test Template"}`,
		IPAddress:  "127.0.0.1",
	}

	if err := repo.AddAuditLog(entry); err != nil {
		t.Fatalf("AddAuditLog() error = %v", err)
	}

	// Add more entries
	entry2 := &models.AuditLogEntry{
		UserID:     "user-123",
		UserEmail:  "test@example.com",
		Action:     "update",
		EntityType: "template",
		EntityID:   "tmpl-123",
	}
	repo.AddAuditLog(entry2)

	entry3 := &models.AuditLogEntry{
		UserID:     "user-456",
		UserEmail:  "other@example.com",
		Action:     "delete",
		EntityType: "campaign",
		EntityID:   "camp-123",
	}
	repo.AddAuditLog(entry3)

	// List all
	entries, total, err := repo.ListAuditLog(models.AuditLogFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListAuditLog() error = %v", err)
	}

	if len(entries) != 3 {
		t.Errorf("ListAuditLog() returned %d entries, want 3", len(entries))
	}
	if total != 3 {
		t.Errorf("ListAuditLog() total = %d, want 3", total)
	}

	// Filter by user
	entries, _, err = repo.ListAuditLog(models.AuditLogFilter{UserID: "user-123", Limit: 10})
	if err != nil {
		t.Fatalf("ListAuditLog() error = %v", err)
	}

	if len(entries) != 2 {
		t.Errorf("ListAuditLog() with user filter returned %d entries, want 2", len(entries))
	}

	// Filter by action
	entries, _, err = repo.ListAuditLog(models.AuditLogFilter{Action: "delete", Limit: 10})
	if err != nil {
		t.Fatalf("ListAuditLog() error = %v", err)
	}

	if len(entries) != 1 {
		t.Errorf("ListAuditLog() with action filter returned %d entries, want 1", len(entries))
	}
}

func TestSettingsRepository_LogActionClientIP(t *testing.T) {
	db := setupTestDB(t)
	repo := NewSettingsRepository(db)
	proxies, err := tracking.ParseTrustedProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	repo.SetTrustedProxies(proxies)

	tests := []struct {
		action     string
		remoteAddr string
		xff        string
		want       string
	}{
		{"untrusted_peer", "198.51.100.7:1234", "203.0.113.5", "198.51.100.7"},
		{"trusted_proxy", "127.0.0.1:1234", "203.0.113.5", "203.0.113.5"},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.RemoteAddr = tt.remoteAddr
		req.Header.Set("X-Forwarded-For", tt.xff)
		repo.LogAction(req, "user-1", "u@example.com", tt.action, "test", "", "")

		entries, _, err := repo.ListAuditLog(models.AuditLogFilter{Action: tt.action, Limit: 10})
		if err != nil {
			t.Fatalf("ListAuditLog() error = %v", err)
		}
		if len(entries) != 1 || entries[0].IPAddress != tt.want {
			t.Errorf("%s: logged IP = %+v, want %s", tt.action, entries, tt.want)
		}
	}
}

func TestListAuditLogFilters(t *testing.T) {
	db := setupTestDB(t)
	r := NewSettingsRepository(db)
	for _, e := range []models.AuditLogEntry{
		{UserID: "u1", UserEmail: "A@example.com", Action: "create", EntityType: "template", EntityID: "t1"},
		{UserID: "u1", UserEmail: "A@example.com", Action: "delete", EntityType: "template", EntityID: "t2"},
		{UserID: "u2", UserEmail: "b@example.com", Action: "create", EntityType: "campaign", EntityID: "c1"},
	} {
		if err := r.AddAuditLog(&e); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(t, db, `UPDATE audit_log SET created_at = '2020-05-01 10:00:00' WHERE entity_id = 't2'`)
	day := func(s string) *time.Time {
		v, _ := time.Parse("2006-01-02", s)
		return &v
	}
	for name, c := range map[string]struct {
		f    models.AuditLogFilter
		want int
	}{
		"none":        {models.AuditLogFilter{}, 3},
		"user id":     {models.AuditLogFilter{UserID: "u1"}, 2},
		"user email":  {models.AuditLogFilter{UserEmail: "a@EXAMPLE.com"}, 2},
		"entity":      {models.AuditLogFilter{EntityType: "template", EntityID: "t1"}, 1},
		"action":      {models.AuditLogFilter{Action: "create"}, 2},
		"since":       {models.AuditLogFilter{Since: day("2021-01-01")}, 2},
		"until":       {models.AuditLogFilter{Until: day("2021-01-01")}, 1},
		"both":        {models.AuditLogFilter{Since: day("2020-01-01"), Until: day("2020-12-31")}, 1},
		"offset only": {models.AuditLogFilter{Offset: 2}, 1},
	} {
		got, total, err := r.ListAuditLog(c.f)
		if err != nil || len(got) != c.want {
			t.Errorf("%s: %d entries (total %d), want %d, err %v", name, len(got), total, c.want, err)
		}
	}
	// the total ignores the page
	got, total, _ := r.ListAuditLog(models.AuditLogFilter{Limit: 1})
	if len(got) != 1 || total != 3 {
		t.Errorf("page: %d of %d", len(got), total)
	}
}
