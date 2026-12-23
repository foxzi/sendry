package repository

import (
	"database/sql"
	"errors"

	"github.com/foxzi/sendry/internal/web/models"
)

// Why a winner cannot be sent.
var (
	// ErrNoABTest: the job has no A/B test.
	ErrNoABTest = errors.New("the run has no A/B test")
	// ErrNotInABTest: the version was not one of the test.
	ErrNotInABTest = errors.New("the version is not part of the A/B test")
)

// ABWinnerResult is what a sent winner changed.
type ABWinnerResult struct {
	Job         *models.SendJob
	VariantName string
	Released    int64 // held items that became pending
}

// PickABWinner sends a version to the final part of the A/B test of a job: the
// rules of the panel's "send winner" and of the MCP tool. The job must have a
// test and be running or paused, the version must be one of the test, and the
// winner must not have been picked.
// Errors: ErrJobNotFound, ErrNoABTest, *JobStatusError, ErrNotInABTest,
// ErrABDecided.
func PickABWinner(jobs *JobRepository, tr *TrackingRepository, jobID, variantID string) (*ABWinnerResult, error) {
	job, err := jobs.GetByID(jobID)
	if err != nil {
		return nil, err
	}
	if job == nil {
		return nil, ErrJobNotFound
	}
	if !job.AB.Enabled() {
		return nil, ErrNoABTest
	}
	if job.Status != "running" && job.Status != "paused" {
		return nil, &JobStatusError{Status: job.Status}
	}
	// the version must be one of the test: a variant of the campaign added
	// later was never compared
	results, err := tr.ABResults(jobID)
	if err != nil {
		return nil, err
	}
	var picked *models.ABVariantResult
	for i := range results {
		if results[i].VariantID == variantID {
			picked = &results[i]
		}
	}
	if picked == nil {
		return nil, ErrNotInABTest
	}
	n, err := jobs.ReleaseABHeld(jobID, variantID)
	if err != nil {
		return nil, err
	}
	return &ABWinnerResult{Job: job, VariantName: picked.VariantName, Released: n}, nil
}

// LatestPilot returns the newest pilot (dry run) of a campaign, nil if none.
// With sentOnly only pilots that handed at least one email to the MTA count: a
// pilot cancelled or failed before that has shown nobody anything.
func (r *JobRepository) LatestPilot(campaignID string, sentOnly bool) (*models.SendJob, error) {
	var id string
	err := r.db.QueryRow(`SELECT id FROM send_jobs WHERE campaign_id = ? AND COALESCE(dry_run, 0) = 1
		AND (? = 0 OR EXISTS (SELECT 1 FROM send_job_items i WHERE i.job_id = send_jobs.id AND i.status IN ('queued', 'sent')))
		ORDER BY created_at DESC LIMIT 1`, campaignID, sentOnly).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return r.GetByID(id)
}

// UnfinishedJob returns the id and status of a launch of the campaign that is
// scheduled, running or paused ("" when there is none): the one that keeps
// another launch of the campaign from starting.
func (r *JobRepository) UnfinishedJob(campaignID string) (id, status string, err error) {
	err = r.db.QueryRow(`SELECT id, status FROM send_jobs
		WHERE campaign_id = ? AND status IN ('scheduled', 'running', 'paused') ORDER BY created_at LIMIT 1`, campaignID).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return id, status, err
}
