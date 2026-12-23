package mcp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

func (s *Server) jobTools() []tool {
	return []tool{
		{name: "pause_job", perm: models.MCPPermJobs, add: s.addPauseJob},
		{name: "cancel_job", perm: models.MCPPermJobs, add: s.addCancelJob},
	}
}

type jobControlIn struct {
	JobID string `json:"job_id" jsonschema:"ID of the job, from list_jobs"`
}

type cancelJobIn struct {
	JobID       string `json:"job_id" jsonschema:"ID of the job, from list_jobs"`
	ConfirmCode string `json:"confirm_code,omitempty" jsonschema:"the code from the warning of the previous refused call of this tool; pass it only after the person saw the warning and explicitly agreed"`
}

type jobControlOut struct {
	JobID          string `json:"job_id"`
	Campaign       string `json:"campaign"`
	CampaignID     string `json:"campaign_id"`
	Status         string `json:"status" jsonschema:"the status the job has now"`
	PreviousStatus string `json:"previous_status"`
	Note           string `json:"note"`
}

// controlJob runs a pause or cancel and shapes the answer. change does the
// conditional update; the repository errors become answers the caller can act on.
func (s *Server) controlJob(ctx context.Context, auth *models.MCPAuth, tool, action, id string, wrongStatus string, extra map[string]any,
	change func(id string) (*repository.JobTransition, error)) (jobControlOut, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return jobControlOut{}, errors.New("job_id is required (see list_jobs)")
	}
	tr, err := change(id)
	if err != nil {
		var se *repository.JobStatusError
		switch {
		case errors.Is(err, repository.ErrJobNotFound):
			shown, _ := capText(id, 60)
			return jobControlOut{}, userErrf("job %q not found", shown)
		case errors.As(err, &se):
			return jobControlOut{}, userErrf("the job is %s: %s", se.Status, wrongStatus)
		}
		return jobControlOut{}, s.internal(strings.ReplaceAll(tool, "_", " "), err)
	}
	job, err := s.jobs.GetByID(id)
	if err != nil || job == nil {
		// the change is made; only the answer is poorer
		if err != nil {
			s.logger.Error("MCP: job lookup after change failed", "job_id", id, "error", err)
		}
		job = &models.SendJob{ID: id}
	}
	d := map[string]any{"campaign_id": job.CampaignID, "from": tr.From, "to": tr.To}
	maps.Copy(d, extra)
	s.auditEntity(ctx, auth, "job", action, id, d)
	return jobControlOut{
		JobID: id, Campaign: job.CampaignName, CampaignID: job.CampaignID, Status: tr.To, PreviousStatus: tr.From,
	}, nil
}

func (s *Server) addPauseJob(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "pause_job",
		Description: "Pause a RUNNING send job: the worker starts no new emails of it, " +
			"emails already handed to the MTA are not recalled and the few being sent at that very moment still go out. " + anyJob +
			"Only a running job can be paused; a scheduled, finished or already paused one is refused. " +
			"A pause loses nothing: the job goes on after resume_job (launch group) or from the panel, so use it when something looks wrong. " +
			"To drop a job for good, a scheduled one too, use cancel_job.",
		Annotations: writeTool("Pause job", false),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in jobControlIn) (*sdk.CallToolResult, jobControlOut, error) {
		out, err := s.controlJob(ctx, auth, "pause_job", "pause", in.JobID, "only a running job can be paused; use get_job to see its state", nil,
			s.jobs.PauseJob)
		if err != nil {
			return nil, jobControlOut{}, err
		}
		out.Note = "The job is paused: no new emails are started (those being sent at this moment may still go out). It goes on after resume_job (launch group, needs the person's explicit yes) or from the panel."
		return nil, out, nil
	})
}

func (s *Server) addCancelJob(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "cancel_job",
		Description: "Cancel a running, paused or scheduled send job, a pilot or a full launch. " + anyJob +
			"THIS CANNOT BE UNDONE: a cancelled job is never resumed and its remaining recipients get nothing; emails already handed to the MTA are not recalled and the few being sent at that very moment still go out. " +
			"To stop a running job while the person decides, use pause_job. A finished or already cancelled job is refused. " +
			"Call get_job first. " + foreignJob + consentRule,
		Annotations: &sdk.ToolAnnotations{Title: "Cancel job", DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in cancelJobIn) (*sdk.CallToolResult, jobControlOut, error) {
		foreign, err := s.confirmForeignJob(auth, "cancel_job", strings.TrimSpace(in.JobID), in.ConfirmCode, []string{"running", "paused", "scheduled"},
			func(_ *models.SendJob, st models.JobStats) (string, any, error) {
				// the count goes down while the job runs, so it is not part of the code
				return fmt.Sprintf("Cancelling cannot be undone: about %d email(s) not sent yet will never be sent.", st.Pending+st.Held), nil, nil
			})
		if err != nil {
			return nil, jobControlOut{}, err
		}
		out, err := s.controlJob(ctx, auth, "cancel_job", "cancel", in.JobID, "only a running, paused or scheduled job can be cancelled; use get_job to see its state", foreignDetails(foreign),
			s.jobs.CancelJob)
		if err != nil {
			return nil, jobControlOut{}, err
		}
		out.Note = "The job is cancelled for good: no new emails are started (those being sent at this moment may still go out)."
		return nil, out, nil
	})
}
