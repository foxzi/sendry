package repository

import (
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

func TestDNSBLRepository_SaveGet(t *testing.T) {
	repo := NewDNSBLRepository(setupTestDB(t))

	if c, err := repo.Get("mx1", "203.0.113.10"); err != nil || c != nil {
		t.Fatalf("Get() before any check = %v, %v; want nil", c, err)
	}

	first := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if err := repo.Save(&models.DNSBLCheck{ServerName: "mx1", IP: "203.0.113.10", Error: "timeout", CheckedAt: first}); err != nil {
		t.Fatal(err)
	}
	second := first.Add(time.Hour)
	if err := repo.Save(&models.DNSBLCheck{ServerName: "mx1", IP: "203.0.113.10", Result: `{"ip":"203.0.113.10"}`, CheckedAt: second}); err != nil {
		t.Fatal(err)
	}

	c, err := repo.Get("mx1", "203.0.113.10")
	if err != nil || c == nil {
		t.Fatalf("Get() = %v, %v", c, err)
	}
	if c.Error != "" || c.Result != `{"ip":"203.0.113.10"}` || !c.CheckedAt.Equal(second) {
		t.Errorf("Get() = %+v, want the second check only", c)
	}
	if c, _ := repo.Get("mx1", "203.0.113.11"); c != nil {
		t.Errorf("another address of the server got %+v", c)
	}
}
