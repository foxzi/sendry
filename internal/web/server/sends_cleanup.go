package server

import (
	"context"
	"time"

	"github.com/foxzi/sendry/internal/web/repository"
)

const (
	// sendsCleanupInterval is how often old sends are deleted
	sendsCleanupInterval = 24 * time.Hour
	// sendsCleanupBatch keeps each write lock on the database short
	sendsCleanupBatch = 500
	sendsCleanupPause = 100 * time.Millisecond
)

// purgeOldSends deletes the sends created before cutoff, batch by batch
func purgeOldSends(ctx context.Context, sends *repository.SendRepository, cutoff time.Time, batch int) (int, error) {
	total := 0
	for {
		n, err := sends.DeleteOlderThan(cutoff, batch)
		total += n
		if err != nil || n < batch {
			return total, err
		}
		select {
		case <-ctx.Done():
			return total, nil
		case <-time.After(sendsCleanupPause):
		}
	}
}

// sendsCleanupLoop deletes sends older than database.sends_max_age_days at
// startup and then every sendsCleanupInterval until ctx is done.
func (s *Server) sendsCleanupLoop(ctx context.Context) {
	if s.cfg.Database.SendsMaxAgeDays == nil || *s.cfg.Database.SendsMaxAgeDays <= 0 {
		return
	}
	days := *s.cfg.Database.SendsMaxAgeDays
	sends := repository.NewSendRepository(s.db.DB)
	ticker := time.NewTicker(sendsCleanupInterval)
	defer ticker.Stop()

	for {
		n, err := purgeOldSends(ctx, sends, time.Now().AddDate(0, 0, -days), sendsCleanupBatch)
		if err != nil {
			s.logger.Error("failed to delete old sends", "error", err)
		}
		if n > 0 {
			s.logger.Info("deleted old sends", "count", n, "max_age_days", days)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
