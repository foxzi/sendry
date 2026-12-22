package mcp

import (
	"context"
	"errors"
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
func (s *Server) controlJob(ctx context.Context, auth *models.MCPAuth, tool, action, id string, wrongStatus string,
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
		case errors.Is(err, repository.ErrJobNotOwned):
			return jobControlOut{}, s.refused(auth, tool, "job not owned", userErrf(
				"cancel_job only cancels pilots launched through MCP by the owner of this token; this job is not one of them. "+
					"Use pause_job to stop it, and cancel it in the panel if that is needed"))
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
	s.auditEntity(ctx, auth, "job", action, id, map[string]any{
		"campaign_id": job.CampaignID, "from": tr.From, "to": tr.To,
	})
	return jobControlOut{
		JobID: id, Campaign: job.CampaignName, CampaignID: job.CampaignID, Status: tr.To, PreviousStatus: tr.From,
	}, nil
}

func (s *Server) addPauseJob(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "pause_job",
		Description: "Pause a RUNNING send job (any job, a pilot or a full launch, started from the panel or MCP): the worker starts no new emails of it, " +
			"emails already handed to the MTA are not recalled and the few being sent at that very moment still go out. Only a running job can be paused; a scheduled, finished or already paused one is refused. " +
			"A person resumes the job in the panel (or you with resume_job, when the token has the launch group and the job was launched through MCP), so use this when something looks wrong. " +
			"To drop a job for good use cancel_job (limited to your own pilots).",
		Annotations: writeTool("Pause job", false),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in jobControlIn) (*sdk.CallToolResult, jobControlOut, error) {
		out, err := s.controlJob(ctx, auth, "pause_job", "pause", in.JobID, "only a running job can be paused; use get_job to see its state",
			s.jobs.PauseJob)
		if err != nil {
			return nil, jobControlOut{}, err
		}
		out.Note = "The job is paused: no new emails are started (those being sent at this moment may still go out). A person resumes or cancels it in the panel; a job launched through MCP can be resumed with resume_job (launch group) after the person's explicit yes."
		return nil, out, nil
	})
}

func (s *Server) addCancelJob(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "cancel_job",
		Description: "Cancel a pilot launched through MCP BY THE OWNER OF THIS TOKEN (launch_pilot, by any token of the same user): a running, paused or scheduled one. " +
			"THIS CANNOT BE UNDONE: a cancelled job is never resumed; emails already handed to the MTA are not recalled and the few being sent at that very moment still go out. " +
			"Any other job (launched in the panel, or by another user) is refused: pause it with pause_job and let a person cancel it in the panel. " +
			"A finished or already cancelled job is refused.",
		Annotations: &sdk.ToolAnnotations{Title: "Cancel pilot", DestructiveHint: ptr(true), OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in jobControlIn) (*sdk.CallToolResult, jobControlOut, error) {
		out, err := s.controlJob(ctx, auth, "cancel_job", "cancel", in.JobID, "only a running, paused or scheduled job can be cancelled; use get_job to see its state",
			func(id string) (*repository.JobTransition, error) { return s.jobs.CancelMCPPilot(id, auth.User.ID) })
		if err != nil {
			return nil, jobControlOut{}, err
		}
		out.Note = "The pilot is cancelled for good: no new emails are started (those being sent at this moment may still go out)."
		return nil, out, nil
	})
}
