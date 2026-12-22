package repository

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

// SetSkippedUnsubscribed stores how many list recipients were left out at job
// start because they are unsubscribed in the list.
func (r *JobRepository) SetSkippedUnsubscribed(jobID string, n int) error {
	_, err := r.db.Exec("UPDATE send_jobs SET skipped_unsubscribed = ?, updated_at = ? WHERE id = ?",
		n, time.Now().UTC(), jobID)
	return err
}

// GetVariantTemplates returns the template sources frozen for a job, by
// variant id. Variants without a snapshot (or with a snapshot from before the
// source was stored) are absent. The rendered snapshot HTML is not read.
func (r *JobRepository) GetVariantTemplates(jobID string) (map[string]*models.JobVariantTemplate, error) {
	rows, err := r.db.Query(`
		SELECT variant_id, COALESCE(template_id, ''), COALESCE(template_version, 0),
			COALESCE(template_subject, ''), COALESCE(template_preheader, ''), template_html, COALESCE(template_text, '')
		FROM job_variant_snapshots
		WHERE job_id = ? AND template_html IS NOT NULL`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]*models.JobVariantTemplate{}
	for rows.Next() {
		t := &models.JobVariantTemplate{}
		if err := rows.Scan(&t.VariantID, &t.TemplateID, &t.TemplateVersion, &t.Subject, &t.Preheader, &t.HTML, &t.Text); err != nil {
			return nil, err
		}
		out[t.VariantID] = t
	}
	return out, rows.Err()
}

// FreezeVariantTemplate stores the snapshot of a job variant together with its
// frozen template source. An existing snapshot that already has a source is
// kept as is (the first freeze wins); one without a source is completed.
func (r *JobRepository) FreezeVariantTemplate(s *models.JobVariantSnapshot, t *models.JobVariantTemplate) error {
	return freezeVariantTemplate(r.db, s, t, false)
}

// freezeVariantTemplate stores the snapshot and frozen source of a variant.
// With keep an existing row is left alone whatever it holds.
func freezeVariantTemplate(db execer, s *models.JobVariantSnapshot, t *models.JobVariantTemplate, keep bool) error {
	links := s.Links
	if links == nil {
		links = []models.LinkInfo{}
	}
	linksJSON, err := json.Marshal(links)
	if err != nil {
		return err
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now().UTC()
	}
	conflict := `DO UPDATE SET
			variant_name = excluded.variant_name, template_id = excluded.template_id,
			template_version = excluded.template_version, html = excluded.html, links = excluded.links,
			template_subject = excluded.template_subject, template_preheader = excluded.template_preheader, template_html = excluded.template_html,
			template_text = excluded.template_text, created_at = excluded.created_at
		WHERE job_variant_snapshots.template_html IS NULL`
	if keep {
		conflict = `DO NOTHING`
	}
	_, err = db.Exec(`
		INSERT INTO job_variant_snapshots (job_id, variant_id, variant_name, template_id, template_version, html, links,
			template_subject, template_preheader, template_html, template_text, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(job_id, variant_id) `+conflict,
		s.JobID, s.VariantID, s.VariantName, t.TemplateID, t.TemplateVersion, s.HTML, string(linksJSON),
		t.Subject, t.Preheader, t.HTML, t.Text, s.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to freeze variant template: %w", err)
	}
	return nil
}

