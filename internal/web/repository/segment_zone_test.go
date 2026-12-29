package repository

import (
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

func TestSegmentDateInZone(t *testing.T) {
	for tz, want := range map[string]string{"": "2026-12-28 00:00:00", "Europe/Moscow": "2026-12-27 21:00:00"} {
		seg := &models.Segment{TZ: tz, Conditions: []models.SegmentCondition{
			{Field: models.SegmentFieldAdded, Op: models.SegmentOpAfter, Value: "2026-12-28"}}}
		if err := seg.Validate(); err != nil {
			t.Fatal(err)
		}
		_, args, err := segmentWhere(seg, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if args[0] != want {
			t.Errorf("zone %q: day starts at %v, want %s", tz, args[0], want)
		}
	}
	if err := (&models.Segment{TZ: "Mars/Base", Conditions: []models.SegmentCondition{
		{Field: models.SegmentFieldTag, Op: models.SegmentOpHas, Value: "x"}}}).Validate(); err == nil {
		t.Error("unknown time zone accepted")
	}
}
