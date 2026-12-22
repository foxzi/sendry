package repository

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Statuses a job may be paused or cancelled from.
var (
	jobPausableFrom    = []string{"running"}
	jobCancellableFrom = []string{"running", "paused", "scheduled"}
)

// ErrJobNotFound is returned when the job to pause or cancel does not exist.
var ErrJobNotFound = errors.New("job not found")

// ErrJobNotOwned is returned when a cancel is limited to the pilots of one MCP
// user and the job is not one of them.
var ErrJobNotOwned = errors.New("job was not launched by this user through MCP")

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
	return r.transition(id, "paused", jobPausableFrom, nil)
}

// CancelJob cancels a running, paused or scheduled job, with the same
// guarantee as PauseJob. It is the panel's cancel: any job.
func (r *JobRepository) CancelJob(id string) (*JobTransition, error) {
	return r.transition(id, "cancelled", jobCancellableFrom, nil)
}

// CancelMCPPilot cancels, as CancelJob does, only a pilot launched through MCP
// by the user; any other job, or an empty userID, gives ErrJobNotOwned.
func (r *JobRepository) CancelMCPPilot(id, userID string) (*JobTransition, error) {
	if userID == "" {
		return nil, ErrJobNotOwned
	}
	return r.transition(id, "cancelled", jobCancellableFrom, &userID)
}

// ResumeJob resumes a paused job; errors as PauseJob.
func (r *JobRepository) ResumeJob(id string) (*JobTransition, error) {
	return r.transition(id, "running", []string{"paused"}, nil)
}

// RestartJob sets a completed or failed job running again (a retry of its
// failed items); errors as PauseJob.
func (r *JobRepository) RestartJob(id string) (*JobTransition, error) {
	return r.transition(id, "running", []string{"completed", "failed"}, nil)
}

// FinishJob is the worker's end of a job: completed or failed, only from
// running, so a job paused or cancelled since the worker read it keeps that.
func (r *JobRepository) FinishJob(id, status string) error {
	_, err := r.transition(id, status, []string{"running"}, nil)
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

func (r *JobRepository) transition(id, to string, from []string, onlyMCPUser *string) (*JobTransition, error) {
	tx, err := r.db.Begin() // takes the write lock (_txlock=immediate)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var prev, owner string
	var dryRun bool
	err = tx.QueryRow(`SELECT status, COALESCE(mcp_user_id, ''), COALESCE(dry_run, 0) FROM send_jobs WHERE id = ?`, id).Scan(&prev, &owner, &dryRun)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrJobNotFound
	}
	if err != nil {
		return nil, err
	}
	if onlyMCPUser != nil && (owner != *onlyMCPUser || !dryRun) {
		return nil, ErrJobNotOwned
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