// GetCampaignSettings returns the campaign settings frozen for a job, or nil
// when the job has not frozen them yet.
func (r *JobRepository) GetCampaignSettings(jobID string) (*models.JobCampaignSettings, error) {
	var data string
	err := r.db.QueryRow("SELECT settings FROM job_campaign_settings WHERE job_id = ?", jobID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := &models.JobCampaignSettings{}
	if err := json.Unmarshal([]byte(data), s); err != nil {
		return nil, fmt.Errorf("parse frozen campaign settings: %w", err)
	}
	return s, nil
}

// FreezeCampaignSettings stores the campaign settings of a job. It is
// write-once: when the job already has them, the stored ones are kept. The
// settings the job ends up with are returned either way, never nil without an
// error.
func (r *JobRepository) FreezeCampaignSettings(jobID string, s *models.JobCampaignSettings) (*models.JobCampaignSettings, error) {
	data, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if _, err := r.db.Exec(`
		INSERT INTO job_campaign_settings (job_id, settings, created_at) VALUES (?, ?, ?)
		ON CONFLICT(job_id) DO NOTHING`, jobID, string(data), time.Now().UTC()); err != nil {
		return nil, fmt.Errorf("failed to freeze campaign settings: %w", err)
	}
	// the row is never updated, so this is what the first freeze stored
	kept, err := r.GetCampaignSettings(jobID)
	if err != nil {
		return nil, err
	}
	if kept == nil {
		return nil, fmt.Errorf("campaign settings of job %s are missing right after the freeze", jobID)
	}
	return kept, nil
}

// FreezeJobSettings freezes the campaign settings of a job from the campaign,
// its variants and the global variables as they are now, if the job has not
// frozen them yet, and returns the stored ones. The worker calls it for a job
// that started without a freeze (it was running at upgrade time, or a retry
// dropped the snapshot).
func (r *JobRepository) FreezeJobSettings(jobID string) (*models.JobCampaignSettings, error) {
	tx, err := r.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := freezeJobSettings(tx, jobID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	kept, err := r.GetCampaignSettings(jobID)
	if err != nil {
		return nil, err
	}
	if kept == nil {
		return nil, fmt.Errorf("campaign settings of job %s are missing right after the freeze", jobID)
	}
	return kept, nil
}

// freezeJobSettings is FreezeJobSettings inside a transaction: the launch, the
// start of a scheduled job and a restart freeze in the same transaction that
// sets the job running. The job's own open tracking is made consistent with
// the frozen campaign one (it stays off when the launch had no public origin).
func freezeJobSettings(tx *sql.Tx, jobID string) error {
	var exists int
	if err := tx.QueryRow("SELECT COUNT(*) FROM job_campaign_settings WHERE job_id = ?", jobID).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return nil
	}
	s := &models.JobCampaignSettings{SubjectOverrides: map[string]string{}, GlobalVariables: map[string]string{}}
	err := tx.QueryRow(`
		SELECT c.id, c.name, COALESCE(c.from_email, ''), COALESCE(c.from_name, ''), COALESCE(c.reply_to, ''), COALESCE(c.variables, ''),
			COALESCE(c.track_opens, 0), COALESCE(c.track_clicks, 0), COALESCE(c.add_utm, 0)
		FROM send_jobs j JOIN campaigns c ON c.id = j.campaign_id WHERE j.id = ?`, jobID).
		Scan(&s.CampaignID, &s.Name, &s.FromEmail, &s.FromName, &s.ReplyTo, &s.Variables, &s.TrackOpens, &s.TrackClicks, &s.AddUTM)
	if err != nil {
		return fmt.Errorf("load campaign of job %s: %w", jobID, err)
	}
	if err := scanPairs(tx, `SELECT id, COALESCE(subject_override, '') FROM campaign_variants WHERE campaign_id = ?`, s.SubjectOverrides, s.CampaignID); err != nil {
		return err
	}
	if err := scanPairs(tx, `SELECT key, value FROM global_variables`, s.GlobalVariables); err != nil {
		return err
	}
	if _, ok := s.GlobalVariables["current_year"]; !ok {
		s.GlobalVariables["current_year"] = strconv.Itoa(time.Now().Year())
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO job_campaign_settings (job_id, settings, created_at) VALUES (?, ?, ?)
		ON CONFLICT(job_id) DO NOTHING`, jobID, string(data), time.Now().UTC()); err != nil {
		return fmt.Errorf("failed to freeze campaign settings: %w", err)
	}
	_, err = tx.Exec(`UPDATE send_jobs SET track_opens = CASE WHEN ? THEN COALESCE(track_opens, 1) ELSE 0 END WHERE id = ?`, s.TrackOpens, jobID)
	return err
}

func scanPairs(tx *sql.Tx, query string, into map[string]string, args ...any) error {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		into[k] = v
	}
	return rows.Err()
}
