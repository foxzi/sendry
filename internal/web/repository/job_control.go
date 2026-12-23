package repository

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

// Statuses a job may be paused or cancelled from.
var (
	jobPausableFrom    = []string{"running"}
	jobCancellableFrom = []string{"running", "paused", "scheduled"}
)

// ErrJobNotFound is returned when the job to pause or cancel does not exist.
var ErrJobNotFound = errors.New("job not found")

// JobStatusError is returned when the job is in a status the change is not
// allowed from.
type JobStatusError struct {
	Status string // the current status
}

func (e *JobStatusError) Error() string { return "job is " + e.Status }

// JobTransition is what a successful pause or cancel changed.
type JobTransition struct {
	From string
	To   string
}

// PauseJob pauses a running job. The status is checked and changed in one
// conditional update, so a job that finished or was cancelled meanwhile is not
// touched. Errors: ErrJobNotFound, *JobStatusError.
func (r *JobRepository) PauseJob(id string) (*JobTransition, error) {
	return r.transition(id, "paused", jobPausableFrom)
}

// CancelJob cancels a running, paused or scheduled job, with the same
// guarantee as PauseJob.
func (r *JobRepository) CancelJob(id string) (*JobTransition, error) {
	return r.transition(id, "cancelled", jobCancellableFrom)
}

// ResumeJob resumes a paused job; errors as PauseJob.
func (r *JobRepository) ResumeJob(id string) (*JobTransition, error) {
	return r.transition(id, "running", []string{"paused"})
}

// RestartJob sets a completed or failed job running again (a retry of its
// failed items); errors as PauseJob.
func (r *JobRepository) RestartJob(id string) (*JobTransition, error) {
	return r.transition(id, "running", []string{"completed", "failed"})
}

// FinishJob is the worker's end of a job: completed or failed, only from
// running, so a job paused or cancelled since the worker read it keeps that.
func (r *JobRepository) FinishJob(id, status string) error {
	_, err := r.transition(id, status, []string{"running"})
	return err
}

// JobStatus returns the current status of a job ("" when it does not exist).
func (r *JobRepository) JobStatus(id string) (string, error) {
	var st string
	err := r.db.QueryRow(`SELECT status FROM send_jobs WHERE id = ?`, id).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return st, err
}

func (r *JobRepository) transition(id, to string, from []string) (*JobTransition, error) {
	return r.transitionChecked(id, to, from, nil)
}

// errNothingToRetry is what the retry's pre-check returns to stop without a change.
var errNothingToRetry = errors.New("no failed items")

// countItems counts the items of a job in a status.
func countItems(tx execer, jobID, status string) (int, error) {
	var n int
	err := tx.QueryRow(`SELECT COUNT(*) FROM send_job_items WHERE job_id = ? AND status = ?`, jobID, status).Scan(&n)
	return n, err
}

// WillSendOnResume counts the emails a resume of the job lets out: the pending
// ones, and with an automatic A/B test whose winner is not picked also the
// held ones of the final part, because the worker picks the winner by itself
// and releases them. The held items of a manual test wait for a person
// (send_ab_winner) and are not counted.
func (r *JobRepository) WillSendOnResume(id string) (int, error) {
	q := r.db
	n, err := countItems(q, id, "pending")
	if err != nil {
		return 0, err
	}
	var autoUndecided bool
	err = q.QueryRow(`SELECT COALESCE(ab_test_percent, 0) > 0 AND COALESCE(ab_manual, 0) = 0 AND COALESCE(ab_winner_id, '') = ''
		FROM send_jobs WHERE id = ?`, id).Scan(&autoUndecided)
	if errors.Is(err, sql.ErrNoRows) {
		return n, nil
	}
	if err != nil {
		return 0, err
	}
	if autoUndecided {
		held, err := countItems(q, id, models.JobItemStatusHeld)
		if err != nil {
			return 0, err
		}
		n += held
	}
	return n, nil
}

// RetryJob puts the failed items of a completed or failed job back to pending
// and sets the job running again, in one transaction, and returns how many
// items were reset. A job without failed items is left as it is
// (0, nil). With keepFrozen the frozen campaign settings and templates are kept
// even when nothing was delivered, so the retry resends the email the job was
// launched with (MCP); without it they are dropped then and the retry takes
// the current campaign and templates (the panel). Errors: ErrJobNotFound,
// *JobStatusError.
func (r *JobRepository) RetryJob(id string, keepFrozen bool) (int64, error) {
	var n int64
	_, err := r.transitionChecked(id, "running", []string{"completed", "failed"}, func(tx *sql.Tx) error {
		failed, err := countItems(tx, id, models.JobItemStatusFailed)
		if err != nil {
			return err
		}
		if failed == 0 {
			return errNothingToRetry
		}
		n, err = resetFailedItems(tx, id, keepFrozen)
		return err
	})
	if errors.Is(err, errNothingToRetry) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return n, nil
}

// transitionChecked is transition with a check run in the same transaction
// after the status is verified and before it is changed; an error of it stops
// the change.
func (r *JobRepository) transitionChecked(id, to string, from []string, pre func(*sql.Tx) error) (*JobTransition, error) {
	tx, err := r.db.Begin() // takes the write lock (_txlock=immediate)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var prev string
	err = tx.QueryRow(`SELECT status FROM send_jobs WHERE id = ?`, id).Scan(&prev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrJobNotFound
	}
	if err != nil {
		return nil, err
	}

	if pre != nil {
		if !slices.Contains(from, prev) {
			return nil, &JobStatusError{Status: prev}
		}
		if err := pre(tx); err != nil {
			return nil, err
		}
	}

	now := time.Now()
	// the same columns setJobStatus sets
	var startedAt, completedAt *time.Time
	switch to {
	case "running":
		startedAt = &now
	case "completed", "failed", "cancelled":
		completedAt = &now
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	args := []any{to, startedAt, completedAt, now, id}
	for _, s := range from {
		args = append(args, s)
	}
	res, err := tx.Exec(`UPDATE send_jobs SET status = ?, started_at = COALESCE(started_at, ?), completed_at = ?, updated_at = ?
		WHERE id = ? AND status IN (`+marks+`)`, args...)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, &JobStatusError{Status: prev}
	}
	if to == "running" {
		// a resume keeps the frozen settings; a restart after a retry that
		// dropped them freezes again
		if err := freezeJobSettings(tx, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return &JobTransition{From: prev, To: to}, nil
}
