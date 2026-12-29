package repository

import (
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

// The chart cuts days in the viewer's zone: 22:30 UTC is the next day in UTC+3
func TestTimeSeriesDayInZone(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	y := time.Now().UTC().AddDate(0, 0, -2)
	at := time.Date(y.Year(), y.Month(), y.Day(), 22, 30, 0, 0, time.UTC)
	if _, err := db.Exec(`INSERT INTO sends (id, from_address, to_addresses, sender_domain, server_name, status, created_at)
		VALUES ('s1', 'a@example.com', '[]', 'example.com', 'mx1', 'sent', ?)`, at); err != nil {
		t.Fatal(err)
	}
	msk := time.FixedZone("MSK", 3*3600)
	for _, c := range []struct {
		loc *time.Location
		day int
	}{{nil, at.Day()}, {msk, at.In(msk).Day()}} {
		points, err := NewSendRepository(db).GetTimeSeries(models.MonitoringFilter{Period: "7d", Loc: c.loc})
		if err != nil {
			t.Fatal(err)
		}
		if len(points) != 1 || points[0].Timestamp.Day() != c.day {
			t.Errorf("zone %v: points %+v, want one on day %d", c.loc, points, c.day)
		}
	}
}
