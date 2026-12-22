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
// winner must not have been picked. With expectedHeld >= 0 the job must have
// exactly that many held items, counted in the transaction of the release.
// Errors: ErrJobNotFound, ErrNoABTest, *JobStatusError, ErrNotInABTest,
// ErrABDecided, *CountMismatchError.
func PickABWinner(jobs *JobRepository, tr *TrackingRepository, jobID, variantID string, expectedHeld int) (*ABWinnerResult, error) {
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
	n, err := jobs.ReleaseABHeldExpecting(jobID, variantID, expectedHeld)
	if err != nil {
		return nil, err
	}
	return &ABWinnerResult{Job: job, VariantName: picked.VariantName, Released: n}, nil
}

// LatestPilot returns the newest pilot (dry run) of a campaign, nil if none.
func (r *JobRepository) LatestPilot(campaignID string) (*models.SendJob, error) {
	var id string
	err := r.db.QueryRow(`SELECT id FROM send_jobs WHERE campaign_id = ? AND COALESCE(dry_run, 0) = 1
		ORDER BY created_at DESC LIMIT 1`, campaignID).Scan(&id)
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
